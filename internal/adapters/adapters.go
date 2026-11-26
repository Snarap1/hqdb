// Package adapters opens connections for a profile's adapter: postgres,
// mysql, mssql, odbc (compat), clickhouse, redis, or mongodb. Open and
// OpenDatabase open plain connections; OpenReusable opens one the MCP
// server keeps across tool calls (ADR-0006).
package adapters

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/redis/go-redis/v9"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Snarap1/hqdb/internal/config"
	"github.com/Snarap1/hqdb/internal/secrets"
)

// DB is an open connection to one profile. The terminal UI and the MCP
// server each open their own, so they never share session state.
type DB interface {
	// Kind is the adapter name: postgres, mysql, mssql, odbc, clickhouse, redis, or mongodb.
	Kind() string
	// Close releases the connection.
	Close()
}

// SQL is a database/sql-backed connection.
type SQL struct {
	kind string
	db   *sql.DB
	// profile and database are set only on a postgres connection: the Profile
	// it was opened from, and the Database it was explicitly bound to ("" for
	// the login's default). They let it open sibling connections to the
	// other Databases of the same server (ForDatabase, ADR-0004).
	profile  map[string]any
	database string
	// epoch is set only on a postgres connection opened by OpenReusable;
	// it arms the session reset between checkouts (ADR-0006).
	epoch *sessionEpoch
	// stateless is set on a clickhouse connection over HTTP, where every
	// request is its own session.
	stateless bool
}

func (c *SQL) Kind() string { return c.kind }
func (c *SQL) Close()       { _ = c.db.Close() }

// SQL exposes the underlying handle; it is only valid for SQL adapters.
func (c *SQL) SQL() *sql.DB { return c.db }

// Redis is a go-redis connection.
type Redis struct {
	client *redis.Client
	sep    string
}

func (c *Redis) Kind() string { return "redis" }
func (c *Redis) Close()       { _ = c.client.Close() }

// Redis exposes the underlying client; it is only valid for redis profiles.
func (c *Redis) Redis() *redis.Client { return c.client }

// Sep is the key separator configured for the redis profile.
func (c *Redis) Sep() string { return c.sep }

// Open validates the profile and opens a fresh connection for its
// adapter.
func Open(p map[string]any) (DB, error) {
	q, adapter, err := resolved(context.Background(), p)
	if err != nil {
		return nil, err
	}
	return openAdapter(adapter, q)
}

// resolved validates p and returns a copy of it with every secret
// reference expanded (internal/secrets), together with p's adapter.
// Resolution happens here, at the public entries, and nowhere else: both
// front ends and hqdb check reach a database only through them, while the
// rest of the program (list_profiles, the pool's hash, ADR-0006) keeps
// seeing the raw table from the config file. Validation runs after the
// expansion, so a reference may fill any string option and the expanded
// value is still checked.
func resolved(ctx context.Context, p map[string]any) (map[string]any, string, error) {
	files, err := config.SecretFiles()
	if err != nil {
		return nil, "", err
	}
	q, err := secrets.Resolve(ctx, p, files)
	if err != nil {
		return nil, "", err
	}
	adapter, err := config.Validate(q)
	if err != nil {
		return nil, "", err
	}
	return q, adapter, nil
}

// openAdapter opens the resolved, validated profile q for adapter.
func openAdapter(adapter string, q map[string]any) (DB, error) {
	switch adapter {
	case "postgres":
		return openPostgres(q)
	case "mysql":
		return openMySQL(q)
	case "mssql", "odbc":
		return openMSSQL(q, adapter)
	case "clickhouse":
		return openClickHouse(q)
	case "redis":
		return openRedis(q)
	case "mongodb":
		return openMongo(q)
	default:
		return nil, fmt.Errorf("adapter %q is not supported; supported: %s", adapter, config.SupportedAdapters)
	}
}

// ErrNotSQL is the error for a tool that only works on SQL profiles, naming
// the redis or mongodb equivalent when the profile is one of those.
func ErrNotSQL(kind, tool string) error {
	switch kind {
	case "redis":
		return fmt.Errorf("%s is not available for redis; use run_redis", tool)
	case "mongodb":
		return fmt.Errorf("%s is not available for mongodb; use run_mongo", tool)
	}
	return fmt.Errorf("%s is not available for %s", tool, kind)
}

// hostPort returns host and port with the given defaults; an empty host
// becomes localhost so DSNs never silently fall back to a unix socket.
func hostPort(p map[string]any, defaultHost string, defaultPort int) (string, int, error) {
	host, err := config.OptStr(p, "host")
	if err != nil {
		return "", 0, err
	}
	if host == "" {
		host = defaultHost
	}
	port, ok, err := config.OptInt(p, "port")
	if err != nil {
		return "", 0, err
	}
	if !ok || port == 0 {
		port = defaultPort
	}
	return host, port, nil
}

