# Repository Guidelines

## Project Overview

`hqdb` is a terminal database client for humans and AI agents, in Go: one binary, one config, two front ends over a shared core.
`hqdb` opens the terminal UI (Bubble Tea v2, `internal/ui`); `hqdb mcp` serves the same Profiles over MCP on stdio (`internal/server`); `hqdb check` validates the config (`internal/check`).
Adapters: `postgres`, `mysql`, `mssql`, `odbc` (TDS, no ODBC driver), `clickhouse`, `redis`, `mongodb`.
It reads only its own TOML files (`hqdb.toml`, `.hqdb.toml`, `$XDG_CONFIG_HOME/hqdb/config.toml`, `[tool.hqdb]` in `pyproject.toml`, `HQDB_CONFIG`).
Every Profile has an **Access mode**, `read-only` (default) or `read-write`, and both front ends obey it (ADR-0003).
Vocabulary (Profile, Catalog, Data view, Console, Access mode) is in `GLOSSARY.md`; decisions are in `docs/adr/`.

## Architecture

One domain package per concern under `internal/`; `main.go` at the root is only argument dispatch.
Dependency direction: `config` ← `adapters` ← {`catalog`, `ddl`, `rediscmd`, `mongocmd`, `check`, `server`}, `values` ← `mask/detect` ← `mask` ← {`check`, `server`}, `values`/`sqlrows` ← {`query`, `export`, `rediscmd`}, `adapters`/`query` ← `dataview` ← `internal/ui`, `sqlrows` ← `console` ← `internal/ui`, `consolestate` ← `internal/ui`.
`internal/ui` never imports `internal/server` (enforced by `internal/ui/arch_test.go`), and nothing imports `server` except `main`.

Screening lives at the front ends, never in the core:
- The core execution functions (`query.Run`, `export.Query`, `rediscmd.Run`, `mongocmd.Run`, `console.Run`) run whatever they are given.
- The detectors are `readonly.Violation` (SQL), `rediscmd.CommandViolation` (default-deny whitelist), `mongocmd.OperationViolation` (`insertOne`, `insertMany`, `updateOne`, `deleteOne`), and `mongocmd.PipelineViolation` (`$out`/`$merge`).
- `internal/server` calls `screen(access, violation)`: refuse with `Refused (read-only profile): <reason>` on a read-only Profile, run unscreened on a read-write one.
- `internal/ui` Consoles call `consoleCore.runOrAsk`: refuse a violation on a read-only Profile, otherwise ask before any write; the SQL Data view screens its typed WHERE/ORDER BY on a read-only Profile. `Model.bindAccess` hands each new tab its Profile's access.

Masking (ADR-0005) lives in `internal/server` only, through `internal/mask`; the terminal UI never imports it and never masks.
- `server.Serve` makes the session key once (`maskKey`); every tool call builds a fresh `mask.Masker` from it and the reloaded `[masking]` table, and `openProfile` returns it (nil unless the Profile sets `mask = true`).
- Each handler defers `maskErr` right after `openProfile`, so error texts are masked too; statement tools call `guard`, which runs the marker screen (`mask.MarkerViolation`, whatever the Access mode) before the access screen.
- `export.Query` takes an optional `RowTransform`; the server passes `Masker.Row`, the terminal UI passes nil.

The MCP server keeps a **connection pool** (`internal/server/pool.go`, ADR-0006): keyed by Profile, Database, and a hash of the Profile table, one checkout per call, 60 s idle TTL; config, Access mode, and Masker are still resolved on every call.
After a statement hqdb did not write (`opened.ranStatement`), the connection is reset when the call ends (`adapters.ResetSession`: postgres `DISCARD ALL`, mssql TDS reset) or closed where the adapter cannot reset (mysql, clickhouse native, redis off the allowlist; `adapters.ResetsSession`).
Every successful MCP handler returns `lean(req, out, summarize...(out))` (`internal/server/results.go`, ADR-0007): the text content is a value-free summary for clients that read `structuredContent` (`--result-text auto` detects Claude Code), else the SDK's full JSON.
The terminal UI keeps one lazy connection per (Profile, Database) pair (`internal/ui/pool.go`; a postgres Profile without `dbname` discovers its Databases, ADR-0004) plus a dedicated session per SQL Console, bound to one Database.
Every terminal UI tab kind implements the `tab` interface (`internal/ui/tab.go`); `adapterui.go` is the one per-Adapter dispatch table.
Visual design follows `docs/ui/TUI database client.html`; colors live only in `theme.go`.

