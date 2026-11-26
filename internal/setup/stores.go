package setup

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Snarap1/hqdb/internal/config"
	"github.com/Snarap1/hqdb/internal/secrets"
)

// Runner runs one external command and returns its standard output:
// command is a full shell-free invocation, and stdin ("" for none) is
// written to the command's standard input, so a secret never appears in
// a command line where a CLI accepts it through stdin. Production uses
// exec; the tests fake it.
type Runner func(command string, args []string, stdin string) (string, error)

// ExecRunner is the production Runner.
func ExecRunner() Runner {
	return func(command string, args []string, stdin string) (string, error) {
		c := exec.Command(command, args...)
		if stdin != "" {
			c.Stdin = strings.NewReader(stdin)
		}
		var out strings.Builder
		c.Stdout = &out
		c.Stderr = &out
		if err := c.Run(); err != nil {
			return "", fmt.Errorf("%s failed: %v: %s", command, err, strings.TrimSpace(out.String()))
		}
		return out.String(), nil
	}
}

// Store is a secret store hqdb setup can move a credential into.
type Store struct {
	// ID is the stable identifier used in messages and tests.
	ID string
	// Title is the store as the wizard shows it.
	Title string
	// Available gates the wizard: the store can be used on this machine
	// at all, and the CLI it needs is present.
	Available bool
	// Reference returns the option value the Profile gets: the form that
	// reads the secret back where a connection is opened.
	Reference func(profile string) string
	// Move stores secret for one Profile and returns notes for the user:
	// wiring the store needs outside hqdb (empty for none).
	Move func(run Runner, s Secret, secret string) ([]string, error)
	// Verify reads the secret back and compares, proving the store and
	// the reference work before the config is touched. nil when there is
	// nothing to verify through the store.
	Verify func(run Runner, s Secret, secret string) error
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

// SecretsFile is the secrets file that belongs to the config file
// contributing one Profile: the same directory, config.SecretFileName.
func SecretsFile(configFile string) string {
	return filepath.Join(filepath.Dir(configFile), config.SecretFileName)
}

// Stores returns every store in the order the wizard offers them: the
// platform's own first (ADR-0009), then pass, then the secrets file. The
// list still carries unavailable stores - a caller asks Available which
// ones the wizard can show.
func Stores() []Store {
	return stores(runtime.GOOS)
}

// stores is Stores with the platform passed in, so every platform's
// answer is a test on every platform.
func stores(goos string) []Store {
	var list []Store
	if s, ok := osStore(goos); ok {
		list = append(list, s)
	}
	return append(list, passStore(goos), fileStore())
}

// Available returns the stores the wizard can offer here.
func Available(stores []Store) []Store {
	out := make([]Store, 0, len(stores))
	for _, s := range stores {
		if s.Available {
			out = append(out, s)
		}
	}
	return out
}

// osStore is the platform's own credential store, written through its
// CLI (ADR-0009). goos is a parameter, not runtime.GOOS, so the Windows
// answer below is a test on every platform.
func osStore(goos string) (Store, bool) {
	switch goos {
	case "windows":
		// No store on Windows. `cmdkey` writes and lists but cannot read
		// a password back, so the read would have to be hqdb's own
		// Credential Manager call - and a binary that pulls a stored
		// password out and prints it is what an infostealer looks like
		// to an antivirus, a store reviewer, and an endpoint agent.
		// Windows gets the secrets file instead, which needs no CLI.
		return Store{}, false
	case "darwin":
		return Store{
			ID:        "keychain",
			Title:     "macOS Keychain (security)",
			Available: execLook("security"),
			Reference: func(profile string) string {
				return fmt.Sprintf("${cmd:security find-generic-password -s hqdb -a %s -w}", profile)
			},
			Move: func(run Runner, s Secret, secret string) ([]string, error) {
				if _, err := run("security", []string{
					"add-generic-password", "-s", "hqdb", "-a", s.Profile, "-w", secret, "-U",
				}, ""); err != nil {
					return nil, err
				}
				return nil, nil
			},
			Verify: func(run Runner, s Secret, secret string) error {
				got, err := run("security", []string{
					"find-generic-password", "-s", "hqdb", "-a", s.Profile, "-w",
				}, "")
				if err != nil {
					return err
				}
				return sameSecret(got, secret)
			},
		}, true
	default:
		return Store{
			ID:        "secret-service",
			Title:     "Secret Service (secret-tool)",
			Available: execLook("secret-tool"),
			Reference: func(profile string) string {
				return fmt.Sprintf("${cmd:secret-tool lookup service hqdb profile %s}", profile)
			},
			Move: func(run Runner, s Secret, secret string) ([]string, error) {
				if _, err := run("secret-tool", []string{
					"store", "--label=hqdb/" + s.Profile, "service", "hqdb", "profile", s.Profile,
				}, secret); err != nil {
					return nil, err
				}
				return nil, nil
			},
			Verify: func(run Runner, s Secret, secret string) error {
				got, err := run("secret-tool", []string{
					"lookup", "service", "hqdb", "profile", s.Profile,
				}, "")
				if err != nil {
					return err
				}
				return sameSecret(got, secret)
			},
		}, true
	}
}

// passStore is pass, offered where its CLI is installed and the shell
// can run it. Windows is left out because pass is a bash script and
// refers to a ${cmd:...} there runs through cmd /C, which executes only
// a native program or a .bat/.cmd; gopass is the same store with a
// native .exe binary, and it is what a Windows user installs.
func passStore(goos string) Store {
	return Store{
		ID:        "pass",
		Title:     "pass",
		Available: goos != "windows" && execLook("pass"),
		Reference: func(profile string) string {
			return "${cmd:pass show hqdb/" + profile + "}"
		},
		Move: func(run Runner, s Secret, secret string) ([]string, error) {
			// insert -m reads the secret from stdin, so it never appears
			// in a command line or a process listing.
			if _, err := run("pass", []string{"insert", "-m", "-f", "hqdb/" + s.Profile}, secret+"\n"); err != nil {
				return nil, err
			}
			return nil, nil
		},
		Verify: func(run Runner, s Secret, secret string) error {
			got, err := run("pass", []string{"show", "hqdb/" + s.Profile}, "")
			if err != nil {
				return err
			}
			return sameSecret(got, secret)
		},
	}
}

// fileStore writes the secret into the hqdb.secrets.toml beside the
// config file that contributes the Profile, and the config gets a
// ${file:KEY} reference. It is the one store available on every platform:
// no CLI, no shell, no keyring session, so Windows gets it too (ADR-0009).
// The file is plain text mode 0600, untracked, so the config itself stays
// shareable.
func fileStore() Store {
	return Store{
		ID:        "file",
		Title:     "secrets file beside the config (hqdb.secrets.toml)",
		Available: true,
		Reference: func(profile string) string {
			return "${file:" + KeyName(profile) + "}"
		},
		Move: func(_ Runner, s Secret, secret string) ([]string, error) {
			path := SecretsFile(s.File)
			if err := SaveFile(path, KeyName(s.Profile), secret); err != nil {
				return nil, err
			}
			return []string{"keep " + filepath.Base(path) + " out of version control, for example in .gitignore"}, nil
		},
		Verify: func(_ Runner, s Secret, secret string) error {
			path := SecretsFile(s.File)
			got, _, found, err := secrets.Lookup([]string{path}, KeyName(s.Profile))
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("%s does not carry %s", path, KeyName(s.Profile))
			}
			return sameSecret(got, secret)
		},
	}
}

// sameSecret compares a store's read-back with the secret, trimming the
// trailing newline CLIs print.
func sameSecret(got, secret string) error {
	if strings.TrimRight(got, "\r\n") != secret {
		return fmt.Errorf("the store did not read back the same value it was given; check the store's own state")
	}
	return nil
}

// execLook reports whether the named CLI is installed.
func execLook(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}
