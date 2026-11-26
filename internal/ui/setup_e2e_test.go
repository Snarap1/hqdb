package ui_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/Snarap1/hqdb/internal/config"
	"github.com/Snarap1/hqdb/internal/secrets"
	"github.com/Snarap1/hqdb/internal/setup"
	"github.com/Snarap1/hqdb/internal/ui"
)

// startSetup starts the setup wizard over the found secrets, offering
// only the secrets file store so the flow is deterministic and never
// touches a real secret manager (its Move just writes the file).
func startSetup(t *testing.T, cfg *config.Config) *teatest.TestModel {
	t.Helper()
	found, err := setup.Find(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var stores []setup.Store
	for _, s := range setup.Stores() {
		if s.ID == "file" {
			stores = append(stores, s)
		}
	}
	tm := teatest.NewTestModel(t, ui.NewSetupModel(found, nil, stores, nil), teatest.WithInitialTermSize(100, 30))
	t.Cleanup(func() {
		tm.Quit()
		time.Sleep(50 * time.Millisecond)
	})
	return tm
}

func TestSetupWizardMovesLiteralPasswords(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	cfgPath := filepath.Join(home, "hqdb.toml")
	text := `[profiles.prod]
adapter = "postgres"
password = "literal"

[profiles.secured]
adapter = "postgres"
password = "${cmd:pass show hqdb/secured}"
`
	if err := os.WriteFile(cfgPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HQDB_CONFIG", cfgPath)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	tm := startSetup(t, cfg)

	// The list names the one literal credential without rendering it:
	// the secret is lowercase "literal", while the hint says "Literal".
	screen := waitForText(t, tm, "prod")
	if strings.Contains(screen, "literal") {
		t.Fatalf("the wizard rendered the secret:\n%s", screen)
	}
	if strings.Contains(screen, "secured") {
		t.Errorf("the already-referenced profile was listed; it must not be:\n%s", screen)
	}
	// Enter picks the secrets, Enter the env store, Enter confirms.
	tm.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, tm, "secrets file beside the config")
	tm.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, tm, "${file:PROD_PASSWORD}")
	tm.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	waitForText(t, tm, "Run hqdb check to confirm")

	// The config carries the reference where the literal was, and the
	// env file carries the value; the referenced profile is untouched.
	got, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `password = "${file:PROD_PASSWORD}"`) {
		t.Errorf("the config was not patched:\n%s", got)
	}
	if strings.Contains(string(got), `password = "literal"`) {
		t.Errorf("the literal survived:\n%s", got)
	}
	keys, err := setup.Keys(setup.SecretsFile(cfgPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0] != "PROD_PASSWORD" {
		t.Errorf("the secrets file keys = %v, want PROD_PASSWORD alone", keys)
	}
	if value, _, found, err := secrets.Lookup([]string{setup.SecretsFile(cfgPath)}, "PROD_PASSWORD"); err != nil || !found || value != "literal" {
		t.Errorf("the secrets file value = %q, %v, %v; want literal", value, found, err)
	}
	// The done screen reports the move; any key quits.
	tm.Send(tea.KeyPressMsg{Code: 'q', Text: "q"})
	tm.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
}
