# Install

How to install backsight and set it up for Claude Code, Codex, Mistral Vibe or any combination. The short path is in the [README](../README.md#before-you-start); words you may not know are in the [glossary](glossary.md).

## Requirements

- **Linux**, amd64 (the arm64 binary is built but not tested), or **Windows 11**, x86_64, without administrator rights: see [backsight on Windows](windows.md) for its own requirements and install, which need no Docker. Or a **Mac** with Apple silicon, tested in CI as a client of a server on another machine: see [backsight on macOS](macos.md).
- On Linux, **Docker**, usable by your user without `sudo`, with **Docker Compose v2** (the `docker compose` plugin, not the old `docker-compose`):
  - install Docker Engine: [docs.docker.com/engine/install](https://docs.docker.com/engine/install/) (on Debian and Ubuntu, the distribution's `docker.io` package with its Compose v2 package works too);
  - let your user run it: `sudo usermod -aG docker $USER`, then log out and back in ([Linux post-install steps](https://docs.docker.com/engine/install/linux-postinstall/)). Members of the `docker` group have root-level access to the machine; [rootless Docker](https://docs.docker.com/engine/security/rootless/) avoids that and works too;
  - check with `docker compose version`, without `sudo`.
- **Claude Code** 2.1.309 or newer, with the `claude` command on your PATH: [install Claude Code](https://code.claude.com/docs/en/setup).
- Or, instead or as well, **Codex** 0.167.0 or newer, with the `codex` command on your PATH: see [Codex](codex.md#requirements).
- Or **Mistral Vibe** 3.2.9 or newer (3.2.10 or newer on Windows), with the `vibe` command on your PATH (`pip install mistral-vibe`): see [Mistral Vibe](vibe.md#requirements). On Windows, discoverable Git Bash is also required; the install refuses without it ([Windows](windows.md)).
- **An LLM provider for the memory server**, which extracts memories from your sessions ([cost](../README.md#what-it-costs), [terms and data location](privacy.md#your-llm-provider)):
  - an API key from a pay-as-you-go account: [DeepSeek](https://platform.deepseek.com/api_keys) (top up a few dollars first), [Anthropic](https://platform.claude.com/settings/keys), [OpenAI](https://platform.openai.com/api-keys) or [Mistral](https://docs.mistral.ai/getting-started/quickstarts/studio/activate-and-generate-api-key) (its default model, Mistral 5 Flash, is [Public Preview](privacy.md#mistral-public-preview-models); Small 4 is GA), or a compatible endpoint;
  - or [Ollama](https://ollama.com/download) on this machine, with no key (on Linux it must listen on an address the server container reaches: see [Local models with Ollama](#local-models-with-ollama));
  - or your Claude subscription, which Anthropic's terms are against: see [the subscription lane](privacy.md#the-claude-subscription-lane).
- About **6 GB of free disk** for the server image and its models.
- Without Docker, on Linux x86_64, the server can run as two systemd user units instead, for this PC only and without the web UI: `backsight setup --runtime native` ([the native runtime](native-runtime.md)). On Windows x86_64 that is the default, under a scheduled task and backsight's own supervisor.
- `curl`, `tar`, and `minisign` or OpenSSL 3 to check the release signature (macOS ships neither: `brew install minisign`).

The exact versions each release pins are in [compatibility.md](compatibility.md).

## Install the binary

On Windows, in PowerShell (details in [backsight on Windows](windows.md#install-the-binary)):

```powershell
powershell -ExecutionPolicy ByPass -c "irm https://raw.githubusercontent.com/Barben360/backsight/main/scripts/install.ps1 | iex"
```

On Linux, and on macOS after `brew install minisign` (details in [backsight on macOS](macos.md#install-the-binary)):

```sh
curl -fsSL https://raw.githubusercontent.com/Barben360/backsight/main/scripts/install.sh | sh
```

The script:

1. finds the newest release, pre-releases included, through GitHub's API (no account or token needed), and downloads it for your OS and architecture;
2. checks the signature of its `checksums.txt` with the release key written in the script, then the archive's checksum, and stops if either fails;
3. installs the binary under backsight's data directory, with the signed checksums next to it (the binary checks itself against them on its first run);
4. links `~/.local/bin/backsight` to a [shim](glossary.md#shim) that always points at the current version.

If `~/.local/bin` is not on your PATH, the script prints the `export PATH=…` line to add to your shell profile.

To install one given release instead of the newest, set its download URL:

```sh
curl -fsSL https://raw.githubusercontent.com/Barben360/backsight/main/scripts/install.sh | BACKSIGHT_RELEASE_URL=https://github.com/Barben360/backsight/releases/download/<tag> sh
```

If the script cannot list the releases (no network to `api.github.com`, or GitHub's limit of 60 requests an hour for an address without a token), it stops and names `BACKSIGHT_RELEASE_URL`: set it as above, with a tag from the [releases page](https://github.com/Barben360/backsight/releases).

To install from release files you downloaded yourself (`checksums.txt`, `checksums.txt.minisig` and the archive in one directory), run `BACKSIGHT_RELEASE_DIR=<dir> sh install.sh`. Nothing is downloaded then.

## Run setup

```sh
backsight setup
```

Setup checks the machine, asks a few questions, shows its plan, and asks for your consent before changing anything. Then it:

1. writes backsight's config and generates the server's keys;
2. renders and starts the Hindsight server in Docker, on `127.0.0.1` only;
3. configures the memory bank;
4. checks that your LLM provider can extract a memory;
5. indexes these docs into a docs [bank](glossary.md#bank) for `backsight guide search`;
6. wires Claude Code: a plugin with the hooks, the memory tools and the skills, plus a permission rule for the memory tools;
7. sets how long Claude Code keeps its transcripts, as you answered;
8. installs the background jobs (a timer every 15 minutes and a daily one) and, with backups on, generates your backup identity, the key backups are encrypted to;
9. runs `backsight verify`: every hook and the memory tools as Claude Code runs them, then a store-and-recall round trip (with Codex, `backsight verify --codex` checks Codex's the same way; with Vibe, `backsight verify --vibe` checks Vibe's);
10. unwires an older Hindsight integration from Claude Code, if you chose to (see below);
11. queues your past sessions for import ([backfill](glossary.md#backfill)), if you accepted, and starts the first `jobs tick` at once so the import begins before setup ends;
12. queues the folder of notes you gave for import ([import](import.md)), if you accepted, and starts the first `jobs tick` if the backfill did not.

With Codex or Vibe installed, setup first asks which tools to wire. With Codex picked, it adds Codex's two plugins after step 7, verifies them in step 9, offers Codex's past sessions in step 11's backfill, and after step 12 queues the import of Codex's own memories and turns them off, each only as you answered ([Codex](codex.md#install)). With Vibe picked, it generates Vibe's plugin and writes its four approval keys after step 7, verifies them in step 9 with `backsight verify --vibe`, and offers Vibe's past sessions in step 11's backfill ([Mistral Vibe](vibe.md#install)). With Codex or Vibe alone, the steps that are Claude Code's alone (6, 7 and 10) are skipped: "Claude Code is not among the tools wired".

The first run downloads about 2.4 GB: the server images (about 1.2 GB, with Docker's progress shown), then the embedding models at the server's first start (about 1.2 GB; setup prints the time spent while it waits). Expect several minutes on a home connection. Every step is journaled: if setup stops, `backsight setup --resume` continues where it stopped, the server it started included.

A rerun of `backsight setup` reuses your earlier answers and lists them under the plan. To change them, run `backsight setup --reconfigure`: it asks every question again, your earlier answers as the defaults (Enter keeps one). Or give one answer with `--answer id=value`, for example `--answer provider=openai`. Once the server is installed, the provider, model and backups answers live in `config.toml`: edit them there.

When it finishes, restart Claude Code (or run `/reload-plugins`) so the plugin loads. Restart Codex too, and trust backsight's hooks in the review it shows at start ([Codex](codex.md#trust-the-hooks)). Restart Vibe as well if it is wired: sessions pin the plugin set they started with, and Vibe asks no hook trust review ([Mistral Vibe](vibe.md)).

## Setup questions

| Question | Choices | Default |
|---|---|---|
| `provider`: the LLM that extracts memories | `deepseek`, `anthropic`, `openai`, `mistral`, `ollama`, `claude-code` | `deepseek` |
| `model` | depends on the provider; with `mistral`: `mistral-5-flash`, `mistral-5-nano` (both Public Preview) or `mistral-small-2603` (GA) | the provider's preset (`mistral-5-flash` with `mistral`) |
| `base_url`, only with `anthropic`, `openai`, `mistral` or `ollama`: the provider's API address | a URL, or empty for the provider's own | the provider's own (`https://api.mistral.ai/v1` with `mistral`, `http://host.docker.internal:11434` with `ollama`) |
| `ack_subscription`, only with `claude-code`: accept the subscription's terms | `yes` | none, you must answer |
| `ack_preview`, only with a Mistral 5 model: accept its [Public Preview terms](privacy.md#mistral-public-preview-models) (possible training use, no opt-out, no zero data retention), for the memories already on the server and for later sessions | `yes` | none, you must answer |
| `tools`, only when Codex or Vibe is installed: which coding tools to wire | `claude-code`, `codex`, `vibe`, comma-separated for several | every tool found |
| `retention`, only with Claude Code: how long it keeps transcripts | a number of days (`3650` offered), or `keep` (leave Claude Code's setting) | `3650` |
| `backups`: daily encrypted backups | `on`, `off` | `on` |
| `briefing_refresh`: how often the server may rewrite a project's briefing, the summary each session starts with; each option shows what it costs a month per active project with your model | `1h`, `6h`, `24h`, or any duration (`90m`; `0` is no floor) | `6h` |
| `reference`, only when another Hindsight integration is wired: unwire it | `retire`, `keep` | `retire` |
| `backfill`, only when a tool picked keeps past sessions (Claude Code's transcripts, Codex's history, Vibe's): import them in the background | `yes`, `no` | `yes` (`no` with `claude-code` or a Mistral 5 model) |
| `import`: import a folder of notes or another tool's memory files ([import](import.md)) | `yes`, `no` | `no` |
| `import_path`, only after `import=yes`: the folder (`~` is your home folder) | a folder | none, you must answer; setup checks it holds files to import and shows their count and cost. A rerun leaves a folder already imported alone (`backsight import <folder>` sends its new files) |
| `codex_import`, only with Codex, when its own memories hold files to send: import them in the background ([Codex](codex.md#codexs-own-memories)) | `yes`, `no` | `no` (`yes` recommended, except with a Mistral 5 model) |
| `codex_memories`, only with Codex, when its own memories are on: turn them off | `off`, `keep` | `off` |
| `consent`: go ahead with the plan | `yes`, `no` | none, you must answer |

Notes on the choices:

- **deepseek** is the default (model `deepseek-flash`, DeepSeek V4.1 Flash, not the Pro model) and among the cheapest; DeepSeek processes and stores data **in the People's Republic of China**. **anthropic** (Claude Haiku 5.5) costs about the same per session. **ollama** keeps everything on your machine, with lower quality memories and slow extraction on a CPU. **claude-code** uses your Claude subscription: Anthropic's terms say developers "may not collect, store, or intermediate Claude.ai credentials or session tokens" ([legal and compliance](https://code.claude.com/docs/en/legal-and-compliance)), so an Anthropic API key is recommended instead; the usage also counts against your plan. Costs: [README](../README.md#what-it-costs); each provider's terms: [privacy.md](privacy.md#your-llm-provider).
- **mistral** needs a separate Mistral API key and defaults to Mistral 5 Flash (`mistral-5-flash`), which is **Public Preview: Mistral may use what you send for training, with no opt-out and no zero data retention** ([what that covers](privacy.md#mistral-public-preview-models)). Setup stops until you accept it (`ack_preview`), and importing past sessions or files then defaults to `no`. Mistral Small 4 (`--answer model=mistral-small-2603`) is GA and has no such terms; Mistral 5 Nano (`mistral-5-nano`) is Preview too, at half Flash's price. Setup writes native `provider = "openai"`, the model and `base_url = "https://api.mistral.ai/v1"`; `mistral` is the setup answer, not a new Hindsight provider id ([configuration](configuration.md#llm-the-model-that-extracts-memories)). It is separate from Mistral Vibe authentication ([Vibe](vibe.md)).
- **briefing_refresh**: each rewrite reads the project's memories with the server's LLM (about 105,000 input tokens). Measured on one install, a project worked on daily gets about 2 rewrites a day at `6h`, 5 at `1h` and 1 at `24h`; a project with no new memories gets none. A briefing can be as far behind as the floor; `memory_search` always finds the newest memories. Setup writes the answer to `config.toml` as `recall.briefing_refresh_interval` only when it is not `6h`; change it there later ([configuration](configuration.md)). Every PC sharing one memory should use the same value: a PC joined with `backsight connect` is not asked and keeps `6h` until you set it in its `config.toml`. On a Claude subscription, rewrites cost no money but count against your plan.
- **retention**: Claude Code deletes transcripts after 30 days by default. Transcripts are the only source for importing past sessions and rebuilding memory, so setup offers to keep them ten years.
- `backsight setup --plan` shows the checks, answers and steps without changing anything.

## Secrets

Setup never takes a key as an argument or an answer. In a terminal, after your consent, it asks for the LLM key at a hidden prompt. Run without a terminal (`--non-interactive`, or by an agent), it stops with exit code 10 and tells you to set it yourself:

```sh
backsight secret set llm_api_key
backsight setup --resume
```

`secret set` reads the value at a prompt, without echo (or from a pipe, `--from-env VAR` or `--from-file FILE`). Run it in a terminal, not with `!` in Claude Code: that gives it no terminal, and it says so and saves nothing. The same two commands replace a wrong key.

With the `claude-code` provider, run `claude setup-token` first and set its token as `llm_api_key`.

`backsight secret list` shows which secrets are set, never their values. Setup generates the server's API key, its web UI key and the database password, and, with backups on, the backup identity (in its jobs step).

If the provider rejects the key (a typo, a revoked key), setup stops at the server step, says so, and leaves the server running. Set the right key with `backsight secret set llm_api_key`, then run `backsight setup --resume`: it takes the running server for its own and checks the key again.

Changing `provider` or the `base_url` host requires confirming the key again: setup, direct install and SSH installation stop with exit 10 before startup until you run `backsight secret set llm_api_key` on the server's host, then resume or rerun the command. A model-only change within the same provider and endpoint keeps the confirmation. An existing install records its current scope after the key passes the provider check; the setup record holds only a non-secret scope hash and confirmation bit, never key material or a key fingerprint.

## Local models with Ollama

With the `ollama` provider, the server, which runs in a container, calls Ollama at `http://host.docker.internal:11434`: your machine, as the container sees it. Setup's `base_url` question changes that address.

- **macOS and Windows (Docker Desktop)**: nothing to change. Docker Desktop forwards that address to Ollama on your machine (Docker on these platforms is not tested yet). On the [native runtime](native-runtime.md) (Windows' default) there is no container: the server reads `host.docker.internal` as `127.0.0.1`, where Ollama listens by default.
- **Linux (Docker Engine 20.10 or newer)**: backsight maps `host.docker.internal` to your machine's Docker gateway, but Ollama listens only on `127.0.0.1` by default, which the container cannot reach. Make Ollama listen on an address the container reaches, then restart it.

With the systemd service Ollama's installer sets up, run `sudo systemctl edit ollama`, add these two lines, then `sudo systemctl restart ollama`:

```ini
[Service]
Environment="OLLAMA_HOST=172.17.0.1"
```

Ollama has no authentication: anyone who reaches its port can use your models, download new ones and delete them. Choose the address with that in mind:

| `OLLAMA_HOST` | Who reaches Ollama | Trade-off |
|---|---|---|
| `172.17.0.1`, Docker's default bridge (`ip -4 addr show docker0` shows yours) | this machine and its containers, not your network | Ollama must start after Docker, which creates that address (add `After=docker.service` under `[Unit]` in the same override); the `ollama` command on this machine then needs `OLLAMA_HOST=172.17.0.1` too |
| `0.0.0.0`, every interface | also every device on your network | simplest; block port 11434 from outside with a firewall |

A firewall on this machine (ufw, firewalld) can also block the container: allow port 11434 from Docker's networks (`172.16.0.0/12` by default), with ufw `sudo ufw allow from 172.16.0.0/12 to any port 11434 proto tcp`.

To check that a container reaches Ollama before you run setup:

```sh
docker run --rm --add-host=host.docker.internal:host-gateway busybox wget -qO- http://host.docker.internal:11434/api/version
```

It prints Ollama's version. Setup then tests the model itself: its LLM check runs one extraction, and `backsight server llm check` runs it again at any time.

## After setup

- Save your **backup identity** somewhere else, a password manager for example: `backsight backup identity show | pass insert -m backsight/backup-identity` (or without the pipe, to see it). Without it, your backups cannot be decrypted. See [backups-and-restore.md](backups-and-restore.md).
- If you accepted the backfill, the import has already started and goes on in the background; `backsight doctor` shows its progress.
- `backsight doctor` checks the whole install at any time.
- Daily use: [daily-use.md](daily-use.md).
- To share this memory with another PC, open this server to it and join it from there with `backsight connect`: [several-pcs.md](several-pcs.md).

## Install with a coding agent

A coding agent (Claude Code or another) can install backsight for you: point it at [agent-guide.md](agent-guide.md). It drives the same commands with `--json` and asks you each question. You type secrets yourself: `backsight secret set <name>` in a terminal of your own, or piped from your password manager (`pass show <entry> | backsight secret set <name>`). Not with `!` in Claude Code, which gives the command no terminal to prompt in.

## Where backsight keeps its files

`backsight paths` prints every directory. On Linux:

| What | Where |
|---|---|
| Binaries, the shim, the server's Compose files, backups, Codex's plugins (`codex-marketplace`) | `~/.local/share/backsight` |
| `config.toml` and `secrets.toml` | `~/.config/backsight` |
| State: cursors, outboxes, journals, logs | `~/.local/state/backsight` |
| The command on PATH | `~/.local/bin/backsight` |

The XDG variables (`XDG_DATA_HOME`, `XDG_CONFIG_HOME`, `XDG_STATE_HOME`) move them. `BACKSIGHT_HOME=<dir>` puts everything under one directory instead, for a test install for example.

With Mistral Vibe wired, the Vibe-started memory server does not receive the XDG variables or `BACKSIGHT_STATE_DIR`: it resolves the default directories instead. Use the default directories or `BACKSIGHT_HOME` for all backsight directories with Vibe ([Mistral Vibe](vibe.md#requirements)).

On Windows:

| What | Where |
|---|---|
| Binaries, the shim, the server and its data, backups | `%LOCALAPPDATA%\backsight` |
| `config.toml` and `secrets.toml` | `%LOCALAPPDATA%\backsight\config` |
| State: cursors, outboxes, journals, logs | `%LOCALAPPDATA%\backsight\state` |
| The command on PATH | `%LOCALAPPDATA%\Programs\backsight\backsight.exe` |

`BACKSIGHT_HOME` works the same way there.

## Replacing an existing Hindsight install

If Claude Code is already wired to a Hindsight server through another integration (the Hindsight npm plugin, Python hooks, a retro timer), setup detects it. Once backsight's own wiring passes `verify`, setup unwires the old pieces from Claude Code, keeping a copy of each file it edits. Your CLAUDE.md is never edited.

The old server and its data are left running and untouched: stop it yourself once you no longer need it as a fallback. Once `backsight backup verify` passed on backsight's newest backup within the last 7 days, doctor's `reference-server` line says the old server can be stopped and gives the command; stopping keeps its data. Your past sessions reach the new memory through backfill. `backsight setup --undo` puts the old wiring back.

## A server-only host

A machine that only holds the shared memory for your other PCs, a home server or a NAS for example, needs Docker and an LLM provider, not Claude Code, Codex or Mistral Vibe:

```sh
backsight setup --role server
```

Setup writes `role = "server"` under `[server]` in `config.toml`, installs the server, the documentation bank and the scheduler entries, and skips what wires Claude Code, Codex or Mistral Vibe: its pre-flight does not look for the `claude`, `codex` or `vibe` command, it skips the questions about the tools, retention, the briefing refresh, an older Hindsight install, backfill and imports, and its `client`, `retention`, `codex`, `vibe`, `verify`, `reference`, `backfill`, `import`, `codex_import` and `codex_memories` steps read `skipped: server-only host`. Both scheduled jobs are installed: `jobs maintain` makes the daily backup, and `jobs tick` starts the server again once its private address is back after a reboot. `backsight doctor` reports the checks that look at Claude Code as `not a client: server-only host`. `backsight setup --undo` reverses what setup did there.

Then open the server to your other PCs with `backsight server expose --private <address>` (a tailnet address keeps the API key encrypted), which hands out the connection token they join with; `backsight server token` writes it again. The token holds the API key: carry it to the other PC yourself. Joining, offline laptops and a lost laptop: [several-pcs.md](several-pcs.md).

The PCs that join also share, through the server, which memories Claude used or hid on each (memory ids, numbers and times only; `feedback.share_ledger` in [configuration.md](configuration.md#feedback-which-memories-claude-used)).

On a machine already set up for Claude Code (`role = "both"`, the default), `--role server` stops with a usage error naming `server.role`: setup does not unwire Claude Code.

## Undo setup

```sh
backsight setup --undo
```

This reverses what setup changed: Claude Code's files (from the copies setup kept), the scheduler entries, the plugin, Codex's plugins and its memories setting ([Codex](codex.md#uninstall-and-undo)), Mistral Vibe's plugin and its approval keys ([Mistral Vibe](vibe.md#uninstall-and-undo)), the server it started, and any old integration it unwired. Config, secrets and the memory database are kept. Add `--plan` to see the list first. To remove backsight completely, see [uninstall.md](uninstall.md).
