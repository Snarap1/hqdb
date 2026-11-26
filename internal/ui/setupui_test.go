package ui

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/Snarap1/hqdb/internal/secrets"
	"github.com/Snarap1/hqdb/internal/setup"
)

// setupKey is the key press the terminal produces for one action the
// wizard binds.
func setupKey(t *testing.T, name string) tea.KeyPressMsg {
	t.Helper()
	switch name {
	case "space":
		return tea.KeyPressMsg{Code: ' ', Text: " "}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "a":
		return tea.KeyPressMsg{Code: 'a', Text: "a"}
	case "q":
		return tea.KeyPressMsg{Code: 'q', Text: "q"}
	}
	t.Fatalf("unknown key %q", name)
	return tea.KeyPressMsg{}
}

// setupSend applies one key, and runs the command it returns, so the
// wizard's own result message reaches it the way the program would.
func setupSend(t *testing.T, m SetupModel, name string) SetupModel {
	t.Helper()
	next, cmd := m.Update(setupKey(t, name))
	m = next.(SetupModel)
	if cmd != nil {
		if msg := cmd(); msg != nil {
			next, _ = m.Update(msg)
			m = next.(SetupModel)
		}
	}
	return m
}

// setupType types s one key at a time, the way a terminal delivers it.
func setupType(t *testing.T, m SetupModel, s string) SetupModel {
	t.Helper()
	for _, r := range s {
		next, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = next.(SetupModel)
	}
	return m
}

// setupSendAll applies a key sequence.
func setupSendAll(t *testing.T, m SetupModel, keys ...string) SetupModel {
	t.Helper()
	for _, k := range keys {
		m = setupSend(t, m, k)
	}
	return m
}

// setupTestSecrets returns two credentials whose values are never used
// by the key handling, so their files need not exist.
func setupTestSecrets() []setup.Secret {
	return []setup.Secret{
		{Profile: "alpha", Kind: setup.KindPassword, Value: "alpha-secret", File: "/nonexistent"},
		{Profile: "beta", Kind: setup.KindPassword, Value: "beta-secret", File: "/nonexistent"},
	}
}

// setupTestStores returns one available store, so the store step opens.
func setupTestStores() []setup.Store {
	return []setup.Store{{
		ID:        "test",
		Title:     "test store",
		Available: true,
		Reference: func(profile string) string { return "${env:TEST_" + strings.ToUpper(profile) + "_PASSWORD}" },
	}}
}

// TestSetupPickKeys covers the credential list's keys: space toggles the
// row under the cursor and nothing more, enter continues only with a
// selection, a flips every row, esc from the store step keeps the
// selection.
func TestSetupPickKeys(t *testing.T) {
	cases := []struct {
		name     string
		keys     []string
		checked  []bool
		stage    setupStage
		notice   bool
		contains string
	}{
		{
			name:    "space clears the row under the cursor and stays",
			keys:    []string{"space"},
			checked: []bool{false, true},
			stage:   setupPickSecrets,
		},
		{
			name:    "a second space puts it back",
			keys:    []string{"space", "space"},
			checked: []bool{true, true},
			stage:   setupPickSecrets,
		},
		{
			name:    "space after down clears the second row",
			keys:    []string{"down", "space"},
			checked: []bool{true, false},
			stage:   setupPickSecrets,
		},
		{
			name:    "enter keeps the selection and opens the store step",
			keys:    []string{"down", "space", "enter"},
			checked: []bool{true, false},
			stage:   setupPickStore,
		},
		{
			name:    "enter with nothing selected stays and says so",
			keys:    []string{"a", "enter"},
			checked: []bool{false, false},
			stage:   setupPickSecrets,
			notice:  true,
		},
		{
			name:    "a after clearing selects every row again",
			keys:    []string{"a", "a"},
			checked: []bool{true, true},
			stage:   setupPickSecrets,
		},
		{
			name:    "esc from the store step keeps the selection",
			keys:    []string{"down", "space", "enter", "esc"},
			checked: []bool{true, false},
			stage:   setupPickSecrets,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := setupSendAll(t, NewSetupModel(setupTestSecrets(), nil, setupTestStores(), nil), c.keys...)
			if m.stage != c.stage {
				t.Errorf("stage = %d, want %d", m.stage, c.stage)
			}
			for i, want := range c.checked {
				if got := m.checked[i]; got != want {
					t.Errorf("checked[%d] = %v, want %v", i, got, want)
				}
			}
			body := m.body()
			if got := strings.Contains(body, "nothing is selected"); got != c.notice {
				t.Errorf("notice shown = %v, want %v:\n%s", got, c.notice, body)
			}
			if c.notice {
				if !strings.Contains(body, "space toggles") {
					t.Errorf("the notice does not say how to select:\n%s", body)
				}
			}
		})
	}
}

