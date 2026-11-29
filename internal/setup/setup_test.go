package setup

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Snarap1/hqdb/internal/config"
	"github.com/Snarap1/hqdb/internal/secrets"
)

// loadFrom writes text as the only config file in an isolated HOME and
// loads it, so Find sees a single contributing file.
func loadFrom(t *testing.T, text string) (*config.Config, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	path := filepath.Join(home, "hqdb.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HQDB_CONFIG", path)
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg, path
}

func TestFind(t *testing.T) {
	const text = `default_profile = "prod"

# a comment that must survive
[profiles.prod]
adapter = "postgres"
host = "db"
password = "literal"          # inline comment

[profiles.ref]
adapter = "postgres"
password = "${file:ref}"

[profiles.removed]
adapter = "postgres"
password = "${cmd:pass show hqdb/removed}"

[profiles.empty]
adapter = "postgres"
password = ""

[profiles.url]
adapter = "postgres"
conn_str = "postgres://u:p%40ss@127.0.0.1:5432/db"

[profiles.nopass]
adapter = "postgres"
conn_str = "postgres://u@127.0.0.1:5432/db"

[profiles.local-odbc]
adapter = "odbc"
conn_str = [
  "Driver={ODBC Driver 18 for SQL Server};",
  "Server=127.0.0.1,51433;",
  "Pwd=odbc-secret;",
]
`
	cfg, path := loadFrom(t, text)
	got, err := Find(cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := []Secret{
		{Profile: "local-odbc", Kind: KindODBC, Value: "odbc-secret", File: path},
		{Profile: "prod", Kind: KindPassword, Value: "literal", File: path},
		{Profile: "url", Kind: KindURL, Value: "p@ss", File: path},
	}
	if len(got) != len(want) {
		t.Fatalf("Find = %d secrets (%+v), want %d", len(got), got, len(want))
	}
	// FilePaths may surface the same file twice through discovery when
	// HOME and cwd overlap; the profiles and kinds must match regardless.
	for i := range want {
		if got[i].Profile != want[i].Profile || got[i].Kind != want[i].Kind || got[i].Value != want[i].Value {
			t.Errorf("secret %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestHasLiteral(t *testing.T) {
	cases := []struct {
		name string
		p    map[string]any
		want bool
	}{
		{"literal password", map[string]any{"password": "x"}, true},
		{"referenced password", map[string]any{"password": "${file:X}"}, false},
		{"empty password", map[string]any{"password": ""}, false},
		{"url with password", map[string]any{"conn_str": "postgres://u:p@h/db"}, true},
		{"odbc password", map[string]any{"conn_str": []any{"Pwd=x;"}}, true},
		{"none", map[string]any{"host": "h"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := HasLiteral(c.p); got != c.want {
				t.Errorf("HasLiteral = %v, want %v", got, c.want)
			}
		})
	}
}

func TestPatchPassword(t *testing.T) {
	const text = `default_profile = "prod"

# the header comment survives
[profiles.prod]
adapter = "postgres"
host = "db"                  # and this one
password = "literal"          # inline comment survives

[profiles.other]
adapter = "redis"
password = "keep-me"
`
	path := filepath.Join(t.TempDir(), "hqdb.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := "${file:prod}"
	if err := Patch(path, "prod", KindPassword, "literal", ref); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(after)
	for _, want := range []string{
		`password = "${file:prod}"          # inline comment survives`,
		"# the header comment survives",
		`host = "db"                  # and this one`,
		`password = "keep-me"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("patched file lost %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "literal") {
		t.Errorf("the literal survived:\n%s", got)
	}
}

func TestPatchQuotedHeaderAndProfile(t *testing.T) {
	const text = "[profiles.\"my prod\"]\npassword = \"s3cret\"\n"
	path := filepath.Join(t.TempDir(), "hqdb.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Patch(path, "my prod", KindPassword, "s3cret", "${file:my prod}"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), `password = "${file:my prod}"`) {
		t.Errorf("got:\n%s", got)
	}
}

func TestPatchURLPassword(t *testing.T) {
	const text = "[profiles.url]\nconn_str = \"postgres://u:p%40ss@127.0.0.1:5432/db\"\n"
	path := filepath.Join(t.TempDir(), "hqdb.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Patch(path, "url", KindURL, "p@ss", "${file:url}"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	want := `conn_str = "postgres://u:${file:url}@127.0.0.1:5432/db"`
	if !strings.Contains(string(got), want) {
		t.Errorf("got:\n%s\nwant %q", got, want)
	}
}

func TestPatchODBCListElement(t *testing.T) {
	const text = `[profiles.odbc]
adapter = "odbc"
conn_str = [
  "Driver={ODBC Driver 18 for SQL Server};",
  "Server=127.0.0.1,51433;",
  "Pwd=odbc-secret;",
]
`
	path := filepath.Join(t.TempDir(), "hqdb.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Patch(path, "odbc", KindODBC, "odbc-secret", "${file:odbc}"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	want := `"Pwd=${file:odbc};",`
	if !strings.Contains(string(got), want) {
		t.Errorf("got:\n%s", got)
	}
	// The list is still a list: the parsed value joins with the space.
	doc, err := config.FileDoc(path)
	if err != nil {
		t.Fatal(err)
	}
	p := doc["profiles"].(map[string]any)["odbc"].(map[string]any)
	cs, err := config.OptConnStr(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cs, "${file:odbc}") {
		t.Errorf("conn_str = %q, want the reference joined in", cs)
	}
}

func TestPatchRefusesWhatItCannotRewrite(t *testing.T) {
	cases := []struct {
		name, text, profile string
		kind                SecretKind
		secret              string
		want                string
	}{
		{"multiline password", "[profiles.p]\npassword = \"\"\"li\nteral\"\"\"\n", "p", KindPassword, "li\nteral",
			"the password value of profile \"p\" could not be rewritten safely (multiline, escaped, or no longer the literal value); edit it by hand"},
		{"already referenced", "[profiles.p]\npassword = \"${file:X}\"\n", "p", KindPassword, "old",
			"the password value of profile \"p\" could not be rewritten safely (multiline, escaped, or no longer the literal value); edit it by hand"},
		{"missing profile", "[profiles.other]\npassword = \"x\"\n", "p", KindPassword, "x",
			`could not find profile "p"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hqdb.toml")
			if err := os.WriteFile(path, []byte(c.text), 0o600); err != nil {
				t.Fatal(err)
			}
			err := Patch(path, c.profile, c.kind, c.secret, "${file:p}")
			if err == nil {
				t.Fatal("expected a refusal")
			}
			if !strings.HasPrefix(err.Error(), c.want) && !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %q, want %q", err, c.want)
			}
			// Nothing was written.
			got, _ := os.ReadFile(path)
			if string(got) != c.text {
				t.Errorf("the file changed on a refusal:\n%s", got)
			}
		})
	}
}

func TestPatchKeepsOtherTopLevelValues(t *testing.T) {
	const text = `default_profile = "p"

[profiles.p]
password = "x"

[masking]
columns = ["name"]
`
	path := filepath.Join(t.TempDir(), "hqdb.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Patch(path, "p", KindPassword, "x", "${file:p}"); err != nil {
		t.Fatal(err)
	}
	doc, err := config.FileDoc(path)
	if err != nil {
		t.Fatal(err)
	}
	if doc["default_profile"] != "p" {
		t.Errorf("default_profile = %v, want p", doc["default_profile"])
	}
	m, _ := doc["masking"].(map[string]any)
	if !reflect.DeepEqual(m, map[string]any{"columns": []any{"name"}}) {
		t.Errorf("masking = %#v, want untouched", m)
	}
}

// TestSecretsFile pins where the value goes: hqdb.secrets.toml beside the
// config that contributes the Profile, mode 0600, with the header that
// says not to commit it, and a key that is the Profile name (ADR-0009).
func TestSecretsFile(t *testing.T) {
	dir := t.TempDir()
	configFile := filepath.Join(dir, "hqdb.toml")
	if err := os.WriteFile(configFile, []byte("[profiles.prod]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := SecretsFile(configFile)
	if path != filepath.Join(dir, config.SecretFileName) {
		t.Fatalf("secrets file = %q, want it beside the config", path)
	}
	if err := SaveFile(path, KeyName("my prod"), "s3cr et"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "Keep this file out of version control") {
		t.Errorf("secrets file misses the header: %q", data)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("secrets file mode = %v, want 0600", info.Mode().Perm())
	}
	// Re-running updates the key instead of doubling it, and leaves other
	// keys alone.
	if err := SaveFile(path, "other", "other"); err != nil {
		t.Fatal(err)
	}
	if err := SaveFile(path, KeyName("my prod"), "rotated"); err != nil {
		t.Fatal(err)
	}
	keys, err := Keys(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(keys, []string{"my prod", "other"}) {
		t.Errorf("keys = %v, want both, sorted", keys)
	}
	if err := VerifyFile(path, "my prod", "rotated"); err != nil {
		t.Errorf("VerifyFile after rotation = %v", err)
	}
	if err := VerifyFile(path, "my prod", "s3cr et"); err == nil {
		t.Error("VerifyFile must fail on a mismatch")
	}
}

func TestSaveFileRefusesBrokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hqdb.secrets.toml")
	if err := os.WriteFile(path, []byte("not toml ["), 0o600); err != nil {
		t.Fatal(err)
	}
	err := SaveFile(path, "A", "b")
	if err == nil || !strings.Contains(err.Error(), "was not changed") {
		t.Fatalf("SaveFile = %v, want a refusal", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "not toml [" {
		t.Errorf("the file changed: %q", data)
	}
}

func TestFindMissing(t *testing.T) {
	const text = `[profiles.prod]
adapter = "postgres"
password = "${file:prod}"

[profiles.shared]
adapter = "postgres"
password = "${file:prod}"

[profiles.odbc]
adapter = "odbc"
conn_str = ["Server=h,1433;", "Pwd=${file:odbc};"]

[profiles.done]
adapter = "redis"
`
	cfg, path := loadFrom(t, text)
	if err := SaveFile(SecretsFile(path), "odbc", "there"); err != nil {
		t.Fatal(err)
	}
	got, err := FindMissing(cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := []Missing{
		{Profile: "prod", Key: "prod", File: path},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("FindMissing = %+v, want %+v (a key two profiles name is asked once)", got, want)
	}
}

func TestWriteSavesMissingValues(t *testing.T) {
	dir := t.TempDir()
	configFile := filepath.Join(dir, "hqdb.toml")
	results := Write([]Filled{
		{Missing: Missing{Profile: "prod", Key: "prod", File: configFile}, Value: "pw"},
		{Missing: Missing{Profile: "other", Key: "other", File: configFile}, Value: ""},
	})
	if len(results) != 2 {
		t.Fatalf("Write = %+v, want two results", results)
	}
	if !results[0].Ok || results[0].Kind != KindFile || results[0].Reference != "${file:prod}" {
		t.Errorf("first result = %+v", results[0])
	}
	if results[1].Ok || results[1].Err == nil {
		t.Errorf("an empty value must fail: %+v", results[1])
	}
	value, _, found, err := secrets.Lookup([]string{SecretsFile(configFile)}, "prod")
	if err != nil || !found || value != "pw" {
		t.Errorf("secrets file = %q, %v, %v; want pw", value, found, err)
	}
}

func TestApplyEndToEnd(t *testing.T) {
	const text = `[profiles.prod]
adapter = "postgres"
password = "literal"

[profiles.keep]
adapter = "redis"
password = "keep-me"
`
	_, path := loadFrom(t, text)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	found, err := Find(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Both profiles carry literals; the item below moves only prod, so
	// keep must stay exactly as it was.
	var prod *Secret
	for i := range found {
		if found[i].Profile == "prod" {
			prod = &found[i]
		}
	}
	if prod == nil {
		t.Fatalf("Find = %+v, want prod", found)
	}
	results := Apply([]Secret{*prod})
	if len(results) != 1 || !results[0].Ok {
		t.Fatalf("Apply = %+v", results)
	}
	if results[0].Reference != "${file:prod}" {
		t.Errorf("reference = %q", results[0].Reference)
	}
	after, err := config.FileDoc(path)
	if err != nil {
		t.Fatal(err)
	}
	p := after["profiles"].(map[string]any)["prod"].(map[string]any)
	if p["password"] != "${file:prod}" {
		t.Errorf("prod password = %v", p["password"])
	}
	keep := after["profiles"].(map[string]any)["keep"].(map[string]any)
	if keep["password"] != "keep-me" {
		t.Errorf("keep password = %v, want untouched", keep["password"])
	}
	secretsPath := SecretsFile(path)
	if _, _, found, err := secrets.Lookup([]string{secretsPath}, "prod"); err != nil || !found {
		t.Errorf("the secrets file does not carry the value: %v, %v", found, err)
	}
	if keepKeys, err := Keys(secretsPath); err != nil || !reflect.DeepEqual(keepKeys, []string{"prod"}) {
		t.Errorf("secrets keys = %v, %v; want prod alone", keepKeys, err)
	}
}

func TestApplyWriteFailureLeavesConfig(t *testing.T) {
	const text = `[profiles.prod]
password = "literal"
`
	_, path := loadFrom(t, text)
	// A directory where the secrets file belongs makes the write fail, the
	// way a read-only home does: the config must stay exactly as it was.
	if err := os.MkdirAll(SecretsFile(path), 0o700); err != nil {
		t.Fatal(err)
	}
	results := Apply([]Secret{{Profile: "prod", Kind: KindPassword, Value: "literal", File: path}})
	if len(results) != 1 || results[0].Ok {
		t.Fatalf("Apply = %+v, want a failure", results)
	}
	if !strings.Contains(results[0].Err.Error(), "writing ") {
		t.Errorf("err = %v", results[0].Err)
	}
	// The config still carries the literal: nothing was stranded.
	got, _ := os.ReadFile(path)
	if string(got) != text {
		t.Errorf("the config was patched although the write failed:\n%s", got)
	}
}

// TestKeyName pins the wizard's key naming: the Profile name itself, so
// `${file:pg-dev}` names its Profile, with a normalized fallback only for
// a name a reference cannot carry.
func TestKeyName(t *testing.T) {
	cases := []struct{ profile, want string }{
		{"pg-dev", "pg-dev"},
		{"my prod", "my prod"},
		{"Prod_1", "Prod_1"},
		{"a}b", "A_B"},
		{"", ""},
	}
	for _, c := range cases {
		if got := KeyName(c.profile); got != c.want {
			t.Errorf("KeyName(%q) = %q, want %q", c.profile, got, c.want)
		}
	}
	if got := KeyName("prod"); strings.Contains(got, "PASSWORD") {
		t.Errorf("KeyName(%q) = %q, want no password suffix", "prod", got)
	}
}
