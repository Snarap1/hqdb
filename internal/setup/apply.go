package setup

import (
	"fmt"

	"github.com/Snarap1/hqdb/internal/secrets"
)

// Item pairs one found Secret with the Store chosen for it.
type Item struct {
	Secret Secret
	Store  Store
}

// Filled is one missing ${file:KEY} reference and the value the user gave
// it: the config already carries the reference, so only the secrets file
// changes.
type Filled struct {
	Missing Missing
	Value   string
}

// Result reports one applied item.
type Result struct {
	// Profile is the Secret's or Missing's Profile name.
	Profile string
	// Kind is the Secret's kind, or KindFile for a value written into a
	// secrets file.
	Kind SecretKind
	// Ok is true when the secret is stored and the config references it
	// (or, for a filled reference, when the value reached the file).
	Ok bool
	// Err is the failure when Ok is false; it never contains the secret.
	Err error
	// Notes is the wiring the user must do outside hqdb (the secrets
	// file gitignore hint).
	Notes []string
	// Reference is the option value the Profile carries, or would carry.
	Reference string
}

// Apply moves every item's secret into its store, then patches the
// config. The store is proven first: its read-back (Verify) must return
// the same secret before the config file is touched, so a store that did
// not take the value never strands the config pointing at it. A failed
// item is reported and skipped; the other items still apply.
func Apply(items []Item, run Runner) []Result {
	var out []Result
	for _, it := range items {
		r := Result{Profile: it.Secret.Profile, Kind: it.Secret.Kind, Reference: it.Store.Reference(it.Secret.Profile)}
		if !secrets.HasReference(r.Reference) {
			r.Err = fmt.Errorf("store %q did not produce a reference form (got a literal); nothing was changed", it.Store.ID)
			out = append(out, r)
			continue
		}
		notes, err := it.Store.Move(run, it.Secret, it.Secret.Value)
		if err != nil {
			r.Err = fmt.Errorf("storing in %s failed: %v", it.Store.Title, err)
			out = append(out, r)
			continue
		}
		r.Notes = notes
		if it.Store.Verify != nil {
			if err := it.Store.Verify(run, it.Secret, it.Secret.Value); err != nil {
				r.Err = fmt.Errorf("%s did not read the secret back: %v", it.Store.Title, err)
				out = append(out, r)
				continue
			}
		}
		if err := Patch(it.Secret.File, it.Secret.Profile, it.Secret.Kind, it.Secret.Value, r.Reference); err != nil {
			r.Err = fmt.Errorf("stored in %s, but the config was not rewritten: %v", it.Store.Title, err)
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
