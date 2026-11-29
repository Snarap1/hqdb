package setup

import (
	"fmt"

	"github.com/Snarap1/hqdb/internal/secrets"
)

// Filled is one missing ${file:KEY} reference and the value the user gave
// it: the config already carries the reference, so only the secrets file
// changes.
type Filled struct {
	Missing Missing
	Value   string
}

// Result reports one applied credential.
type Result struct {
	// Profile is the Secret's or Missing's Profile name.
	Profile string
	// Kind is the Secret's kind, or KindFile for a value written into a
	// secrets file.
	Kind SecretKind
	// Ok is true when the secret reached the secrets file and the config
	// references it (or, for a filled reference, when the value reached
	// the file).
	Ok bool
	// Err is the failure when Ok is false; it never contains the secret.
	Err error
	// Notes is what the user must do outside hqdb (the gitignore hint).
	Notes []string
	// Reference is the option value the Profile carries, or would carry.
	Reference string
}

// Apply moves every literal secret into the secrets file beside the config
// file that contributes its Profile, then patches the config line to the
// ${file:KEY} reference (ADR-0009). The write is proven first: the file
// must read the value back before the config is touched, so the config is
// never stranded pointing at a value the file does not carry. A failed
// secret is reported and skipped; the other ones still apply.
func Apply(found []Secret) []Result {
	var out []Result
	for _, s := range found {
		r := Result{
			Profile:   s.Profile,
			Kind:      s.Kind,
			Reference: "${file:" + KeyName(s.Profile) + "}",
		}
		path := SecretsFile(s.File)
		if !secrets.HasReference(r.Reference) {
			r.Err = fmt.Errorf("the secrets file reference %q is not a reference form; nothing was changed", r.Reference)
			out = append(out, r)
			continue
		}
		if err := SaveFile(path, KeyName(s.Profile), s.Value); err != nil {
			r.Err = fmt.Errorf("writing %s failed: %v", path, err)
			out = append(out, r)
			continue
		}
		r.Notes = []string{"keep " + path + " out of version control, for example in .gitignore"}
		if err := Patch(s.File, s.Profile, s.Kind, s.Value, r.Reference); err != nil {
			r.Err = fmt.Errorf("stored in %s, but the config was not rewritten: %v", path, err)
			out = append(out, r)
			continue
		}
		r.Ok = true
		out = append(out, r)
	}
	return out
}

// Write saves the values of missing ${file:KEY} references into the
// secrets file beside each Profile's config file, proving every write by
// reading it back. A failed write is reported and skipped; the other
// items still apply. The config is not touched: it already carries the
// references.
func Write(items []Filled) []Result {
	var out []Result
	for _, it := range items {
		r := Result{
			Profile:   it.Missing.Profile,
			Kind:      KindFile,
			Reference: "${file:" + it.Missing.Key + "}",
		}
		path := SecretsFile(it.Missing.File)
		if it.Value == "" {
			r.Err = fmt.Errorf("no value was given for %s; nothing was written", it.Missing.Key)
			out = append(out, r)
			continue
		}
		if err := SaveFile(path, it.Missing.Key, it.Value); err != nil {
			r.Err = fmt.Errorf("writing %s failed: %v", path, err)
			out = append(out, r)
			continue
		}
		r.Notes = []string{"keep " + path + " out of version control, for example in .gitignore"}
		r.Ok = true
		out = append(out, r)
	}
	return out
}
