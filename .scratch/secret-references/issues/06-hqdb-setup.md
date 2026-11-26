# 06: hqdb setup wizard

Status: done

`internal/setup` (ADR-0009): Find scans merged Profiles for literal credentials (password key, URL conn_str password, ODBC Pwd), Stores offers the platform store (secret-tool / security, written through their CLI), pass, and the secrets file on every platform; Apply stores, verifies the read-back, then patches only the contributing config line, verified before an atomic rename. FindMissing plus a masked prompt fill the `${file:KEY}` values a cloned shared config still needs, and Write saves them into the secrets file beside the contributing config.
Windows gets the secrets file alone: no CLI there reads a password back, and reading the Credential Manager from hqdb is what an antivirus treats as an infostealer, so `cmdkey`, a `credential get` subcommand, and `pass` are all out.
`internal/ui/setupui.go` is the wizard over it.
`hqdb check` hints `literal credentials; run hqdb setup` on an otherwise-passing Profile.
