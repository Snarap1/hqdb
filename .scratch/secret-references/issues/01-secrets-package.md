# 01: internal/secrets package

Status: done

`internal/secrets`: `Resolve(p, files)` returns a copy of the profile table with references expanded (strings and list elements; non-strings untouched; input never mutated).
`Expand(s, files)` expands one value without rescanning the result.
`Check(p, files)` validates references without connecting: every `${file:KEY}` must resolve, and the removed `${env:...}` and `${cmd:...}` forms are refused.
Contract error wording, table-driven tests: no secrets file, absent key, empty value, non-string value, unreadable file, empty key, both removed forms.
