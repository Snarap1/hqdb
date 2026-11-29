# hqdb setup and the secrets file

ADR-0008 added the `${file:KEY}` reference a Profile reads a secret through, but moving an existing plaintext config onto it was manual work: create the key, edit the file, get both right.
`hqdb setup` does that move: it finds the literal credentials, writes each one into the secrets file beside the config, proves the file reads it back, and rewrites the config line.

The wizard also closes the other half of the story: a config cloned from a teammate already carries `${file:KEY}` references, so it has no literal to move and the wizard would have nothing to do.
For those it asks for the values, one by one, with a masked prompt, and writes them into the member's own secrets file.
That is why the shared config and `hqdb setup` work together: the file is shared, the values are typed once per machine.

## What the wizard does

For every literal credential - the `password` key, a password inside a URL-form `conn_str`, a `Pwd=`/`Password=` value in an ODBC conn_str - the wizard writes the value into `hqdb.secrets.toml` beside the config file that contributes the Profile, reads it back to prove the write, and only then patches the config to `${file:<Profile>}`.
For every `${file:KEY}` no secrets file carries yet, it asks for the value and writes it into the file beside the config that contributes the Profile.
The wizard never renders a secret, and a write that does not read back never gets its reference into the config, so the config is never stranded pointing at a value the file does not carry.
Nothing reaches a file before the last step: an Esc on the prompt leaves the machine untouched.
Without a terminal the wizard prints the same work list instead of failing on a TTY, so an agent can act on it.

## The secrets file

`hqdb.secrets.toml` is flat TOML, mode 0600, beside the config file.
It is the one secret store hqdb has, and it needs no CLI, no shell, and no keyring session, so it behaves the same on Linux, macOS, and Windows.
`hqdb setup` writes it whole, atomically (temp file in the same directory, mode 0600, then rename), under a header line that says not to commit it, and it reads every write back before reporting success.
The file is hqdb's own, so other keys survive but comments and key order do not.
A key is named after the Profile it serves - Profile names are unique in the merged config, so `${file:pg-dev}` names its Profile and two Profiles can never collide on one - and a mangle-free fallback (upper case, everything outside `[A-Z0-9]` replaced by `_`) covers a name a `${file:...}` body cannot carry.

## Why hqdb offers no other store

An OS keychain or a `pass` entry cannot be read back without a command, and ADR-0008 removed the `${cmd:...}` form.
The alternatives were both worse than a file:

- a native read of the OS store (Keychain, DPAPI, Secret Service) means cgo or per-OS branches against a single Go binary, and on Windows it means hqdb pulling a stored password out of the Credential Manager and printing it - which is indistinguishable, to an antivirus scanner, a store reviewer, and an endpoint agent, from an infostealer doing exactly that.
  A database client that gets flagged or quarantined on Windows is worse than one that leaves a value in a plain file.
- keeping the command form alive only for the wizard would put it back into the config format, with the cache, the timeout, and the per-platform shell that ADR-0008 rejected.

So the wizard writes the file and nothing else, and a user who keeps a credential in a keyring copies it in once with the manager's own CLI.

## The caveats the wizard cannot remove

The secrets file is plain text mode 0600: it keeps the credential out of the shared config, not out of reach of a process running as the same user.
It belongs in `.gitignore`, and the wizard says so in its notes.
A store that holds the credential already - a keyring, `pass`, a Vault server - is not made less safe by this: the file is written from a value the user typed or copied, and the manager stays the source of truth for the next rotation.

## Patching the config

The config file is rewritten surgically, not remarshalled: only the one line carrying the credential changes, so comments, ordering, and every other value stay exactly as the user wrote them.
The result is verified before the write - the file must parse, the Profile must carry the reference where the credential lived, the old literal must be gone, and every other value must be unchanged - and the write is atomic (temp file in the same directory, then rename).
A line the rewriter cannot prove - a multiline or escaped string, a value that is no longer what `Find` saw - is refused with `edit it by hand` rather than guessed at.
A Profile is patched in the file that contributes it under the merge order, and a `pyproject.toml` profile is patched inside its `[tool.hqdb.profiles.<name>]` section.

`hqdb check` points at the wizard instead of failing: a Profile with a literal credential reports `ok  literal credentials; run hqdb setup`, because a plaintext config is valid, just not where the user wants it.
A `${file:KEY}` that no secrets file carries fails the check with the file it looked in and the same `run hqdb setup` hint.
