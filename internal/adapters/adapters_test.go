package adapters

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Snarap1/hqdb/internal/config"
)

// secretsFor isolates config discovery in a temp HOME and returns the
// path of the secrets file beside the config.
func secretsFor(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, ".config"))
	cfgPath := filepath.Join(dir, "hqdb.toml")
	if err := os.WriteFile(cfgPath, []byte("[profiles.p]\nadapter = \"postgres\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HQDB_CONFIG", cfgPath)
	path := filepath.Join(dir, config.SecretFileName)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseODBC(t *testing.T) {
	cases := []struct {
		name string
		conn string
		want odbcConn
	}{
		{
			name: "mssql driver string",
			conn: "Driver={ODBC Driver 18 for SQL Server};Server=127.0.0.1,1433;Database=dev_db;Uid=sa;Pwd=pw;Encrypt=no;",
			want: odbcConn{
				driver:   "ODBC Driver 18 for SQL Server",
				host:     "127.0.0.1",
				port:     1433,
				database: "dev_db",
				user:     "sa",
				password: "pw",
				encrypt:  "disable",
			},
		},
		{
			name: "server without port defaults to 1433",
			conn: "Server=127.0.0.1;Database=dev_db;",
			want: odbcConn{host: "127.0.0.1", port: 1433, database: "dev_db"},
		},
		{
			name: "encrypt mandatory maps to true",
			conn: "Server=127.0.0.1;Encrypt=yes;",
			want: odbcConn{host: "127.0.0.1", port: 1433, encrypt: "true"},
		},
		{
			name: "encrypt strict stays strict",
			conn: "Server=127.0.0.1;Encrypt=strict;",
			want: odbcConn{host: "127.0.0.1", port: 1433, encrypt: "strict"},
		},
		{
			name: "braced value keeps semicolons out of the split",
			conn: "Driver={ODBC;Driver 18};Server=127.0.0.1;",
			want: odbcConn{driver: "ODBC;Driver 18", host: "127.0.0.1", port: 1433},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseODBC(tc.conn)
			if err != nil {
				t.Fatalf("parseODBC(%q): %v", tc.conn, err)
			}
			if got != tc.want {
				t.Errorf("parseODBC(%q) = %+v, want %+v", tc.conn, got, tc.want)
			}
		})
	}
}

func TestParseODBCMissingServer(t *testing.T) {
	if _, err := parseODBC("Driver={X};Database=db;"); err == nil {
		t.Error("expected an error when the ODBC string has no Server")
	}
}

func TestClickHouseProtocolDefault(t *testing.T) {
	cases := []struct {
		port int
		want clickhouse.Protocol
	}{
		{8123, clickhouse.HTTP},
		{8443, clickhouse.HTTP},
		{9000, clickhouse.Native},
		{59000, clickhouse.Native},
	}
	for _, tc := range cases {
		if got := defaultClickHouseProtocol(tc.port); got != tc.want {
			t.Errorf("port %d: protocol = %v, want %v", tc.port, got, tc.want)
		}
	}
}

func TestErrNotSQLNamesRedisEquivalent(t *testing.T) {
	if got := ErrNotSQL("redis", "run_query").Error(); got != "run_query is not available for redis; use run_redis" {
		t.Errorf("got %q", got)
	}
	if got := ErrNotSQL("duckdb", "run_query").Error(); got != "run_query is not available for duckdb" {
		t.Errorf("got %q", got)
	}
}

func TestOpenRejectsUnknownProfileKey(t *testing.T) {
	// Open validates before touching any driver.
	_, err := Open(map[string]any{"adapter": "postgres", "nope": "x"})
	if err == nil {
		t.Fatal("expected an error for an unknown profile key")
	}
	want := `unknown option "nope" for adapter "postgres"; valid options: access, adapter, conn_str, database, dbname, host, mask, password, port, sslmode, user`
	if err.Error() != want {
		t.Errorf("got %q, want %q", err, want)
	}
}

// A bare `dbname=` is not a valid libpq pair: the pgx parser reads the next
// token as the value, so the following pair is swallowed and the server is
// asked for a database named after the next keyword. openPostgres must drop
// empty pairs instead, leaving the login's default database in effect.
func TestPostgresDSNOmitsEmptyPairs(t *testing.T) {
	dsn := pgDSN(
		pgKV("host", "10.0.0.5"),
		pgKV("port", "5432"),
		pgKV("user", "app"),
		pgKV("password", ""),
		pgKV("dbname", ""),
		pgKV("sslmode", "prefer"),
	)
	cfg, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgconn.ParseConfig(%q): %v", dsn, err)
	}
	if cfg.Database != "" {
		t.Errorf("Database = %q, want empty so the server picks the login default", cfg.Database)
	}
	if cfg.User != "app" || cfg.Host != "10.0.0.5" || cfg.Port != 5432 {
		t.Errorf("host/port/user mangled: %s:%d %q", cfg.Host, cfg.Port, cfg.User)
	}
	if cfg.TLSConfig == nil {
		t.Error("sslmode=prefer was lost")
	}
}

