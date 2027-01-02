# Several PCs, one memory

How to share one memory between your PCs. One machine holds the server: the [**host**](glossary.md#host). The other PCs join it with `backsight connect`: the [**clients**](glossary.md#client). Words you may not know are in the [glossary](glossary.md).

- **Shared**: the memory itself, so a decision stored on one PC is recalled on the others, and which memories Claude used or hid on each PC (memory ids, numbers and times only; `feedback.share_ledger` in [configuration.md](configuration.md#feedback-which-memories-claude-used)).
- **Kept on each PC**: Claude Code's transcripts, Codex's and Vibe's sessions, the queue of notes waiting for the server, `config.toml` and `secrets.toml`.
- **The host's job**: the server, its backups, its updates and restores. A purge (`backsight forget <id> --purge --yes`) can be run from any PC and holds on all of them ([below](#restore-and-purge-with-several-pcs)).

## Choose the host

Pick a machine that is on whenever you work:

- **A PC that already runs backsight** for Claude Code, Codex or Vibe: nothing to install, go on with [Open the server to your other PCs](#open-the-server-to-your-other-pcs).
- **A home server or a NAS** without Claude Code, Codex or Vibe: `backsight setup --role server` there installs the server only ([A server-only host](install.md#a-server-only-host)). It needs Docker and an LLM provider. On Linux, user timers stop while you are logged out unless lingering is on (`sudo loginctl enable-linger <user>`), and with them the daily backup.

While the host is off or out of reach, clients do not lose anything: sessions stay in their transcripts and notes in their queue, sent once the server answers ([Away from home](#away-from-home)).

## Open the server to your other PCs

On the host, find its private address (`tailscale ip -4` for a tailnet, `ip addr` for the LAN), check the change, then make it:

```sh
backsight server expose --private <ip> --plan
backsight server expose --private <ip> --out <file>
```

The server then listens on that address as well as on `127.0.0.1`, and the host itself keeps using `127.0.0.1`. expose restarts the server under the maintenance lock, checks it answers on both addresses, and writes the [connection token](glossary.md#connection-token) to `<file>` ([below](#the-connection-token)). If the server does not come back healthy, `config.toml` is put back and the server started again on it (even one that was stopped before expose).

- **A tailnet address** (Tailscale: `100.x`) keeps the API key encrypted on the way.
- **A LAN address** sends the API key in clear to anyone on that network. expose stops and asks: on a network you trust, rerun with `--answer cleartext_lan=yes`.
- **A public address** is refused, and so is an address no interface of the host has: the message lists the ones it has ([Another PC cannot reach the server](troubleshooting.md#another-pc-cannot-reach-the-server)).

On every client, doctor's `server` check says how the API key travels: over a tailnet address (or a `*.ts.net` name), as information, that WireGuard encrypts it; over any other address, as a warning, that it travels unencrypted on that network, with the way to move the server to a tailnet address.

`backsight server expose --loopback` closes the server to the other PCs again.

After a reboot, Docker may start before the address exists (Tailscale or DHCP still coming up), and the server stays down, on the host too. backsight starts it again on its own once the address is back: see [After a reboot the server was down for a while](troubleshooting.md#after-a-reboot-the-server-was-down-for-a-while-private-exposure).

## The connection token

A client joins with a connection token. It holds the server's address on your private network and its web UI's, the bank, the **API key**, the [server's id](glossary.md#server-id) and Hindsight version, and the host's LLM provider, model and prices (for cost estimates). Never the LLM key.

`backsight server expose --private <ip> --out <file>` already wrote one. To make another at any time, on the host:

```sh
backsight server token --out <file>
```

The file is readable by you only (mode 0600; on Windows an access list: you, SYSTEM and Administrators only, set before the token is written, whatever the folder allows; an existing file is replaced). Without `--out`, the token goes to a terminal only: `--json` or a piped output needs `--out`. The server must be exposed and running.

A token starts with `bst1.`, or with `bst2.` when the host extracts with a Mistral [Public Preview model](privacy.md#mistral-public-preview-models): that one also names the terms and a random consent epoch, and needs backsight v1.17.0 or newer on the other PC. An older one refuses it and changes nothing. Neither carries the host's base URL: the client knows Mistral by its model's name.

- Carry the file to the other PC yourself (`scp` over your own ssh, a USB stick), never through a chat or a shared folder.
- Once `connect` is done, delete it on both machines: the host keeps the file it wrote, and connect reminds you but never deletes it itself.
- Never paste it into a chat with Claude or another agent. backsight masks it before it stores the session, but the transcript on disk and the agent's provider have it: rotate the key ([A lost laptop](#a-lost-laptop)). connect refuses a token given on its command line, where your shell history keeps it, and tells you to rotate too.

## Join from another PC

1. [Install the binary](install.md#install-the-binary). A client needs Claude Code, Codex, Vibe or any combination, not Docker: all the PCs share one memory, whatever tools each runs.
2. Copy the token file over, then check what connect would do:

   ```sh
   backsight connect --token-file <file> --plan
   ```

3. Join, then delete the file here and on the host:

   ```sh
   backsight connect --token-file <file>
   ```

   `backsight connect --token -` reads the token on stdin instead, at a hidden prompt in a terminal.

connect first checks the server, reading only: it answers, accepts the key, holds the token's bank and has the token's server id. A token naming a public IP address is refused. When the server's Hindsight differs from this backsight's pin, connect warns and goes on. Each refusal leaves this PC as it was: see [connect refuses the token](troubleshooting.md#connect-refuses-the-token). When the server does not answer from this PC (Tailscale down, a firewall, a guest Wi-Fi), see [Another PC cannot reach the server](troubleshooting.md#another-pc-cannot-reach-the-server).

It then shows its plan and asks (`--answer consent=yes` without a terminal), and writes:

- `config.toml`: the server's address and bank, `server.mode = "remote"`, and the host's provider, model and prices in `[llm]`, never a key;
- the API key in `secrets.toml`;
- the server's id in `state.json`, so this PC notices if another server ever answers at that address.

Last, it runs setup's client steps: the wiring of Claude Code, Codex, Vibe or any combination (with Codex or Vibe installed, setup asks which: `--answer tools=claude-code`, `codex`, `vibe`, comma-separated; `--codex-home <dir>` names a Codex home other than `$CODEX_HOME` or `~/.codex`, `--vibe-home <dir>` a Vibe home other than `$VIBE_HOME` or `~/.vibe`), Claude Code's transcript retention, the background jobs, `backsight verify`, and the offer to import your past sessions ([backfill](glossary.md#backfill)), priced with the host's LLM. Nothing about the provider or backups: those are the host's. If the host extracts with a Claude subscription (the `claude-code` provider), your sessions are extracted on it too, so connect asks you to accept its terms first (`--answer ack_subscription=yes` without a terminal). The same goes for a Mistral Public Preview model, whose terms allow training on what you send: see [a host on a Mistral Public Preview model](#a-host-on-a-mistral-public-preview-model). If a setup step stops, `backsight setup --resume` goes on. Every flag is in [commands.md](commands.md#install-and-wiring).

Restart Claude Code (or run `/reload-plugins`), and Codex and Vibe if they are wired. Until then, a session open while you ran connect recalls from the new server at once (each hook reads the config when it runs), but its memory tools keep the old one: their searches and reads still go there, and they write nothing to it (a note Claude stores waits in this PC's queue for the new server).

Such a session started before this PC joined. The 15-minute job leaves it to the backfill, but when Claude Code, Codex or Vibe ends it, it is sent whole to the new server, its turns from before the connect included, whatever you answered to the backfill offer: declining the backfill keeps out only the sessions that ended before. To keep a session off the shared server, end it before you run connect, and decline the backfill.

## A host on a Mistral Public Preview model

Your sessions go to the host, and the host's LLM reads them. With a Mistral 5 model, Mistral may then use them for training, with no opt-out ([the terms](privacy.md#mistral-public-preview-models)). So each PC accepts for itself:

- **connect asks before it changes anything**: at a terminal after the plan, without one `--answer ack_preview=yes` (exit 10 until then). If you refuse, nothing is written or sent.
- **Joining again with the same token does not ask again.** Another model, endpoint or version of the terms does.
- **When the host moves to, from or between these models, its API key changes.** The other PCs lose access at once: their sessions and notes wait on each PC, and nothing is sent. To go on, make a new token on the host (`backsight server token --out <file>`) and run `backsight connect --token-file <file>` on each PC. What waited is then sent, once.
- **Over ssh** (`backsight server install --ssh`), one `--answer ack_preview=yes` covers the host and this PC. It is asked even when the host has already accepted.

If the host was stopped in the middle of such a change, it gives out no token and sends nothing until `backsight server start`, which puts the previous model and key back. Run the change again after that.

## A PC that already has its own server

A PC that runs its own server can join a shared one with the same `backsight connect`. The plan adds what leaving its server means:

- **Its server is backed up, the archive verified, then stopped.** Its data and backups are kept. If the backup fails or does not verify, connect stops and nothing changes: see [connect stopped because the backup did not verify](troubleshooting.md#connect-stopped-because-the-backup-did-not-verify). The server must answer first: `backsight server start`.
- **Its past sessions are offered again** to the shared server, from the transcripts on this PC, counted and priced like the backfill offer: the host's LLM extracts them again.
- **Saved notes with no transcript left on this PC** stay in the old bank only: the plan counts them.

`backsight connect --undo` puts back this PC's `config.toml`, key and sends as they were before connect, and starts its own server again. Sessions sent to the shared server meanwhile stay there.

## Install the server on another machine over ssh

From a PC that uses the memory, one command installs the server on a Linux machine you reach over ssh, and joins it:

```sh
backsight server install --ssh user@host --plan
backsight server install --ssh user@host
```

- It runs your own `ssh`, with your keys and your `known_hosts`. An unknown or changed host key is refused, never accepted: connect once yourself with `ssh user@host` and check the fingerprint first.
- It reads the host, shows the plan and asks before it changes anything there; the LLM key goes to the host's secrets on stdin, never on a command line.
- It opens the server on the address your ssh reached. `--private <ip>` picks another: a tailnet address, or a LAN one with `--answer cleartext_lan=yes`, as for `server expose`.
- `--json` prints one progress line per step on stderr. `--non-interactive` never prompts: give `--answer consent=yes` and the LLM key with `--llm-key-from-file <file>`.
- After a failure, run the same command again: every step can run again, so it goes on from where it stopped. The host is never rolled back; `backsight setup --undo` there undoes its setup.
- Then it joins from this PC as `connect` does, wiring Claude Code, Codex, Vibe or any combination: this PC's answers `tools`, `codex_import` and `codex_memories` go with `--answer`, `--codex-home <dir>` names a Codex home other than `$CODEX_HOME` or `~/.codex`, and `--vibe-home <dir>` a Vibe home other than `$VIBE_HOME` or `~/.vibe` (kept for a rerun; `--print-commands` puts the answers on its `connect` line, and refuses `--codex-home`: give it to that `connect` yourself).

No ssh access to the host? `backsight server install --print-commands` prints the same steps as commands to run yourself, on the host then on this PC. Every refusal and its fix: [server install --ssh stopped](troubleshooting.md#server-install---ssh-stopped).

## See all your PCs' activity

Each PC that shares (`feedback` and `feedback.share_ledger` on, the default) puts its daily figures on the server, and reads the others' ([what is in them](privacy.md#what-your-pcs-share-with-each-other)): counts per UTC day, no text, no project, no session. `backsight stats` then reads them together:

```sh
backsight stats overview --machines all
backsight stats cost --machines all --days 30
```

- **What is added up**: prompts that got memory, turns where Claude used memory, the declaring coverage, wrong reports, the write flow, the days of the calendar and the releases. The context a session adds is an average over the sessions of every PC, and the time memory adds to a prompt a range read from the PCs' buckets (`1.0–2.0 s`, marked approximate), with this PC's exact figures beside it.
- **The scope line**: the last line of every view says `Activity on all PCs on this server (3)`, how far the other PCs' figures reach (`other PCs up to 2026-10-29`, the oldest of them), how many documents were set aside, and `other PCs not filtered` under `--project`, since the other PCs send no project: their whole figures are added. `--json` has the same in `scope.pcs`, with each PC: its short id, system, first-seen day, the last day its figures cover (`until`), when it sent them (`sent_at`, UTC; null for this PC, whose figures are live), whether it is quiet (`stale`) and whether it typed a prompt in the window (`active`).
- **Gone quiet and dropped**: a PC that sent nothing for 2 days is marked as stopped sending (`stale`) but still counted; one that sent nothing for 30 days is left out. A PC counts in a window by the noon (UTC) of each of its days, so a window of a day or less holds the days whose noon falls in it; a longer one takes as many days as it lasts, rounded (the first noons it holds: one day for 30 hours, two for 36 or 47).
- **What stays this PC's**: the verdict, the statuses of the write flow and of the context a session adds (`status on this PC`), the context added per prompt and the time of a search (the text marks both `this PC` beside the added-up lines of `stats cost`), the sessions, memories and projects lists (`--machines all` answers this PC's there, and `scope.machines` says so, as for `stats bank`, `stats system` and `stats defs`, which have nothing to add up), the day-by-day table of `stats days` (the calendar adds the other PCs' prompts), and everything the other PCs do not send: sessions, projects, memory ids, the server and doctor checks.
- **Where the PCs are listed**: `backsight stats system` has a table of them: system, first day, last send, backsight version, how far their figures reach, and the documents set aside with why. A document is set aside when it cannot be read or is not in the expected format (`not valid`) or is over 1 MiB (`over the 1 MiB cap`); one that says `written by a newer backsight` was published by a backsight with format `v` 2 or later: update this PC. At most 64 documents set aside are listed (and counted in the scope line); the `backsight jobs tick` line counts every one (`70 document(s) ignored, the first 64 listed`). The dashboard shows the same table on System and adds the PCs up on its pages: see [Several PCs](dashboard.md#several-pcs).
- **One PC, one id**: a state folder copied to another PC copies its machine id, so the two PCs overwrite one document and each skips the other. Give the copy its own: remove `machine_id` from its state folder, and the next `backsight jobs tick` makes a new one. A plain state wipe or reinstall also creates a new machine id: the old document stays on the server and is counted as another PC until it is dropped after 30 days. To avoid that, run `backsight uninstall --purge-local` before the wipe: it deletes this PC's document from the server.
- **How fresh**: the other PCs' figures are fetched every 6 hours and each PC sends its own once a UTC day, up to the day before.
- **Sharing off** (`feedback` or `feedback.share_ledger` off): nothing is sent or read, and `--machines all` answers this PC's. A running [dashboard](dashboard.md#several-pcs) reads these settings when it starts, so after turning sharing on or off, stop it and start it again.

## Away from home

With a tailnet address, a laptop reaches the host from anywhere Tailscale is up; with a LAN address, only at home. A laptop that cannot reach the host, or a host that is off, costs you recall, not data:

- **Prompts.** backsight gives the server 3 s to accept a connection. Each prompt then costs at most about 3 s, until 3 prompts in a row failed: recall pauses for 5 minutes and prompts are no longer delayed (`network.breaker_*` in [configuration.md](configuration.md#network)). A server that takes the call and does not answer pauses recall after one prompt, which waited the recall's 17 s. Hooks keep their time limits.
- **Notes** Claude stores wait in this PC's queue, and **sessions** in Claude Code's transcripts, Codex's sessions or Mistral Vibe's stores.
- **After an hour** without an answer, the next session's start line adds "⚠️ memory server silent since …", and doctor's `server-reach` check warns: when the server last answered, whether recall is paused, how many notes are queued and how many sessions wait. The `Server` line of `backsight stats` shows the same record, read on this PC without asking the server.
- **Back home**, the next `backsight jobs tick` (every 15 minutes) sends everything that waited.

Measured on a test machine, the prompt hook's 95th percentile was about 1.2 s with the client and the server on the same network, and about 1.4 s with 80 ms of delay added to the link.

## Different versions on the host and a PC

Each backsight pins one Hindsight version. When the server runs another, doctor's `version-skew` check on the client reports it: a warning when the major or minor version differs, information when only the patch does. Nothing is refused: hooks and recall keep working.

The bank's extraction settings are the host's. A client never sends its own, and its `backsight update apply` skips the server and the bank: doctor's `bank-config` check says so.

To update, run `backsight update apply` on the host first: it moves the server to its new pin and gives the bank the new settings. Then update each PC. The PC's `version-skew` check compares Hindsight versions, not backsight releases: it reports a difference until the PC's backsight pins the Hindsight version the server runs. See [update.md](update.md).

Update every PC together, soon after the host. A session's later turns go to the server as parts, each a document of its own, and an older backsight on another PC reads only the first document of a session: a session continued there may be stored twice, never lost. No check tells you that another PC runs an older backsight, as `version-skew` compares only Hindsight versions.

## A lost laptop

The laptop holds the API key. On the host, give the server a new one:

```sh
backsight server token --rotate --plan
backsight server token --rotate --out <file>
```

The old key and every token handed out before are refused from then on. The host follows on its own. On every other PC, run `backsight connect --token-file <file>` with the new token, then delete the file. Sessions open there follow at their next memory call. If the server does not run on the new key, the old key is put back and the server started on it, and the old token still works; when that fails too, the message says what to run.

## Restore and purge with several PCs

- **A restore on the host** ([Restoring a backup](backups-and-restore.md#restoring-a-backup)) gives the bank a new restore [epoch](glossary.md#epoch). Each client catches up at its next `backsight jobs tick`: it compares what it sent with what the server now holds, and sends again, from its own transcripts, the sessions the backup lacked. Meanwhile doctor's `restore-epoch` check says it has not caught up.
- **A purge** (`backsight forget <id> --purge --yes`, or `backsight forget --project <name> --purge`) on any PC writes [tombstones](glossary.md#tombstone) to the server. Every PC reads them before it sends anything, so the purged turns are never sent again from any PC's transcripts, not even after a restore ([Removing what was stored](privacy.md#removing-what-was-stored)).
- **A project folded** into another (`backsight projects fold <old> --into <new>`) on any PC moves every PC's memories of it, but the alias that sends later work under `<new>` lives in that PC's `config.toml`: run the same command once on each other PC. The fold is recorded on the server, so until you do, `backsight doctor` on that PC warns with the command to run, and its daily re-attribution never moves the folded memories back (update backsight on every PC first: an older version does not know the record). That PC still sends its new work under `<old>`, including the next turns of a session the fold moved, until you run the command there; the fold run again on the first PC, or the run on that PC, moves them. `backsight projects fold --undo <old>` is per PC too: doctor on the others says to run it there ([Folding a retired project](daily-use.md#folding-a-retired-project-into-another)).
- **A host replaced** by a fresh install and a restore of its backup ([Restoring on a new machine](backups-and-restore.md#restoring-on-a-new-machine)) keeps its server id, which lives in its data. A restore brings back the database, not `config.toml` nor `secrets.toml`, so the new host has a new API key and listens on `127.0.0.1` only: open it again there with `backsight server expose --private <ip> --out <file>`, then run `backsight connect --token-file <file>` on each client. Since the id is the same, each client's sends go on where they were. A host reinstalled without a restore has a new id: doctor's `server-id` check errors on every client, and they send nothing until you join the new server ([doctor: a different server answers at this address](troubleshooting.md#doctor-a-different-server-answers-at-this-address)).

## A session continued on two PCs

You copy a transcript to another PC and resume the session on both: a [split session](glossary.md#split-session). Each PC sends the turns the server does not hold from it, as the session's next part, so nothing is lost unless a part is given up (below). The part both PCs share may be stored twice. doctor's `split-session` check names such sessions, as information.

One case is caught later: both PCs sent the same part of the session before the server stored either (each part is a document of its own, and the later send replaces the earlier), or the server lost a part it had accepted. The PC whose part was replaced or lost reads that part back at a later `jobs tick` and sends its missing turns again, as the session's next part. If it still cannot compare after 24 hours, it gives up, and doctor's `replace-unconfirmed` check warns: see [doctor: a session part was never confirmed](troubleshooting.md#doctor-a-session-part-was-never-confirmed).

After a restore of the host, the PC that did not send the session's last part may send the whole session again, as its transcript holds it, the part both PCs share included: stored twice rather than lost.

## What a client does not do

The server and its banks are the host's. On a client, the commands that manage the server (`server start`, `server stop`, `server status`, `server upgrade`, `server token`, `server expose`, `server llm check`, `backup create`, `restore`, …) refuse and name the command to run on the host, and so do `backsight bank apply` and `backsight guide index`, which write the host's banks. Nothing changes on the client. The full list: [commands.md](commands.md#server) and [A command says to run it on the server's host](troubleshooting.md#a-command-says-to-run-it-on-the-servers-host).
