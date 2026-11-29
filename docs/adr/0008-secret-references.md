# Secret references in Profiles

Profile passwords used to live in the config file in plain text, in the `password` key or inside a `conn_str` URL or ODBC string.
The file is committed, backed up, and read by agents, and the password traveled with it.
Masking (ADR-0005) protects what a Profile returns, not what its own config holds, so this is a separate layer.

## Decision

A string option may carry a reference to a secret instead of the secret itself:

- `${file:KEY}`: the value of `KEY` in the nearest `hqdb.secrets.toml`, a file beside a config file that is kept out of version control.
  The config is committed and shared, every member keeps their own values in their own untracked file.

That is the only reference form.
It expands inside a longer value, so it works in a `conn_str` URL and in each element of the ODBC list form.
A string that matches no form is literal text: a password written in the file keeps working, and the reference syntax is the only change to the config format.

Earlier drafts had two more forms, and both are now errors rather than literals, because a config written for them must not quietly send `${env:NAME}` or `${cmd:...}` as the password:

- `${env:NAME}` read the environment.
  It is gone because it moved the secret into the environment of every process launched from that shell: an agent started there sees it in `env`, another process of the same user reads `/proc/<pid>/environ`, and a crash report or a pasted `env` output carries it along.
  A `.sh` file that is sourced is a file of plain text secrets whose blast radius is the whole session, which is strictly worse than a file only hqdb reads.
- `${cmd:command}` ran a command through the shell and used its standard output, which is how `pass`, `op`, `vault`, `security`, and `secret-tool` were reached.
  It is gone because it was a second, weaker read path beside the file:
  - a shared config stopped being portable: reading it required that CLI, installed and logged in, on every machine and in every container;
  - it needed a per-command cache (connections of some adapters reopen after every statement) and a 30 s timeout against a command waiting on a prompt, so a config value could block a tool call for half a minute;
  - `hqdb check` could not verify it without running it, so its syntax was all that could be checked ahead of time;
  - the shell differed per platform, `sh -c` here against `cmd /C` there, where a bash script like `pass` silently does not work;
  - the secret crossed a pipe out of a child process, and every wrapper, `set -x`, or `echo` in the way is one more place it can be printed, while the file form is read by hqdb alone.

Everything a secret manager holds still reaches hqdb: read the value out once with the manager's own CLI and write it into the secrets file, or let `hqdb setup` write it (ADR-0009).
The file costs no CLI, no shell, no session, and no timeout, and it behaves the same on Linux, macOS, and Windows.

## The secrets file

`hqdb.secrets.toml` is discovered the way config files are, and the closest one wins:

1. beside every discovered config file, in the reverse of the merge order (so the working directory and `HQDB_CONFIG` come first, `$HOME` last);
2. then `$XDG_CONFIG_HOME/hqdb/hqdb.secrets.toml`.

The file is flat TOML, one key per credential:

```toml
pg-dev = "throwaway"
prod = "s3cr et"
```

`hqdb setup` names a key after the Profile it belongs to: Profile names are unique in the merged config, so two Profiles can never share one, and `${file:pg-dev}` says which Profile the value serves without a suffix to remember. A key written by hand can be anything.

It is written mode `0600` by `hqdb setup` (ADR-0009) and belongs in `.gitignore`.
The first file that sets a key answers, even when the answer is empty: an empty value is an error naming the file, because it means the key was never filled in.

## Where the expansion happens

Only inside the public `adapters.Open`, `OpenDatabase`, `OpenReusable`, and `Databases` entries, which are the single way both front ends and `hqdb check --probe` reach a database.
Each of them asks `config.SecretFiles` for the search order and passes it down.
Validation runs after the expansion, so a reference may fill any string option and the expanded value is still checked.
Everything else keeps seeing the raw table from the config file: `list_profiles`, the terminal UI's config tree, and the MCP pool, which hashes the raw table for its key (ADR-0006).
A config edit therefore produces a new pool key, and a rotated secret reaches a newly opened connection only, exactly as an edited password does.
The secrets file is read once per connection open, with each file parsed at most once per resolution.

## Errors never echo the secret

Every failure names the reference (which holds no secret) and a reason: `secret reference ${file:KEY}: KEY is not set in <path>; run hqdb setup or add the key`, `secret reference ${file:KEY}: no secrets file found; looked at <paths>; run hqdb setup`, or `secret reference ${file:}: key is empty`.
A removed form is reported the same way, naming the replacement: `secret reference ${cmd:...}: the ${cmd:...} form is no longer supported; store the value in hqdb.secrets.toml and reference it as ${file:KEY}`.
Error messages that name a `conn_str` go through `config.RedactConnStr`, which replaces URL credentials and ODBC `Pwd=`/`Password=` values with `***`; `FillFromURL` also drops `url.Parse`'s own error, which embeds the URL verbatim.

## Alternatives rejected

- Environment variables.
  The secret ends up in every child process of the shell, in `/proc`, and in an agent's transcript when it runs `env`; a shared config plus a per-machine environment file also asks every member to wire a shell up, which Windows does differently or not at all.
- A command's standard output (`${cmd:...}`).
  Rejected for the reasons above: it read through a shell and a CLI on every machine, needed a cache and a timeout, could not be validated without running, and put the secret into a child process's output.
- An encrypted config with a master password.
  `hqdb mcp` is a headless stdio server an agent launches in the background; there is no one to ask, and a pinentry dependency would break the fully non-interactive mode.
- Native OS keychain integration (Keychain, DPAPI, Secret Service).
  It needs cgo or per-OS branches against the single Go binary, and with no command form there would be no read path at all: the value is copied into the secrets file once instead (ADR-0009).
- "Encryption" with a key baked into the binary, the way some GUI clients ship it.
  It is obfuscation, not protection, and it teaches users that the file is safe to commit when it is not.
