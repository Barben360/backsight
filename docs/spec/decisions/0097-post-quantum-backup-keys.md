# 0097 — Post-quantum backup keys: new keys hybrid, old keys kept to read, rotation on request

- **Date**: 2026-12-10
- **Status**: accepted (agent, under the author's delegation; open to veto)
- **Decided by**: agent, on issue https://github.com/Barben360/backsight/issues/372
- **Amends**: 0023 (the identity generated at setup is X25519; the user's own recipient "such as an SSH key"); SPEC §11.8 and A.2. Ends the `.golangci.yml` rule that silenced age 1.4.0's deprecation of classic keys (backsight PR https://github.com/Barben360/backsight/pull/366).

## Context
age 1.4.0 deprecates its classic keys (X25519 `age1…`, SSH) for long-term confidentiality: a file encrypted to them today could be decrypted by a future quantum computer ("harvest now, decrypt later", https://age-encryption.org/pq-warning). Its replacement is a hybrid ML-KEM-768 + X25519 key: recipient `age1pq1…` (about 1,960 characters), identity `AGE-SECRET-KEY-PQ-1…`. backsight's archives hold the whole memory database and `secrets.toml`, live for weeks in `backup.dir` and are often synced elsewhere for longer: the case the warning names.

Constraints (issue 372):
- age refuses to encrypt one file to both a post-quantum and a classic recipient ("incompatible recipients"), so an archive is either post-quantum or classic.
- SSH keys have no post-quantum form.
- Every archive ever written must stay readable with the key that encrypted it.
- No deletion or re-encryption without the user's opt-in.
- A user who saved the key elsewhere (a password manager, `backup identity import` on another PC) must be told when the key that matters changes: a silent change leaves that copy unable to read the next archives.

## Decision

### 1. New keys are hybrid
The identity setup generates (and the first backup, when none exists) is a hybrid one (`age.GenerateHybridIdentity`). Its recipient, `age1pq1…`, encrypts the archives and is listed in the manifest.

### 2. `backup_identity` holds every key, the current one first
`backup_identity` in `secrets.toml` keeps its name and type (one string) and becomes an age identity list: one key per line, the current one first, the ones it replaced after it. The first key's recipient encrypts new archives (when `backup.recipient` is empty); every key decrypts (`backup verify`, `restore`, connect's and the maintain job's checks). Keys are never removed by backsight. `backup identity show` prints them all (the advice on stderr says the first is the current one and the others read older archives); `backup identity import` accepts that output: one key or several, classic or hybrid, in the order given.

Why one field rather than a new `backup_identities_old` key: `secrets.toml` is read strictly (an unknown key refuses the whole file). A new key would make a binary older than this one refuse `secrets.toml` everywhere, hooks and server included, after a downgrade; with the same field, `secrets.toml` still loads and hooks, recall, retain and the server keep working.

**Downgrade.** A binary from before this decision (1.13 or older) parses `backup_identity` as one X25519 key, so a hybrid key or a several-key list breaks everything that reads it:
- `backup create` and the maintain job's backup, `backup verify`, `backup identity show`, `restore` (its safety backup, and its decryption without `--identity`), the safety backup of `server upgrade` (so an `update apply` across a server pin change fails and rolls back), the runtime switch, `connect` and `retain reattribute` (both back up first) all fail with an error naming `backup_identity`;
- its doctor counts no archive as this install's ("no backup of this install yet");
- its `backup identity import` keeps only the last `AGE-SECRET-KEY-` line of its input, which for `show`'s output is the oldest key, without a word;
- its redaction does not know the `AGE-SECRET-KEY-PQ-1…` shape (the exact value of `secrets.toml` is still masked).

Nothing is lost as long as nothing rewrites `backup_identity`: an older binary writes it only through `backup identity import --force` (keeps the last key of its input) and `secret set backup_identity` (keeps the first line of a pipe), each replacing the whole list. The user docs therefore say: do not go back below this version once a hybrid key exists; if you did, update again; never set the key with an older `import` or `secret set`; keep every key. This version refuses `secret set backup_identity` and names `backup identity import`, which keeps every key. On an older binary, `jobs maintain` still runs but its steps gated on a verified backup (the moves made after one, the legacy bank rename) wait every day, and its auto-update (`update.auto_apply`) can bring the newer version back.

### 3. An existing X25519 key keeps working until the user rotates it
An install whose `backup_identity` is X25519 keeps encrypting to it after the update: nothing changes on its own, so the copy the user saved still reads every archive. Doctor's new `backup-key` check warns and names the fix, `backsight backup identity rotate`:

- under the maintenance lock; refused when `backup.recipient` is set (the key that reads those archives is the user's, not this machine's), on a client of a shared server, and with nothing to rotate (no key yet: the first backup makes a hybrid one; the current key already hybrid: nothing changed, exit 0);
- copies `secrets.toml` byte for byte to `secrets.toml.bak-<UTC timestamp>` beside it (0600, never over an existing file), then writes the new `backup_identity` (a new hybrid key, then the previous keys) with the atomic write that refuses a file changed since it was read;
- never prints the key; it says the key changed and that a copy saved before holds only the previous key: save the new one (`backup identity show`).

Rotation is a command, not a step of `update apply` (option 2 of the issue, without a later flip of the default for existing installs): an automatic rotation would change the key behind the user's saved copy, and a lost disk would then leave the next archives unreadable. `uninstall --purge-local` deletes the `secrets.toml.bak-*` copies with `secrets.toml` (they hold the same keys).

### 4. No re-encryption, no mixed archive
Archives made before a rotation stay as they are and are read with the old key, kept in `backup_identity`. Retention (7 daily, 4 weekly) replaces the ones in `backup.dir` within about five weeks; copies synced elsewhere stay classic, which the user docs say. Re-encrypting existing archives (option 3) is not done: it is the heaviest path and cannot reach the synced copies. An archive is never encrypted to both the new and the old key: age refuses the mix, and a classic recipient beside the hybrid one would keep the archive classic.

### 5. `backup.recipient`
- accepts `age1pq1…` recipients;
- a classic recipient (`age1…`, `ssh-ed25519`, `ssh-rsa`) a user configured keeps working, with the `backup-key` warning: refusing it would stop every backup at the update, and a missing backup is a worse loss than a classic one;
- a list mixing post-quantum and classic recipients is refused before anything is dumped (usage error, nothing changed), with the reason: age cannot encrypt one file to both.

### 6. Reading keys
`--identity <file>` (`backup verify`, `restore`) reads an age identity file (classic or hybrid keys, several lines) or an SSH private key, as before. Doctor's `backup` check counts as this install's the archives made for any key of `backup_identity`.

### 7. Doctor `backup-key`
Warn when the next archive would be classic: `backup_identity`'s current key is X25519 (fix: `backsight backup identity rotate`, then save the new key), or `backup.recipient` names a classic recipient (fix: replace it with an `age1pq1…` recipient, `age-keygen` 1.4 or later makes one). OK when the next archive is post-quantum, with the count of older keys kept. Info when backups are off, made on the server's host, or no key exists yet. A key that cannot be parsed warns without quoting it.

### 8. Redaction and lint
Redaction masks `AGE-SECRET-KEY-PQ-1…` as it masks `AGE-SECRET-KEY-1…`, also right after an escaped newline (`\n`), the form a several-key `backup_identity` takes in `secrets.toml`. The `.golangci.yml` rule silencing SA1019 for age's classic keys is removed; the calls that stay on purpose (parsing a classic recipient a user configured, test fixtures standing for archives made before this decision) carry a `//nolint:staticcheck` naming this decision.

## Not done
- Re-encrypting existing archives, and deleting old keys.
- Rotating a key that is already hybrid (a compromised key): `rotate` does nothing then.
- A setting to opt back into classic keys for new installs.
