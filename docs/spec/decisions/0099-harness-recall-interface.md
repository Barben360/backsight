# 0099 — A read-only recall interface for harnesses: `recall`, `mcp --read-only`, a retention-sweep warning

- **Date**: 2026-12-10
- **Status**: accepted
- **Decided by**: author, issue https://github.com/Barben360/backsight/issues/365 (the five requests of a harness that runs headless Claude Code sessions on the user's machine)
- **Amends**: SPEC §7 (a read-only server), §15 (doctor `retention-sweep`), §17 (`recall`, `mcp --read-only`), A.3 (`transcript-days.jsonl`); 0054 E23 (`recall-prompt` stays the replay gate's, hidden; `recall` is the programs' interface)

## Context
A harness starts `claude -p` sessions on the user's own login. Its sessions stay out of memory already (`CLAUDE_CODE_ENTRYPOINT=sdk-<name>`, the default `privacy.skip_entrypoints`), and `docs/harnesses.md` says which directories to deny its agents and how one `cleanupPeriodDays` in a session's `--settings` sweeps the user's own transcripts. Reading the memory is what is missing:

- `recall-prompt` is the only command that turns a prompt into the block the prompt hook injects. It is hidden, its fields are the replay gate's, and it builds the whole hook environment: the code that writes a live-session record (skipped only because it passes no session id), and a ledger read that logs to telemetry.
- `backsight search` takes keyword queries, not a prompt, and its ledger read can write telemetry too.
- The MCP server offers `memory_store` and `memory_credit` to any agent that loads it.
- Nothing tells the user that a sweep removed transcripts until a rebuild misses them.

## Decision

### 1. `backsight recall`: the prompt hook's recall, for programs
`backsight recall [<prompt>… | --stdin] [--cwd <dir> | --project <name>] [--json]`.

