# Troubleshooting

What to do when setup or memory stops working, and how to report a problem. Words you may not know are in the [glossary](glossary.md).

## Start with doctor

```sh
backsight doctor
```

doctor checks the whole install and changes nothing: the server, the bank, Claude Code's wiring, the jobs, the queues, backups, updates, disk and recent usage. Each line is `ok`, `info`, `WARN` or `ERROR`, and every problem comes with a `fix:` line, usually a command to run. `backsight doctor --json` gives the same report as JSON.

`backsight verify` goes further: it runs every hook and the memory tools as Claude Code does, then a store-and-recall round trip (`--no-round-trip` skips the round trip and its LLM call); `backsight verify --codex` does the same for Codex. `backsight verify --live` checks real use, read-only: this PC's latest settled session (30 minutes after its last turn) reached the server whole and its facts were consolidated, with an observation from it or, failing that, from one of this PC's 5 previous sessions. "pending" means not yet, with how long to wait; "fail" comes with a fix.

## Setup stopped

Setup records each step it finished. Whatever stopped it, fix the cause it names, then:

```sh
backsight setup --resume
```

It goes on from the step that failed, with your earlier answers. `backsight setup --plan` shows the checks and steps without changing anything, and `backsight doctor` checks what is already installed.

### Docker refuses your user

Setup's `docker` check or its server step says `permission denied` about `/var/run/docker.sock`: your user cannot use Docker without `sudo`.

```sh
sudo usermod -aG docker $USER
```