// TestSetupAppliesOnlyCheckedSecrets walks the wizard with one row
// cleared and proves the config and the store saw exactly that one
// credential: a partial selection must never move the others.
func TestSetupAppliesOnlyCheckedSecrets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hqdb.toml")
	text := `[profiles.alpha]
password = "alpha-secret"

[profiles.beta]
password = "beta-secret"
`
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := []setup.Secret{
		{Profile: "alpha", Kind: setup.KindPassword, Value: "alpha-secret", File: path},
		{Profile: "beta", Kind: setup.KindPassword, Value: "beta-secret", File: path},
	}
	var stores []setup.Store
	for _, s := range setup.Stores() {
		if s.ID == "file" {
			stores = append(stores, s)
		}
	}
	if len(stores) == 0 {
		t.Fatal("setup.Stores carries no secrets file store")
	}

	// beta is checked by default, so clearing it selects alpha alone:
	// down to beta, space to clear it, enter for the store, enter for its
	// only row, enter to confirm.
	m := setupSendAll(t, NewSetupModel(secrets, nil, stores, nil),
		"down", "space", "enter", "enter", "enter")
	if m.stage != setupDone {
		t.Fatalf("stage = %d, want setupDone; results = %+v", m.stage, m.results)
	}
	if len(m.results) != 1 || m.results[0].Profile != "alpha" || !m.results[0].Ok {
		t.Fatalf("results = %+v, want alpha alone and ok", m.results)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `password = "${file:ALPHA_PASSWORD}"`) {
		t.Errorf("alpha was not moved to the reference:\n%s", got)
	}
	if !strings.Contains(string(got), `password = "beta-secret"`) {
		t.Errorf("beta was rewritten although it was not checked:\n%s", got)
	}
	keys, err := setup.Keys(setup.SecretsFile(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0] != "ALPHA_PASSWORD" {
		t.Errorf("secrets file keys = %v, want ALPHA_PASSWORD alone (beta was not checked)", keys)
	}
}

