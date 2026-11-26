# 01: internal/secrets package

Status: done

`internal/secrets`: `Resolve(ctx, p, files)` returns a copy of the profile table with references expanded (strings and list elements; non-strings untouched; input never mutated).
`Check(p, files)` validates references without running commands: a `${file:KEY}` must resolve, a `${cmd:...}` body must be non-empty, and the removed `${env:...}` form is refused.
Contract error wording, table-driven tests: no secrets file, absent key, empty value, non-string value, unreadable file, empty key, empty command, command failure with a stderr hint, timeout, removed env form.
A per-process cache of command outputs with a 5-minute TTL and a test-replaceable clock.
