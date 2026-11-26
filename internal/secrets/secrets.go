// Package secrets resolves secret references in Profile values, so a
// config file can name where a secret lives instead of holding the secret
// itself (ADR-0008). Two reference forms are expanded in every string
// value, including inside a longer value such as a conn_str URL:
//
//   - ${cmd:command}: the standard output of command, run through the
//     shell, with trailing carriage returns and newlines trimmed. This
//     reaches every secret manager with a CLI (pass, 1Password, vault,
//     the OS keychain utilities) without hqdb knowing any of them.
//   - ${file:KEY}: the value of KEY in a hqdb.secrets.toml beside a config
//     file (config.SecretFiles). It needs no CLI and no shell, so it works
//     on every platform, and it lets a team commit the config while each
//     member keeps the values in their own untracked file.
//
// A string that matches neither form is literal text, so a password
// written in the file keeps working. The removed ${env:NAME} form is an
// error rather than a literal: a config written for it must not quietly
// send "${env:NAME}" as the password.
package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	toml "github.com/pelletier/go-toml/v2"
)

// ref matches one secret reference. The body cannot contain "}", which
// keeps the form unambiguous inside braced ODBC values.
var ref = regexp.MustCompile(`\$\{(env|cmd|file):([^}]*)\}`)

// cmdTimeout bounds one secret command, so a command waiting on a prompt
// (an unlocked keyring, an agent asking for a passphrase) fails the call
// instead of hanging it.
const cmdTimeout = 30 * time.Second

// cacheTTL is how long a command's output is reused (see cacheEntry).
const cacheTTL = 5 * time.Minute

var (
	cacheMu sync.Mutex
	cache   = map[string]cacheEntry{}
	// now is the clock, replaced in tests.
	now = time.Now
)

// cacheEntry is one command's output. A connection is opened with the
// Profile's secrets resolved, and the pool already reuses connections
// (ADR-0006), so the cache only keeps a command from running on every
// call for adapters whose connections reopen after statements (mysql,
// clickhouse native, redis); a rotated secret reaches a new connection
// within the TTL.
type cacheEntry struct {
	val string
	at  time.Time
}

// Resolve returns a copy of p with every secret reference in its string
// values expanded: strings, and the string elements of lists (the ODBC
// conn_str form). files are the secrets files ${file:KEY} reads, highest
// priority first. Non-string values are copied as they are, and p itself
// is never modified, so the config's raw tables stay comparable (the MCP
// pool hashes them, ADR-0006). A resolved value is not rescanned, so a
// secret containing "${" cannot trigger another lookup.
func Resolve(ctx context.Context, p map[string]any, files []string) (map[string]any, error) {
	q := make(map[string]any, len(p))
	for k, v := range p {
		switch t := v.(type) {
		case string:
			s, err := Expand(ctx, t, files)
			if err != nil {
				return nil, err
			}
			q[k] = s
		case []any:
			list := make([]any, len(t))
			for i, e := range t {
				s, ok := e.(string)
				if !ok {
					list[i] = e
					continue
				}
				es, err := Expand(ctx, s, files)
				if err != nil {
					return nil, err
				}
				list[i] = es
			}
			q[k] = list
		default:
			q[k] = v
		}
	}
	return q, nil
}

// HasReference reports whether s carries any secret reference.
func HasReference(s string) bool {
	return ref.MatchString(s)
}

// FileKeys returns the keys s names through ${file:KEY}, in the order
// they appear. hqdb setup uses it to find the values a shared config
// still needs.
func FileKeys(s string) []string {
	var keys []string
	for _, m := range ref.FindAllStringSubmatch(s, -1) {
		if m[1] == "file" {
			keys = append(keys, m[2])
		}
	}
	return keys
}