- **What it answers**: the memory block the prompt hook injects for the first prompt of a session: the same query (fenced code dropped, redacted, cut at `recall.query_chars`), scopes (the project with the transverse pool and the linked projects, the whole bank, related and named projects), floors, kind skip, date tie-break, feedback boost and selection (`recall.prompt_hits`, `prompt_hits_max`, `prompt_chars`). The block is the header and the memory lines, exactly the text the hook adds; the hook's closing credit line, its reminder, its project and detector lines are not part of it (they speak of tools and rules of the user's own sessions). Without a session there is no seen set and no sticky muting, and the hook's decision rules (first-prompt length, topic shift, pointers, machine messages, breaker, maintenance) do not apply: the caller asked.
- **Scope**: the project of `--cwd` (default: the current directory) as the hook resolves it (`.backsight.toml`, git main worktree, directory), with the projects it links; or `--project <name>`: that name (the transverse keyword or an alias is the pool's first alias) with its family, no directory's related projects. Both flags: exit 2. A name over 64 characters or with control characters: exit 2.
- **Kept out**: a directory under `privacy.exclude_paths` or opted out by its `.backsight.toml` (`--cwd`), or a project kept out by its name (`--project`, the check of `memory_store` and `memory_credit`: an `exclude_paths` entry on it, or a checkout this PC recorded that is opted out; the transverse pool is exempt): refused, exit 20, nothing searched. The message for `--project` gives no reason: the matching exclusion is a path the caller did not give. The prompt hook still recalls in the user's own excluded sessions; a program reads on the user's behalf and does not.
- **Limit of a refusal**: it covers the scope asked for. The search also reads the whole bank, the projects named and the linked ones, so a hit can still be an excluded project's older memory, stored before the exclusion; `forget --project` removes those. Filtering hits by project would need every project of the bank judged at each prompt, for projects other machines own too.
- **Stdin**: at most 1 MiB, a longer input refused (exit 2) rather than cut, since a cut prompt would be answered as if whole; closed within 10 s (exit 2), so that a caller that forgets to close the pipe gets an answer; SIGTERM or SIGINT meanwhile ends it (exit 20).
- **Output**: `--json` data `{project, linked[], ids[], block, partial}`: `ids` the memories in the block in its order, `block` `""` when nothing passed the floors, `partial` true when a scope failed and another answered. Text: the block and a newline, nothing when empty. Plain look (no splash, no color): the same bytes at a terminal and in a pipe.
- **Exit codes**: 0 answered (an empty block included); 2 invalid invocation (no prompt, a prompt both ways, both scope flags, an invalid name, a `--cwd` that is empty or no directory, the stdin bounds); 10 no config, or `components.read` off; 20 a kept-out scope, or every scope failed (server down, key refused, budget spent), the reason in the message.
- **Time**: the search has the prompt hook's budget (17 s), every scope in parallel; with start-up a caller allows 20 s. What has not answered by then counts as failed.
- **Writes nothing**: no live-session record, no session state, no sticky counts, no breaker or reach record, no telemetry, no feedback journal line, no outbox, no ledger write (the ledger and the shared counts are read read-only; a failed read is not logged; an idle `ledger.db` is opened immutable, since a plain read-only open makes SQLite leave a `-wal` and a `-shm` beside it. With a `-wal` there, from a process at work or one that was killed, even a read-only open creates or rebuilds the `-shm`: `ledger.db` is then not opened, and `ledger.json`, exported after each fold, is read with the hidings journaled since. The answer is the same, unless a crash fell between a fold and its export: the boosts are then one fold behind, the hidings are not). It reads `config.toml`, `secrets.toml`, the entity index, the families file and the ledger.
- **Stability**: the command, its flags, the JSON fields above and the exit codes are kept; fields may be added. The block's wording follows the instruction set, like the hook's.
- `recall-prompt` stays as it is (hidden, the replay gate's fields): the gate compares releases on it.

### 2. `backsight mcp --read-only`
The same server with `memory_search` and `memory_read` only. `memory_store` writes a note; `memory_credit` journals a credit and can retire a memory: both are writes, both are absent, so a call to either is an unknown tool. The server writes nothing either: no telemetry, no `recall` journal line. Its instructions are the short guide without the credit ask and the store rule, and a search answer ends without the credit or citation line. The project is the server's start directory, as for a session without a hook record.

It applies `recall`'s rule at each call, the privacy settings read again: a kept-out start directory refuses `memory_search` and `memory_read`, a kept-out name in `projects` refuses the search, and no message gives a path. The limit is the same (older memories of an excluded project among the whole-memory, named and related hits). The full server is unchanged: it serves the user's own sessions, which read the memory wherever they run.

### 3. The harness page
`docs/harnesses.md` (embedded, written for issue 365 before this decision) keeps its sections and gains the recall contract (§1), the read-only server (§2), and the doctor warning (§5); "Importing a task's digest" says why each task's folder must stand apart (§4).

### 4. Forgetting one task's import: covered, no new code
Checked in the code (`internal/cli/import.go`, `internal/fileimport`): an import's id is derived from the machine and the folder's absolute path, so each folder is its own import; `import purge <id>` deletes every document under that import's prefix and those its manifest lists, with the memories extracted from them, then forgets the folder. One folder per task gives per-task forgetting. The one condition: task folders are siblings, never inside another imported folder (a file an outer import holds is skipped by the inner one, and the outer one's purge takes it). No label on `import`.

### 5. doctor `retention-sweep`
- **Recorded**: `jobs maintain` appends the count of Claude Code transcripts (`projects/*/*.jsonl`, as the `retention` check counts them) by UTC day of last modification to `<state>/transcript-days.jsonl`, with the directory counted (the wired profile's, not the job's environment) and the retention in effect. One count per UTC day and directory, the day's first (a second run after a sweep must not replace the count from before it), the last 8 kept. A directory that cannot be read records nothing. File metadata only: no transcript is opened. doctor itself stays read-only.
- **Compared**: doctor counts the same way and compares with each kept count of the same directory: over the days at least two days before that count's own day (a recent session may still be written) and within the smallest retention in effect from that count to now (less one day: Claude Code's own sweep removes older ones, and raising the retention later does not change what it removed), lost = the kept count's transcripts minus today's, read from the oldest day up to the first that still has one: a sweep leaves nothing older than its period, so a loss that leaves the oldest days is a project deleted or sessions resumed. A directory that cannot be read is "not counted" (info), never "all gone".
- **Warns** when the largest loss is at least 20 transcripts and at least 10 % of that count's: "N transcripts last written between <dates> are gone since <date>", with the fix: restore `~/.claude/projects` from a backup while one still holds them, and look for a session started with its own `cleanupPeriodDays`. Below: ok, the loss in the detail. No count yet: info. A sweep stays visible while a count from before it is kept (8 daily counts) and disappears once the transcripts are back.
- **Why these values**: a sweep removes every transcript older than its period, usually a large share; a user deleting a few sessions, or resuming an old one (its date moves), loses a handful. The retention window keeps Claude Code's own sweep at a short retention from warning.

## Not done
- No `--linked` flag: `--project` brings its family, and a caller wanting another project searches it with its own call.
- No label for `import`: one folder per task does it.
- Codex's rollouts are not counted: the hazard is Claude Code's `cleanupPeriodDays`.