Rules that look like bugs and are not:
- SQL screening matches write keywords as whole words, so `SELECT ... FOR UPDATE` and a column literally named `update` or `comment` are refused on a read-only Profile.
- Config merge is top-level key replacement, not deep merge; a project `[masking]` replaces the global one whole.
- Markers differ between MCP sessions: the key is random per process and never stored.
- The MCP pool closes a mysql or native clickhouse connection after every `run_query`/`export_query`: neither has a session reset, so only Catalog and DDL calls reuse them.
- A bare `name` column is not masked: it is deliberately not a built-in rule; users add it to `[masking] columns`.
- A phone stored as a bare integer is caught by column name only: the phone detector needs a `+`, `00`, or a national trunk prefix.
- Profiles are raw `map[string]any` tables read through `config.Opt*` accessors; per-adapter key validation rejects unknown keys with the valid-key list.
- `hqdb setup` has one store, `hqdb.secrets.toml` beside the config: an OS keyring read would need cgo or per-OS code, and a binary that prints a stored password out of the Credential Manager is what an antivirus treats as an infostealer (ADR-0009).
- The `${env:...}` and `${cmd:...}` forms are refused, not treated as literals: a config written for them must not send "${cmd:pass show db}" as the password. `${file:KEY}` is the only reference form (ADR-0008).
- `hqdb.secrets.toml` is plain text mode 0600 beside a config file, and `${file:KEY}` reads the nearest one; a team commits the config and gitignores this file (ADR-0008).

## Development Commands

```sh
go build -o hqdb .
go vet ./... && gofmt -l .
go test ./...                       # unit tests, no network
bash testdata/fixtures.sh up        # Docker fixtures on 127.0.0.1 (pg, mysql, mssql, clickhouse, redis, mongo)
HQDB_E2E=1 go test ./...            # MCP e2e (root package) and TUI e2e (internal/ui, teatest)
vhs docs/demo.tape                  # re-record the demo; docs/demo.tape has the ffmpeg step to docs/demo.gif
```

In MCP mode stdout is the protocol channel: diagnostics go to stderr, never `fmt.Print` to stdout.
The repo's own `hqdb.toml` is the project config for the fixtures, with the values in the gitignored `hqdb.secrets.toml` beside it; `testdata/fixtures.toml` stays the flat copy the e2e tests read.
ClickHouse in this environment works over HTTP (8123/8443) only.
Releases come from `.github/workflows/release.yml` on a `v*` tag, which stamps `main.version`; the installers fetch `hqdb_<os>_<arch>.<tar.gz|zip>` and match the binary by file name.

## Conventions

- Errors are plain `fmt.Errorf`/`errors.New`; refusal and validation message wording is part of the contract, so every change needs a matching table-driven test.
- MCP handlers return a Go `error` (the SDK sets `IsError`), never an error inside the payload.
- English only in messages and docs; each sentence on its own line in prose docs.
- Commit messages carry no `Co-Authored-By` trailer for the agent, even when the harness suggests one.
- `docs/config-guide.md` is the user-facing reference (locations, access modes, adapter keys, `conn_str` forms, policy, registration, troubleshooting); keep it, `README.md`, and `.claude/skills/hqdb-config/` in sync with behavior changes.
- `docs/masking.md` is the user-facing reference for how masking behaves (what is masked, markers, name rules, detectors, limits); the guide keeps only the masking config keys and links to it.
- `apm/` only registers `hqdb mcp` with a harness; config material belongs in the guide.

## Testing

- Unit tests sit next to their package: behavioral, table-driven, no network.
- E2E is gated behind `HQDB_E2E=1` and uses only `testdata/fixtures.toml` (loopback hosts, throwaway credentials).
  The MCP suite builds the binary and drives `hqdb mcp` with the SDK client; it adds a read-write `pg-rw` Profile for access-mode cases.
  The TUI suite drives the root model in-process with `teatest`, makes fixture Profiles read-write by default (`loadFixtureConfigAs` for read-only), and asserts on rendered frames only.
- Both suites share the Docker fixtures and run concurrently, so a test asserts on the objects it needs rather than on everything present.

## Agent skills

- Issue tracker: local markdown under `.scratch/<feature-slug>/`; see `docs/agents/issue-tracker.md`.
- Domain docs: `GLOSSARY.md` and `docs/adr/`; see `docs/agents/domain.md`.
