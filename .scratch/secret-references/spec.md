# Secret references in Profiles

Status: ready-for-agent

## Problem

Profile passwords live in the config file in plain text (the `password` key, or inside a `conn_str` URL or ODBC string).
The file is committed, backed up, and read by agents; the password travels with it.

## Decision

Add one reference form a string value may carry instead of a secret (ADR-0008):

- `${file:KEY}`: the value of `KEY` in the nearest `hqdb.secrets.toml`, a plain-text 0600 file beside a config file that stays out of version control. This is the form a team uses: the config is committed, the values are per machine.
- `${env:NAME}` and `${cmd:command}` were tried and dropped: the environment form puts the secret into every child process of the shell, `/proc`, and an agent's transcript when it runs `env`; the command form needs a CLI and a shell on every machine, a cache, a timeout, and cannot be validated without running it. Both are errors rather than literals.

Rules:

- References expand in every string value, including inside a longer `conn_str` and each element of the ODBC list form.
- Anything not matching a form is literal text: a literal password keeps working (backward compatibility).
- Resolution happens only inside the public `adapters.Open*` entries, so both front ends and `hqdb check --probe` get it from one place and the MCP pool keeps hashing the raw Profile table (ADR-0006).
- `hqdb check` validates references without connecting: syntax, and that every `${file:KEY}` resolves in a local secrets file.
- No error message ever echoes a resolved secret; `FillFromURL` and `parseODBC` redact credentials before naming a `conn_str`.

## Non-goals

- Encrypted config with a master password: `hqdb mcp` is a headless stdio server with nobody to ask.
- Native OS keychain integration: cgo and per-OS code against the single Go binary, with no read path once the `cmd:` form is gone.
- `${...}` escaping: a password containing the exact reference syntax is vanishingly rare and stays configurable through `file:`.
