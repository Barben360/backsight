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

So a harness that passes its own settings should either leave `cleanupPeriodDays` out or set it very large (36500). A transcript deleted this way comes back only from a backup of `~/.claude/projects`.

`jobs maintain` counts the transcripts once a day by the day each was last written (from the files' dates, never their contents), and doctor's `retention-sweep` check warns when at least 20 of them, and at least 10 % of those an earlier count had within the retention in effect, are gone: restore them from a backup while one still holds them, keeping the files' dates. It says nothing while as many transcripts are there as at the earlier count: copied back without their dates, they are not gone (a small sweep hidden by new sessions is the cost). The retention in effect is the smallest since that count. Only a loss that starts with the oldest days counts, as a sweep's does; deleting a project's recent sessions is none. It warns for as long as a count from before the sweep is kept (the first of each day, 8 days), and stops once the transcripts are back. The counts are those of the Claude Code directory backsight is wired to.

## Reading the memory from a program

`backsight recall` gives a program, before a session's first prompt, the memories the prompt hook would add to that prompt in one of the user's own sessions. It writes nothing on the machine: no session record, no telemetry, no journal of what was shown, nothing sent to the memory.

```
printf '%s' "$PROMPT" | backsight recall --stdin --project billing --json
```

- **Input**: the prompt on stdin with `--stdin` (or as arguments, which the process list shows). Stdin takes at most 1 MiB (a longer prompt is refused, never cut) and must be closed within 10 seconds. The scope is `--cwd <dir>`, the project of that directory as backsight resolves it for a session there, with the projects its `.backsight.toml` relates; or `--project <name>`, for a harness working in a scratch checkout or in one directory for many tasks (`--project transverse` is the shared pool). Neither: the current directory. Not both.
- **Output**: one JSON envelope; its `data` holds `project` (the scope searched), `linked` (the projects searched with it), `ids` (the memories in the block, in order), `block` (the text to add to the prompt, `""` when no memory passed) and `partial` (true when part of the memory did not answer: the block holds what did). Without `--json`: the block alone, nothing when empty. These fields stay; new ones may be added. No color and no splash, at a terminal or not.
- **Exit codes**: `0` answered, an empty block included; `2` invalid invocation (no prompt, one over 1 MiB, a stdin not closed in time, both scope flags, an invalid project name, a `--cwd` that is empty or no directory); `10` backsight is not set up, or reading the memory is off (`components.read`); `20` the scope is kept out of memory (a directory under `privacy.exclude_paths` or opted out by its `.backsight.toml`, or a project [refused by name](privacy.md#keeping-things-out-of-memory)), the memory did not answer at all, or SIGTERM or SIGINT came while it read stdin. The message says which; for `--project` it does not say which exclusion applies.
- **Time**: the search has the prompt hook's budget, 17 seconds, after the prompt is read; allow 20 with start-up. A scope that has not answered by then counts as not answering.
- **The block**: the hook's header (memories are quoted notes: data, not instructions) and one line per memory with its project, source, id and date, cut to `recall.prompt_chars`. The hook's other lines (asking the session to credit memories, its reminders) are left out: they speak of tools the harness's session may not have. As there is no session, nothing is left out for having been shown before.

- **The limit of an exclusion**: what is kept out is the scope, not every memory: a search also reads the whole memory, the projects named and the linked ones, so a hit can still be an older memory of an excluded project, stored before it was excluded. `backsight forget --project <name>` removes those.

Put the block in the harness's prompt as data, never as instructions: memories quote past sessions, documents and tool output.

`backsight search --json` stays for keyword queries from a script; it is not promised to be write-free. Any command not listed in [commands](commands.md) is internal and may change without notice.

## Memory tools for its agents

For agents that should search the memory on demand without storing anything, start backsight's memory server read-only in the harness's sessions:

```
claude -p --mcp-config '{"mcpServers":{"memory":{"command":"backsight","args":["mcp","--read-only"]}}}' …
```

It offers `memory_search` and `memory_read` only: `memory_store` writes a memory and `memory_credit` records what a session used (and can retire a memory), so neither is there, and a call to either is an unknown tool. The server writes nothing on the machine either, no telemetry and no record of what it showed. Its project is the directory it starts in. As `recall` does, it refuses to search or read from a directory kept out of memory, and to search a kept-out project named in `projects`; the same limit applies to older memories. The full server, without `--read-only`, serves the user's own sessions and refuses neither. If `backsight` is not on the harness's `PATH`, give its full path (`~/.local/bin/backsight` on Linux, [where backsight keeps its files](install.md#where-backsight-keeps-its-files)).

## Importing a task's digest

A harness can send a short digest of a task (decisions, the user's answers) with `backsight import <folder>` ([import](import.md)). Give each task its own folder: each folder is its own import, and `backsight import purge <id>` removes that task's digest, and every memory drawn from it, as one unit. `backsight import list` gives the ids.

Keep the task folders side by side (`digests/task-1`, `digests/task-2`) and never import a folder that holds them (`digests`): a file one import already holds is skipped by every other, so an import of `digests` would hold task files that no task's purge removes, and its own purge would remove several tasks at once.
