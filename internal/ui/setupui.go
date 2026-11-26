package ui

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/term"

	"github.com/Snarap1/hqdb/internal/config"
	"github.com/Snarap1/hqdb/internal/setup"
)

// setupStage is where the "hqdb setup" wizard is.
type setupStage int

const (
	setupFill setupStage = iota
	setupPickSecrets
	setupPickStore
	setupConfirm
	setupApplying
	setupDone
)

var (
	setupTitleStyle = lipgloss.NewStyle().Foreground(colorBright).Bold(true)
	setupHintStyle  = lipgloss.NewStyle().Foreground(colorMuted)
	setupRefStyle   = lipgloss.NewStyle().Foreground(colorLight)
	setupOkStyle    = lipgloss.NewStyle().Foreground(colorGreen)
	setupFailStyle  = lipgloss.NewStyle().Foreground(colorRed)
	setupSelStyle   = lipgloss.NewStyle().Foreground(colorAccent)
)

// SetupModel is the wizard over internal/setup: pick the literal
// credentials to move, pick the store, apply, see the results. The
// wizard never renders a secret, only where it lives.
type SetupModel struct {
	secrets  []setup.Secret
	missing  []setup.Missing // ${file:KEY} references with no value yet
	stores   []setup.Store   // the available ones
	runner   setup.Runner
	stage    setupStage
	cursor   int
	checked  map[int]bool
	storeIdx int
	// fillIdx is the missing reference being typed for, and input the
	// value typed so far; filled collects the values until they are
	// written, so nothing reaches a file before the apply step.
	fillIdx int
	input   []rune
	filled  []setup.Filled
	results []setup.Result
	// notice is the wizard's own complaint about the current stage, such
	// as entering the store step with nothing selected. It never carries a
	// secret.
	notice string
	width  int
	height int
}

// NewSetupModel builds the wizard over the literal credentials found,
// the ${file:KEY} references still missing a value, and the stores it may
// offer. runner executes the stores' commands; tests inject a fake.
func NewSetupModel(secrets []setup.Secret, missing []setup.Missing, stores []setup.Store, runner setup.Runner) SetupModel {
	checked := make(map[int]bool, len(secrets))
	for i := range secrets {
		checked[i] = true
	}
	m := SetupModel{
		secrets: secrets,
		missing: missing,
		stores:  setup.Available(stores),
		runner:  runner,
		checked: checked,
		stage:   setupDone,
	}
	switch {
	case len(missing) > 0:
		m.stage = setupFill
	case len(secrets) > 0:
		m.stage = setupPickSecrets
	}
	return m
}

// Init is a no-op; the wizard starts on its list.
func (m SetupModel) Init() tea.Cmd { return nil }

// Update moves the wizard through its stages.
func (m SetupModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case setupResultsMsg:
		m.results, m.stage = msg.results, setupDone
		return m, nil
	case tea.KeyPressMsg:
		return m.key(msg)
	}
	return m, nil
}

// key handles one key for the current stage. q and ctrl+c always quit;
// esc steps back, enter steps forward.
func (m SetupModel) key(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	s := msg.String()
	if s == "ctrl+c" {
		return m, tea.Quit
	}
	if m.stage == setupFill {
		// Every key but the control ones types here: the value is a
		// password, so "q" and "space" are input, not commands.
		return m.fillKey(msg)
	}
	switch m.stage {
	case setupPickSecrets:
		switch s {
		case "q", "esc":
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor < len(m.secrets)-1 {
				m.cursor++
			}
		case "space", " ":
			// bubbletea names the key "space"; " " is kept for the raw
			// form. Space only toggles: the default is all checked, so
			// advancing here would carry every other credential along.
			m.checked[m.cursor] = !m.checked[m.cursor]
			m.notice = ""
		case "enter":
			if !m.anyChecked() {
				m.notice = "nothing is selected: space toggles a credential, a selects or clears them all"
				return m, nil
			}
			m.notice, m.stage, m.cursor = "", setupPickStore, 0
		case "a":
			all := true
			for i := range m.secrets {
				all = all && m.checked[i]
			}
			for i := range m.secrets {
				m.checked[i] = !all
			}
		}
	case setupPickStore:
		switch s {
		case "q":
			return m, tea.Quit
		case "esc":
			m.notice, m.stage, m.cursor = "", setupPickSecrets, 0
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor < len(m.stores)-1 {
				m.cursor++
			}
		case "enter":
			m.stage = setupConfirm
		}
	case setupConfirm:
		switch s {
		case "q":
			return m, tea.Quit
		case "esc", "n":
			m.stage = setupPickStore
		case "enter", "y":
			m.stage = setupApplying
			return m, m.apply()
		}
	case setupDone:
		return m, tea.Quit
	}
	return m, nil
}