// pgKV renders one libpq keyword/value pair, or "" when the value is empty so
// the caller can drop it. A value containing whitespace, a quote or a
// backslash is single-quoted, since the keyword/value format is
// whitespace-separated.
func pgKV(key, value string) string {
	if value == "" {
		return ""
	}
	if strings.ContainsAny(value, " \t\n\r\v\f'\\") {
		return key + "='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
	}
	return key + "=" + value
}

// pgDSN joins the non-empty pairs into a libpq keyword/value connection string.
func pgDSN(pairs ...string) string {
	kept := pairs[:0:0]
	for _, p := range pairs {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, " ")
}

func openMySQL(p map[string]any) (DB, error) {
	p, err := config.FillFromURL(p, "mysql")
	if err != nil {
		return nil, err
	}
	host, port, err := hostPort(p, "localhost", 3306)
	if err != nil {
		return nil, err
	}
	user, err := config.OptStr(p, "user")
	if err != nil {
		return nil, err
	}
	pass, err := config.OptStr(p, "password")
	if err != nil {
		return nil, err
	}
	dbname, err := config.DBOpt(p)
	if err != nil {
		return nil, err
	}
	tlsOpt, err := config.OptStr(p, "tls")
	if err != nil {
		return nil, err
	}
	if tlsOpt == "" {
		tlsOpt = "false"
	}
	dsn := fmt.Sprintf("%s:%s@tcp(%s)/%s?parseTime=true&tls=%s",
		user, pass, net.JoinHostPort(host, strconv.Itoa(port)), dbname, tlsOpt)
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, err
	}
	return &SQL{kind: "mysql", db: db}, nil
}

func openMSSQL(p map[string]any, adapter string) (DB, error) {
	var host string
	var port int
	var user, pass, dbname, encrypt string
	if adapter == "odbc" {
		cs, err := config.OptConnStr(p)
		if err != nil {
			return nil, err
		}
		if cs == "" {
			return nil, fmt.Errorf("adapter \"odbc\" requires conn_str")
		}
		opts, err := parseODBC(cs)
		if err != nil {
			return nil, err
		}
		host, port, user, pass, dbname, encrypt = opts.host, opts.port, opts.user, opts.password, opts.database, opts.encrypt
	} else {
		p, err := config.FillFromURL(p, "mssql")
		if err != nil {
			return nil, err
		}
		var err2 error
		host, port, err2 = hostPort(p, "localhost", 1433)
		if err2 != nil {
			return nil, err2
		}
		if user, err = config.OptStr(p, "user"); err != nil {
			return nil, err
		}
		if pass, err = config.OptStr(p, "password"); err != nil {
			return nil, err
		}
		if dbname, err = config.DBOpt(p); err != nil {
			return nil, err
		}
		if encrypt, err = config.OptStr(p, "encrypt"); err != nil {
			return nil, err
		}
	}
	if encrypt == "" {
		encrypt = "disable"
	}
	// The ODBC driver is not used; go-mssqldb speaks TDS directly.
	dsn := fmt.Sprintf("sqlserver://%s:%s@%s?database=%s&encrypt=%s",
		user, pass, net.JoinHostPort(host, strconv.Itoa(port)), dbname, encrypt)
	params, err := msdsn.Parse(dsn)
	if err != nil {
		return nil, err
	}
	// NewConnectorWithProcessQueryText rewrites '?' placeholders to '@pN',
	// matching the '?' convention the catalog and ddl packages use for
	// every other adapter.
	db := sql.OpenDB(mssql.NewConnectorWithProcessQueryText(params))
	return &SQL{kind: adapter, db: db}, nil
}

// odbcConn is the subset of an ODBC connection string hqdb understands.
type odbcConn struct {
	driver   string
	host     string
	port     int
	database string
	user     string
	password string
	encrypt  string
}

// parseODBC splits an ODBC connection string into its keys. Values may be
// braced ({ODBC Driver 18 for SQL Server}), which is how real profiles quote
// the driver name.
func parseODBC(cs string) (odbcConn, error) {
	var out odbcConn
	for _, field := range splitODBCFields(cs) {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = unbraceODBCValue(strings.TrimSpace(value))
		switch key {
		case "driver":
			out.driver = value
		case "server", "data source", "addr", "address", "network address":
			host, portStr, hasPort := strings.Cut(value, ",")
			out.host = strings.TrimSpace(host)
			if hasPort {
				if strings.Contains(portStr, ",") {
					return out, fmt.Errorf("could not parse port from ODBC Server %q", value)
				}
				n, err := strconv.Atoi(strings.TrimSpace(portStr))
				if err != nil {
					return out, fmt.Errorf("could not parse port from ODBC Server %q: %v", value, err)
				}
				out.port = n
			}
		case "database", "initial catalog":
			out.database = value
		case "uid", "user", "username":
			out.user = value
		case "pwd", "password":
			out.password = value
		case "encrypt":
			out.encrypt = mapEncrypt(value)
		}
	}
	if out.host == "" {
		return out, fmt.Errorf("ODBC conn_str has no Server: %s", config.RedactConnStr(cs))
	}
	if out.port == 0 {
		out.port = 1433
	}
	return out, nil
}

