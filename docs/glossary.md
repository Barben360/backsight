# Glossary

The words these docs, `backsight doctor` and `--help` use, in one or two lines each.

## Hindsight

The open-source memory server backsight installs and runs for you, in Docker or natively ([the native runtime](native-runtime.md), the default on Windows): [vectorize-io/hindsight](https://github.com/vectorize-io/hindsight). It stores what your sessions taught, turns it into memories with an LLM, and searches them.

## Bank

One memory store on the Hindsight server, named by an id. Your memory is the bank `backsight` (`server.bank` in [configuration.md](configuration.md); `claude-memory` on installs before v0.1.4-m5 until `backsight bank rename` moves it). backsight keeps two more beside it: `backsight-docs` holds these docs for `backsight guide search`, and `backsight-control` holds backsight's own records (tombstones, restore epochs). Neither mixes with your memories.

## Memory

One thing the server remembers: a short fact in English, tagged with its project and dated, kept with the documents it came from. A memory is either a raw fact or an observation. `backsight read <id>` shows one.

## Fact

Short for **raw fact**: what extraction writes from one document, one durable statement with a kind (decision, correction, convention, pitfall, state, lesson, plan) and a date. `memory_store` and `backsight store` take every kind but `plan`: plans come from the sessions. Facts you or your agent store with `backsight store` or `memory_store` are raw facts too.

The server also gives each raw fact one of two types, and `backsight stats bank` and the dashboard count them apart. An **agent action** (the server's `experience`) is a fact the extraction model read as something the agent did itself ("I changed the retry delay"); a **fact** (the server's `world`) is everything else, rules and decisions stated in a session included. Both come from the same documents, sessions mostly. The split is the model's judgement, so it moves when the extraction model changes. backsight treats both types alike: recall reads observations, and falls back to both types together.

## Observation

A memory the server consolidates from several raw facts on one subject, and updates as new facts arrive: one observation per subject, holding its current value, since when, and the value it replaced. Most memories that recall returns are observations.

## Document

What a session, a subagent report or a stored fact is sent as: the text the server extracts facts from, with an id such as `conversation:<session>`. Purging a memory deletes the documents it came from.

## Extraction and consolidation

**Extraction** is the server's LLM reading a document and writing its raw facts. **Consolidation** is the server merging raw facts into observations. Both run in the background, on the provider you chose at setup, and are what backsight costs you ([README](../README.md#what-it-costs)).

## Project

The unit memories are grouped by: the Git repository a session ran in (a worktree counts as its main repository), or the directory outside one. A `.backsight.toml` at a repository's root, kept untracked by git, can give it another name ([daily-use.md](daily-use.md#projects-and-the-transverse-memory)).

## Transverse pool

The project that holds what is true everywhere: your preferences, conventions and rules. Sessions started in your home directory or `~/.claude` go there; a stored fact goes there only when named (`--project transverse`, or `project: "transverse"` for Claude), and `backsight memory notes --project transverse` lists the recent ones. Recall always searches it together with the current project. Its names are `projects.transverse` in [configuration.md](configuration.md#projects).

## Related projects

Projects that a repository's untracked `.backsight.toml` lists under `related`: recall searches them together with the current project. A file git tracks is not trusted for `related` or `project`.

## Recall

Finding the memories that match a prompt or a question and bringing them into the agent's context: on each prompt (the prompt hook), at session start (the briefing), and when the agent calls `memory_search`. See [how-it-works.md](how-it-works.md).

## Briefing

The short page the agent gets at session start about the current project: open items, recent work, rules in force. The server writes it from the project's memories, as notes to verify: your words in the session and the project's `CLAUDE.md` or `AGENTS.md` take precedence.

## Credit, confident miss

How a memory shown to the agent counts once its turn is over: a **credit** when the agent reported using it, a **confident miss** when it was shown near the top and the agent, reporting on that turn, did not use it then or later in the session, before the showing settles (at least 30 minutes old and its turn over), **unknown** when the agent never reported. Recall ranks memories by these counts ([how-it-works.md](how-it-works.md#which-memories-helped)).

## Save prompt

The line the prompt hook adds when your prompt looks like a rule, a correction or an approval, asking the agent to store it with `memory_store` if it is durable.

## Retain

Sending text to the server so it becomes memory: Hindsight's word, and backsight's command group (`backsight retain flush`, `backsight retain backfill`). These docs mostly say **send**.

## Settle

A session settles when it ends, or once its last turn is 30 minutes old (the turns of a session still open, once they are 2 hours old): it is then sent. New turns of a session already sent wait for 30,000 characters or 6 hours since its last send (`retain.*` in [configuration.md](configuration.md)), unless the session ends.

## Backfill

Sending your past sessions, the ones each coding tool still keeps on disk, so memory starts with your history. It runs in the background within a spending cap (`backsight retain backfill`).

## Outbox

The local queue where stored facts and subagent reports wait while the server is unreachable. They are sent once it is back; nothing is lost.

## Quarantine

Sessions or notes the server refused or did not store, set aside so they do not block the others. They are kept locally with the reason, and `backsight retain retry-quarantine` tries them again once the cause is fixed. `backsight doctor` counts them.

## Tombstone

The record a purge leaves for each document it deleted: its id, session, project and last turn, never its text. It makes sure the purged turns are never sent again, from your transcripts, a backfill, a retry or another machine, and that a restore of an older backup deletes them again.

## Epoch

Short for **restore epoch**: a counter that each restore of a backup raises on the server. Every machine compares it, and the time of that restore, with the ones it last saw, and when either changed (a host restored on a new machine may count from a number a client already holds), catches up before sending anything: it sends again what the restored backup lacks and purges again what was purged since. `backsight jobs tick` does it.

## Host

The machine that runs the memory server your PCs share: a PC that also runs a coding tool, or a home server set up with `backsight setup --role server`. The server's backups, updates and restores are its job. See [several-pcs.md](several-pcs.md).

## Client

A PC that uses the memory server of another machine, the host, since `backsight connect` (`server.mode = "remote"` in its `config.toml`). It keeps its own transcripts, queue of notes and secrets, and leaves managing the server to the host.

## Connection token

What a PC joins a host with, as a file that `backsight server expose` or `backsight server token` writes on the host: the server's private address and its web UI's, its bank, its API key, its id and Hindsight version, and the host's LLM provider, model and prices, never the LLM key. It holds the API key: carry it yourself, never through a chat.

## Server id

A random id the server keeps in its `<bank>-control` bank, written by `backsight server install` (or by the first connection token made) and carried by every connection token. A client records it at `connect` and checks it, so it notices when another server answers at the host's address; a restore keeps it.

## Split session

A session resumed on two PCs from a copied transcript. Each PC sends the turns the server does not hold from it as the session's next part, so the part both share may be stored twice; doctor's `split-session` check names such sessions.

## Shim

The small program `~/.local/bin/backsight` points to. It always starts the current version of backsight, so an update or a rollback changes one link, and the hooks never call a stale binary. On Windows it is `current.exe`, a copy of the current version, and the command on PATH (`%LOCALAPPDATA%\Programs\backsight\backsight.exe`) is a copy of it: an update renames a running copy aside (`.old-<n>`) and puts the new one in its place ([Windows](windows.md#updates-and-uninstall-while-claude-code-runs)).

## Hooks, plugin, memory tools, skills

How backsight plugs into Claude Code. The **plugin** `backsight` holds the **hooks** (commands Claude Code runs at session start, on each prompt, and so on), the four **memory tools** Claude calls (`memory_search`, `memory_read`, `memory_store`, `memory_credit`, served over MCP) and the **skills** (`/backsight:remember`, `/backsight:pause`, `/backsight:memory-retro`, `/backsight:memory`, `/backsight:doctor`, `/backsight:update`). See [how-it-works.md](how-it-works.md#hooks).

In Codex, the same pieces come as two plugins: `backsight@backsight` (the memory tools, from a server Codex names `backsight`, and the skills, called `$backsight:remember` and so on) and `backsight-hooks@backsight` (the hooks). See [Codex](codex.md). In Mistral Vibe they come as one generated plugin directory (`<vibe home>/plugins/backsight/`): the memory tools as `mcp_backsight.memory_search` and so on, the skills invoked `/backsight:remember` and so on, and the hooks. See [Mistral Vibe](vibe.md).

## Embedding model and reranker

The two small models the server runs on your CPU to search: the **embedding model** (`multilingual-e5-small`) turns text into vectors to find candidates, the **reranker** (`mmarco-mMiniLMv2-L12-H384-v1`) scores each candidate against the query. Both are downloaded from Hugging Face on the server's first start and work across languages.