// TestSetupFillStage covers the step that asks for the values a shared
// config still needs: typing, an empty value, and leaving early.
func TestSetupFillStage(t *testing.T) {
	// fillSetup builds a fresh config directory, so one subtest's writes
	// never answer another subtest's references.
	fillSetup := func(t *testing.T) (string, []setup.Missing) {
		t.Helper()
		configFile := filepath.Join(t.TempDir(), "hqdb.toml")
		if err := os.WriteFile(configFile, []byte("[profiles.prod]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return configFile, []setup.Missing{
			{Profile: "prod", Key: "PROD_PASSWORD", File: configFile},
			{Profile: "prod", Key: "REPORT_PASSWORD", File: configFile},
		}
	}
	stores := setupTestStores()

	t.Run("values go to the secrets file beside the config", func(t *testing.T) {
		configFile, missing := fillSetup(t)
		m := NewSetupModel(nil, missing, stores, nil)
		if m.stage != setupFill {
			t.Fatalf("stage = %d, want setupFill", m.stage)
		}
		m = setupType(t, m, "one")
		m = setupSend(t, m, "enter")
		if m.stage != setupFill || m.fillIdx != 1 {
			t.Fatalf("after the first value: stage = %d, fillIdx = %d; want the second value", m.stage, m.fillIdx)
		}
		m = setupType(t, m, "two")
		m = setupSend(t, m, "enter")
		if m.stage != setupDone {
			t.Fatalf("stage = %d, want setupDone; results = %+v", m.stage, m.results)
		}
		for _, r := range m.results {
			if !r.Ok || r.Kind != setup.KindFile {
				t.Errorf("result = %+v, want an ok secrets file write", r)
			}
		}
		path := setup.SecretsFile(configFile)
		for key, want := range map[string]string{"PROD_PASSWORD": "one", "REPORT_PASSWORD": "two"} {
			got, _, found, err := secrets.Lookup([]string{path}, key)
			if err != nil || !found || got != want {
				t.Errorf("%s = %q, %v, %v; want %q", key, got, found, err, want)
			}
		}
		if body := m.body(); strings.Contains(body, "one\n") || strings.Contains(body, "two\n") {
			t.Errorf("the wizard rendered a typed value:\n%s", body)
		}
	})

	t.Run("an empty value stays on the step", func(t *testing.T) {
		_, missing := fillSetup(t)
		m := setupSend(t, NewSetupModel(nil, missing, stores, nil), "enter")
		if m.stage != setupFill || m.fillIdx != 0 {
			t.Errorf("stage = %d, fillIdx = %d; want the first value again", m.stage, m.fillIdx)
		}
		if !strings.Contains(m.body(), "the value is empty") {
			t.Errorf("no complaint about the empty value:\n%s", m.body())
		}
	})

	t.Run("esc leaves without writing", func(t *testing.T) {
		configFile, missing := fillSetup(t)
		m := NewSetupModel(nil, missing, stores, nil)
		m = setupType(t, m, "typed")
		_, cmd := m.Update(setupKey(t, "esc"))
		if cmd == nil {
			t.Fatal("esc must quit the wizard")
		}
		if _, err := os.Stat(setup.SecretsFile(configFile)); err == nil {
			t.Error("esc wrote the secrets file; nothing may be written before the apply step")
		}
	})

	t.Run("fill comes before the credential list", func(t *testing.T) {
		configFile, missing := fillSetup(t)
		withLiterals := []setup.Secret{{Profile: "alpha", Kind: setup.KindPassword, Value: "x", File: configFile}}
		m := NewSetupModel(withLiterals, missing, stores, nil)
		if m.stage != setupFill {
			t.Fatalf("stage = %d, want setupFill first", m.stage)
		}
		m = setupType(t, m, "one")
		m = setupSend(t, m, "enter")
		m = setupType(t, m, "two")
		m = setupSend(t, m, "enter")
		if m.stage != setupPickSecrets {
			t.Errorf("stage = %d, want the credential list after the values", m.stage)
		}
	})
}

// TestPrintPlan pins the non-interactive path: without a terminal the
// wizard prints what it would do, naming files and keys but no values, so
// an agent or a CI job can act on it.
func TestPrintPlan(t *testing.T) {
	found := []setup.Secret{
		{Profile: "prod", Kind: setup.KindPassword, Value: "literal", File: "/cfg/hqdb.toml"},
	}
	missing := []setup.Missing{
		{Profile: "stage", Key: "STAGE_PASSWORD", File: "/cfg/hqdb.toml"},
	}
	var out bytes.Buffer
	PrintPlan(&out, found, missing)
	got := out.String()
	for _, want := range []string{
		"literal credentials to move into a store:",
		"prod",
		"password",
		"/cfg/hqdb.toml",
		"values the config references but no secrets file carries:",
		"STAGE_PASSWORD",
		"/cfg/hqdb.secrets.toml",
		"run hqdb setup in a terminal",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("plan misses %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "literal\n") || strings.Contains(got, "= \"") {
		t.Errorf("the plan renders a secret:\n%s", got)
	}
}
