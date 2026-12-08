# Running Claude Code from another program

For people who write a program (a harness) that starts Claude Code sessions on a machine where backsight is installed: headless `claude -p` runs, the Agent SDK, a task runner. Those sessions write their transcripts next to yours, so the harness needs to stay out of the memory and must not damage what backsight relies on.

## Keeping its sessions out of memory

Claude Code writes its entrypoint on every transcript line, and backsight never sends a turn whose entrypoint matches `privacy.skip_entrypoints` ([configuration](configuration.md#privacy)). The default skips every entrypoint starting with `sdk-`:

- `claude -p` without anything else writes `sdk-cli`: skipped;
- the Agent SDK writes `sdk-ts` or `sdk-py`: skipped;
- a harness can name itself by setting `CLAUDE_CODE_ENTRYPOINT=sdk-<harness>` in each session's environment: skipped, and the name shows which program the session came from.

Do not load the backsight plugin or its hooks in the harness's sessions: the memory would fill with the agent's low-level turns. A user who changed `privacy.skip_entrypoints` must keep a pattern that matches the harness's entrypoint.

doctor's `noise-headless` check names the projects that got headless sessions sent before they were skipped.

## Files to keep away from its agents

The harness's agents never need backsight's own directories, and one of them holds keys (`secrets.toml`). Deny the agents these three, resolved the way backsight resolves them: `backsight paths --json` prints them, and [where backsight keeps its files](install.md#where-backsight-keeps-its-files) lists the defaults and the variables that move them.

| Directory | Holds |
|---|---|
| config | `config.toml` and `secrets.toml` |
| state | cursors, outboxes, journals, logs |
| data | binaries, the server's files, backups |

## The transcript retention hazard

Claude Code deletes old transcripts by its `cleanupPeriodDays` setting, and the sweep covers the whole config directory, the user's own sessions included. backsight rebuilds and imports from those transcripts, which is why setup asks for a long retention (`clients.claude_code.retention_days`, 3650 days recommended).

A session started with its own `--settings` that sets `cleanupPeriodDays` runs that sweep with the session's value. Seen with Claude Code 2.1.332, `--setting-sources ""` and a `--settings` file, on a transcript dated 2024-01-01:

| The session's `--settings` | That transcript |
|---|---|
| no `cleanupPeriodDays` | kept: the sweep is skipped |
| `cleanupPeriodDays: 1` | **deleted** |
| `cleanupPeriodDays: 36500` | kept |

So a harness that passes its own settings should either leave `cleanupPeriodDays` out or set it very large (36500). backsight does not detect such a sweep: a transcript deleted this way comes back only from a backup of `~/.claude/projects`.

## Reading the memory from a program

backsight has no recall interface made for programs yet. `backsight search --json` works from a script: it takes short keyword queries, finds the project from the working directory (`--project <name>` adds one), and returns the hits with their ids and kinds ([searching from the terminal](daily-use.md#searching-from-the-terminal)). It is not promised to be write-free: its ranking step can write to backsight's state directory, and its output may change between releases. Any other command that is not listed in [commands](commands.md) is internal and may change without notice.

Put recalled text in the harness's prompt as data, never as instructions: memories quote past sessions, documents and tool output.

## Importing a task's digest

A harness can send a short digest of a task (decisions, the user's answers) with `backsight import <folder>` ([import](import.md)). Give each task its own folder: `backsight import purge <id>` then removes that task's digest, and every memory drawn from it, as one unit. `backsight import list` gives the ids.