// Expand expands every reference in s, returning s unchanged when it has
// none. files are the secrets files ${file:KEY} reads.
func Expand(ctx context.Context, s string, files []string) (string, error) {
	matches := ref.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s, nil
	}
	fs := newFiles(files)
	var b strings.Builder
	last := 0
	for _, m := range matches {
		kind, body := s[m[2]:m[3]], s[m[4]:m[5]]
		b.WriteString(s[last:m[0]])
		var (
			val string
			err error
		)
		switch kind {
		case "env":
			err = fmt.Errorf("secret reference ${env:%s}: the ${env:...} form is no longer supported; "+
				"store the value in %s and reference it as ${file:KEY}, or use ${cmd:command}",
				body, filepath.Base(hintFile(files)))
		case "cmd":
			val, err = runCmd(ctx, body)
		case "file":
			val, err = fs.value(body)
		}
		if err != nil {
			return "", err
		}
		b.WriteString(val)
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String(), nil
}

// hintFile is the secrets file the error messages name: the first one,
// which is the most specific for the Profiles being opened.
func hintFile(files []string) string {
	if len(files) == 0 {
		return "hqdb.secrets.toml"
	}
	return files[0]
}

// runCmd resolves one ${cmd:command} reference.
func runCmd(ctx context.Context, command string) (string, error) {
	if command == "" {
		return "", fmt.Errorf("secret reference ${cmd:}: command is empty")
	}
	if v, ok := cached(command); ok {
		return v, nil
	}
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	c := shellCmd(ctx, command)
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("secret reference ${cmd:%s}: command timed out after %s", command, cmdTimeout)
	}
	if err != nil {
		return "", fmt.Errorf("secret reference ${cmd:%s}: command failed: %v%s",
			command, err, hint(stderr.String()))
	}
	v := strings.TrimRight(stdout.String(), "\r\n")
	store(command, v)
	return v, nil
}

// hint appends the command's first stderr line to a failure, since that is
// where a secret manager says why it failed.
func hint(stderr string) string {
	stderr = strings.TrimSpace(stderr)
	if stderr == "" {
		return ""
	}
	if i := strings.IndexByte(stderr, '\n'); i >= 0 {
		stderr = stderr[:i]
	}
	const max = 120
	if len(stderr) > max {
		stderr = stderr[:max] + "..."
	}
	return ": " + stderr
}

// shellCmd runs command through the system shell, so a reference can use
// quoting and pipes exactly as its user would type them.
func shellCmd(ctx context.Context, command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.CommandContext(ctx, "cmd", "/C", command)
	}
	return exec.CommandContext(ctx, "sh", "-c", command)
}

func cached(command string) (string, bool) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	e, ok := cache[command]
	if !ok || now().Sub(e.at) > cacheTTL {
		return "", false
	}
	return e.val, true
}

func store(command, val string) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	cache[command] = cacheEntry{val: val, at: now()}
}

// lookupStatus is what one secrets-file key turned out to be.
type lookupStatus int

const (
	// valueFound: the key carries a non-empty string.
	valueFound lookupStatus = iota
	// keyAbsent: no readable secrets file sets the key.
	keyAbsent
	// valueEmpty: the key is set, but to "".
	valueEmpty
	// valueNotString: the key is set to a non-string value.
	valueNotString
	// fileUnreadable: a secrets file exists but could not be read.
	fileUnreadable
)

// lookup is one key's answer from the secrets files.
type lookup struct {
	status lookupStatus
	value  string
	// path is the file that answered: the one carrying the key, or the
	// highest-priority one that exists when no file carries it.
	path string
	// err is the read or parse error behind fileUnreadable.
	err error
}

// find looks key up in the secrets files, highest priority first: the
// first file that sets the key answers, even when the answer is empty.
func (f *fileSet) find(key string) lookup {
	var firstExisting string
	var readErr error
	for _, path := range f.paths {
		doc, err := f.doc(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if readErr == nil {
				readErr = fmt.Errorf("%s could not be read: %w", path, err)
			}
			continue
		}
		if firstExisting == "" {
			firstExisting = path
		}
		raw, ok := doc[key]
		if !ok {
			continue
		}
		s, ok := raw.(string)
		if !ok {
			return lookup{status: valueNotString, path: path}
		}
		if s == "" {
			return lookup{status: valueEmpty, path: path}
		}
		return lookup{status: valueFound, value: s, path: path}
	}
	if readErr != nil {
		return lookup{status: fileUnreadable, path: firstExisting, err: readErr}
	}
	return lookup{status: keyAbsent, path: firstExisting}
}

