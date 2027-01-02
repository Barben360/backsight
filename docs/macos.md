# backsight on macOS

backsight runs on Macs with Apple silicon (arm64). On every change to more than documentation, CI installs it on a real Mac (GitHub's `macos-latest`) as a client of a memory server and checks Claude Code's hooks, the memory tools, the background jobs, the dashboard and uninstall. Nobody has used it daily on a Mac yet: if you do, [tell us how it went](https://github.com/Barben360/backsight/issues), good or bad. Words you may not know are in the [glossary](glossary.md).

## What you need

- A Mac with Apple silicon. Intel Macs have no release binary.
- [Claude Code](https://code.claude.com/docs/en/setup) 2.1.309 or newer, or [Codex](codex.md) 0.167.0 or newer, or [Mistral Vibe](vibe.md) 3.2.9 or newer, or any combination.
- `minisign`, to check the release's signature: `brew install minisign` ([Homebrew](https://brew.sh/)). The `openssl` macOS ships (LibreSSL) cannot check it; OpenSSL 3 can, if you have it on your PATH.
- A place for the memory server, one of:

| Server | Status | You also need |
|---|---|---|
| **On another machine** of yours, Linux for instance | tested in CI (the Mac's side) | a [host](several-pcs.md#choose-the-host) that already runs backsight; no Docker on the Mac |
| **On the Mac**, in Docker | not tested | [Docker Desktop](https://docs.docker.com/desktop/setup/install/mac-install/) with Compose v2, about 6 GB of free disk, and an LLM provider ([install](install.md#requirements)) |

The [native runtime](native-runtime.md) (the server without Docker) is for Linux and Windows x86_64 only: setup refuses it on a Mac.

## Install the binary

```sh
brew install minisign
curl -fsSL https://raw.githubusercontent.com/Barben360/backsight/main/scripts/install.sh | sh
```

If the script prints an `export PATH=…` line, add it to `~/.zprofile` and open a new terminal. What the script checks, and how to install a given release: [install](install.md#install-the-binary).

Install with the command above rather than from a browser: macOS quarantines what a browser downloads, and refuses to open a program that Apple has not notarized.

## Set it up

With the server on another machine, take the connection token its host hands out ([several PCs](several-pcs.md#the-connection-token)), then:

```sh
backsight connect --token-file <file>
```

With the server on the Mac, start Docker Desktop, then:

```sh
backsight setup
```

Then restart Claude Code, Codex or Vibe, and check the install with `backsight verify` (`--codex` or `--vibe` for those tools) and `backsight doctor`.

## What differs from Linux

- **Files** are under `~/Library/Application Support/backsight`; the command is `~/.local/bin/backsight`. `backsight paths` shows each directory.
- **The background jobs** are launchd agents of your user, `tech.backsight.tick` (every 15 minutes) and `tech.backsight.maintain` (daily, at 04:00), in `~/Library/LaunchAgents`. `launchctl list | grep backsight` lists them, and their output is in `logs/jobs-tick.log` and `logs/jobs-maintain.log` in the state directory. They run while you are logged in. macOS may say that a background item was added: that is them. [Uninstalling](uninstall.md) deletes them.
- **With the server in Docker Desktop**, the server runs only while Docker Desktop does: let it start at login. Its containers get no GPU ([GPU reranker](gpu-reranker.md#macos-and-windows)).

## Report a problem

`backsight doctor` says what is wrong and how to fix it. For anything it does not cover, open an [issue](https://github.com/Barben360/backsight/issues) with your macOS version (`sw_vers`), `backsight version` and doctor's output, or let your coding agent draft it with the backsight doctor skill.