func (m SetupModel) anyChecked() bool {
	for i := range m.secrets {
		if m.checked[i] {
			return true
		}
	}
	return false
}

// fillKey handles one key of the missing-value step: printable keys build
// the value, Enter saves it and moves to the next reference, Esc leaves
// without writing anything (nothing is written before the apply step).
func (m SetupModel) fillKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch s := msg.String(); s {
	case "esc":
		return m, tea.Quit
	case "enter":
		if len(m.input) == 0 {
			m.notice = "the value is empty: type it, or Esc to leave the rest unanswered"
			return m, nil
		}
		m.filled = append(m.filled, setup.Filled{Missing: m.missing[m.fillIdx], Value: string(m.input)})
		m.input, m.notice = nil, ""
		m.fillIdx++
		if m.fillIdx < len(m.missing) {
			return m, nil
		}
		m.fillIdx = 0
		if len(m.secrets) > 0 {
			m.stage, m.cursor = setupPickSecrets, 0
			return m, nil
		}
		m.stage = setupApplying
		return m, m.apply()
	case "backspace":
		if len(m.input) > 0 {
			m.input = m.input[:len(m.input)-1]
		}
	case "space":
		m.input = append(m.input, ' ')
	default:
		if msg.Text != "" {
			m.input = append(m.input, []rune(msg.Text)...)
		}
	}
	return m, nil
}

// apply writes the filled values, then moves every checked secret into the
// chosen store.
func (m SetupModel) apply() tea.Cmd {
	var items []setup.Item
	if len(m.secrets) > 0 {
		store := m.stores[m.storeIdx]
		for i, s := range m.secrets {
			if m.checked[i] {
				items = append(items, setup.Item{Secret: s, Store: store})
			}
		}
	}
	filled := m.filled
	return func() tea.Msg {
		results := setup.Write(filled)
		return setupResultsMsg{results: append(results, setup.Apply(items, m.runner)...)}
	}
}

// setupResultsMsg carries the wizard's results back into the model.
type setupResultsMsg struct {
	results []setup.Result
}

// View renders the wizard's current stage.
func (m SetupModel) View() tea.View {
	var v tea.View
	v.AltScreen = true
	if m.width == 0 || m.height == 0 {
		v.SetContent("")
		return v
	}
	v.SetContent(m.pad(m.body()))
	return v
}

// body renders the wizard's current stage.
func (m SetupModel) body() string {
	var b strings.Builder
	fmt.Fprintln(&b, setupTitleStyle.Render("hqdb setup"))
	fmt.Fprintln(&b)
	switch m.stage {
	case setupFill:
		miss := m.missing[m.fillIdx]
		fmt.Fprintf(&b, "%s\n\n", setupHintStyle.Render(fmt.Sprintf(
			"%d of %d: the config references a value %s does not carry yet.",
			m.fillIdx+1, len(m.missing), filepath.Base(setup.SecretsFile(miss.File)))))
		fmt.Fprintf(&b, "  %-16s %s\n\n", miss.Profile, setupRefStyle.Render("${file:"+miss.Key+"}"))
		fmt.Fprintf(&b, "  %s%s\n", setupSelStyle.Render("value: "), setupSelStyle.Render(strings.Repeat("*", len(m.input))))
		if m.notice != "" {
			fmt.Fprintln(&b, setupFailStyle.Render(m.notice))
		}
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, setupHintStyle.Render("Enter saves, Esc leaves without writing, ctrl+c quits. Nothing reaches a file before the last step."))
	case setupPickSecrets:
		fmt.Fprintln(&b, setupHintStyle.Render("Literal credentials found. Space toggles, a all, Enter continues, q quits."))
		if m.notice != "" {
			fmt.Fprintln(&b, setupFailStyle.Render(m.notice))
		}
		fmt.Fprintln(&b)
		for i, s := range m.secrets {
			mark, row := " ", m.secretRow(s)
			if m.checked[i] {
				mark = "x"
			}
			style := setupSelStyle
			if i != m.cursor {
				style = lipgloss.NewStyle().Foreground(colorText)
			}
			fmt.Fprintf(&b, "%s %s\n", setupHintStyle.Render(mark), style.Render(row))
		}
	case setupPickStore:
		fmt.Fprintln(&b, setupHintStyle.Render("Move them into which store?"))
		fmt.Fprintln(&b)
		for i, s := range m.stores {
			style := setupSelStyle
			if i != m.cursor {
				style = lipgloss.NewStyle().Foreground(colorText)
			}
			fmt.Fprintf(&b, "  %s\n", style.Render(s.Title))
		}
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, setupHintStyle.Render("The store is written through its own CLI; the config gets a reference that reads it back (ADR-0008)."))
	case setupConfirm:
		if len(m.filled) > 0 {
			fmt.Fprintln(&b, setupHintStyle.Render(fmt.Sprintf(
				"%d value(s) go to %s.", len(m.filled), filepath.Base(setup.SecretsFile(m.filled[0].Missing.File)))))
			fmt.Fprintln(&b)
		}
		fmt.Fprintln(&b, setupHintStyle.Render("The config lines change to:"))
		fmt.Fprintln(&b)
		store := m.stores[m.storeIdx]
		for i, s := range m.secrets {
			if !m.checked[i] {
				continue
			}
			fmt.Fprintf(&b, "  %s %s\n", m.secretRow(s), setupOkStyle.Render("->"))
			fmt.Fprintf(&b, "    %s\n", setupRefStyle.Render(store.Reference(s.Profile)))
		}
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, setupHintStyle.Render("Enter applies, Esc picks another store, q quits."))
	case setupApplying:
		fmt.Fprintln(&b, setupHintStyle.Render("Writing the credentials..."))
	case setupDone:
		for _, r := range m.results {
			style, word := setupOkStyle, "ok"
			if !r.Ok {
				style, word = setupFailStyle, "FAIL"
			}
			fmt.Fprintf(&b, "%s %-16s %-14s %s\n", style.Render(word), r.Profile, r.Kind, setupRefStyle.Render(r.Reference))
			if r.Err != nil {
				fmt.Fprintf(&b, "    %s\n", setupFailStyle.Render(r.Err.Error()))
			}
			for _, n := range r.Notes {
				fmt.Fprintf(&b, "    %s\n", setupHintStyle.Render(n))
			}
		}
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, setupHintStyle.Render("Run hqdb check to confirm. Any key quits."))
	}
	return b.String()
}

