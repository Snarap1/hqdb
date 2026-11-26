# Secret references in Profiles

Profile passwords used to live in the config file in plain text, in the `password` key or inside a `conn_str` URL or ODBC string.
The file is committed, backed up, and read by agents, and the password traveled with it.
Masking (ADR-0005) protects what a Profile returns, not what its own config holds, so this is a separate layer.

## Decision

A string option may carry a reference to a secret instead of the secret itself:

- `${file:KEY}`: the value of `KEY` in the nearest `hqdb.secrets.toml`, a file beside a config file that is kept out of version control.
  This is the form a team uses: the config is committed and shared, every member keeps their own values in their own untracked file.
- `${cmd:command}`: the standard output of `command`, run through the shell, with trailing carriage returns and newlines trimmed.
  One form reaches every secret manager with a CLI - `pass`, `op` (1Password), `vault`, `secret-tool`, `security` - without hqdb knowing any of them, and it is the stronger choice where the manager already holds the credential.

Both forms expand inside a longer value, so they work in a `conn_str` URL and in each element of the ODBC list form.
A string that matches neither form is literal text: a password written in the file keeps working, and the reference syntax is the only change to the config format.

The first draft of this ADR also had `${env:NAME}`.
It is gone, and the form is now an error rather than a literal, because it moved the secret into the environment of every process launched from that shell: an agent started there sees it in `env`, another process of the same user reads `/proc/<pid>/environ`, and a crash report or a pasted `env` output carries it along.
A `.sh` file that is sourced is a file of plain text secrets whose blast radius is the whole session, which is strictly worse than a file only hqdb reads.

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
A `${cmd:...}` Profile therefore keeps one pool key whatever the command returns, and a config edit still produces a new key.
The secrets file is read once per connection open, with each file parsed at most once per resolution.

A command's output is cached per command for five minutes.
Connections are pooled anyway, so the cache only keeps a command from running on every call for adapters whose connections reopen after statements (mysql, clickhouse native, redis).
A rotated secret reaches a newly opened connection within the cache TTL; a pooled connection holds the password it was opened with until the pool evicts it, exactly as it holds one from an edited file until the next checkout.

`hqdb check` validates references without running any command: the syntax, and that every `${file:KEY}` resolves in a local secrets file.
`--probe` resolves for real, so a broken `${cmd:...}` fails its probe line.

## Errors never echo the secret

Every failure names the reference (which holds no secret) and a reason: `secret reference ${file:KEY}: KEY is not set in <path>; run hqdb setup or add the key`, `secret reference ${cmd:command}: command failed: exit status 1: <first stderr line>`, or `command timed out after 30s`.
The timeout keeps a command waiting on a prompt (an unlocked keyring, an agent asking for a passphrase) from hanging a call.
Error messages that name a `conn_str` go through `config.RedactConnStr`, which replaces URL credentials and ODBC `Pwd=`/`Password=` values with `***`; `FillFromURL` also drops `url.Parse`'s own error, which embeds the URL verbatim.

## Alternatives rejected

- Environment variables.
  The secret ends up in every child process of the shell, in `/proc`, and in an agent's transcript when it runs `env`; a shared config plus a per-machine environment file also asks every member to wire a shell up, which Windows does differently or not at all.
- An encrypted config with a master password.
  `hqdb mcp` is a headless stdio server an agent launches in the background; there is no one to ask, and a pinentry dependency would break the fully non-interactive mode.
- Native OS keychain integration (Keychain, DPAPI, Secret Service).
  It needs cgo or per-OS branches against the single Go binary, and the `cmd:` form already reaches each keychain's CLI.
- "Encryption" with a key baked into the binary, the way some GUI clients ship it.
  It is obfuscation, not protection, and it teaches users that the file is safe to commit when it is not.
