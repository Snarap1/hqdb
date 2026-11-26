package secrets

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// secretsFile writes a secrets file and returns its path.
func secretsFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hqdb.secrets.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExpandLiteral(t *testing.T) {
	// Only a full ${cmd:...} or ${file:...} form is a reference;
	// everything else is literal, so a password written in the file keeps
	// working.
	literals := []string{
		"",
		"no reference at all",
		"$HOME",
		"{file:KEY}",
		"${HOME}",
		"${file KEY}",
		"${file:unclosed",
		"${cmd:unclosed",
		"${vault:prod/password}",
	}
	for _, s := range literals {
		got, err := Expand(context.Background(), s, nil)
		if err != nil {
			t.Errorf("Expand(%q) = %v, want no error", s, err)
		}
		if got != s {
			t.Errorf("Expand(%q) = %q, want it unchanged", s, got)
		}
	}
}

func TestExpandFile(t *testing.T) {
	path := secretsFile(t, "PW = \"v\"\n\n# a comment\nexportish = \"${cmd:echo no}\"\n")
	cases := []struct{ in, want string }{
		{"${file:PW}", "v"},
		{"postgres://u:${file:PW}@h/db", "postgres://u:v@h/db"},
		{"${file:PW}${file:PW}", "vv"},
		{"pre ${file:PW} post", "pre v post"},
		// A value is not rescanned, so a stored "${" neither expands nor
		// fails.
		{"${file:exportish}", "${cmd:echo no}"},
	}
	for _, c := range cases {
		got, err := Expand(context.Background(), c.in, []string{path})
		if err != nil {
			t.Errorf("Expand(%q) = %v, want no error", c.in, err)
		}
		if got != c.want {
			t.Errorf("Expand(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestExpandFilePriority(t *testing.T) {
	first := secretsFile(t, "PW = \"first\"\nONLY = \"second-file\"\n")
	other := secretsFile(t, "PW = \"other\"\nONLY = \"other-only\"\n")
	// The first file that sets the key answers, and a key it does not
	// carry comes from the next one.
	if got, err := Expand(context.Background(), "${file:PW}", []string{first, other}); err != nil || got != "first" {
		t.Errorf("Expand = %q, %v; want first", got, err)
	}
	if got, err := Expand(context.Background(), "${file:ONLY}", []string{secretsFile(t, "X = \"y\"\n"), other}); err != nil || got != "other-only" {
		t.Errorf("Expand = %q, %v; want other-only", got, err)
	}
}

func TestExpandFileErrors(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.toml")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing.toml")
	num := secretsFile(t, "NUM = 1\nBLANK = \"\"\n")
	cases := []struct {
		name  string
		files []string
		in    string
		want  string
	}{
		{
			"no file at all", []string{missing}, "${file:PW}",
			"secret reference ${file:PW}: no secrets file found; looked at " + missing + "; run hqdb setup",
		},
		{
			"key absent", []string{num}, "${file:PW}",
			"secret reference ${file:PW}: PW is not set in " + num + "; run hqdb setup or add the key",
		},
		{
			"empty value", []string{num}, "${file:BLANK}",
			"secret reference ${file:BLANK}: BLANK in " + num + " is empty; run hqdb setup or fill it by hand",
		},
		{
			"not a string", []string{num}, "${file:NUM}",
			"secret reference ${file:NUM}: NUM in " + num + " is not a string",
		},
		{
			"empty key", []string{num}, "${file:}",
			"secret reference ${file:}: key is empty",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Expand(context.Background(), c.in, c.files)
			if err == nil || err.Error() != c.want {
				t.Errorf("Expand = %v, want %q", err, c.want)
			}
		})
	}
	// A directory where the file should be: the OS words the read error
	// differently on each platform, so only the prefix is pinned.
	_, err := Expand(context.Background(), "${file:PW}", []string{dir})
	want := "secret reference ${file:PW}: " + dir + " could not be read:"
	if err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("Expand = %v, want the prefix %q", err, want)
	}
}

func TestExpandEnvRemoved(t *testing.T) {
	want := "secret reference ${env:HOME}: the ${env:...} form is no longer supported; " +
		"store the value in hqdb.secrets.toml and reference it as ${file:KEY}, or use ${cmd:command}"
	_, err := Expand(context.Background(), "${env:HOME}", nil)
	if err == nil || err.Error() != want {
		t.Errorf("Expand = %v, want %q", err, want)
	}
	// The removed form is still a reference: a config must not treat it as
	// a literal password.
	if !HasReference("${env:HOME}") {
		t.Error("HasReference(${env:HOME}) = false, want true")
	}
}

func TestExpandCmd(t *testing.T) {
	// echo works under both sh and cmd; the trailing newline is trimmed.
	got, err := Expand(context.Background(), "${cmd:echo secret}", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != "secret" {
		t.Errorf("got %q, want %q", got, "secret")
	}
}

func TestExpandCmdFailed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh stderr redirection syntax")
	}
	_, err := Expand(context.Background(), "${cmd:echo boom >&2; exit 3}", nil)
	want := "secret reference ${cmd:echo boom >&2; exit 3}: command failed: exit status 3: boom"
	if err == nil || err.Error() != want {
		t.Errorf("got %v, want %q", err, want)
	}
}

func TestExpandCmdCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Expand(ctx, "${cmd:echo canceled}", nil)
	if err == nil {
		t.Fatal("a canceled context must fail the command")
	}
	if !strings.Contains(err.Error(), "command failed") {
		t.Errorf("got %v, want a command failure", err)
	}
}

