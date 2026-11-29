package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	// Only a full ${file:...} form is a reference; everything else is
	// literal, so a password written in the file keeps working.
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
		got, err := Expand(s, nil)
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
		got, err := Expand(c.in, []string{path})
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
	if got, err := Expand("${file:PW}", []string{first, other}); err != nil || got != "first" {
		t.Errorf("Expand = %q, %v; want first", got, err)
	}
	if got, err := Expand("${file:ONLY}", []string{secretsFile(t, "X = \"y\"\n"), other}); err != nil || got != "other-only" {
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
			_, err := Expand(c.in, c.files)
			if err == nil || err.Error() != c.want {
				t.Errorf("Expand = %v, want %q", err, c.want)
			}
		})
	}
	// A directory where the file should be: the OS words the read error
	// differently on each platform, so only the prefix is pinned.
	_, err := Expand("${file:PW}", []string{dir})
	want := "secret reference ${file:PW}: " + dir + " could not be read:"
	if err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("Expand = %v, want the prefix %q", err, want)
	}
}

func TestRemovedForms(t *testing.T) {
	// Both removed forms are errors naming the replacement, and both stay
	// references: a config must not treat either as a literal password.
	cases := []struct{ in, want string }{
		{
			"${env:HOME}",
			"secret reference ${env:HOME}: the ${env:...} form is no longer supported; " +
				"store the value in hqdb.secrets.toml and reference it as ${file:KEY}",
		},
		{
			"pre ${cmd:pass show db/prod} post",
			"secret reference ${cmd:pass show db/prod}: the ${cmd:...} form is no longer supported; " +
				"store the value in hqdb.secrets.toml and reference it as ${file:KEY}",
		},
	}
	for _, c := range cases {
		_, err := Expand(c.in, nil)
		if err == nil || err.Error() != c.want {
			t.Errorf("Expand(%q) = %v, want %q", c.in, err, c.want)
		}
		if !HasReference(c.in) {
			t.Errorf("HasReference(%q) = false, want true", c.in)
		}
	}
	// The message names the first searched file when there is one.
	path := secretsFile(t, "PW = \"v\"\n")
	_, err := Expand("${cmd:pass show db/prod}", []string{path})
	if err == nil || !strings.Contains(err.Error(), "store the value in hqdb.secrets.toml") {
		t.Errorf("Expand = %v, want the file name in the message", err)
	}
}

func TestResolveRemovedForm(t *testing.T) {
	p := map[string]any{"password": "${cmd:pass show db/prod}"}
	if _, err := Resolve(p, nil); err == nil {
		t.Fatal("a ${cmd:...} value must fail the profile")
	}
	// A Profile that carries one is reported as a reference by hqdb setup
	// and hqdb check, so neither treats it as a literal credential.
	if !HasReference(p["password"].(string)) {
		t.Error("HasReference on a ${cmd:...} value = false, want true")
	}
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
	got, err := Resolve(p, []string{path})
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
	if _, err := Resolve(p, []string{filepath.Join(t.TempDir(), "none.toml")}); err == nil {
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
		{"removed env form", map[string]any{"password": "${env:MISSING}"},
			"secret reference ${env:MISSING}: the ${env:...} form is no longer supported; " +
				"store the value in hqdb.secrets.toml and reference it as ${file:KEY}"},
		{"removed cmd form", map[string]any{"password": "${cmd:pass show db/prod}"},
			"secret reference ${cmd:pass show db/prod}: the ${cmd:...} form is no longer supported; " +
				"store the value in hqdb.secrets.toml and reference it as ${file:KEY}"},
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
