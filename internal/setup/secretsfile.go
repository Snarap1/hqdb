package setup

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/Snarap1/hqdb/internal/config"
)

// SecretsFile is the secrets file that belongs to the config file
// contributing one Profile: the same directory, config.SecretFileName.
func SecretsFile(configFile string) string {
	return filepath.Join(filepath.Dir(configFile), config.SecretFileName)
}

// KeyName is the secrets file key the wizard writes for a Profile: the
// Profile name itself. Names are unique in the merged config, so two
// Profiles can never share a key, and `${file:pg-dev}` says which Profile
// the value belongs to without a suffix to remember. A name a
// ${file:...} reference cannot carry (one holding "}") falls back to the
// upper-cased form with everything outside [A-Z0-9] replaced by "_".
func KeyName(profile string) string {
	if profile != "" && !strings.Contains(profile, "}") {
		return profile
	}
	var b strings.Builder
	for _, r := range strings.ToUpper(profile) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return b.String()
}

// SaveFile sets key to value in the secrets file at path, creating the
// file and its directory when they are missing. hqdb owns this file, so
// its comments and key order are not preserved; only the values are. The
// write is atomic (a temp file in the same directory, then a rename) and
// the file is mode 0600, because it holds plain-text secrets.
func SaveFile(path, key, value string) error {
	if key == "" {
		return fmt.Errorf("secrets file key is empty")
	}
	doc := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		if err := toml.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("%s could not be parsed, so it was not changed: %v", path, err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	doc[key] = value
	body, err := toml.Marshal(doc)
	if err != nil {
		return err
	}
	text := secretFileHeader + string(body)
	if err := writeFile(path, text); err != nil {
		return err
	}
	return VerifyFile(path, key, value)
}

// secretFileHeader is the first line of a written secrets file: the one
// place that says the file must not be committed.
const secretFileHeader = "# Written by hqdb setup. Keep this file out of version control.\n"

// VerifyFile reads the key back from path and compares it, so a write
// that did not take is reported instead of leaving the config pointing at
// a value the file does not carry.
func VerifyFile(path, key, value string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	doc := map[string]any{}
	if err := toml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%s could not be parsed: %v", path, err)
	}
	got, ok := doc[key].(string)
	if !ok || got != value {
		return fmt.Errorf("%s does not read back the value it was given", path)
	}
	return nil
}

// Keys returns the keys a secrets file sets, sorted, so a caller can see
// what the file already carries before adding one.
func Keys(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	doc := map[string]any{}
	if err := toml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

// writeFile replaces path with text atomically: a temp file in the same
// directory (so the rename stays on one filesystem), mode 0600, then the
// rename. A failed write leaves the old file untouched.
func writeFile(path, text string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".hqdb-secrets-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}