// A password or user with spaces must survive the whitespace-separated
// keyword/value format, and an explicit dbname must be carried through.
func TestPostgresDSNQuotesSpecialValues(t *testing.T) {
	dsn := pgDSN(
		pgKV("host", "127.0.0.1"),
		pgKV("port", "5432"),
		pgKV("user", "odd user"),
		pgKV("password", `p a\s'`),
		pgKV("dbname", "appdb"),
		pgKV("sslmode", "disable"),
	)
	cfg, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgconn.ParseConfig(%q): %v", dsn, err)
	}
	if cfg.User != "odd user" {
		t.Errorf("User = %q, want %q", cfg.User, "odd user")
	}
	if cfg.Password != `p a\s'` {
		t.Errorf("Password = %q, want %q", cfg.Password, `p a\s'`)
	}
	if cfg.Database != "appdb" {
		t.Errorf("Database = %q, want %q", cfg.Database, "appdb")
	}
}

func TestMongoURI(t *testing.T) {
	cases := []struct {
		name    string
		profile map[string]any
		uri, db string
	}{
		{"defaults", map[string]any{"adapter": "mongodb"}, "mongodb://localhost:27017", ""},
		{"host keys", map[string]any{"host": "db1", "port": int64(27018), "database": "app"}, "mongodb://db1:27018", "app"},
		{"conn_str db", map[string]any{"conn_str": "mongodb://u:p@a:1,b:2/app?replicaSet=rs0"}, "mongodb://u:p@a:1,b:2/app?replicaSet=rs0", "app"},
		{"explicit db wins", map[string]any{"conn_str": "mongodb+srv://c.example.net/app", "database": "other"}, "mongodb+srv://c.example.net/app", "other"},
	}
	for _, c := range cases {
		uri, db, err := mongoURI(c.profile)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if uri != c.uri || db != c.db {
			t.Errorf("%s: got (%q, %q), want (%q, %q)", c.name, uri, db, c.uri, c.db)
		}
	}
	if _, _, err := mongoURI(map[string]any{"conn_str": "postgres://x"}); err == nil {
		t.Error("non-mongodb conn_str: want error")
	}
}

func TestErrNotSQLMongo(t *testing.T) {
	if got := ErrNotSQL("mongodb", "run_query").Error(); got != "run_query is not available for mongodb; use run_mongo" {
		t.Errorf("got %q", got)
	}
}

func TestParseODBCMissingServerDoesNotLeakPassword(t *testing.T) {
	_, err := parseODBC("Driver={X};Database=db;Uid=sa;Pwd=secret;")
	if err == nil {
		t.Fatal("expected an error when the ODBC string has no Server")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error leaks the password: %v", err)
	}
	want := "ODBC conn_str has no Server: Driver={X};Database=db;Uid=sa;Pwd=***;"
	if err.Error() != want {
		t.Errorf("got %q, want %q", err, want)
	}
}

func TestOpenResolvesSecretReferences(t *testing.T) {
	// A broken reference fails Open before any dial, so the wiring of
	// secrets.Resolve into the public entries is observable without a
	// driver or network.
	path := secretsFor(t, "PW = \"pw\"\n")
	_, err := Open(map[string]any{"adapter": "postgres", "host": "127.0.0.1",
		"password": "${file:MISSING}"})
	want := "secret reference ${file:MISSING}: MISSING is not set in " + path + "; run hqdb setup or add the key"
	if err == nil || err.Error() != want {
		t.Errorf("Open = %v, want %q", err, want)
	}
	// The key the file carries resolves, so the failure moves past the
	// reference to the connection itself.
	_, err = Open(map[string]any{"adapter": "postgres", "host": "127.0.0.1", "port": int64(1),
		"password": "${file:PW}"})
	if err != nil && strings.Contains(err.Error(), "secret reference") {
		t.Errorf("a resolvable reference still failed: %v", err)
	}
}

func TestOpenRefusesRemovedForms(t *testing.T) {
	// The removed forms fail Open before any driver work, proving the
	// wiring of secrets.Resolve into the public entries without opening a
	// connection.
	p := map[string]any{"adapter": "postgres", "host": "127.0.0.1",
		"password": "${cmd:pass show db/prod}"}
	_, err := Open(p)
	want := "secret reference ${cmd:pass show db/prod}: the ${cmd:...} form is no longer supported; " +
		"store the value in hqdb.secrets.toml and reference it as ${file:KEY}"
	if err == nil || err.Error() != want {
		t.Errorf("Open = %v, want %q", err, want)
	}
}