// splitODBCFields splits on ';' while keeping braced values intact.
func splitODBCFields(cs string) []string {
	var fields []string
	var cur strings.Builder
	braced := false
	for _, r := range cs {
		switch {
		case r == '{':
			braced = true
			cur.WriteRune(r)
		case r == '}':
			braced = false
			cur.WriteRune(r)
		case r == ';' && !braced:
			fields = append(fields, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		fields = append(fields, cur.String())
	}
	return fields
}

func unbraceODBCValue(v string) string {
	if len(v) >= 2 && strings.HasPrefix(v, "{") && strings.HasSuffix(v, "}") {
		return v[1 : len(v)-1]
	}
	return v
}

// mapEncrypt translates the ODBC Encrypt values into go-mssqldb encrypt values.
func mapEncrypt(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "no", "false", "0", "optional":
		return "disable"
	case "strict":
		return "strict"
	default:
		return "true"
	}
}

// defaultClickHouseProtocol is HTTP for the HTTP ports and native otherwise.
func defaultClickHouseProtocol(port int) clickhouse.Protocol {
	if port == 8123 || port == 8443 {
		return clickhouse.HTTP
	}
	return clickhouse.Native
}

// clickhouseProtocol maps a profile protocol value to the driver protocol.
func clickhouseProtocol(name string) (clickhouse.Protocol, error) {
	switch name {
	case "http", "https":
		return clickhouse.HTTP, nil
	case "native":
		return clickhouse.Native, nil
	}
	return 0, fmt.Errorf("clickhouse protocol must be \"http\" or \"native\" (got %q)", name)
}

func openClickHouse(p map[string]any) (DB, error) {
	p, err := config.FillFromURL(p, "clickhouse")
	if err != nil {
		return nil, err
	}
	host, port, err := hostPort(p, "localhost", 8123)
	if err != nil {
		return nil, err
	}
	user, err := config.OptStr(p, "user")
	if err != nil {
		return nil, err
	}
	pass, err := config.OptStr(p, "password")
	if err != nil {
		return nil, err
	}
	database, err := config.OptStr(p, "database")
	if err != nil {
		return nil, err
	}
	if database == "" {
		database, err = config.DBOpt(p)
		if err != nil {
			return nil, err
		}
	}
	secure, err := config.OptBool(p, "secure")
	if err != nil {
		return nil, err
	}
	protocol, err := config.OptStr(p, "protocol")
	if err != nil {
		return nil, err
	}
	opts := &clickhouse.Options{
		Addr: []string{net.JoinHostPort(host, strconv.Itoa(port))},
		Auth: clickhouse.Auth{Database: database, Username: user, Password: pass},
	}
	if protocol == "" {
		opts.Protocol = defaultClickHouseProtocol(port)
	} else {
		proto, err := clickhouseProtocol(protocol)
		if err != nil {
			return nil, err
		}
		opts.Protocol = proto
	}
	if secure {
		opts.TLS = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	}
	db := clickhouse.OpenDB(opts)
	// clickhouse-go sends no session_id over HTTP, so SET and temporary
	// tables last for one request only.
	return &SQL{kind: "clickhouse", db: db, stateless: opts.Protocol == clickhouse.HTTP}, nil
}

func openRedis(p map[string]any) (DB, error) { return openRedisWith(p, false) }

// openRedisWith opens a redis client; a reusable one (ADR-0006) never
// retries a command, because go-redis retries on network errors, and a
// write whose reply was lost would then run twice. A dead pooled
// connection is still replaced before a command is sent: go-redis checks
// an idle connection's health when it takes it from its pool.
func openRedisWith(p map[string]any, reusable bool) (DB, error) {
	host, port, err := hostPort(p, "localhost", 6379)
	if err != nil {
		return nil, err
	}
	user, err := config.OptStr(p, "user")
	if err != nil {
		return nil, err
	}
	pass, err := config.OptStr(p, "password")
	if err != nil {
		return nil, err
	}
	dbNum, _, err := config.OptInt(p, "database")
	if err != nil {
		return nil, err
	}
	secure, err := config.OptBool(p, "secure")
	if err != nil {
		return nil, err
	}
	sep, err := config.OptStr(p, "separator")
	if err != nil {
		return nil, err
	}
	if sep == "" {
		sep = ":"
	}
	opts := &redis.Options{
		Addr:     net.JoinHostPort(host, strconv.Itoa(port)),
		Username: user,
		Password: pass,
		DB:       dbNum,
	}
	if reusable {
		opts.MaxRetries = -1
	}
	if secure {
		opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	}
	return &Redis{client: redis.NewClient(opts), sep: sep}, nil
}