// secretRow renders one credential's location, never its value.
func (m SetupModel) secretRow(s setup.Secret) string {
	return fmt.Sprintf("%-16s %-14s %s", s.Profile, s.Kind, filepath.Base(s.File))
}

// pad keeps the view tall enough for the alternate screen.
func (m SetupModel) pad(s string) string {
	lines := strings.Count(s, "\n") + 1
	h := m.height
	if h < lines+1 {
		return s
	}
	return s + strings.Repeat("\n", h-lines)
}

// RunSetup is "hqdb setup": it finds the literal credentials to move into
// a store and the ${file:KEY} references a shared config still needs, and
// runs the wizard over them. With neither, it says so and exits quietly.
// Without a terminal it prints the work list instead, so an agent can fill
// the secrets file by hand.
func RunSetup(cfg *config.Config) error {
	found, err := setup.Find(cfg)
	if err != nil {
		return err
	}
	missing, err := setup.FindMissing(cfg)
	if err != nil {
		return err
	}
	if len(found) == 0 && len(missing) == 0 {
		fmt.Println("nothing to set up: no literal credentials and no unfilled ${file:KEY} reference")
		return nil
	}
	if !interactiveStdin() {
		PrintPlan(os.Stdout, found, missing)
		return nil
	}
	stores := setup.Stores()
	if len(setup.Available(stores)) == 0 {
		// The secrets file store is always available, so this only guards
		// a future platform with no store at all.
		fmt.Println("no secret store is available on this machine; write hqdb.secrets.toml by hand instead")
		return nil
	}
	m := NewSetupModel(found, missing, stores, setup.ExecRunner())
	_, err = tea.NewProgram(m).Run()
	return err
}

// interactiveStdin reports whether standard input is a terminal, which the
// wizard needs; without one it cannot prompt for a value. A character
// device is not enough: /dev/null is one too.
func interactiveStdin() bool {
	return term.IsTerminal(os.Stdin.Fd())
}

// PrintPlan writes the wizard's work list without prompting: the literal
// credentials a store could take, and the ${file:KEY} values that are
// still missing with the file each one belongs in. It never writes a
// secret, and it is what hqdb setup prints when no terminal is attached.
func PrintPlan(w io.Writer, found []setup.Secret, missing []setup.Missing) {
	if len(found) > 0 {
		fmt.Fprintln(w, "literal credentials to move into a store:")
		for _, s := range found {
			fmt.Fprintf(w, "  %-16s %-14s %s\n", s.Profile, s.Kind, s.File)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintln(w, "values the config references but no secrets file carries:")
		for _, m := range missing {
			fmt.Fprintf(w, "  %-16s %-20s %s\n", m.Profile, m.Key, setup.SecretsFile(m.File))
		}
	}
	fmt.Fprintln(w, "run hqdb setup in a terminal to be prompted, or write these into the files by hand")
}
