# Update

How backsight finds, checks and installs new releases.

## How you learn about a release

The daily job checks backsight's GitHub releases. When a newer one exists:

- the next session shows one line with the installed and new versions only, and the two ways to update: "⬆️ backsight 0.1.14-m6 → 0.1.15-m6 · update here: `/backsight:update` · or in a terminal: `backsight update apply`" (in Codex it names `$backsight:update`; "(3 newer)" follows the new version when several releases are newer);
- `backsight doctor` shows it in its `update` check.

`backsight update check` asks now and lists the newer releases with their notes. `backsight changelog` prints the notes of every release (`--since <version>` for the newer ones only). Release notes are not signed, so no session line shows them; `/backsight:update` summarises them only when you ask for an update.

The checks carry no memory or usage data. GitHub limits anonymous requests; if you hit the limit, set `GH_TOKEN` (or `GITHUB_TOKEN`) in the environment.

## Pre-releases

Releases are stable from v1.0.0 on; the v0.1 releases before it were pre-releases (a suffix such as `-m7`). A pre-release is offered when the installed version is a pre-release itself, so a v0.1 install is offered v1.0.0, or when `config.toml` opts in:

```toml
[update]
prereleases = true
```

A stable install is never moved to a pre-release otherwise.

## Installing an update

### From a Claude Code session

Type `/backsight:update` (or ask Claude to update backsight). Claude:

1. runs `backsight version` and `backsight update check`, and tells you the installed version, the new one and what changes;
2. runs `backsight update apply --plan` and reports the target version, the client migrations and the server step;
3. once you agree, runs `backsight update apply --version <that version>`, which Claude Code asks you to approve: it is never pre-approved;
4. relays the outcome, then asks you to type `/reload-plugins` (Claude cannot run it).

Without the skill, `! backsight update apply` typed in the prompt runs the update in the session's shell.

### From a Codex session

Type `$backsight:update`: the same steps, ending with a request to restart Codex, and to review backsight's hooks again when the update changed them. Codex's sandbox may block the update, which writes outside the workspace and downloads the release: Codex then asks you to approve running it with escalated permissions ([Codex](codex.md#updates)).

### From a Vibe session

Type `/backsight:update`: the same steps, ending with a request to restart Mistral Vibe — sessions pin the plugin set they started with, so the restart is what loads the new plugin. Vibe asks no hook trust review ([Mistral Vibe](vibe.md#updates)).

### From a terminal

```sh
backsight update apply --plan
backsight update apply
```

`--plan` downloads and verifies the release into a temporary directory, lists the steps, the client migrations and the server change, and changes nothing.

`update apply`:

1. downloads the release archive with its `checksums.txt` and signature, and verifies both; if either fails, nothing changes (exit 20);
2. takes the maintenance lock, installs the new binary next to the old one, and switches the shim, so `backsight` on your PATH runs the new version (on Windows, where running coding tool sessions hold the shim, it renames the running copy aside: [Windows](windows.md#updates-and-uninstall-while-claude-code-runs));
3. runs the new version's client migrations, its plugin update and its scheduler refresh, and with Codex wired, its `client install --codex`, which adds again the Codex plugins whose files changed, and with Vibe wired, its `client install --vibe`, which regenerates Vibe's plugin;
4. if the new release pins another Hindsight version, upgrades the server (below);
5. runs the new version's `bank apply`, which sends its bank template when it differs from the one the bank was given (a failure there is only a warning: run `backsight bank apply`). From v0.1.4-m5 it first renames a bank still called `claude-memory` to `backsight` (`backsight bank rename`); when the server is busy, the daily job does it after its backup;
6. indexes the new version's docs for `backsight guide search` (a failure there is only a warning);
7. migrates the local metrics index with the new version, only once the update is committed, so a rollback never meets a migrated index (a failure there is only a warning: the next `jobs tick` retries);
8. migrates or builds the feedback ledger (`feedback/ledger.db`) with the new version, also once the update is committed (a failure there is only a warning: the next `jobs tick` retries);
9. on Windows, restarts the server's supervisor when it needs to ([Windows](windows.md#updates-and-uninstall-while-claude-code-runs));
10. records the update.

Then restart Claude Code (or run `/reload-plugins`) to load the new plugin, and restart Codex and Vibe. When the update changed backsight's hooks, Codex asks you to review them again ([Codex](codex.md#trust-the-hooks)); Vibe asks no review, but its sessions pin the plugin set they started with, so the restart is what loads the new plugin ([Mistral Vibe](vibe.md#updates)).

After the upgrade that brings it, the maintenance run every 15 minutes (`jobs tick`) also adds earlier history to the per-memory counts: the memories shown and the clear credits that this machine's telemetry and the Claude Code transcripts still on disk recorded. It spends at most a minute per run and goes on at the next one until it is done; `backsight feedback import` does it at once.

`--version <v>` installs a given version instead of the newest; it must be newer than the installed one (an update never downgrades: exit 2). `--allow-unordered` lets the server upgrade deploy a Hindsight version it cannot order against the deployed one: the same image tag with another digest, or on native a lock the new release does not know (on native, an update between releases never needs it, see [native upgrades](native-runtime.md#upgrades)). `--source <dir>` reads releases from a local directory instead of GitHub.

## Server upgrades

When a release pins a newer Hindsight server, `update apply` runs `backsight server upgrade` as the new binary. It:

1. pulls the new image, or on the [native runtime](native-runtime.md) installs the new version's virtual environment beside the running one, which keeps serving (a failure changes nothing);
2. makes a safety backup and verifies it in a throwaway database;
3. deploys and starts the new version (on native: points the server unit at the new environment and restarts it; on Windows, writes `supervise.json` for it and restarts the supervisor), waits for health and runs a recall.

Any failure from the deploy on puts the safety backup back into the previous version (on native, the server unit runs the previous environment again; the new one stays on disk) and exits 30. On native, a passed upgrade removes the environments older than the previous one. A server upgrade never downgrades. The pinned versions are listed in [compatibility.md](compatibility.md).

## When an update fails

- **Exit 20**: the download or its signature failed, or something blocks the update (a lock held, Docker stopped). Nothing changed.
- **Exit 20 after a failed rollback**: a step failed, and so did putting things back. The message names the command that returns to the previous version: run it, then `backsight doctor`.
- **Exit 10, Mistral 5 rollback refused**: the current or snapshotted config selects a Mistral Public Preview model, and the previous binary is older than v1.17.0 or its version cannot be determined. The refused rollback restores no files, calls no server and moves no shim; the update marker stays for doctor. Keep the newer binary and fix the failed step, or first select another model. A manual downgrade is unsupported for Mistral 5: older binaries also refuse an explicit `llm.reasoning_effort` because their TOML decoder is strict. With several PCs, update the others before the host moves to a Mistral 5 model: an older backsight cannot join it.
- **Exit 30**: a step failed before the server upgrade passed. backsight put back its config and state, the server, the shim and the previous plugin: you are on the old version, as before.
- **Exit 40**: the update itself passed but recording it failed. Run `backsight update apply` again: it finishes the update.

If an update was interrupted (a crash, a reboot), `backsight doctor` shows an `update-incomplete` error with the command that resumes it, usually `backsight update apply`.

## Automatic updates

Updates are manual by default. To let the daily job install them:

```toml
[update]
auto_apply = true
```

A release that fails to install is skipped until a newer one appears or you run `backsight update apply` yourself.
