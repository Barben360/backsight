# The native runtime

backsight runs its memory server in Docker by default. The native runtime runs the same server without Docker: Hindsight from PyPI, on [pg0](https://pypi.org/project/pg0-embedded/)'s PostgreSQL with pgvector, as two systemd user units of your own user on Linux. On Windows, where it is the default, a scheduled task of your own and backsight's supervisor run the same server: [backsight on Windows](windows.md) covers what differs there. This page says what it is, what it lacks and how to set it up. Words you may not know are in the [glossary](glossary.md).

## What it is

- `backsight-db.service` runs the database: the PostgreSQL that pg0 ships, started directly by systemd, listening on `127.0.0.1` only.
- `backsight-server.service` runs Hindsight's API (`hindsight-api`) from a Python virtual environment, on `127.0.0.1:<the API port>` (8888 by default). It needs the database unit and stops with it.

The units are named after `server.project` (`<project>-db.service`, `<project>-server.service`) and live beside backsight's job timers in your user's systemd directory (`~/.config/systemd/user`). backsight writes, enables, starts, stops and disables them; you never edit them. Everything else lives under backsight's data directory, in `server/native` (`<server.compose_dir>/native`).

## What it lacks

- **No web UI.** The native runtime runs Hindsight's API, not its control plane; doctor and the `backsight` commands cover what you need.
- **This PC only.** The server listens on `127.0.0.1`: `backsight server expose --private` is refused, and so is `setup --role server` (a server-only host exists to serve other PCs). Use the docker runtime for a [shared memory](several-pcs.md).
- **Linux x86_64 and Windows x86_64 only.** Other platforms are refused at every way in. Not tested on WSL. On Windows a scheduled task and backsight's own supervisor run the server instead of systemd units: [backsight on Windows](windows.md).
- **Another PostgreSQL build.** pg0 ships PostgreSQL 18.7 with pgvector 0.8.7, where the Docker image runs 18.6 with 0.8.7: the dump format is the same, and backups restore across both ([backups and restore](backups-and-restore.md)). On Linux the database uses the `C.UTF-8` locale (on Windows, pg0 creates it with your own): case-insensitive matching and text search handle accented letters (`École` matches `école`), and its sort order never changes with a system update. That order is by code point (`Zoé` before `apple`), where the Docker image sorts by language: only the order of listed text differs after a switch. On Linux backsight unpacks that PostgreSQL from pg0 and creates the database itself, without starting pg0: pg0's start puts the libraries it ships on the search path of `/bin/sh`, which then stops working where it is bash built with readline 8.3 (Arch Linux and distributions based on it).

## What it needs

On Linux:

- **A systemd user session**, reached from a login session of your user (an ssh login, not `su` or `sudo`): the server runs as your user's units. A container without systemd cannot run it.
- **Lingering** on for your user, so the units run while you are logged out and start at boot: `loginctl enable-linger` (once; no `sudo` needed on most distributions). Setup checks it and stops until it is on.
- About **3.5 GB of free disk**: Python, the virtual environment, the models and the first months of data.
- No Docker.

On Windows: 3.5 GB of free disk, a short enough path, Task Scheduler and `conhost.exe --headless`, no administrator rights ([setup on Windows](windows.md#set-it-up)).

## Set it up

```sh
backsight setup --runtime native
```

Setup asks its usual questions; `--runtime native` is the `runtime` answer (`--answer runtime=native` is the same, and `backsight setup --resume` keeps it). Its pre-flight then checks the platform, the user session, lingering, the API port and the disk instead of Docker. The server step downloads uv, Python, Hindsight's packages (each checked against the hash this release pins) and the models, then creates the database, records its identity and starts both units. Without `--runtime`, setup installs on Docker, as before, except on Windows x86_64, where native is the default.

An install already on Docker keeps its runtime: `setup --runtime native` over it is refused, since its memory is in Docker's database. Moving an existing install from one runtime to the other is `backsight server runtime switch`, which takes a verified backup in one and restores it into the other ([below](#switch-runtimes)).

## Where it keeps its files

Under `server/native` in backsight's data directory (on Windows the layout differs a little: [what runs on your PC](windows.md#what-runs-on-your-pc)):

| Path | What |
|---|---|
| `uv/<version>/uv` | The pinned [uv](https://github.com/astral-sh/uv), checked against its sha256. It is never taken from your `PATH`. |
| `python/` | The pinned Python (3.11), installed by uv. |
| `venv/<Hindsight version>-<lock hash>/` | Hindsight's virtual environment, one per locked set of packages, so an upgrade installs beside the running one. |
| `home/` | The units' `HOME` (mode 0700): the database and PostgreSQL in `home/.pg0`, where pg0 keeps them (`instances/hindsight/data`, `installation/<PostgreSQL version>/`). An upgrade to a new PostgreSQL minor release unpacks it beside the previous one, runs the same database on it (no dump and restore), and removes the previous one once it passed ([upgrades](#upgrades)). |
| `hf/` | The embedding and reranking models (`HF_HOME`). |
| `server.env` | The server's environment, its keys included (mode 0600). The units read it; no key is ever on a command line or in a unit file. |
| `identity` | The identifier of the database backsight created or restored (mode 0600). |
| `postgres-maintained` | The PostgreSQL the database was created on or last brought up to ([upgrades](#upgrades)). |

## Logs and state

```sh
backsight server status
journalctl --user -u backsight-server.service
journalctl --user -u backsight-db.service
```

On Windows the logs are files: `<project>-supervisor.log`, `<project>-db.log` and `<project>-api.log` in the state directory's `logs` ([logs](windows.md#logs)).

`backsight server start` and `backsight server stop` start, and stop and disable, both units (on Windows, enable and disable the scheduled task). The units carry none of your shell's Python, uv, Hugging Face or PostgreSQL client variables, and the server reads no `.env` file: what you set for your own projects does not reach the server.

## Upgrades

`backsight server upgrade` (which `backsight update apply` runs) installs the new virtual environment beside the running one, takes a verified safety backup, then restarts the server on the new one, and rolls back to the safety backup on any failure, as on Docker.

A native version is the Hindsight release followed by its lock's hash (`1.3.1-f41653d2324e`). A release of backsight that changes only Python packages or PostgreSQL keeps the Hindsight release and brings a new lock. Each backsight knows every lock released before its own, in order, so the upgrade moves to the newer lock by itself, `update.auto_apply` included, and refuses to go back to an older one. Only a lock it does not know, one from a newer backsight, cannot be ordered: `--allow-unordered` then deploys this backsight's own.

When the upgrade brings a new PostgreSQL minor release, the database keeps its files: same major version, no dump and restore. A database last run on a PostgreSQL before 18.7 (every native install before backsight's move to PostgreSQL 18.7) is brought up to it once, during the upgrade, after the database starts on the new PostgreSQL and before the server does (on Windows the supervisor starts both together: the server then waits on each index while it is rebuilt), while every client holds its sends:

- a `REINDEX` of the indexes the 18.2 to 18.7 release notes ask to rebuild: every GIN index (Hindsight's text search ones among them), GiST `gist_trgm_ops`, btree on `bpchar`, `btree_gist`'s and `ltree`'s, should the schema have any. A plain `REINDEX`, one index at a time: no client writes meanwhile, so it needs none of `CONCURRENTLY`'s slower double build, and leaves no half-built copy behind;
- an `ANALYZE` (18.6: a GIN index built in parallel could leave its table's row estimate wrong);
- `ALTER EXTENSION vector UPDATE`, to the pgvector the new PostgreSQL ships (0.8.5 to 0.8.7); this one at every upgrade that brings a newer pgvector.

Each statement stops after 30 minutes. The upgrade's output has a `postgres` step, and its `--json` a `postgres` object, with what was rebuilt. Once the upgrade passed, `postgres-maintained` records the PostgreSQL the database was brought up to, so it never runs again for it; a database backsight creates is recorded from the start. When it fails, the upgrade fails at its start step and rolls back: the verified safety backup is restored into a new database (whose indexes are built afresh) and the previous version runs. Every rollback removes `postgres-maintained`, since the previous backsight may run an older PostgreSQL on the database: the next upgrade runs it again. An older backsight installed by hand after a successful upgrade is not covered: remove `postgres-maintained` yourself before upgrading again, so the rebuild runs.

Once the upgrade passed, the PostgreSQL installation the server ran before is removed (only directories named after a PostgreSQL version): the server, a rollback's restore and every tool run the new one. An upgrade that rolls back keeps it, since `update apply` then puts the previous backsight back, which runs its own. A removal that fails is a warning, not a failure.

## The guards

The database never starts on the wrong data. Before each start, from backsight, at boot or when systemd restarts it, the database unit runs `backsight server native-check` (on Windows the supervisor runs it, before it starts the database): it refuses a database that is missing, empty, or another one than the identity recorded, and stops a PostgreSQL running on the database's files outside the unit, never adopting it. After each start, backsight checks that `fsync` is on and stops both units when it is not. backsight creates a database only when it installs the server, never at a plain start, so a lost database is never silently replaced by an empty memory. Each refusal names what to do ([troubleshooting](troubleshooting.md#the-native-server-does-not-start)); `backsight restore <archive>` works after every one of them.

Uninstalling removes backsight, and with it that guard: `backsight uninstall` therefore stops and disables both units even when it keeps the server, its data left in place; `--delete-data` stops and disables them before removing anything. On Windows it stops the supervisor and deletes its scheduled task instead. Backups are never deleted.

## Switch runtimes

```sh
backsight server runtime switch native --plan
backsight server runtime switch native
backsight server runtime switch docker
```

Not on Windows in this release: Docker on Windows is untested, so the switch is refused there, both ways.

The switch moves the memory of this install to the other runtime, either way, with nothing for your clients to do: the server keeps its URL, its API key and its server id, and no restore epoch is written (the target holds exactly what the source held).

What it checks first, before anything stops: that the source runs the Hindsight release this backsight installs on the target (otherwise `backsight server upgrade` comes first: a switch never upgrades); for native, the platform, the systemd user session, lingering, 3.5 GB of disk and the shim the database unit runs before every start (`<data>/bin/current server native-check`: one missing or pointing at a removed binary is installed again, after your go; one that runs a backsight older than the native runtime is refused: run this backsight's `client install` first); for Docker, Docker and Compose. Then it downloads what the target runs (uv, Python, the virtual environment and the models; or the images). A refusal or a failed download changes nothing. `--plan` stops there and lists the steps. Under the maintenance lock, before anything stops, it reads `config.toml` and `secrets.toml` again: when either changed during the downloads, it stops there, nothing changed, and its rerun checks them again.

Then, under the maintenance lock (hooks queue their sends, jobs wait):

1. It recalls up to 20 of the bank's most recent memories, each by its own text, and keeps their top 10.
2. It stops the source's API, its database still running, so nothing is written after the backup; backs it up (an ordinary archive in your backups directory) and verifies the archive in a throwaway database of the **target** runtime.
3. It stops the source. Its data stays where it is.
4. It writes the target's files with the same secrets and API port, starts the target's database alone and restores the archive into it (on native, it records the database's identity).
5. **The gate**: it compares the target's data with the source's, exactly: each table's rows and a hash of its keys, the bank list and the control documents (the server id, the restore epoch, the feedback ledgers). Any difference fails the switch.
6. It starts the target, waits for health and recalls the same memories again: it reports the overlap of the top 10 (`overlap@10`) beyond near-ties, the raw one and how many near-tie swaps it counted, for instance `20 probes: overlap@10 1.00 beyond near-ties (raw 0.79, 31 near-tie swaps)`.
7. Only then it writes `server.runtime` to `config.toml`.

**Recall may differ slightly**, and that is a warning, never a failure. Both runtimes run the same models, but Docker's reranker runs on PyTorch and native's on ONNX: on identical data (the gate proved it), their scores differ by about 0.001, and memories whose scores nearly tie at the 10th place can swap across it. The two numbers:

- **raw**: the share of each memory's top 10 before the switch that is in its top 10 after, averaged over the memories. Near-tie swaps lower it on a healthy switch.
- **beyond near-ties**: the same, but a memory the target ranks just past the 10th place also counts as found when its score is within 0.01 of the target's 10th score. This one is the switch's verdict: below 0.9 the switch warns. `backsight stats` and doctor show it; `logs/runtime-switch.jsonl` keeps both.

**A failure, or Ctrl-C**, anywhere from step 2 to step 7 stops the target (native: its units disabled) and starts the source as it was; `config.toml` is unchanged and the backup is kept; the command exits 20 naming the step. If the switch is killed outright (a crash, a power cut), doctor reports it, and running the same `backsight server runtime switch <runtime>` again first puts the source back, then switches. Either way, one runtime only is left to start at boot. A rollback that itself fails says what to run (`backsight server start`, and how to stop the target).

`backsight stats` shows the runtime and the last switch; each passed switch is also a line in `logs/runtime-switch.jsonl` under backsight's state directory.

### Clean up after a switch

The runtime you switched from keeps its data (the Docker volumes, or `server/native`), so switching back stays possible: a switch back restores the current memory over it, never the old one. Once you are happy with the new runtime:

```sh
backsight server runtime clean --plan
backsight server runtime clean
```

It shows everything it deletes and its size, asks, then deletes the other runtime's server and data: on Docker the database volume, the model cache, the containers and backsight's `compose.yaml` and `.env`; on native all of `server/native`, the database, the Python environments and the models (also what a failed switch to native downloaded there). The runtime in use and the backups are never touched.

## Licences

backsight does not ship these: they are downloaded on your machine when the server is installed, under their own licences.

| Component | Licence, and where to read it |
|---|---|
| uv, by Astral | MIT or Apache-2.0: [LICENSE-MIT](https://github.com/astral-sh/uv/blob/main/LICENSE-MIT), [LICENSE-APACHE](https://github.com/astral-sh/uv/blob/main/LICENSE-APACHE). |
| CPython, as built by [python-build-standalone](https://github.com/astral-sh/python-build-standalone) | The [Python Software Foundation License](https://docs.python.org/3/license.html); the libraries each build bundles keep their own licences, which python-build-standalone's repository and documentation list. |
| Hindsight (`hindsight-api-slim`) and the other Python packages | Each package's own: its licence ships in its `*.dist-info` directory in the virtual environment (`venv/<version>/lib/python3.11/site-packages/`), and its PyPI page names it. The packages and versions are those of backsight's lock, `internal/server/nativelock/requirements-linux-amd64.txt` in the source (on Windows, `requirements-windows-amd64.txt`, in `venv\<version>\Lib\site-packages\`). |
| On Windows, the Microsoft Visual C++ runtime DLLs, from the [`msvc-runtime`](https://pypi.org/project/msvc-runtime/) package | Proprietary, Microsoft's terms for these runtime files: the package declares its licence as "Proprietary" on PyPI, and its `*.dist-info` holds what it ships of the terms. |
| PostgreSQL and pgvector, shipped by `pg0-embedded` | The [PostgreSQL License](https://www.postgresql.org/about/licence/), and [pgvector's](https://github.com/pgvector/pgvector/blob/master/LICENSE); pg0's own is in its `*.dist-info`. |
| The models | As in the [README](../README.md#third-party-components). |