func TestExpandCmdCache(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh command chaining syntax")
	}
	f := filepath.Join(t.TempDir(), "calls")
	cmd := "${cmd:echo x >> " + f + "; echo v}"
	got, err := Expand(context.Background(), cmd, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != "v" {
		t.Errorf("got %q, want %q", got, "v")
	}
	if _, err := Expand(context.Background(), cmd, nil); err != nil {
		t.Fatal(err)
	}
	if n := countLines(t, f); n != 1 {
		t.Errorf("command ran %d times, want 1 (cached)", n)
	}
	// An expired entry runs the command again.
	cacheMu.Lock()
	for k, e := range cache {
		cache[k] = cacheEntry{val: e.val, at: now().Add(-cacheTTL - time.Second)}
	}
	cacheMu.Unlock()
	if _, err := Expand(context.Background(), cmd, nil); err != nil {
		t.Fatal(err)
	}
	if n := countLines(t, f); n != 2 {
		t.Errorf("command ran %d times after expiry, want 2", n)
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(strings.TrimRight(string(data), "\n"), "\n") + 1
}

func TestResolve(t *testing.T) {
	path := secretsFile(t, "PW = \"pw\"\n")
	p := map[string]any{
		"host":     "127.0.0.1",
		"port":     int64(5432),
		"password": "${file:PW}",
		"conn_str": []any{"Server=127.0.0.1,1433;", "Pwd=${file:PW};"},
		"mask":     true,
	}
	got, err := Resolve(context.Background(), p, []string{path})
	if err != nil {
		t.Fatal(err)
	}
	if v := got["password"]; v != "pw" {
		t.Errorf("password = %v, want pw", v)
	}
	if _, ok := got["port"].(int64); !ok {
		t.Errorf("port = %v, want the int64 copied as it is", got["port"])
	}
	if _, ok := got["mask"].(bool); !ok {
		t.Errorf("mask = %v, want the bool copied as it is", got["mask"])
	}
	list, ok := got["conn_str"].([]any)
	if !ok || len(list) != 2 || list[1] != "Pwd=pw;" {
		t.Errorf("conn_str = %v, want the list elements expanded", got["conn_str"])
	}
	// The input table is never modified: the config's raw tables stay
	// comparable for the MCP pool's hash (ADR-0006).
	if p["password"] != "${file:PW}" {
		t.Errorf("input profile was modified: %v", p["password"])
	}
	if l := p["conn_str"].([]any); l[1] != "Pwd=${file:PW};" {
		t.Errorf("input list was modified: %v", l[1])
	}
}

func TestResolveError(t *testing.T) {
	p := map[string]any{"password": "${file:PW}"}
	if _, err := Resolve(context.Background(), p, []string{filepath.Join(t.TempDir(), "none.toml")}); err == nil {
		t.Fatal("a broken reference must fail the whole profile")
	}
}

func TestFileKeys(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"literal", nil},
		{"${file:A}", []string{"A"}},
		{"${file:A}-${cmd:echo x}-${file:B}", []string{"A", "B"}},
		{"${env:X}", nil},
	}
	for _, c := range cases {
		got := FileKeys(c.in)
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("FileKeys(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestLookup(t *testing.T) {
	first := secretsFile(t, "A = \"one\"\nBLANK = \"\"\n")
	second := secretsFile(t, "B = \"two\"\nA = \"shadowed\"\n")
	files := []string{first, second}
	cases := []struct {
		key, value, path string
		found            bool
	}{
		{"A", "one", first, true},
		{"B", "two", second, true},
		// An empty value is not a value: the wizard must ask for it.
		{"BLANK", "", first, false},
		{"NOPE", "", first, false},
	}
	for _, c := range cases {
		value, path, found, err := Lookup(files, c.key)
		if err != nil {
			t.Errorf("Lookup(%q) = %v", c.key, err)
		}
		if value != c.value || path != c.path || found != c.found {
			t.Errorf("Lookup(%q) = %q, %q, %v; want %q, %q, %v", c.key, value, path, found, c.value, c.path, c.found)
		}
	}
}

func TestCheck(t *testing.T) {
	path := secretsFile(t, "PW = \"v\"\n")
	files := []string{path, filepath.Join(t.TempDir(), "none.toml")}
	cases := []struct {
		name    string
		profile map[string]any
		want    string // "" for a pass
	}{
		{"literal password", map[string]any{"password": "plain"}, ""},
		{"file reference", map[string]any{"password": "${file:PW}"}, ""},
		{"absent file key", map[string]any{"password": "${file:MISSING}"},
			"secret reference ${file:MISSING}: MISSING is not set in " + path + "; run hqdb setup or add the key"},
		{"file reference in a list", map[string]any{"conn_str": []any{"Pwd=${file:MISSING};"}},
			"secret reference ${file:MISSING}: MISSING is not set in " + path + "; run hqdb setup or add the key"},
		{"empty command", map[string]any{"password": "${cmd:}"},
			"secret reference ${cmd:}: command is empty"},
		{"removed env form", map[string]any{"password": "${env:MISSING}"},
			"secret reference ${env:MISSING}: the ${env:...} form is no longer supported; " +
				"store the value in hqdb.secrets.toml and reference it as ${file:KEY}, or use ${cmd:command}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Check(c.profile, files)
			if c.want == "" {
				if err != nil {
					t.Errorf("Check = %v, want a pass", err)
				}
				return
			}
			if err == nil || err.Error() != c.want {
				t.Errorf("Check = %v, want %q", err, c.want)
			}
		})
	}
}

func TestCheckNeverRunsCommands(t *testing.T) {
	f := filepath.Join(t.TempDir(), "proof")
	if err := Check(map[string]any{"password": "${cmd:touch " + f + "}"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f); err == nil {
		t.Error("Check executed the command; it must validate without running")
	}
}