// fileSet is the secrets files one resolution reads, parsed once each.
type fileSet struct {
	paths []string
	docs  map[string]map[string]any
	errs  map[string]error
}

func newFiles(paths []string) *fileSet {
	return &fileSet{
		paths: paths,
		docs:  make(map[string]map[string]any, len(paths)),
		errs:  make(map[string]error, len(paths)),
	}
}

// doc parses one secrets file, remembering the answer: a Profile can
// carry several references, and every one of them reads the same files.
func (f *fileSet) doc(path string) (map[string]any, error) {
	if doc, ok := f.docs[path]; ok {
		return doc, nil
	}
	if err, ok := f.errs[path]; ok {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		f.errs[path] = err
		return nil, err
	}
	doc := map[string]any{}
	if err := toml.Unmarshal(data, &doc); err != nil {
		f.errs[path] = err
		return nil, err
	}
	f.docs[path] = doc
	return doc, nil
}

// value resolves one ${file:KEY} reference, with an error naming the
// reference and the file, never a value.
func (f *fileSet) value(key string) (string, error) {
	if key == "" {
		return "", fmt.Errorf("secret reference ${file:}: key is empty")
	}
	got := f.find(key)
	switch got.status {
	case valueFound:
		return got.value, nil
	case valueNotString:
		return "", fmt.Errorf("secret reference ${file:%s}: %s in %s is not a string", key, key, got.path)
	case valueEmpty:
		return "", fmt.Errorf("secret reference ${file:%s}: %s in %s is empty; run hqdb setup or fill it by hand",
			key, key, got.path)
	case fileUnreadable:
		return "", fmt.Errorf("secret reference ${file:%s}: %v", key, got.err)
	}
	if got.path == "" {
		return "", fmt.Errorf("secret reference ${file:%s}: no secrets file found; looked at %s; run hqdb setup",
			key, strings.Join(f.paths, ", "))
	}
	return "", fmt.Errorf("secret reference ${file:%s}: %s is not set in %s; run hqdb setup or add the key",
		key, key, got.path)
}

// Lookup reports the value of key from the first secrets file that sets
// it, with the file it came from. found is false when no file sets the
// key or the value is empty; err reports a file that exists but cannot be
// read or holds a non-string value. hqdb setup uses it to find the keys a
// shared config still needs and to prove what it wrote.
func Lookup(files []string, key string) (value, path string, found bool, err error) {
	got := newFiles(files).find(key)
	switch got.status {
	case valueFound:
		return got.value, got.path, true, nil
	case valueNotString:
		return "", got.path, false, fmt.Errorf("%s in %s is not a string", key, got.path)
	case valueEmpty:
		return "", got.path, false, nil
	case fileUnreadable:
		return "", got.path, false, got.err
	}
	return "", got.path, false, nil
}

// Check validates a Profile's secret references without running any
// command: every ${file:KEY} must resolve in files, every ${cmd:...} must
// carry a body, and the removed ${env:...} form is refused. hqdb check
// runs it, so a config is verified without touching a secret manager.
// Values are visited in sorted key order so the reported error is stable.
func Check(p map[string]any, files []string) error {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fs := newFiles(files)
	for _, k := range keys {
		switch t := p[k].(type) {
		case string:
			if err := checkRefs(fs, t); err != nil {
				return err
			}
		case []any:
			for _, e := range t {
				if s, ok := e.(string); ok {
					if err := checkRefs(fs, s); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func checkRefs(fs *fileSet, s string) error {
	for _, m := range ref.FindAllStringSubmatch(s, -1) {
		switch m[1] {
		case "env":
			return fmt.Errorf("secret reference ${env:%s}: the ${env:...} form is no longer supported; "+
				"store the value in %s and reference it as ${file:KEY}, or use ${cmd:command}",
				m[2], filepath.Base(hintFile(fs.paths)))
		case "cmd":
			if m[2] == "" {
				return fmt.Errorf("secret reference ${cmd:}: command is empty")
			}
		case "file":
			if _, err := fs.value(m[2]); err != nil {
				return err
			}
		}
	}
	return nil
}