Log out and back in (a new terminal is not enough), check that `docker info` works without `sudo`, then `backsight setup --resume`. Members of the `docker` group have root-level access to the machine; [rootless Docker](https://docs.docker.com/engine/security/rootless/) is the alternative. If Docker is not running: `sudo systemctl enable --now docker`. If `docker compose` is unknown (setup's `compose` check says `Docker Compose v2 is missing`), install the Compose v2 plugin ([docs.docker.com/compose/install](https://docs.docker.com/compose/install/)).

### Setup on the native runtime stops at its pre-flight

`backsight setup --runtime native` ([the native runtime](native-runtime.md)) checks what the native server needs instead of Docker; nothing is written until they pass.

| Check | Setup says | What to do |
|---|---|---|
| `platform` | `the native runtime runs on Linux x86_64 and Windows x86_64 only in this release` | Native runs on Linux x86_64 and Windows x86_64 only. Run setup without `--runtime native` (Docker), or install the server on such a machine and connect this PC to it ([several PCs](several-pcs.md)). |
| `linger` | `lingering is off for your user` | Without lingering, your user's units, the server's included, stop when you log out. Run `loginctl enable-linger` once, then `backsight setup --resume`. |
| `systemd` | `no systemd user session here`: `no systemd user session is reachable from this shell` | The native server runs as your user's systemd units, so setup must reach your user manager. Run setup from a login session of your user (an ssh login, not `su` or `sudo`). A machine without one, such as a container, cannot run the native server: use Docker there. Unlike the timers, `--answer scheduler=off` does not get past it. |
| `disk` | `only N GB free, the native server needs 3.5 GB` | Free some space, or set `BACKSIGHT_HOME` to a larger disk. |

On Windows ([backsight on Windows](windows.md)), where native is setup's default, the pre-flight checks these instead of `systemd` and `linger`:

| Check | Setup says | What to do |
|---|---|---|
| `path-length` | `the native server's venv … is N characters` | Windows limits a path to 260 characters unless long paths are turned on, which needs administrator rights. The server's Python environment has files 140 characters below its root, so that root must stay within 110. Set `BACKSIGHT_HOME` to a short directory of yours (`C:\bs`, say) and run `backsight setup` again from that shell. |
| `path-chars` | `… holds a %, which Task Scheduler expands in the server task's command line` | Task Scheduler replaces `%NAME%` in a task's command line with a variable's value, so the server's task would run another path. Set `BACKSIGHT_HOME` to a directory without `%` and run setup again. |
| `api_port` | `port N is taken by another program` | As on Linux; on Windows Hyper-V can also reserve port ranges (`netsh interface ipv4 show excludedportrange protocol=tcp` lists them). Choose another port: `--answer api_port=<port>`. |
| `conhost` | `conhost.exe --headless did not run` | The server's task runs its supervisor under `conhost.exe --headless` (a console with no window), which Windows 10 version 1809 and later have. Update Windows. |
| `task` (warning) | `Task Scheduler refused the server's task` | A policy of your organization blocks your own scheduled tasks. Setup goes on: it writes `server.start_on_session = true` and starts the server without the task, until you log off; each Claude Code session starts it when it is down, and so does `backsight server start`. It no longer starts at logon by itself, and after `backsight server stop` sessions leave it down until `backsight server start`. A later setup whose probe passes removes the setting. |

`--runtime native` is also refused, exit 2, with `--role server` (a server-only host exists to serve other PCs, and native serves this PC only) and over an install already on Docker (its memory is in Docker's database: `backsight server runtime switch native` moves it).

### A port is taken

Setup says `port 8888 is taken by another program` (or `9999`, the web UI's).

- **backsight's own server, from the run that stopped**: setup takes it for its own and goes on, unless you changed the `project` answer. Then stop it with `backsight server stop` first, or keep the earlier project.
- **Another program**: `ss -ltnp` shows which one. Stop it, or give backsight other ports: `backsight setup --answer api_port=<port> --answer ui_port=<port>`.

### The provider rejected the key

The server step fails on its LLM check with `the <provider> API rejected the key in llm_api_key`. The server it started keeps running. Set the key again, then resume:

```sh
backsight secret set llm_api_key
backsight setup --resume
```

With the `claude-code` provider on a server-only host (no Claude Code there), run `claude setup-token` on a machine that has Claude Code, and set its token on the host with `backsight secret set llm_api_key`.

The resume takes the running server for its own and checks the key again. Other provider answers name the provider's reason, with other fixes: a balance to top up (DeepSeek answers 402), a model name the provider does not know, or a wrong base URL. `backsight server llm check` tests the provider again, storing nothing.

### Setup seems stuck

On the first run, the server step downloads the server images and its models, about 2.4 GB: several minutes on a home connection, longer on a slow one. Setup shows Docker's download progress, then the time spent while the server's first start downloads its models. If it really stops, interrupt it and run `backsight setup --resume`.

### An image does not unpack

Setup pulls each image up to 3 times before it stops, and says what Docker's last line points at: the network, the disk, or an image Docker got but could not unpack. That last one reads `failed to extract layer … failed to unmount /var/lib/containerd/tmpmounts/… device or resource busy`. It happens on this machine, not on the network: something holds containerd's temporary mounts while it unpacks the layers, most often an on-access antivirus scanner.

1. Pull the image named in the message yourself, for example `docker pull pgvector/pgvector:pg18@sha256:…`: Docker keeps the layers it has, and a second pull usually passes.
2. Run `backsight setup --resume`.
3. If it keeps failing, look for mounts the failed pulls left: `findmnt | grep containerd/tmpmounts`, and remove each with `sudo umount <path>`. Excluding `/var/lib/containerd` from the scanner, or pausing it during setup, prevents it.

### Claude Code is missing or too old

Setup's `claude` check needs Claude Code 2.1.309 or newer, with `claude` on your PATH: `claude update`, or [install Claude Code](https://code.claude.com/docs/en/setup). A host that only serves the memory for your other PCs needs no Claude Code: run `backsight setup --role server` there, and setup does not look for `claude`.

Setup's `codex` check runs when you wire Codex: it needs Codex 0.167.0 or newer, with `codex` on your PATH (`npm install -g @openai/codex@latest`). Setup wires Claude Code only when you pick it, and skips its `claude` check otherwise.

## The server is down

Symptoms: no memories in your sessions, one "⚠️ backsight · memory unavailable (server unreachable)" message, doctor's `server` check in error.

```sh
backsight server status
backsight server start
```

While the server is down, nothing is lost: sessions stay in Claude Code's transcripts and notes wait in a local queue. They are sent once it is back. If doctor says Docker is not running, start it (`systemctl start docker`) and check that your user can run `docker` without `sudo`.

If the server rejects the API key, the key in `secrets.toml` and the server's `.env` differ: `backsight server render` writes the `.env` from your secrets again, then `backsight server start`.

On another PC, after `backsight server token --rotate` on the server's host: the server now runs on a new API key and the old token no longer works. Every other PC joins again with the new token, which `backsight server token --out <file>` writes on the host: carry the file to each PC and run `backsight connect --token-file <file>` there, then delete the file.

### The native server does not start

On the native runtime (`server.runtime = "native"`), the database's unit, `backsight-db.service` (`<server.project>-db.service`), checks the database before every start: from `backsight server start`, at boot, and when systemd restarts it. When the check refuses, neither unit starts, `backsight server start` prints the reason, and `journalctl --user -u backsight-db.service` shows it after a boot. The database lives in `home/.pg0/instances/hindsight` under the native directory (`<server.compose_dir>/native`), and the identifier of the one backsight created or restored is kept beside it, in `identity`.

| The message says the native database is | What happened | What to do |
|---|---|---|
| *missing* | The database's directory is gone (or the native directory was emptied, or `server.compose_dir` now points elsewhere). backsight creates a database only when it installs the native server, never at a plain start, so it does not create an empty one in its place: your sessions would start over on an empty memory. | Put the directory back if you moved or lost it (from your own copy of the disk), then `backsight server start`. Otherwise restore your last backup: `backsight restore <archive>`. |
| *empty* | The directory is there but holds no database (no `data/PG_VERSION`). | The same: put it back, or `backsight restore <archive>`. |
| *not the one backsight recorded* | Another database sits there: its identifier (`pg_controldata`'s "Database system identifier") is not the one in `identity`, for example a copy from another PC. | Put the right one back, or `backsight restore <archive>`. |
| *has no recorded identity* | A database is there but `identity` is missing, so backsight cannot tell it is yours. | `backsight restore <archive>`: it restores into a fresh database and records its identity. Do not write `identity` by hand to get past the check. |

On an install on Docker (`server.runtime` unset or `"docker"`), the same refusals end otherwise: the native database is what a runtime switch left behind (a switch to native that failed or was rolled back), and `backsight restore` acts on Docker's server, not on it. The message then names `backsight server runtime clean`: it deletes the native server and its data (backups are kept), after which `backsight server runtime switch native` starts over on a new native database.

`backsight restore <archive>` works on each of these: it moves the refused database aside, never deleting it, to `hindsight.refused-<Unix time>` beside it, creates a new database, restores the archive into it and records its identity ([after a refused native start](backups-and-restore.md#after-a-refused-native-start)). Delete a `.refused-` directory yourself once you no longer need it.

`a postgres (pid N) runs on … outside backsight-db.service: stopping it, never adopting it`, in the journal: a postgres started outside the unit (by hand, or left by an interrupted command) held the database. The check stops it with the bundled `pg_ctl` (a fast shutdown) and the unit then starts its own. If it is still running 30 seconds later, the start fails and names its pid: stop it (`kill -INT <pid>`), then `backsight server start`. `pg_ctl` stops the process the data directory's `postmaster.pid` names, so when that file names another pid (or is missing) the check stops nothing and the start fails naming both: stop the stray yourself the same way.

`fsync is off on the native database`: the database answered with `fsync` off, so an OS crash could corrupt it, and `backsight server start` stopped and disabled both units. The unit runs it with `fsync=on`; look for a drop-in that changes it (`systemctl --user cat backsight-db.service`), remove it, then `backsight server render` and `backsight server start`.

`the native server's venv … is incomplete`: the virtual environment the server unit runs lacks its `.backsight-complete` mark (an install or upgrade was interrupted while building it, or it was removed by hand), so `backsight server start` started nothing. Run `backsight server install`: it builds this backsight's version again in place and points the unit at it.

On Windows ([backsight on Windows](windows.md#the-memory-server)), the server's supervisor runs the same check before it starts the database: at your logon, from `backsight server start`, and every 5 minutes when the task brings a stopped supervisor back. The database lives in `server\native\db`, and the refusals and what to do are the table's; a restore moves a refused one aside to `db.refused-<Unix time>`. A refused supervisor starts nothing and does not retry until `backsight server stop`: `backsight server status` gives the reason (`refusal` in its JSON), and `<project>-supervisor.log` in the `logs` directory of the state directory says when it happened.

- `a postgres (pid N) runs on … outside the native server's supervisor`: a `postgres.exe` of the server's own PostgreSQL (`server\native\pg`) runs without the supervisor, started by hand or left by an interrupted command. The check stops it with the bundled `pg_ctl`; one still running 30 seconds later fails the start and is named: stop it (`taskkill /F /PID <pid>`), then `backsight server start`.
- `the native database's command line in …\supervise.json sets …, not fsync=on`: `supervise.json` was edited. Run `backsight server render`, then `backsight server start`.
- `fsync is off on the native database: … check …\supervise.json's postgres settings`: the database answered with `fsync` off. Run `backsight server render`, then `backsight server start`.

### Every command says a server-only host cannot run the native runtime

`config.toml: server.role: a server-only host serves other PCs, which the native runtime cannot yet (loopback only): use the docker runtime there`: `config.toml` holds both `runtime = "native"` and `role = "server"` under `[server]`. Setup and the switch never write that pair, so it comes from a hand edit; the native server listens on this PC only in this release, so it cannot serve your other PCs, and every command that reads the config stops on it (doctor's `config` check says the same). Edit `config.toml` back to what runs:

- the server runs on Docker (`docker compose ls` lists its project, `backsight` or your `server.project`): remove the `runtime = "native"` line;
- the server runs natively (`systemctl --user status backsight-server.service`) on a PC that also runs Claude Code: remove the `role = "server"` line.

Then `backsight doctor`. A native install cannot serve other PCs in this release: to make it a server for them, switch it to Docker first (`backsight server runtime switch docker`).

### After a reboot the server was down for a while (private exposure)

A server opened to other PCs (`backsight server expose --private <ip>`) listens on that address and on `127.0.0.1` from one container. When Docker starts at boot before the address exists (Tailscale or DHCP still coming up, or a new DHCP lease), the container cannot listen on it and does not start, and Docker does not try again: this machine's own memory is down too.

backsight starts it again on its own once the address is there: `backsight jobs tick` (every 15 minutes) and the next Claude Code session (at most every 5 minutes) run `backsight server start` in the background, its output in `logs/server-start.log` in the state directory (`backsight paths` shows it). A start that does not bring the server up is not repeated at every look: the next waits 15 minutes, then twice as long each time up to 6 hours, and the count starts over once a `backsight server start` brings the server up (the background one or yours) or backsight sees it stopped by you or no longer exposed on a private address, or, on Linux, the machine restarted since (`server-start-backoff.json` in the state directory holds the count; delete it to try at the next look), and a `server-start.log` over 1 MiB moves to `server-start.log.1`. A server you stopped with `backsight server stop` stays stopped. doctor's `server` check says whether the address is still missing.

To start Docker after Tailscale on Linux, so the address is there first:

```sh
sudo systemctl edit docker.service
```

and add:

```ini
[Unit]
After=tailscaled.service
Wants=tailscaled.service
```

To stop depending on the address, `backsight server expose --loopback` takes the server back to this machine only.

## A server command says the Compose project belongs to another install

Docker Compose knows a project by its name alone, `server.project` (`backsight` by default). A second backsight home on the same machine (`BACKSIGHT_HOME` set, a test install) that keeps the default name would drive the first install's server: recreate its containers from its own files, stop them, or delete them with their memories. So before any command that changes the server's containers (`server start`, `stop`, `install`, `expose`, `upgrade`, `token --rotate`, setup's server step, `restore`, `uninstall --stop` or `--delete-data`, a runtime switch or clean), backsight reads the directory Compose recorded on each of the project's containers (the `com.docker.compose.project.working_dir` label). When it is another install's server directory (one that holds a `compose.yaml`), the command exits 20, nothing changed, and names that directory. doctor's `compose-owner` check reports the same, changing nothing; `server status` and the other read-only commands are not refused.

- This home is a second install: give it a project of its own, `project = "<name>"` under `[server]` in its `config.toml` (lowercase letters, digits, `-` and `_`), then `backsight server install`.
- You meant to act on the other install: run the command from it (with its `BACKSIGHT_HOME`).
- The other directory is an old copy of this install that nothing runs any more: delete its `compose.yaml` and run the command again; this install takes the project over.

A home that was moved or renamed is not refused: its old directory no longer holds a `compose.yaml`, so its next start takes its containers over. The check compares directories after resolving symbolic links (and without case on Windows). When Docker cannot be asked, the command stops before any change, as it would stop at its first Docker call.

## A server command says the native server belongs to another install

The native runtime names what it installs for the whole user account after `server.project` alone: the systemd user units `<project>-db.service` and `<project>-server.service` on Linux; on Windows, the scheduled task `\<project>\server` and the supervisor that answers for the project. A second backsight home of the same user (`BACKSIGHT_HOME` set, a test install) that keeps the default name would rewrite the first install's units to its own directory, then start, stop or disable them; on Windows it would register the task again for itself, or stop the first install's supervisor. So before any command that writes, starts, stops or removes them (`server render`, `start`, `stop`, `install`, `upgrade`, `token --rotate`, setup's server step, `restore`, `uninstall`, a runtime switch or clean), backsight checks that they are this install's:

- each unit names the native directory it runs from (`WorkingDirectory=`, and the database unit's `HOME`);
- the task runs another install's program when its action names a backsight program other than this install's (`<data>\bin\…`);
- the supervisor says which native directory it runs from.

When they belong to another install whose directory still holds its `server.env` (or, for the task, whose program is still there), the command exits 20, nothing changed, and names that install's directory. doctor's `native-owner` check reports the same, changing nothing; `server status` and the other read-only commands are not refused.

- This home is a second install: give it a project of its own, `project = "<name>"` under `[server]` in its `config.toml` (lowercase letters, digits, `-` and `_`), then `backsight server install`.
- You meant to act on the other install: run the command from it (with its `BACKSIGHT_HOME`).
- The other directory is an old copy of this install that nothing runs any more: do what the message says (on Linux, delete that copy's `server.env`; on Windows, delete the task with the `schtasks /Delete` command it gives) and run the command again; this install takes the units or the task over.

A home that was moved or renamed is not refused: its old directory, or its old program, is gone, so its next `server render` or start takes the units or the task over. A unit file that cannot be read stops the command before any change. A supervisor from a backsight release older than this check does not say its directory: it is not refused, and the task check still applies.

On Windows, when Task Scheduler does not answer for the task (`schtasks` fails, and its message cannot tell a missing task from a passing trouble), backsight reads the file Task Scheduler keeps it in, `%SystemRoot%\System32\Tasks\<project>\server`: another install's task there is refused the same way. When that file cannot be read either (Task Scheduler's folder may refuse an account that is not an administrator), the task is driven as before, so an install without a task still starts. With `server.start_on_session`, a Claude Code session starts this install's supervisor only when no other install's supervisor answers and that file names no other install's program; when the file cannot be read, a session can start this install's supervisor while the other install's is stopped, and the other's then stays down until this one stops. A second install of the same user avoids all of this with a `server.project` of its own.

## A command says to run it on the server's host

`this PC is a client of the server at <url>: run backsight <command> on that server's host`: this PC's `server.mode` is `remote`, so the server runs on another machine, and the commands that manage it or write its banks only work there: [the list](commands.md#server). Log in to the machine at the address the message names and run the command it gives. Nothing changed on this PC.

## doctor: a different server answers at this address

doctor's `server-id` check in error, and the session banner "⚠️ a different memory server answers at the joined address": this PC joined a server, and the one answering at its address now has another id (or none). Its host was reinstalled without a restore, or the address now leads to another machine. Each server has its own id, kept in its data, so a host replaced by a fresh install and a restore of its backup keeps its id. Its API key is new, though, and it listens on `127.0.0.1` only (a restore brings back the database, not `config.toml` nor `secrets.toml`): open it there again with `backsight server expose --private <ip> --out <file>`, then join it from each PC with `backsight connect --token-file <file>`; their sends go on where they were ([Several PCs, one memory](several-pcs.md#restore-and-purge-with-several-pcs)).

While it lasts, this PC sends nothing: sessions stay in Claude Code's transcripts and notes in this PC's queue, so nothing is lost. Nor does it write anything else there: `forget` (with `--restore`, `--purge` or `--project`) refuses, `verify`'s round trip fails saying why, and no briefing page is created at session start; recall and the briefing still read what that server holds. To go on with the server now at that address, make a token on its host (`backsight server token --out <file>`) and join it again with `backsight connect --token-file <file>`. If the old server comes back at the address, sending resumes on its own at the next `backsight jobs tick`.

## doctor: a session part was never confirmed

doctor's `replace-unconfirmed` warning: some sessions of this PC had a send fail on the server, and none of them was sent again or dismissed since. It counts the sessions the server's failed retains name (the server accepted a part, then its extraction failed: a rejected key, say) and those with a part this PC gave up checking, however long ago, as long as their transcript is still on this PC to send them from. It names the 5 oldest by their first 8 characters (`--session` takes such a prefix, 8 characters or more), and its fix gives the `--since` day that reaches them all: `backsight retain resend-failed --plan --since <day>`. The warning ends once each is sent again (`--answer resend=yes`) or dismissed (`backsight retain resend-failed --since <day> --session <id> --dismiss`, for a session that cannot go: one left alone, or with nothing left to send because all its turns are now kept out of memory); a session that fails again later is named again. When doctor could not read the server's failed operations, or read only the newest (it gives that read 3 seconds), the check says so: the sessions of the others are not counted.

A part given up: each part of a session is a document of its own, and sending one replaces whatever the server holds under that name, so when two PCs send the same part before the server stores either, the server keeps only the later one; the server can also fail to store a part it accepted. Each PC therefore reads the document again after such a send, and sends its missing turns again as the next part (the `split-session` row of [Other doctor warnings](#other-doctor-warnings)). When the document still cannot be compared 24 hours after the send (absent with nothing to explain it, never readable, with no original_text to compare, or the server's queue never clear), the part is given up at its next look: reported in the tick's log and as a `replace_unconfirmed` telemetry event, which the check reads from every month of telemetry kept.

A part sent while the server's extraction LLM failed (a rejected key, say) is absent there for that reason: the server accepted it, then failed it. `jobs tick` holds the sends while that lasts (see [Extraction fails or costs too much](#extraction-fails-or-costs-too-much)), so only the parts sent before it found the failure end here.

Some of that session's turns from this PC may be missing on the server. They are not lost: they are still in Claude Code's transcript of the session on this PC, as long as its retention keeps it (doctor's `retention` check). `backsight retain resend-failed --plan` lists the sessions of such parts, with the cost of sending each again whole; `backsight retain resend-failed --answer resend=yes` does it (see [Extraction fails or costs too much](#extraction-fails-or-costs-too-much)). When the session named is this PC's latest settled one, `backsight verify --live` compares each of its documents on the server with what this PC sent, by where each part ends (its number and last turn), not by its turns: it fails naming one that is absent or ends elsewhere once the server has nothing left queued for it (pending until then). It passes, naming it as continued on another PC, a document whose later part is another PC's, even when that PC's first part replaced this one's: there the missing turns do not show. For an older session, no command compares it.

## doctor: a session holds back turns of a removed directory

doctor's `resync-held` warning: backsight sent a session of this PC again from the start of its transcript, its record of what it had sent being lost (a restore of the server, a release from quarantine, `backsight retain resend-failed`, `backsight connect` to another server), and some of the session's turns ran in a directory that no longer exists (a removed worktree or clone). Nothing on disk says any more whether those turns were kept out of memory when they ran: a worktree of an excluded repository that lived outside the repository's directory, or a `.backsight.toml` with `retain = false` removed with its directory, no longer says so. Such a turn goes out again only when this PC sent it before (after `connect`, to the earlier server counts), or when this PC's record of the session's turns shows that directory's turns filed under the project today's rules give them; and never when that project, or the one its turn was filed under, is kept out of memory today. A turn this PC kept out when it ran stays out without a word. The others are held back, and the session is named: the 5 oldest by the first 8 characters of their id, with the `--since` day that reaches them all.

What happens to held turns: they are not sent, now or by any later send of the session, until you release them. They are not lost: they stay in the session's transcript on this PC. To decide:

- `backsight retain resend-failed --plan --since <day>` lists the sessions, each left alone for "directory gone", naming the directory.
- One left alone for "a held record's project is kept out of memory on this PC" names why: another directory recorded on this PC under the same project name is excluded (perhaps a different project of that name) or its `.backsight.toml` cannot be read, or the record of this PC's projects cannot. Turns sent before are held too then, rather than sent or given up. Correct what it names, then run the same command without `--plan`; or dismiss the session. When it is a different project that must stay excluded, give that one its own name (`project = "<another name>"` in its `.backsight.toml`): the two are then told apart for good.
- To keep them out of memory for good: `backsight retain resend-failed --since <day> --session <id> --dismiss` stops naming the session, sending nothing; its held turns stay out. A session held back again later is named again.
- To send them: `backsight retain resend-failed --since <day> --session <id> --release-held --answer resend=yes` sends the session again whole, at the extraction cost of the whole session (`--plan` first says what it would send), with the turns held at that time under the project today's rules give them; later sends of the session send those too, while a turn held later waits for its own release. It is refused, nothing changed, while that project is kept out of memory on this PC. Release only turns you know were not kept out when they ran (see [Extraction fails or costs too much](#extraction-fails-or-costs-too-much)).
- The directory's turns belong to a project: `backsight retain resend-failed --since <day> --session <id> --project <name> --answer resend=yes` sends the session again whole with the turns of that directory this PC sent before under `<name>`; a turn it never sent stays held.

**Subagent reports**: a restore of the server does not rebuild a lost subagent report written in a directory removed since when this PC has no record of deciding its project, and no check names it; releasing or sending the session again does not bring it back either. Its text is still in the `subagents` folder beside the session's transcript, for as long as that transcript is kept: to keep what it found, store it as a note.

A session's first send is not concerned (its first flush, or a backfill of a session live retain only set aside): its turns are judged by today's rules, as at any send (see [Keeping things out of memory](privacy.md#keeping-things-out-of-memory)).

## doctor: a retain has waited on the server for hours

doctor's `queue-age` warning: the oldest retain in the server's queue (pending, or being processed) is 6 hours old or more, and no retain completed in the last hour: the queue does not move. A healthy server stores a session part in seconds to minutes. A long import or a large backfill is stored in order, 20 seconds or more a document, so its oldest retain can wait 6 hours on a healthy server: while retains keep completing, doctor shows that as information ("still draining"), with nothing to do. While it is, what was sent is not in memory yet, the repair of a session part another PC replaced or the server lost waits for it, and so does the purge of a part that lands after its session was purged. Six hours leaves most of the day before backsight gives up repairing a part (24 hours after it was sent).

On the server's host, `backsight server status` shows whether the server runs and answers; `backsight server llm check` names a provider that keeps failing (an expired key, a model removed, a quota spent), which leaves operations queued while the server retries them. Fix that, then `backsight server start` restarts a stalled server. The warning clears once the queue moves. doctor shows it as information when it cannot read the queue.

## verify --live: a part is missing between parts the server holds

`backsight verify --live` fails with "the server has no conversation:<session>#part<n>, between parts it holds": a session part this PC sent is not on the server while a later part is, and nothing is queued there, so its retain failed on the server or was lost. Its turns are still in the session's transcript on this PC.

- When the fix says "nothing to do: the next jobs tick sends them again", this PC's check of the session's sends is still pending (up to a day after the send): the next `jobs tick` sends the missing turns again as the session's next part.
- Otherwise, `backsight retain resend-failed --plan` lists the session when the server's failed retain names that part; `--answer resend=yes` sends the session again whole, at the extraction cost of the whole session.

## connect refuses the token

`backsight connect` checks the token and the server before it changes anything: after each of these refusals, nothing changed on this PC.

- **"the token holds the API key: pass it on stdin (--token -) or in a file (--token-file F)"**: the token was given on the command line, where your shell history, and an agent's transcript if an agent ran it, keep it. connect never shows it. Since the key is exposed, run `backsight server token --rotate --out <file>` on the server's host, then `backsight connect --token-file <file>` here (or `backsight connect --token -` and paste it at the hidden prompt).
- **"the server rejected this token's key (rotated?)"**: the host gave its server a new API key (`backsight server token --rotate`) after this token was made. Make a new token on the host (`backsight server token --out <file>`) and run `backsight connect --token-file <file>` with it.
- **"the server at <url> is not the one this token was made for: get a fresh token there"**: another server answers at the token's address. Its host was reinstalled without a restore (a new server has a new id), or the address now leads to another machine. Make a token on the machine that runs the server now (`backsight server token --out <file>`).
- **"is a public address"**: the token names a public IP address, where the API key would cross the internet. On the server's host, open it on a LAN or tailnet address instead (`backsight server expose --private <ip>`), which hands out a new token.
- **"does not answer"**: this PC does not reach the server: see [Another PC cannot reach the server](#another-pc-cannot-reach-the-server).
- **"an update did not finish"**: an update stopped half way, and its way back would write `state.json` and `config.toml` back as they were before it, undoing part of the switch. Run `backsight doctor`, which says how to finish or roll back the update, then run `backsight connect` again (the same for `connect --undo`).
- **"a send of session <id> is still running"**: connect, and `connect --undo`, start this PC's sends over for the other server, and wait up to 2 minutes for the sends already running to end first (one would otherwise record its session as sent to the new server). Run the same command again a little later.
- **"a restore-epoch reconcile is running"**: after a restore of the server, `backsight jobs tick` catches this PC up with it, which may mark sessions to send again. connect, and `connect --undo`, wait up to 2 minutes for that to end before they start the sends over (it would otherwise mark sessions among the new server's). Run the same command again a little later.

## connect stopped because the backup did not verify

On a PC with its own server, `backsight connect` backs it up and verifies the archive (decrypts it and restores it into a throwaway database) before it stops that server. If the backup fails (**"backing up this PC's server failed"**) or the archive does not verify (**"the backup <file> did not verify"**), connect exits 20 and nothing changed: the server still runs, `config.toml`, the key and the sends are as they were; an archive made is kept.

- The backup failed: the server must run for its database to be dumped. Check `backsight server status`, start it with `backsight server start`, and run `backsight backup create` to see the error alone.
- The archive did not verify: run `backsight backup verify <file>` on the archive the message names; [backups-and-restore.md](backups-and-restore.md) says what its errors mean. Once `backsight backup create` then `backsight backup verify <file>` pass, run `backsight connect` again.

If this PC had no backup identity yet, the first backup made one: the message says it was added to `secrets.toml` (`backsight backup identity show` shows it, to keep elsewhere), and nothing else changed.

If its server does not answer at all (**"this PC's server at <url> does not answer"**), connect refuses before the backup: start it with `backsight server start`, then run `backsight connect` again.

Once the backup verified, connect stops the server under the maintenance lock, then writes. If the stop or a write fails, it starts the server again and puts the rest back (exit 30). If it exits 20 instead, the message says what is left; when `config.toml` could not be put back, it names the copy kept in `connect/<time>/` to copy over it.

## Another PC cannot reach the server

`backsight server expose --private <ip>` opens the server on one address of its host. Three refusals stop it before anything changes:

- **"the native runtime serves this PC only (loopback) in this release"**: the host runs the [native runtime](native-runtime.md), which listens on `127.0.0.1` only. A memory shared by several PCs needs the docker runtime on its host: `backsight server runtime switch docker` moves it there.
- **"is not an address of this machine"**: the address belongs to no network interface of the host, so the server could not listen on it. Pick one of the private addresses the message lists; for a tailnet, check that Tailscale is up (`tailscale ip -4`).
- **"the API key travels unencrypted on this network"**: the address is on a LAN, not a tailnet, and every request carries the API key in clear to anyone on that network. Prefer the host's tailnet address (Tailscale: `100.x`). On a network you trust, rerun the same command with `--answer cleartext_lan=yes`.

If the command exits 30, the server did not answer on the new address: `config.toml` was put back and the server started again on it. If it exits 20 after the change, `config.toml` was put back but the server did not start again on it, or `config.toml` could not be put back and the message names what it still sets: the message says what to run.

From the other PC, `backsight connect` says **"the server at <url> does not answer"**, or, on a PC that joined, doctor's `server` check says **"Hindsight unreachable at …"**. Nothing changed on that PC. Check, in order:

- On the host: `backsight server status` shows the server running, and `network.bind_ip` in its `config.toml` is the address the token names.
- From the other PC: `curl http://<ip>:8888/health` (the API port, 8888 unless you chose another). Any answer proves the path; a timeout or a refused connection does not.
- A tailnet: Tailscale is up on both machines (`tailscale status` lists the host), and no Tailscale ACL keeps this PC from the host's API port.
- A LAN: both machines are on the same network, not a guest Wi-Fi that isolates its devices, and no firewall on the host blocks the API port (with ufw: `sudo ufw allow from <subnet> to any port 8888 proto tcp`).

Then run `backsight connect` again; a PC that joined sends what waited at its next `backsight jobs tick`.

`backsight server install` (and setup's server step) gives the server an id, which every connection token carries. If the server does not answer that step, install warns `server id: …` and goes on: memory works on this machine without it. `backsight server install` again writes it, and so does the first connection token made: `backsight server expose --private <ip>`, or `backsight server token` once the server is exposed.

## server install --ssh stopped

`backsight server install --ssh user@host` reads the host, plans and asks before it changes anything there. Each refusal below, up to the consent and the key, leaves both machines as they were.

- **"this PC has no ssh client (OpenSSH)"** (exit 20): install OpenSSH's client here, or print the steps to run on the host yourself with `backsight server install --print-commands`.
- **"this PC is a server-only host"** (exit 2): a server-only host holds no memory of its own to join from. Run the command from a PC that uses the memory.
- **"…'s host key is not in your known_hosts and backsight never accepts an unknown one"** (exit 10): backsight never accepts a host key it does not know. Connect once yourself (`ssh user@host`), check that the fingerprint ssh shows matches the host's (`ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` there), accept it, then run the command again.
- **"the host key of … changed since you last connected"**, or **"is marked revoked"** (exit 20): an attack, or a host reinstalled since. Check with whoever runs it; backsight never removes a host key from `known_hosts`.
- **"ssh could not log in to … without a prompt"** (exit 10): backsight runs ssh without a password prompt. Load your key into the agent (`ssh-add`) or install it on the host (`ssh-copy-id user@host`). **"ssh could not reach …"** quotes ssh's own reason (name, network, firewall).
- **"did not answer the probe as sh does"** or **"cannot read what … runs"**: the host's login shell printed something else than the answer, or the probe failed there (its last line is quoted). Check that `ssh user@host uname -s` prints only `Linux`.
- **"installs on a Linux host only for now"**, **"for which backsight has no release"**: the host is not x86_64 or aarch64 Linux. Install backsight by hand there, as on any machine ([install.md](install.md)); `backsight server install --print-commands` prints the steps to run there.
- **"neither minisign nor OpenSSL 3"** (exit 10): the host needs one of them to check the release signature: install `minisign` (or OpenSSL 3) there. **"lacks tar"** or **"mktemp"**: install them there.
- **"on user@host: backsight … gave no answer backsight can read"**, **"… exited with code …"** or **"… answered something backsight here cannot read"** (exit 20): backsight on the host answered with something else than its JSON, or failed without one (its last stderr line is quoted). Check that `ssh user@host` runs a login shell that prints nothing extra, and that backsight there works (`backsight version` there).
- **"release … has no archive for linux/…"** (exit 20): the release matching this PC carries no build for the host's machine; nothing was changed there. Install by hand there, or use `backsight server install --print-commands` once a release covers it.
- **"… runs backsight x and this PC y"**: an install over ssh never replaces the backsight of an existing install (its updates migrate data). Run `backsight update apply` on the older one so both run the same release, then run the command again.
- **"is set up as a PC that uses the memory"**: the host already uses the memory itself (with Claude Code, Codex or both). Open its server there instead (`backsight server expose --private <ip>`, then `backsight server token --out <file>`), carry the file here and run `backsight connect --token-file <file>`. **"is a client of another memory server"**: install the server on that server's host instead.
- **"the ssh connection reached … at …, which other PCs cannot use"** (exit 10): your ssh went through a loopback, a public address or a tunnel, so that address is no good for your other PCs. Rerun with `--private <ip>`, a LAN or tailnet address of the host (`tailscale ip -4` or `ip addr` there). **"is not a tailnet address"**: as for `backsight server expose`, a LAN address carries the API key in clear; rerun with `--answer cleartext_lan=yes` on a network you trust, or give a tailnet address.
- **"this backsight is a development build"**: no release matches it, so there is nothing to copy. Run the command from a released backsight (`backsight server install --print-commands` refuses a development build too). **"the release source has no version"**: the release of this PC's version cannot be found; with `--source <dir>`, point it at a directory holding that release.
- **"no terminal and nothing on stdin"**, or **"--non-interactive asks no key at a prompt"** (exit 10): the LLM key has nowhere to come from. Pass it with `--llm-key-from-file <file>` (first line), `--llm-key-from-env <var>` or piped on stdin (first line), never as an answer.
- **"would extract with a Claude subscription"** (exit 10): the host's provider is `claude-code`. Read the terms the question shows, then rerun with `--answer ack_subscription=yes`; at a terminal the command asks them itself.

Once the host started changing, a failure keeps what was done there (the host is never rolled back) and prints the same command as `resume`: every step can run again, so running it goes on from where it stopped: the release the host already runs is not sent again, setup resumes from its journal, and the LLM key is set again only when the command carries `--llm-key-from-file` or `--llm-key-from-env` (without either, a key already set on the host is kept).

- **"the release did not install on …"** (exit 20): the host's `install.sh` refused the release this PC sent (its reason is quoted: a signature or checksum mismatch, a cut transfer), and the host may still run its previous backsight. The host's `install.sh` trusts this version's signing key only: during a signing key rotation, a release signed by the next key may pass this PC's check and fail there. Run the command again; if it keeps failing, report it.
- **"on user@host: …"**: backsight on the host refused a step (setup, server expose, server token) with its own exit code and reason, for example Docker not running there. Fix it on the host as the message says, then run the same command here.
- **"the connection token could not be read back"**, **"came back unreadable"** or **"did not come back over ssh"** (exit 20): `backsight server token` ran on the host, but its token did not reach this PC whole. The file it wrote is removed once read; run the same command again, which writes a new one.
- **"the install on … stopped part way"** (exit 40), or **"the ssh connection to … dropped"**: the connection ended during a step, which may have run in part. Run the same command again.
- **"lingering is off"** (a warning): on the host, your user's services stop when you log out, so its backups and update checks only run while you are logged in there. Turn lingering on there: `sudo loginctl enable-linger <user>`.

Declining connect's own question once the host is installed leaves the host installed and this PC as it was (exit 0, connect skipped): running the same command later joins it.

To undo the install on the host, run `backsight setup --undo` there; on this PC, `backsight connect --undo` goes back to its own server when it had one.

## Codex runs no backsight hook

Symptoms, in Codex: no `🧠 backsight` line at your first prompt, no memories added to prompts, while `memory_search` works. `backsight doctor`'s `codex-hooks` and `codex-plugins` checks say which case it is ([the Codex checks](#other-doctor-warnings)).

1. **The hooks are not trusted yet.** Codex runs a plugin's hooks only once you have reviewed them: open Codex and trust backsight's hooks in the list it shows at start, or under `/hooks` (in the desktop app, its Settings). Codex asks again after an update that changed the hooks, and after backsight's data directory moved ([Codex](codex.md#trust-the-hooks)).
2. **The plugins are missing or disabled.** `codex plugin list` should show `backsight@backsight` and `backsight-hooks@backsight`, installed and enabled. If not, `backsight client install --codex` adds them again (Codex then asks you to review the hooks).
3. **A session opened before setup or an update** has the old plugins, or none: restart Codex.
4. **Another Codex home.** backsight wired the Codex home it recorded at install. A Codex started with another `CODEX_HOME` does not have its plugins: run Codex with the home backsight wired, or wire the other one ([Codex](codex.md#install)).

Codex runs each hook through your login shell (`$SHELL -lc`): a profile that prints, prompts or takes seconds slows every prompt, and a hook past its time limit is cut.

## verify --codex fails

`backsight verify --codex` (setup runs it when it wires Codex) runs each of backsight's hooks as Codex does, then its memory server, then a store-and-recall round trip. What a failure means:

- **Exit 10, Codex is not wired**: run `backsight client install --codex` first. **"Codex has nothing to run"**: the shim is missing; `backsight client install --codex` puts it back.
- **A hook fails**: the line names the event and what the hook printed. Run `backsight doctor`: its `codex-drift` check says when the plugins or the shim are not this binary's (`backsight client install --codex` fixes it).
- **The MCP check: "a call naming its session in _meta was not taken as that session's"**, or "a call naming no session was not refused": the memory server did not read each call's session from what Codex sends with it, so pause, privacy and `memory_credit` would not work in Codex. The shim most likely runs an older backsight: `backsight client install --codex`, then `backsight verify --codex` again.
- **The round trip fails**: as for Claude Code's `verify` ([the server is down](#the-server-is-down), [extraction fails](#extraction-fails-or-costs-too-much)).

It does not check that Codex trusts the hooks: doctor's `codex-hooks` check does ([Codex runs no backsight hook](#codex-runs-no-backsight-hook)).

## A backsight command fails inside Codex

A `backsight` command a skill ran in Codex fails with a permission error (writing under your home) or a network error (reaching the memory server): Codex's sandbox blocked it. The skills tell Codex to run that same command again with escalated permissions, which Codex asks you to approve; approve it, or run the command in a terminal of your own ([the sandbox](codex.md#the-sandbox)). The hooks and the memory tools are not affected.

## Codex has an MCP server named backsight

`backsight client install --codex`, or setup at its `codex` step, stops with "Codex already has an MCP server named backsight": a server of yours, in Codex's `config.toml` (`[mcp_servers.backsight]`) or `codex mcp list`, has the name backsight's memory server takes in Codex, so both would share their tool names. Rename yours in `config.toml`, or remove it with `codex mcp remove backsight`, then run the command again (`backsight setup --resume` for setup) ([the server's name](codex.md#the-memory-servers-name)). A server of yours named `memory` is no clash.

## Codex's own memories are on

Codex's own memories (`[features] memories = true` in its `config.toml`) answer the same questions as backsight's, and add their context to every session. Import what they hold first if you want it (`backsight import --from codex --plan`), then turn them off:

```sh
backsight client codex-memories off
```

It removes the line, keeping a copy first; `backsight client codex-memories on` puts it back ([Codex's own memories](codex.md#codexs-own-memories)).

## An older backsight refuses config.toml

After installing an older backsight by hand, every command stops on `config.toml`, naming an unknown key under `clients`: this version wrote Claude Code's table under its new name, `[clients.claude_code]`, which older versions do not know. Rename the header line back to `[client]` (the keys under it stay as they are), or run `backsight client config restore <run>` with the run that renamed it, before installing the older version. A failed `backsight update apply` is not affected: its rollback puts the file back ([configuration](configuration.md#clientsclaude_code-claude-codes-own-settings)).

## Memories are not recalled

1. Restart Claude Code, or run `/reload-plugins`: a session started before setup or an update has no plugin, or the old one.
2. Run `backsight doctor`. A `client` warning ("Claude Code wiring drifted") means the plugin, the permission rule or the shim changed, or the plugin was disabled in Claude Code: run `backsight client install`, which also enables it again.
3. Check that this project is not paused or excluded: `backsight resume` in the session, or `backsight resume --project` in its directory (see [privacy.md](privacy.md)).
4. A new project has no memories yet: they appear after its first sessions are sent and processed.
5. In Codex: see [Codex runs no backsight hook](#codex-runs-no-backsight-hook).

`backsight why` shows what the hooks injected in the latest session, and why.

## Slow recall and GPU acceleration

doctor's `latency` check warns when the prompt hook's p95 is over 2.5 s across 7 days. On CPU, the reranker takes nearly all of a recall: it scores each candidate memory against your prompt. Computing the prompt's embedding is a small part.

**A GPU is not used by itself.** The server runs embeddings and the reranker on the CPU: the pinned server image (Hindsight 1.3.1) ships CPU-only builds of PyTorch and ONNX Runtime, so Hindsight's device options (`HINDSIGHT_API_EMBEDDINGS_ONNX_DEVICE=cuda`, for one) fail in it. setup and doctor's `gpu` check name the GPUs they find, and backsight installs no GPU driver or runtime.

Two ways to make recall faster, both in the server's `compose.override.yaml`, next to its `compose.yaml` (`~/.local/share/backsight/server` on Linux). backsight never writes that file, and backups include it.

**A GPU reranker.** Run the same reranker model on your GPU, in a service next to the server: [GPU reranker](gpu-reranker.md) gives the recipe for NVIDIA, AMD and Intel GPUs, what each needs installed, and how to check and undo it. On a slow CPU it brings a search from seconds to a few hundred milliseconds. doctor's `gpu` check then reports it as your own reranker.

**Fewer rerank candidates.** backsight sets `HINDSIGHT_API_RERANKER_MAX_CANDIDATES=30`. Fewer is faster, at the risk of missing a useful memory:

```yaml
services:
  hindsight:
    environment:
      HINDSIGHT_API_RERANKER_MAX_CANDIDATES: "20"
```

After editing the override, `backsight server start` recreates the server with it.

## Sessions are not saved

A session is sent when it ends, or by the 15-minute job once its last turn is 30 minutes old. New turns of a session already sent wait for 30,000 characters or 6 hours since its last send (`backsight retain waiting` says so); when a session's end could not send them, they go at the latest 6 hours after its last send. `backsight retain flush` sends every unsent session now.

doctor's `writes` check counts what is waiting:

- **Queued notes** wait for the server: bring it back, then `backsight jobs tick`.
- **[Quarantined](glossary.md#quarantine) sessions or notes** were refused by the server. The reasons are in the quarantine folder doctor names. Fix the cause, then `backsight retain retry-quarantine`. A session is also quarantined when the server's document of it has no valid segment number (sending would replace it): backsight checks this before every append, not only when it rebuilds its position from the server.
- **"sending held since …"** (doctor's `bank` check, a `jobs tick`, `retain flush` or `store`): the server's extraction LLM fails, so nothing is sent until it works again. See [Extraction fails or costs too much](#extraction-fails-or-costs-too-much).
- **The notes queue is full** (`hooks.outbox_max_mb`, 500 MB by default): an error. Bring the server back, then `backsight jobs tick`.
- **"nothing sent: this PC's sends started over for another server (connect) since this tick began"** (a `jobs tick`), or **"backfill stopped: this PC's sends started over for another server (connect) since it began"** (a `retain backfill`): `backsight connect` ran while they did. They send nothing more to the old server, delete nothing there (no purge done again, no briefing page pruned) and record nothing for it; the queued notes stay queued. The next `backsight jobs tick` sends to the new server; a backfill is offered again by connect's setup steps.

doctor's `jobs` check warns when a scheduled job is late. On Linux, `systemctl --user list-timers 'backsight-*'` shows the timers. User timers stop while you are logged out unless lingering is on (`loginctl enable-linger`); sessions are then sent at the next login. On Windows the jobs are your scheduled tasks `\backsight\tick` and `\backsight\maintain` (Task Scheduler shows their last run); they run while you are logged on, and a run missed meanwhile runs at your next logon. A run that failed says why in `<project>-jobs-tick.log` or `<project>-jobs-maintain.log`, in the `logs` directory of the state directory ([Windows logs](windows.md#logs)).

## Extraction fails or costs too much

- doctor's `bank` check reports failed operations, counted by type (`retain`, `consolidation`…): the LLM provider refused or failed. For retains it says whether extraction fails now (the bank's latest retain failed, none succeeded since: `backsight server llm check` on the server's host names the cause) or failed in the past (a retain completed since: the sessions sent while it failed may be missing from memory; its fix gives `backsight retain resend-failed --plan --since <day>`, the day of the oldest failed retain the server lists). Each type warns for 7 days after its latest failure, then is information: the server keeps counting them, but nothing fails now. The sessions still missing are counted by doctor's `replace-unconfirmed` check until each is sent again (see [doctor: a session part was never confirmed](#doctor-a-session-part-was-never-confirmed)). The Hindsight web UI's operations page shows why each operation failed.
- doctor's `bank` check reports failed consolidations: facts the server gave up consolidating (it retries a consolidation a provider outage failed a few times, then marks its facts failed). They are in no observation, so recall does not find them, and the server does not retry them on its own. Once its LLM works (`backsight server llm check` on its host), open the Hindsight web UI's bank page, click the failed consolidations count, then **Recover all**: the server consolidates those facts again, at its LLM's cost. The warning stays until then.
- **Sending held**: the server accepts a session before its extraction LLM reads it, so with a key the provider rejects, every session sent would be accepted, then fail on the server and be missing from memory. So when the bank's latest retain failed, `backsight jobs tick` tests the provider as `backsight server llm check` does (storing nothing; a rejected key costs nothing). When the provider fails, this PC sends nothing: sessions wait in Claude Code's transcripts and notes in this PC's queue, nothing is lost. doctor's `bank` check is then an error saying since when, and the session banner says it too. Each tick tests the provider again and sends everything once it works. A rejected key: on the server's host, `backsight secret set llm_api_key`, then `backsight server render` and `backsight server start`; the next `backsight jobs tick` sends. The sessions sent between the key's failure and the first tick that found it may be missing from memory.
- **Sessions sent while extraction failed**: their turns are still in Claude Code's transcripts on the PC that sent them. Once extraction works again, run on that PC `backsight retain resend-failed --plan`: it lists the sessions the server's failed retains and this PC's given-up parts name, and what sending each again whole costs. `backsight retain resend-failed --answer resend=yes` takes a verified backup, deletes each session's documents and queues it: the next `backsight jobs tick` sends every turn again (the parts that had been stored too, so nothing is stored twice). It looks back 30 days unless `--since <day>` says otherwise: doctor's fix gives the day that reaches an older outage. Notes sent while it failed are not covered: they are no longer on this PC.
- **A session left alone, "directory gone"**: some of its turns ran in a directory removed since (a deleted worktree or clone), and this PC has no record of the project they went to, or today's rules would file them under another. You know where they belong: `backsight retain resend-failed --since <day> --session <id> --project <name> --answer resend=yes` sends the session again with those turns under `<name>`; `--plan` first shows it. Only the directories the session was left alone for take the name (a removed directory this PC's record files as before keeps its project), and of their turns only those this PC sent before go: a turn it never sent may have been kept out of memory when it ran, so it stays out. The name is recorded for that session's directories; `backsight retain resend-failed --since <day> --session <id> --forget-project` removes it (turns already sent again stay where they went). Or stop naming the session, sending nothing: `backsight retain resend-failed --since <day> --session <id> --dismiss` (it is named again only if it fails again). `<day>` is the `--since` of the run that listed the session, when the outage is older than the default 30 days.
- `backsight server llm check` tests the extraction model on a fixed sample, storing nothing: it checks the key, the model, the output format and the language.
- A wrong or expired key: `backsight secret set llm_api_key`, then `backsight server render` and `backsight server start`.
- With Ollama on Linux, the server cannot connect: Ollama listens only on `127.0.0.1` by default. See [Local models with Ollama](install.md#local-models-with-ollama).
- `backsight stats` shows the extraction tokens and cost of the last days.
- doctor's `bank` check says "briefing page(s) have another refresh trigger than this PC's": each page named says the floor it has. Without a floor, the server's LLM rewrites the page after every consolidation instead of once per `recall.briefing_refresh_interval`. `backsight jobs maintain` sets this PC's trigger (it does so every day, and the first `jobs tick` after an update, a restore or a bank change does too; a page the server refuses is tried again at most hourly). A page found with another floor usually means another PC sharing the server has another `recall.briefing_refresh_interval`: set the same on every PC.
- A backfill paused on its budget: `backsight retain backfill --plan`, then `backsight retain backfill --max-cost <higher>`.

## Seeing what the server's model was asked

The server logs each call of its model (extraction, consolidation, briefing pages) in its LLM request log, which `backsight stats` reads for tokens and cost. backsight sets `HINDSIGHT_API_LLM_TRACE_MAX_CHARS=1`, so the log keeps the operation, the model and the tokens, and 1 character of each request and answer: no prompt, conversation or memory text. Keep it so day to day.

To find out for a while what the calls hold, for example how many consolidation calls answer that nothing changes, raise it for one day, then put it back:

1. Docker runtime, on the server's host: in `compose.override.yaml`, next to the server's `compose.yaml` (`server.compose_dir`), add under `services:`:

   ```yaml
   hindsight:
     environment:
       HINDSIGHT_API_LLM_TRACE_MAX_CHARS: "20000"
   ```

   (merge it into an existing `hindsight:` part), then run `backsight server start`. The native runtime has no override file: `backsight server start` writes its `server.env` again, so this needs the Docker runtime.
2. A day later, remove those lines (or the file, if it held nothing else) and run `backsight server start` again.

What it exposes: for every call made meanwhile, the first 20,000 characters of what the server's model was sent and answered, so excerpts of your conversations, notes and memories, in clear in the server's database, as readable as your memories are; backups taken meanwhile hold them. The log keeps them for 30 days (`HINDSIGHT_API_LLM_TRACE_RETENTION_DAYS`); putting the setting back stops new ones, it does not remove those already logged. Your LLM provider received that text anyway: the setting changes what the server keeps, not what it sends.

## An import is paused or not moving

`backsight import list` says where each imported folder stands ([import](import.md)); in the commands below, put your folder in place of `~/notes`:

- **waits for past sessions to be sent**: a backfill is still queued. `jobs tick` sends the past sessions first, then the folder. Nothing to do.
- **paused: spending cap reached**: the import spent its cap. `backsight import ~/notes --plan` shows what is left and its cost; `backsight import ~/notes --max-cost <higher>` (or `--max-tokens`) goes on.
- **paused** on the subscription lane: run `backsight import ~/notes --allow-subscription` to accept sending it on your Claude subscription.
- **sending**, but the count of files sent does not move:
  - With no scheduler (`scheduler = off`), nothing sends on its own: run `backsight jobs tick`.
  - While the server's model fails to extract, `jobs tick` holds every send, imports included, and `backsight doctor` says why. They resume once it extracts again.
  - On a client, the import waits while another server answers at the joined address (`backsight doctor` warns).
- `backsight import` stops with exit 20, "the server's memory settings do not know imported files yet": the server's backsight is older than this PC's. Update backsight on the server's computer, then run the import again.
- A file you expected is not sent: `backsight import ~/notes --plan` lists the skipped files by reason (too large, not text, empty, hidden, excluded, a link, unreadable, another extension, or already sent by another import).
- With `--from codex` ([Codex's own memories](codex.md#codexs-own-memories)), `backsight import --from codex --plan` names more reasons:
  - `rollout_on_disk`: a conversation's summary whose conversation is still in Codex's history. The conversation itself is sent instead, by the backfill setup offers, or `backsight retain backfill --tools codex` ([past Codex sessions](codex.md#past-codex-sessions)).
  - `opted_out`: the summary of a folder kept out of memory.
  - `mixes_excluded`: `memory_summary.md` or `MEMORY.md`, which mix every project's work, while Codex's memories hold the work of a folder kept out of memory, or name a folder that cannot be checked from this PC (a network or relative path). The plan names those folders (`mixes_excluded_by` in `--json`). Nothing sends these files while such a folder is in Codex's memories.
  - `bad_header`: a summary whose header cannot be read; `duplicate`: a file the other store holds too, sent once; `codex_working`, `codex_skills`, `codex_notes`, `codex_unknown`: Codex's own working files, skills, notes and unknown names, never sent.

## The metrics index

The metrics index is a local SQLite file (`index/metrics.db` in the state directory) that backsight derives from the telemetry and feedback journal files; it holds counts and times, never text, and can always be built again. `backsight stats index` shows its state without changing anything.

- **Rebuilding it.** `backsight stats index rebuild --plan` first: it lists the months whose files are gone (their rows would be lost) and writes nothing. Then `backsight stats index rebuild`, with `--yes` when months would be lost. Exit 20 with "the metrics index is in use by another backsight process": the dashboard, a `jobs tick` or another command holds it; run it again in a minute (or close the dashboard); the old index is kept.
- **`an update is being applied, try again in a minute`.** An update that has not reached its commit point is running, and the index is not migrated or rebuilt until it has. Wait for it, or rerun `backsight update apply` if it was cut off.
- **A network or synced folder.** `stats index` names the folder (`Folder` line) when the state directory is on a network share or a sync client's folder (OneDrive, iCloud, Dropbox, NFS, SMB). The index then runs without its write-ahead log and syncs every commit (`synchronous=FULL`), which is slower and less safe under two writers: keep the state directory on a local disk. On Windows a mapped network drive (`Z:\`) counts as a network folder. A folder that looks local but cannot give the write-ahead log (some FUSE mounts, a share the system calls local) is found when the index is created: backsight writes a small scratch file `.wal-probe-<pid>.db` in the `index/` folder (about 8 ms, deleted at once, once per process), and when that fails the index runs in the same way, without a `Folder` line since the folder is reported as local. An index already in write-ahead mode is not probed and keeps it: if its folder now refuses it, writes fail until the state directory is back on a local disk.
- **Unreadable twice in a day.** A corrupt index is set aside (`metrics.db.corrupt`) and built again on its own, once a day at most. A second failure within the day stops this: `stats index` shows a `Stopped` line. Run `backsight stats index rebuild` to lift the stop.
- **The `metrics-index` check in `backsight doctor`.** It reads the index without changing it and reports the first problem it finds (the others go in its detail). Every warning has the same fix, `backsight stats index rebuild`, except the folder one: `cannot read the metrics index (<class>)` (the class, such as `corrupt` or `io`, never the error's text); `unreadable, and the automatic rebuild failed (<time>)`; `not migrated to this backsight's schema (<n> of <head>): the last attempt failed at <time>`; `the state directory is on <folder> (a network or synced folder)` (fix: keep the state directory on a local disk); `<n> line(s) of telemetry or journal skipped in the last 24 h (<reason> <n>, ...)` (lines the index could not read, by reason); `<n> h behind while jobs tick runs` (over an hour behind although the job runs). Information instead: `not built yet: the next jobs tick builds it`, and `a newer backsight's index: this one uses its own file beside it`.
- **Two `ingested_at` dates.** In a view (`stats <view> --json`, field `index.ingested_at`) it is when the index was last caught up with the files; in `stats index --json` it is the last time lines were written into the index. A view can read newer than `stats index` when nothing new arrived.
- **A newer index.** After a downgrade, `stats index` shows `Newer`: the index a newer backsight migrated is left alone, and this one works on a side file (`metrics-v<N>.db`) of its own.

### A gap in the server's daily record

The daily job (`backsight jobs maintain`) writes the server's counts to `metrics/server-daily-*.jsonl` in the state directory. A day with no count, or a line that says the server could not be read, means the job ran while the server was down or slow (each call is cut at 3 seconds), or did not run that day (the PC was off, or `backsight doctor` says the scheduler is stopped).

- Past days come back by themselves: the server still holds its memory counts for 90 days and its token use for 30, and the next job writes the days the record lacks. A gap older than that stays.
- Today's count cannot be made up later: a day without a reading stays marked as missing.
- `backsight jobs maintain --json` shows the step's result (`server_daily`, `memory_docs`, `doctor_history`). `not reached (unreachable)` or `(timeout)`: start the server (`backsight server status`) and run `backsight jobs maintain` again. `no server set up`: run `backsight setup`. `the server cannot list memories by creation day`: the server ignores or does not offer that filter (an older Hindsight); the creation days and sources are recorded once the server is updated.
- The record is read-only for you: do not edit the files. To start it again from nothing, delete the `metrics/` folder (the memory is not touched), then run `backsight stats index rebuild --yes`: it lists the months of the record it would drop from the index.

## The dashboard shows an error page

| What you see | Why | What to do |
|---|---|---|
| `misdirected request` (421) | The page was opened under another address than `127.0.0.1:<port>` or `localhost:<port>`: another host name, another port, or an ssh forward to a different local port. | Open the address `backsight dashboard` printed. Over ssh, use the same port on both ends (see [the dashboard guide](dashboard.md#from-another-pc)). |
| `this page opens only from its own links or the address bar` (403) | The browser says the request comes from another site: a link on another web page (webmail included), or on a page served by another local port. A desktop mail app usually works. | Paste the link in the address bar of a tab, or open it from the terminal. |
| `only GET and HEAD` (405) | A program sent a request that changes something (POST and the like). The dashboard only reads. | Use the pages with a browser; scripts use `backsight stats <view> --json`. |
| "This link has expired." (401) | You are not signed in: the link expired (2 minutes), was already used, the session ended (2 hours without use, or the dashboard was restarted), or you signed in on `127.0.0.1` and then opened `localhost:<port>` (the cookie belongs to one host name). | Run `backsight dashboard link` and open the link it prints, as printed (`127.0.0.1`). |

- `no dashboard is running`: start one with `backsight dashboard`.
- `a dashboard is already running at http://127.0.0.1:<port>/` (exit 20): one runs already; `backsight dashboard link` gives a link to it. A `dashboard.json` left by a dashboard that crashed is replaced on its own at the next start on Linux and Windows. On macOS (built, not tested) it can look alive when its process id was reused by another program: if no dashboard is really running (no browser tab answers at that address, no backsight process), delete `dashboard/dashboard.json` in the state directory (`backsight paths` shows it).
- `the memory text shows only in a page you open, from its link or the address bar` (403), or `the memory text opens only with GET` (405): the text page was reached from another page's script or image, or by a program. Open the memory's page and click "Show text".
- `a dashboard is starting`: wait a few seconds, then `backsight dashboard link`.

## A lock or an unfinished operation

| doctor check | Meaning | What to do |
|---|---|---|
| `maintenance` | An update, backup or restore holds the maintenance lock. | Wait for it. If no backsight command runs, the lock is stale: doctor names the file to remove, and `backsight server start` removes a lock whose process is gone (a lock names its owner's process by its start time and boot, so a reused process id or a clock change does not mislead it; a lock written by an older build is judged by its process's start time against the lock's time, which a clock change can mislead, until it is taken again). |
| `locks` | A stale lock from a command that died. | The next run of that command takes it over. |
| `restore` | A restore did not finish. | Run the command doctor gives: rerun the restore, or put the safety archive back with `backsight restore <safety archive> --no-safety`; when it waits at its purge step or only the start on the API key failed, `backsight server start` finishes it. Do not cancel the operations a stalled purge step names (Hindsight's `DELETE /v1/default/banks/<bank>/operations/<id>`): one a worker is running still writes its document after the cancel, once the queue already looks empty, so a purged document can come back. See [backups-and-restore.md](backups-and-restore.md). |
| `update-incomplete` | An update did not finish. | Run the command doctor gives, usually `backsight update apply`, which resumes it. See [update.md](update.md). |
| `restore-epoch` | The server was restored and this machine has not caught up. Or, as an error naming a bank and a number of documents: purged documents are on the server again and the last reconcile could not purge them again; every send holds meanwhile. | `backsight jobs tick` (the 15-minute job does it); for the error, check `backsight server status` first. |
| `purged-documents` | A purged document is on the server again: an older backsight on another machine, a rollback, or another client unaware of purges appended to its id, and the server recreated it with what it sent; recall can return it until it is purged again. It names the document and its session. A warning while `jobs tick` will purge it (it waits for a queued append, or the tick has not looked yet); an error when it waits for you, or no tick looked for an hour. | For the error: `backsight retain purge-again` (with the `claude-code` provider or a server this machine does not run, `--allow-subscription`). When it says an older client keeps writing to it, update backsight on every machine that writes to the bank first. |
| `pending-restore` | Putting Claude Code's files back (`setup --undo` or `client config restore`) stopped midway: some files are as they were before that run, others not. | Run the command doctor gives: `backsight setup --undo` resumes the undo; `backsight client config restore <run>` finishes the restore (add `--force` if it refuses a file changed since). |
| `pending-restore`: files no longer hold backsight's edits | Something rewrote a Claude Code file backsight edited. | `backsight client config apply` puts the edits back, each file backed up first. |

## Other doctor warnings

| doctor check | What to do |
|---|---|
| `platform` (setup's check): `<os>/<arch> has no server image` | The server runs on linux, macOS or Windows, on amd64 or arm64. On another system, run the server on a machine that is one of those and connect this client to it (`backsight connect`). |
| `compose` (setup's check): Docker Compose v2 is missing | backsight runs the server as a compose project: install the Docker Compose v2 plugin, then `backsight setup --resume`. See [Docker refuses your user](#docker-refuses-your-user). |
| `reference` (information, in setup's checks and in doctor): pieces of an older Hindsight install are wired into Claude Code | Setup asks what to do with them (`retire` unwires them, `keep` leaves them); `backsight setup --undo` puts the old wiring back. doctor says the same and names `backsight client retire`, which unwires them. When it cannot read Claude Code's files, doctor warns. See [install.md](install.md#replacing-an-existing-hindsight-install). |
| `api_port`, `ui_port` (setup's checks): a port is taken | See [A port is taken](#a-port-is-taken). |
| `hook <arg>` (`backsight verify`): a hook failed | One check per hook, named by its argument (`hook session-start`). It fails when the hook exits with an error, prints something that is not JSON, or failed or ran out of time behind the supervisor (doctor shows it). Run `backsight doctor`, then `backsight client install` if its `client` check warns. |
| `transcripts` (information, in setup's checks): how many Claude Code transcripts this PC holds, their size and the oldest's date | Information, not a fault: that is what a backfill can read. See `retention` below for how long Claude Code keeps them. |
| `transcripts` (doctor): unknown transcript records this week | Claude Code wrote record types backsight does not know. A type this version knows is not counted, even when an older version recorded it. A warning when a type is new this week, or when there are at least twice as many as last week and at least 5. Claude Code's transcript format may have changed: check that the types doctor names carry no conversation, then report it (below). |
| `backfill`: paused, or in progress | Information while `jobs tick` sends it (progress as done/total). A warning when it is paused: on its budget, `backsight retain backfill --plan`, then `backsight retain backfill --max-cost <higher>`; for another reason doctor gives, `backsight retain backfill` carries on. It also warns when the backfill state cannot be read. |
| `price` (warning): no price known for the configured model | `backsight stats` shows its tokens without a cost, a backfill or an import is capped by tokens instead of money, and `retain backfill --max-cost` is refused. The binary's table knows only some models ([configuration](configuration.md#llm-the-model-that-extracts-memories)). Set `price_input`, `price_cached` and `price_output` under `[llm]` in `config.toml`, from your provider's pricing page. Information, not a warning, with the `claude-code` and `ollama` providers and with any provider whose `llm.base_url` is this machine, a private or a tailnet address (LM Studio, vLLM), which are not billed per token. |
| `recall` (warning): over 5 % of the recall calls failed in 7 days (checked from 20 calls) | The server did not answer, or failed, some of the recall calls prompts make. `backsight server status` on its host; `backsight stats 7` shows when. See [The server is down](#the-server-is-down). |
| `latency` (warning): the prompt hook's 95th percentile is over 2500 ms in 7 days (checked from 20 recalls) | Recall is slow. Once the last 24 h (20 recalls or more) are back under 2500 ms, it reads info, "improving", until the old days leave the 7-day window. See [Slow recall and GPU acceleration](#slow-recall-and-gpu-acceleration). |
| `gpu` (warning): your own reranker is Text Embeddings Inference, with no `--tokenization-workers` | TEI starts one tokenizer per CPU core, each about 200 MB of RAM: several GB on a machine with many cores, for no faster recall. Add `- --tokenization-workers` and `- "2"` to the `reranker` service's `command` in `compose.override.yaml`, then `docker compose up -d reranker` in the server's directory ([GPU reranker](gpu-reranker.md#nvidia-text-embeddings-inference)). |
| `learning` (warning): memory not learning | In the last 24 hours, sends were tried and the server accepted none. `backsight retain flush` shows why, then `backsight server status`. Information instead when sessions have run but none has ended or settled yet. See [Sessions are not saved](#sessions-are-not-saved). |
| `searches` (warning): injections followed by a search fell by half | Over the week against the week before, at least 10 injections in each: the share of the prompts where recall injected memories and Claude then searched memory (memory_search or memory_read) fell by half, the measure of `backsight stats`' Injections line, not its Searches line (which counts every typed prompt of 40 characters or more). Claude searches less after recall injects memories, which means the instructions stopped working or recall turned noisy. `backsight stats 14` and `backsight why` show what recall injects. |
| `metrics-index` (warning): the local metrics index cannot be read, is not migrated, is on a network folder, skipped lines, or lags | See [The metrics index](#the-metrics-index): `backsight stats index rebuild`, or keep the state directory on a local disk. |
| `update` (information): a release is available, or the last update check failed | A failed check (offline, rate limited) is no fault of the install. `backsight update check` looks again; with a release available, `backsight changelog` shows its notes and `backsight update apply` (in Claude Code: `/backsight:update`) installs it. See [update.md](update.md). |
| `mcp` (`backsight verify`): no MCP handshake, or a memory tool missing | `backsight mcp` did not answer the MCP handshake or did not list every memory tool (the message names the tool). Check doctor's `client` check, run `backsight client install` if it warns, then `backsight verify` again. |
| `round_trip` (`backsight verify`): the store-and-recall round trip failed | The scratch bank could not be made, or nothing was extracted or recalled within the wait: the message says which step. `backsight server llm check` tests the extraction model; `backsight verify --no-round-trip` skips this step. |
| `retention`: Claude Code keeps transcripts 30 days | `backsight client retention` keeps them 3650 days, so backfill and rebuilds can read them. |
| `retention-sweep` (warning): transcripts last written on some days are gone since an earlier daily count | `jobs maintain` counts Claude Code's transcripts once a day by the day each was last written (from the files' dates, never their contents), keeping the first count of each of the last 8 days. The check compares counts of the same Claude Code directory, within the smallest retention in effect since, and warns when at least 20 transcripts, and at least 10 % of those an earlier count had, are gone, the oldest days first (a loss that leaves the oldest days whole is no sweep): Claude Code's retention sweep removed them, most likely run by a session started with its own `--settings` naming a short `cleanupPeriodDays` (a program running Claude Code, see [running Claude Code from another program](harnesses.md#the-transcript-retention-hazard)). Restore `~/.claude/projects` from a backup while one still holds them, keeping the files' dates (`cp -a`, `rsync -a`); the warning goes once they are back (as many as at the earlier count, whatever their dates), or once the counts from before the sweep are older than the 8 kept. Information until the first count, and when the transcripts cannot be read. |
| `server-reach`: the server has not answered for over an hour (and the session banner "⚠️ memory server silent since …") | This PC records when its server last answered: at each recall and at each `backsight jobs tick`. The check says when that was, whether recall is paused (the breaker), how many notes are queued and how many sessions have turns not sent yet (counted from the transcripts by the last tick, sessions still open included). Once the server answers doctor again, the check says so and stops warning. `backsight stats` shows the same record on its `Server` line, without asking the server. Check the server on its host (`backsight server status` there) and the network between the two machines (for a tailnet, `tailscale status`). Nothing is lost meanwhile: sessions stay in Claude Code's transcripts and notes in this PC's queue, and the next tick after the server answers sends them. |
| A prompt takes about 3 s while the server is away (a laptop off the home network, a server address that silently drops packets) | backsight gives a server 3 s to accept the connection, then counts the call as failed; after 3 failed prompts the breaker pauses recall and prompts are no longer delayed. Nothing to fix unless the server should be reachable: see `server-reach` above. |
| One prompt took about 17 s, then recall stopped for a few minutes | The server took the call and did not answer within the recall's 17 s, which happens when its reranker is saturated (a large extraction or import running on a CPU). One such prompt pauses recall for 5 minutes (`network.breaker_pause_min`), even if part of the search answered; a session start whose briefing could not be read in its 5 s counts as one failure of the 3 that pause it otherwise. After the pause, recalls get 8 s until one answers, so a server still stuck costs a prompt 8 s every 5 minutes at most. `backsight server status` on the host shows what it is doing; [slow recall](#slow-recall-and-gpu-acceleration) has the levers when this happens often. |
| `version-skew`: the server runs another Hindsight than this backsight pins (warning when the major or minor version differs, information when only the patch does) | Only on a PC that joined a server. Nothing is refused: hooks keep working and recall goes on. The two sides can read each other's data differently, though, so line them up. On the server's host, `backsight update apply` moves it to its backsight's pin; or update this PC's backsight to the host's version. |
| `split-session` (information): a session continued on two PCs | A transcript copied to this PC and resumed on both PCs: the server held it up to a turn of the other PC, which this copy does not contain. backsight reads the session's document before appending, so this is found whether the other PC continued it before or after this PC's last send; when both PCs send within moments of each other, it is found at the next send. Rather than leave this PC's turns unsent, backsight sent what this PC had not sent yet as the session's next part, numbered after the other PC's. One case is found later: both PCs sent the same part of a document before the server stored either (a session copied before either PC sent it, a project both PCs started in it, or both PCs continuing within moments of each other), and the server kept only the later one, which replaced the other PC's turns there. The PC whose part was replaced reads it again at a tick at least 5 minutes after its send, and sends its missing turns again as the next part, even if the session has no new turn. So nothing is lost unless a part is given up (below); the part both PCs share may be stored twice. That tick waits while the server's queue may still change the document: a queued retain names it or names several documents, the queue is longer than backsight reads (500 operations per status), or the queue cannot be read; the session's other sends go on meanwhile. A document purged meanwhile is never sent again. After a restore of the host, the looks start over against the restored document, and the catch-up may send the whole session again from the PC that did not send its last part, as its transcript holds it, the shared part included. After 24 hours a part still unconfirmed (its document absent with nothing to explain it, never readable, with no original_text to compare, or the queue never clear) is given up at its next look (a tick reads at most 50 documents; the others wait for the next tick): never recreated on the server, it is reported in the tick's log and by doctor's `replace-unconfirmed` warning (see [doctor: a session part was never confirmed](#doctor-a-session-part-was-never-confirmed)), and `backsight verify --live` cannot tell whether that PC's turns are missing once another PC's part follows them. The check names the sessions. Nothing to fix. |
| `scheduler`: entries older than this binary's | `backsight jobs refresh` rewrites them without stopping a running job. |
| `bank-config`: the bank holds an older backsight template | `backsight bank apply` sends this version's (`update apply` and `client install` do it too). |
| `bank-config`: bank settings were changed on the server | Someone edited backsight's keys (the UI, the API). `backsight bank apply --force` puts backsight's values back and overwrites those edits; leave it if you made them on purpose. |
| `bank-config`: an older template, or a change made on the server | backsight has no record of the template it sent. `backsight bank apply` sends this version's, over any edit to its keys. |
| `bank-config` (info): the server's host applies the bank's settings | This PC is a client of a shared server: the bank's settings are the host's backsight's, and this PC never sends its own. Keys that differ only mean the host runs another backsight version. To give the bank a newer template, update backsight on the host, or run `backsight bank apply` there. |
| `backup`: no backup, or the last one is old | `backsight backup create`; check the daily job (`jobs` check). Archives made for another backup key (a previous install's, its identity deleted) do not count: this machine cannot decrypt them; `backsight backup identity import` adds that key if you saved it. |
| `backup-key`: the backup key is not post-quantum | An install made before backsight used post-quantum keys still encrypts its backups to its classic (X25519) key: a future quantum computer could decrypt them, and archives are kept and copied for years. Run `backsight backup identity rotate`: it copies `secrets.toml` to `secrets.toml.bak-<date>`, then makes a post-quantum key for the next backups and keeps the old one beside it to read the older ones. Then save the keys again with `backsight backup identity show`: a copy you saved before holds only the old key. See [backups and restore](backups-and-restore.md#post-quantum-keys). |
| `backup-key`: `backup.recipient` names recipients that are not post-quantum | Your own `age1…` or SSH recipients keep working. To make the backups post-quantum, replace them all with `age1pq1…` recipients (`age-keygen` 1.4 or later makes one; SSH keys have no post-quantum form): age cannot encrypt one archive to both kinds, so a list mixing them is refused. |
| `backup-key` (error): `backup.recipient` mixes post-quantum and classic recipients | Every backup is refused: age cannot encrypt one archive to both kinds. Keep only the `age1pq1…` recipients, or only the classic ones until every holder has a post-quantum key. |
| `backup-key`: `backup_identity` cannot be read | `secrets.toml`'s backup key is damaged: backups fail. Put the copy you saved back with `backsight backup identity import --force`. |
| `backup` (info): backups are made on the server's host | This PC is a client of a shared server: its memory lives on the server, and the server's host backs it up (`backsight backup create` there; this PC refuses it). Archives this PC made before it joined, of its own server, stay where they are. |
| `binary`: not self-verified, or does not match its release | Reinstall the release with `install.sh`, then `backsight client install`. |
| `config`: unknown key or invalid value | Correct the key doctor names in `config.toml`. Unknown keys are refused, not ignored. |
| `config`: secrets file readable by others | `chmod 600` on the file doctor names. On Windows, run the `icacls` command doctor's fix gives, in PowerShell (not cmd.exe or Git Bash): it leaves the file to you, SYSTEM and Administrators. |
| `disk`: low free space | Free space where doctor says: the queues, backups and the server's database grow there. |
| `untagged`: memories without a project tag | A server-side problem: report it (below). |
| `noise-transverse`: over 20 % of the transverse pool's observations name another project | New sessions go to the right project. Older ones, while the pool still holds a live fact from a subagent report: `backsight forget --project <transverse alias> --source subagent --plan`, then decide, or leave them. Once none is left, what remains was learnt in conversations started from that directory: `backsight retain reattribute --plan` shows what it would move to its repository (the daily `jobs maintain` runs it), or leave them. |
| `noise-transverse`: growing (its share is 5 points and 3 observations or more above last week's, in a pool of 50 or more) | Something files work in the transverse pool again. `backsight retain reattribute --plan` shows what today's rules would move; the `attribution` check shows how often turns would be filed elsewhere. |
| `reattribution`: sessions mix projects in their documents, or the daily re-attribution does not run | An older version sent a session that moved between repositories as one document. `backsight retain reattribute --plan` lists them with the cost of sending them again per project; `--answer resend=yes` does it, `--answer resend=no` keeps them (the check then only informs). The daily job moves in place, with no extraction, every document that belongs whole to another project, after a backup it verified; when it cannot (backups off, a remote server, a backup that did not verify, the `claude-code` provider), the check says why and `backsight retain reattribute` does it by hand. |
| `noise-headless`: headless (SDK) sessions were sent before they were skipped | `backsight forget --project <project> --plan` for each project doctor names, once the plan shows nothing else worth keeping. |
| `noise-subagent` (info): the share of raw facts that came from subagent reports | Information, not a fault. If one project's subagent reports drown its memories: `backsight forget --project <project> --source subagent --plan`, then decide. |
| `attribution` (info): how often the path rule would file a turn elsewhere | Information, not a fault. Subagent reports already follow the repository their work is in; for the main conversation the rule only records what it would have done, and this check shows how often that differs. |
| `own-owners` (info): the remote owners whose repositories count as yours | Learnt from repositories you committed to and started a recorded session in. One that is not yours (a project you only contributed to): `projects.deny_owners = ["<host/owner>"]` in `config.toml`. |
| `remotes`: two repositories share a project name | Their memories mix in one pool. Give one of them its own name: `project = "<another name>"` in a `.backsight.toml` at its root, left untracked (listed in `.git/info/exclude`): a file git tracks is not trusted for `project`. A remote no session used in the last 7 days is ignored, and a name every session took from an explicit `.backsight.toml` `project` key is not warned: that is a rename (the old name kept) or a pool you share on purpose. |
| `backsight-toml` (info): a `.backsight.toml` tracked by git sets `project` or `related` | Those two keys are ignored: a repository you clone could otherwise choose the project your sessions are stored under, or pull other projects' memories into its sessions. `retain = false` still applies. If the file is yours: `git rm --cached .backsight.toml`, add `.backsight.toml` to `.git/info/exclude` and commit the removal; the file stays on disk, untracked, and applies again. doctor looks at its own directory and at running sessions'. |
| `notes` (info): notes stored in the last 7 days | Information, not a fault: Claude stores facts without asking. Review them with `backsight memory notes` (`--project transverse` for the ones that reach every project); remove a wrong one with `backsight forget`. |
| `transverse-keyword` (warn): documents tagged `project:transverse` | An older replay of a `memory_store` call that named `transverse` kept the word as a project, which a pool recall never searches. Run `backsight retain reattribute`: it re-tags them to the canonical alias in place (the daily `jobs maintain` does it too). Notes of real projects are never moved. |
| `feedback-journal`: cannot append to the journal | The record of which memories were shown to Claude and which it used is lost until it can be written; hooks and recall go on. Make the folder doctor names, and its files, writable by your user, and check free space there. |
| `feedback-journal` (warn): feedback off with `recall.briefing_ab` on | The comparison of the two briefings reads the record feedback keeps, so with `feedback.enabled = false` it records nothing, while the server's LLM keeps rewriting the pages it compares. Set `feedback.enabled = true`, or `recall.briefing_ab = false`. |
| `feedback-journal`: above 200 MB | The month files in the folder doctor names are the history the counts are rebuilt from: moving or deleting one drops the counts it held at the next `jobs tick` (`backsight backup` does not save them). Keep them; remove the oldest only if losing those counts is acceptable. |
| `feedback-ledger`: not built yet | `ledger.db`, the local database of per-memory counts, is built from the journal by the 15-minute `jobs tick` (the first one after an update in progress, when one is). Nothing is wrong until a tick has run: recall reads the copy in `ledger.json` meanwhile. Run `backsight jobs tick` to build it now; its output says why if it cannot. |
| `feedback-ledger`: folded up to a time, long before the newest journal event | The ticks are not folding the journal into `ledger.db`. Run `backsight jobs tick`: its output says why if it cannot; the `jobs` check says whether the scheduler runs it. |
| `feedback-ledger`: `ledger.db` cannot be written in the feedback folder | The ticks fold nothing new until it can; recall reads the last copy of the counts, `ledger.json`, meanwhile. Make the folder doctor names and its files writable by your user, and check the free space there. |
| `feedback-ledger`: `ledger.db` is in use by another process | A fold or a rebuild holds it for a moment, so doctor could not read it. Run `backsight doctor` again. If it stays in use, a backsight process is stuck (`jobs tick` or `feedback rebuild`): end it. |
| `feedback-ledger`: the ledger failed N times in 24 h, mostly a reason | Reads that fail fall back to `ledger.json`, then to no learned ranking; a fold or an export that fails leaves the counts behind. The reason names what failed most: reads of a database in use, of an unreadable database, of a database of another version, or of `ledger.json` as well; writes of `ledger.json`; or updates of the database. `backsight feedback rebuild` recreates the database from the journal. When updates of the database or writes of `ledger.json` fail because the feedback folder cannot be written, the rebuild fails too: see the row "`ledger.db` cannot be written in the feedback folder". |
| `feedback-ledger`: `ledger.db` is damaged, or written by a newer version | A damaged `ledger.db` is set aside as `ledger.db.corrupt` (replacing an older one), at most once a day, and the next `jobs tick` builds a fresh one from the journal; within that day the tick settles nothing. One written by a newer version stays as it is: this version keeps its own `ledger-v<n>.db` beside it, which `jobs maintain` removes once the newer version runs again. `backsight feedback rebuild` recreates the database from the journal at any time. |
| `update apply` warning: the feedback ledger was not migrated | The new version's database could not be migrated or built after the update (in use, a disk error); the update itself is kept. The next `jobs tick` migrates or builds it. While an update is being applied the tick waits for it, and `backsight feedback rebuild` exits 20: run it again once the update is done. |
| `feedback-shared`: the other machines' counts not fetched for more than a day | The 15-minute `jobs tick` fetches them every 6 hours while the server answers. Run `backsight jobs tick`: its output says why if it cannot; the `jobs` check says whether the scheduler runs it. Until then recall uses the counts fetched last. `share_ledger = false` in `[feedback]` stops sharing. |
| `states-check` (warning): N state memories GitHub contradicts, more than the 20 a run retires: none retired | By default (`states_check = "retire"` in `[feedback]`), the 15-minute `jobs tick` retires at most 20 memories per check; a check that finds more retires none, as a safeguard against a mistaken mass retirement. Read the list with `backsight memory states`, then retire them with `backsight memory states --retire` (each reversible with `backsight forget --restore <id>`), or `backsight forget <id>` one by one. |
| `states-check` (warning): the last check retired N of M state memories GitHub contradicts, then failed | The server refused a retirement part way (it was down or restarting): the memories retired stay retired, the others are still live. The next `jobs tick` check (within 6 hours) tries again; to retire them now, run `backsight memory states --retire`. If it keeps failing, `backsight doctor` shows whether the server answers. |
| `states-check` (info): skipped, the gh CLI is not installed or not logged in | The check of the state and plan memories against GitHub needs the `gh` CLI, logged in: install it from https://cli.github.com and run `gh auth login`. Without it nothing is checked and nothing is retired; the rest of backsight works the same. `states_check = "off"` in `[feedback]` turns the check off. |
| `states-check` (info): state and plan memories GitHub contradicts, listed and not retired | `states_check = "list"` in `[feedback]` checks and lists only. `backsight memory states` shows each memory with GitHub's answer and its `backsight forget <id>` command; `backsight memory states --retire` retires them. A memory that also holds a decision, convention or pitfall is listed for review and never retired by the check. |
| `states-check` (info): N plan memories GitHub says are done: listed, never retired automatically | The check retires state memories only: a plan whose pull requests, issues or releases GitHub says are all done is listed for you. Read them with `backsight memory states`; `backsight memory states --retire` retires them (each reversible with `backsight forget --restore <id>`), or `backsight forget <id>` one by one. |
| `states-check` (info): the briefing pages' open items were not checked | The check could not list the briefing pages from the server (it was down, restarting or slow); the memories' verdicts of that check stand. Until the next check (within 6 hours, or at the first `jobs tick` after a page refreshes) the pages' open items read as not yet checked. If it keeps coming back, `backsight doctor` shows whether the server answers. |
| `machines-share` (warning): this PC's daily figures have not reached the server for N h (the server refused or did not answer, the figures could not be computed, or the document is too large) | The 15-minute `jobs tick` sends the daily figures once a UTC day while the server answers, and tries again an hour after a failure. Run `backsight jobs tick`: its line names the cause (`server`, `compute`, `too_large`) and says `daily figures sent` once it works. The line `daily figures: nothing to share yet` is normal on a new PC. `share_ledger = false` in `[feedback]` stops sharing. |
| The `jobs tick` line `other PCs' daily figures not fetched (server)`, `(budget)` or `(cache)` | The tick could not fetch the other PCs' daily figures, and keeps the ones fetched last (`--machines all` goes on with them): `server`: the server did not answer or refused the listing of its control bank; `budget`: the fetch ran out of its 30 seconds (a slow server, or one the shared counts' step already found failing in this tick); `cache`: `metrics/machines.json` in the state directory could not be written (disk full, or a permission). The next tick, 15 minutes later, tries again. Run `backsight jobs tick` once the server answers or after freeing the disk: the line then says `daily figures of N other PC(s) fetched`. A PC whose figures never come stays out of `--machines all`; `share_ledger = false` in `[feedback]` stops the fetch. |
| `machines-share` (warning): this PC's daily figures have not been sent for N h: the activity index never finishes catching up | The figures wait for the activity index, which does not open while an update is being applied, or is not caught up. Run `backsight stats index rebuild`, then `backsight jobs tick`. |
| `reference-server` (info): the old Hindsight server can be stopped | Shown once `backsight backup verify` passed on backsight's newest backup within the last 7 days. Run the stop command doctor gives: the old server's data is kept, and its start command brings it back. See [install.md](install.md#replacing-an-existing-hindsight-install). |
| `docker` (info): not used by the native runtime | On the [native runtime](native-runtime.md) doctor does not ask Docker: the server runs as your user's systemd units (on Windows, under backsight's supervisor). |
| `web-ui` (info): none on the native runtime | The native runtime runs Hindsight's API without its web UI: doctor and the `backsight` commands cover what you need. `backsight server runtime switch docker` brings the web UI back. |
| `native-unit`: a native unit is not active, or not installed | `backsight-db.service` or `backsight-server.service` (`<server.project>-…`) is stopped, failed or restarting. `backsight server start`; if it fails, `journalctl --user -u backsight-db.service -u backsight-server.service` says why, and [The native server does not start](#the-native-server-does-not-start) covers the database's refusals. A unit whose file is gone: `backsight server install` writes it again. |
| `native-fsync`: fsync is not on, or could not be read | The database must run with `fsync` on, or an OS crash could corrupt it. Off: `backsight server stop`, remove the drop-in that changes it (`systemctl --user cat backsight-db.service` shows it), then `backsight server render` and `backsight server start`, which checks it again. Could not be read: the database does not answer; see `native-unit`. On Windows, where the supervisor runs the database with the command line in `supervise.json`: `backsight server render`, then `backsight server start`; could not be read, see `supervisor`. |
| `native-identity`: the native database is missing, empty, another one, or unrecorded | The next start would be refused: see [The native server does not start](#the-native-server-does-not-start) for each case. `backsight restore <archive>` puts your memory back without deleting what is there. |
| `native-stray`: a postgres runs on the native database outside its unit | A postgres started by hand, or left by an interrupted command, holds the database. `backsight server start` runs the unit's check, which stops it (never adopting it) and starts the unit's own; if the start fails, stop the pid doctor names (`kill -INT <pid>`). On Windows, a `postgres.exe` of `server\native\pg` outside the supervisor: `backsight server start` runs the supervisor's check, which stops it; if the start fails, `taskkill /F /PID <pid>`. |
| `native-linger`: linger is off | Without lingering, systemd stops your units at logout and starts none at boot, so the memory server is down whenever you are logged out. `loginctl enable-linger` (some systems need `sudo loginctl enable-linger $USER`). A warning when doctor could not read it. |
| `native-home`: the native `home/` is not 0700 | It holds the database: other users of the machine could read your memory. `chmod 700` on the directory doctor names. On Windows, where another account can read it: run the `icacls` command doctor gives, in PowerShell. |
| `native-venv`: the venv differs from the lock | The server's Python environment does not hold the packages, at the versions, this backsight's lock names (doctor reads their `.dist-info` names). When the server runs another venv than this backsight's, the fix follows their order: `backsight server upgrade` when this backsight's is the newer, `backsight update apply` when the server's is, `backsight server upgrade --allow-unordered` when this backsight cannot order them (a venv from a newer backsight's lock). When it is this backsight's own venv, changed since it was built (a package installed into it by hand): `backsight server stop`, remove its `.backsight-complete` mark, then `backsight server install` builds it again from the lock. |
| `native-task`: the scheduled task is not registered, or disabled | Windows. `\backsight\server` (`\<server.project>\server`) starts the native server at your logon and every 5 minutes. Not registered: `backsight server start` registers it. Disabled (info): `backsight server stop` disabled it, and `backsight server start` enables it again. Info, with no task, when Task Scheduler refused it at setup (`server.start_on_session = true`): each Claude Code session starts the server instead. |
| `supervisor`: the native server's supervisor does not answer, or needs a restart | Windows. The supervisor runs the database and the API and answers on a pipe of your own. Not answering: `backsight server start`; if the server does not come up, `<project>-supervisor.log` in the `logs` directory of backsight's state directory says why. Not answering after a refusal: the last supervisor's reason is shown (see [The native server does not start](#the-native-server-does-not-start)). Stopped by `backsight server stop` (info): nothing to do. "the supervisor's control channel refuses this process": a supervisor started from an elevated terminal runs; stop it from an elevated terminal (`backsight server stop`), then `backsight server start` from a normal one. Another protocol (a warning after an update): `backsight server stop`, then `backsight server start`. An older backsight (info): it runs the newer one from its next restart. A database or API that is not running names their logs, `<project>-db.log` and `<project>-api.log`. |
| `native-dlls`: the VC++ runtime DLLs differ from `dlls.json` | Windows. Postgres and the API load the VC++ runtime from copies backsight made in three places (the copied Postgres's `bin\`, pg0's `bin\` and onnxruntime's `capi\`), checked against `dlls.json` under the native directory. One missing or changed: `backsight server stop`, delete the venv's `.backsight-complete` mark doctor names, then `backsight server install` builds the venv again and copies them. |
| `native-private`: another account can read the data, the config or a secret file | Windows. backsight's data directory, its config directory, `secrets.toml` and `server.env` must be readable by you, SYSTEM and Administrators only. Run the `icacls` command doctor gives, in PowerShell, on the path it names: it removes the inherited entries and the other readers' own, and grants those three alone, by SID. A warning when doctor could not read a DACL. |
| `git-bash`: Claude Code may not find Git Bash | Windows. Claude Code on Windows uses PowerShell as its main shell and runs hooks in Git Bash only when it finds one; otherwise backsight's hooks run in PowerShell, where SessionStart gets no environment file, so the commands Claude runs get no `BACKSIGHT_PROJECT` or `BACKSIGHT_SESSION` (the CLI then names the project from the directory it runs in). Doctor counts Git Bash as found only when `CLAUDE_CODE_GIT_BASH_PATH` names an existing `bash.exe` (Git's `bin\bash.exe`; `git-bash.exe`, the terminal launcher, is a warning) or Git for Windows is in `%ProgramFiles%\Git` or `%LOCALAPPDATA%\Programs\Git`. Run the PowerShell command its fix gives (`[Environment]::SetEnvironmentVariable('CLAUDE_CODE_GIT_BASH_PATH', '<Git>\bin\bash.exe', 'User')`, with the `bash.exe` beside the `git.exe` on your `PATH` when there is one), or install Git for Windows, then restart Claude Code from a new terminal. |
| `codex`: Codex is missing or older than 0.167.0 | Shown once backsight is wired into Codex (`backsight client install --codex`), like every `codex-…` check below. backsight needs Codex 0.167.0 or newer, with `codex` on your `PATH`: `npm install -g @openai/codex@latest`. While the command cannot run, the checks that ask it say they were skipped. |
| `codex-plugins`: backsight's plugins are not installed, or are disabled, in Codex | backsight wires Codex with two plugins, `backsight@backsight` (the memory tools and the skills) and `backsight-hooks@backsight` (the hooks); `codex plugin list` shows both. Run `backsight client install --codex`: it adds the missing or disabled one again. |
| `codex-drift`: Codex wiring drifted | The plugins Codex has are not this binary's (an update that did not finish, files edited in `<data>/codex-marketplace/`), or the shim points elsewhere. Run `backsight client install --codex`. A missing shim is an error: nothing of backsight's can start in Codex. |
| `codex-hooks`: Codex runs none of backsight's hooks | Codex runs a hook only once you trust it: open Codex and trust backsight's hooks in the review it shows at start (or `/hooks`, or the app's Settings); an update that changes them asks again. doctor warns while a hook has no trust recorded in Codex's `config.toml`, and fails when the latest Codex session (started at least 10 minutes ago, since Codex was wired) ran no SessionStart hook, trusted or not, or when Codex's hooks are turned off (`hooks = false` under `[features]`). Fix it in `/hooks`, then start a new session. When Codex was wired by an earlier version, which recorded no wiring time, whether the hooks run is not judged (information): `backsight client install --codex` records it. |
| `codex-tools`: the memory server does not declare what Codex needs | Codex runs `memory_store` and `memory_credit` without asking only when they declare they destroy nothing and reach nothing outside; without that it asks each time, and `codex exec` refuses them. Update backsight (`backsight update apply`), then run `backsight client install --codex`. |
| `codex-rollouts`: unknown Codex rollout records | Information while the same record types come back week after week; a warning when a new type appears or their number doubles: Codex's conversation format may have changed. Those records are left out of what is sent, the rest of each conversation is sent. Check that they carry no conversation, then report it (`backsight report`). |
| `codex-memories`: Codex's own memories are on | Two memories would answer the same questions, both costing tokens at each session. `backsight client codex-memories off` turns Codex's off (a copy of its `config.toml` is kept; `backsight client codex-memories on` turns them on again). When a profile or a command-line flag turns them on, turn them off there. |
| `codex-mcp-name`: Codex has another MCP server named `backsight` | Under Codex, backsight's memory server is named `backsight` (its tools are `mcp__backsight__memory_search` and the like). Another server of that name would have tools named as backsight's, and backsight's hooks would take its calls for memory calls. Rename or remove that server (`codex mcp remove backsight`, or its `[mcp_servers.backsight]` table in `config.toml`). |
| `codex-shim`: the program behind the shim is not the one recorded | Codex trusts backsight's hooks by their declaration, not by the program the shim runs: one replaced since runs at every hook without a new review. If you replaced it yourself (an update, a build of your own), `backsight client install --codex` records it; otherwise find out what changed it. Information when nothing was recorded yet (wired by an earlier version). |
| `shim-copies`: earlier copies of the shim still run | Windows, info. An update renamed the running `current.exe` to `current.exe.old-<n>` (Windows cannot replace a program that runs); Claude Code sessions or the supervisor started before the update still run those copies. Nothing to do: the next `backsight update apply` or `backsight client install` deletes the copies nothing runs any more. Restarting Claude Code releases them sooner. |
| `path-length`: the venv path is too long | Windows. As setup's `path-length` check: the server's Python environment sits too deep for Windows' path limit. Move backsight to a short `BACKSIGHT_HOME` (back up first: `backsight backup create`). |
| `native-refused` (info): a database a restore refused is kept | `backsight restore` moved the database a start refused aside, to `hindsight.refused-<Unix time>`, and never deletes it. doctor lists each one (one line per directory) with the command that deletes it in its detail, never as its fix: run it yourself once you no longer need that database. |
| `runtime-switch`: a runtime switch was cut off | `backsight server runtime switch <runtime>` was killed part way (a crash, a power cut). Run the same command doctor names: it first puts the runtime switched from back, then switches. See [the native runtime](native-runtime.md). |
| `runtime-switch` (info): the last switch, and the other runtime's server kept since | After a switch, the runtime switched from keeps its server and data until you delete them; doctor names what `backsight server runtime clean` would delete (the whole of it: on native the database, the Python environments and the models) and, for a day, the size the switch measured; after that `backsight doctor --json` measures it again (it can take seconds) and the plain `doctor` leaves the size out (`backsight server runtime clean --plan` shows it). Run it once the memory works on the new runtime; backups are kept. |

## Reporting a problem

```sh
backsight report
```

`report` builds a diagnostic: versions, the doctor report, local counts and recent backsight errors. It is redacted: no memory text, prompt, transcript, secret or server answer; your home directory, user name, machine name, bank, the host of a server on another machine (backsight's or the reference one), git remotes, project names and backsight's directories are replaced by placeholders. So is where your machines live: private, CGNAT, link-local and ULA addresses show as `<lan-ip>`, hosts under `.local`, `.lan`, `.home.arpa` or `.internal` as `<lan-host>`, and the user part of a URL as `<user>`; loopback and public addresses stay. A git remote is hidden in every form an error quotes it: whole, as `host:owner/repo`, without its host, and its owner alone. Project names are every one this machine knows: the bank's project tags (when the server answers), the projects of local sessions, cursors and telemetry, the names `.backsight.toml` files give, and the transverse aliases; names everyone's install shares (`.claude`, `backsight`) stay. A name under 4 characters is hidden as a path segment, after `project:` or `--project`, and in the doctor check that lists it, not as an ordinary word. It prints:

- a link that searches existing GitHub issues for the same error;
- a link that opens a new issue with a title and a summary filled in;
- the full diagnostic to paste into it.

It sends nothing. Read the diagnostic, then decide whether to file it. Security problems go through GitHub's private vulnerability reporting instead, see [SECURITY.md](https://github.com/Barben360/backsight/blob/main/SECURITY.md).
