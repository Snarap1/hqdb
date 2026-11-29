# 06: hqdb setup wizard

Status: done

`internal/setup` (ADR-0009): Find scans merged Profiles for literal credentials (password key, URL conn_str password, ODBC Pwd); Apply writes each value into `hqdb.secrets.toml` beside the contributing config, proves the write by reading it back, then patches only the contributing config line, verified before an atomic rename. FindMissing plus a masked prompt fill the `${file:KEY}` values a cloned shared config still needs, and Write saves them into the secrets file beside the contributing config.
The secrets file is the only store, on every platform: an OS keyring read would need cgo or per-OS code, and on Windows a binary that pulls a stored password out of the Credential Manager is what an antivirus treats as an infostealer, so `cmdkey`, a `credential get` subcommand, and `pass` are all out.
`internal/ui/setupui.go` is the wizard over it.
`hqdb check` hints `literal credentials; run hqdb setup` on an otherwise-passing Profile.
