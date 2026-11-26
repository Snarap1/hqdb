package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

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
			m := setupSendAll(t, NewSetupModel(setupTestSecrets(), setupTestStores(), nil), c.keys...)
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
	envFile := filepath.Join(dir, "env.sh")
	var stores []setup.Store
	for _, s := range setup.Stores(envFile) {
		if s.ID == "env" {
			s.Available = true
			stores = append(stores, s)
		}
	}
	if len(stores) == 0 {
		t.Fatal("setup.Stores carries no env store")
	}

	// beta is checked by default, so clearing it selects alpha alone:
	// down to beta, space to clear it, enter for the store, enter for its
	// only row, enter to confirm.
	m := setupSendAll(t, NewSetupModel(secrets, stores, nil),
		"down", "space", "enter", "enter", "enter")
	if m.stage != setupDone {
		t.Fatalf("stage = %d, want setupDone; results = %+v, err = %v", m.stage, m.results, m.err)
	}
	if len(m.results) != 1 || m.results[0].Profile != "alpha" || !m.results[0].Ok {
		t.Fatalf("results = %+v, want alpha alone and ok", m.results)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `password = "${env:HQDB_ALPHA_PASSWORD}"`) {
		t.Errorf("alpha was not moved to the reference:\n%s", got)
	}
	if !strings.Contains(string(got), `password = "beta-secret"`) {
		t.Errorf("beta was rewritten although it was not checked:\n%s", got)
	}
	env, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(env), "HQDB_BETA_PASSWORD") {
		t.Errorf("beta reached the store although it was not checked:\n%s", env)
	}
	if !strings.Contains(string(env), "HQDB_ALPHA_PASSWORD") {
		t.Errorf("alpha did not reach the store:\n%s", env)
	}
}
