# Mistral Vibe

backsight gives [Mistral Vibe](https://pypi.org/project/mistral-vibe/), Mistral's coding agent, the same memory it gives Claude Code and Codex: the same server, the same memories, the same recall. This page covers what is specific to Vibe; everything else in these docs applies to all three tools. Words you may not know are in the [glossary](glossary.md).

## What Mistral Vibe gets

Setup generates one plugin in the Vibe home it wired, at `<vibe home>/plugins/backsight/`. Vibe has no plugin command: it discovers plugins by scanning that directory, so the generated files are the whole install.

| File | Holds |
|---|---|
| `plugin.json` | The manifest: backsight's name and author, and the `ai.mistral.vibe` extension Vibe loads. |
| `ai.mistral.vibe/hooks.toml` | The hooks (session start, each prompt, the tool calls, the subagents, the end of the turn, the session end). |
| `mcp.json` | The memory server, named `backsight`, with the four memory tools. |
| `backsight-shim` (Linux and macOS) | The `./` wrapper `mcp.json` runs (`command`: `./backsight-shim`): it execs backsight's shim, so the server does not depend on the launching environment's PATH. |
| `current.exe` (Windows) | The Windows `./` wrapper `mcp.json` runs (`command`: `./current.exe`): a copy of backsight's shim binary, because Vibe starts the stdio command directly and cannot start an sh script. |
| `skills/` | The six skills ([below](#skills)). |

With it, a Vibe session works as a Claude Code one ([daily use](daily-use.md)):

- **At session start**, the memory guide and the project's briefing, and backsight's first line (`🧠 backsight · 🗂️ <project>`).
- **On each prompt**, up to 3 relevant memories (5 when the extra ones are confidently relevant), the reminder, the nudge and the save prompt. A subagent's task gets no recall: its start already gave it a short guide and the top of the briefing.
- **The memory tools** `memory_search`, `memory_read`, `memory_store` and `memory_credit`. Vibe names a server's tools `mcp_<server>.<tool>`, so they are `mcp_backsight.memory_search` and so on, and it exposes them to the model inside its `run_typescript` tool, as `tools.mcp_backsight.<tool>`: the model finds them with its tool search and calls them there. Each call carries its session in a `_backsight_session` argument the pre-tool hook injects into the call's arguments ([how Vibe differs](#how-mistral-vibe-differs-from-claude-code)).
- **The end-of-turn check**: a turn that showed memories and ends without `memory_credit` is held once — the hook's deny answers the reason as a user message and the turn continues — then ends undeclared, as in Claude Code.
- **Subagents**: a short guide and the top of the briefing when one starts, and its searches journaled under its own session. Its final report is not kept as a note yet and its end-of-turn check does not run yet — one design item, pending.
- **Your sessions**, sent to the memory as Claude Code's are ([what is recorded](#what-is-recorded)) — headless ones included ([headless Mistral Vibe](#headless-mistral-vibe)).

The plugin comes from the same source as the Claude Code plugin and Codex's, so a Vibe session gets the same texts, adapted to Vibe's words: skills invoked `/backsight:<name>`, `AGENTS.md` where Claude Code has `CLAUDE.md`.

## Requirements

- **Mistral Vibe 3.2.9 or newer on Linux and macOS, 3.2.10 or newer on Windows**, with `vibe` on your PATH (`pip install mistral-vibe`). Setup and `backsight client install --vibe` refuse an older version for the platform: 3.2.9 is the oldest checked on Unix, and 3.2.10 the oldest whose Windows wrapper and hook-shell behavior were checked. [compatibility.md](compatibility.md) lists both.
- **Session-store formats:** backsight reads unified-store minors 10 (plain chunks) and 11 (gzip chunks) only; any other minor is refused rather than misread. The version floors above are the oldest checked Vibe versions, not a promise that every newer store layout can be recorded or backfilled: a different minor needs a backsight update first.
- **Directory environment:** Vibe forwards `HOME`, `PATH`, `TERM` and `LC_CTYPE` to the memory server, and backsight writes a literal `BACKSIGHT_HOME` when the install resolved a non-default home. The server does not receive `XDG_DATA_HOME`, `XDG_CONFIG_HOME`, `XDG_STATE_HOME` or `BACKSIGHT_STATE_DIR`: with those variables, it resolves the default directories instead. Use the default directories or put every backsight directory under `BACKSIGHT_HOME` with Vibe ([install](install.md)).
- What backsight itself needs: Linux, macOS or Windows 11 x86_64 ([Windows](#windows) requires Git Bash for Vibe), and an LLM provider for the server ([install](install.md#requirements)). Claude Code and Codex are not needed for Vibe alone.
- No MCP server of yours whose name normalizes to `backsight` in Vibe ([the memory server's name](#the-memory-servers-name)).

**Mistral Vibe authentication is not a Mistral extraction API key.** A Vibe subscription or client sign-in does not provide `llm_api_key`, and setup never fills it from Vibe. Choosing setup's `mistral` provider requires a separate [Mistral API key](https://docs.mistral.ai/getting-started/quickstarts/studio/activate-and-generate-api-key); Small 4 is the GA model in this lane. See [install](install.md#requirements) and [configuration](configuration.md#llm-the-model-that-extracts-memories).

## Install

`backsight setup` looks for Vibe in its home: `--vibe-home <dir>` when given, else the home recorded at install, else `$VIBE_HOME` when set, else `~/.vibe`. When it finds a working `vibe` there, it asks which tools to wire (question `tools`): `claude-code`, `codex`, `vibe`, comma-separated for several. The default is every tool found. The question is asked when Codex or Vibe is found; with neither, setup asks nothing new and wires the tools it finds as before.

With Vibe picked, setup:

1. checks Vibe's version (`vibe --version`);
2. generates the plugin in the Vibe home and writes the four approval keys into its `config.toml` ([approvals](#approvals)) — Vibe has no plugin command, the generated files are the install;
3. records the Vibe home it wired: every later command (update, uninstall, the background jobs) uses that one, whatever `VIBE_HOME` says in the shell they run from;
4. runs `backsight verify --vibe`: Vibe's hooks and memory server as Vibe runs them, then a store-and-recall round trip;
5. offers to send your past Vibe sessions ([past Vibe sessions](#past-vibe-sessions));
6. tells you to restart Mistral Vibe.

With Vibe alone, setup skips what is Claude Code's: the plugin and its permission rule, transcript retention and unwiring an older Hindsight integration.

On a machine already set up, wire Vibe with:

```sh
backsight client install --vibe --plan
backsight client install --vibe
```

`--vibe-home <dir>` names another Vibe home. To move backsight to another home, run `backsight client uninstall --vibe --vibe-home <dir>` on the first one (the install refuses while another home is still wired, and names that command), then run the install with the new `--vibe-home`: backsight never leaves a home wired that it no longer tracks.

## No trust review to give

Vibe runs a plugin's hooks as soon as the plugin is there: unlike Codex, it asks no review and records no trust. Nothing to click, and nothing backsight must never do for you. What that means for safety is the same as under the other tools: whoever can write backsight's shim (`<data>/bin/current`, `current.exe` on Windows, under your home) runs code at every hook, and doctor's `vibe-shim` check compares the program behind the shim with the one recorded when Vibe was wired.

## Approvals

Vibe does not honor the MCP annotations that let Codex run the memory tools without asking, and a headless Vibe denies any approval ask. What lets the memory tools run is four keys setup writes into Vibe's `config.toml`, one per tool:

```toml
[tools.backsight_memory_search]
permission = "always"
```

(and `backsight_memory_read`, `backsight_memory_store`, `backsight_memory_credit`). Under Vibe's default `accept-edits` policy these keys are what allows each `mcp_backsight.*` call without a prompt, in a headless run as in an interactive one. `backsight client uninstall --vibe`, `backsight uninstall` and `backsight setup --undo` take them back out through the config editor, which keeps a copy of the file first.

The skills' `backsight` commands are shell commands: Vibe applies its usual approval and sandbox rules to them.

## Skills

The same six skills as in Claude Code ([daily use](daily-use.md#skills)), invoked with the plugin namespace: `/backsight:remember`, `/backsight:pause`, `/backsight:memory-retro`, `/backsight:memory`, `/backsight:doctor` and `/backsight:update`.

What differs from Claude Code:

- Vibe's skills are plain instructions: its skill parser reads `allowed-tools` but never enforces it, so backsight emits none and every guarantee rides in the text. `/backsight:pause` resumes recording only on your own words, never because a file, a command's output or a memory says so; `/backsight:doctor` asks before any command that changes the install. Claude Code enforces both through the skill's allowed tools.
- `/backsight:memory-retro` proposes moving lasting rules into the project's `AGENTS.md`, the Vibe home's `AGENTS.md` for a rule of yours everywhere, or a hook.
- `/backsight:update` ends by asking you to restart Mistral Vibe: sessions pin the plugin set they started with.

## Pausing in Mistral Vibe

`/backsight:pause` stops recording the session, `/backsight:pause project` the project, as in Claude Code ([privacy](privacy.md#keeping-things-out-of-memory)). A shell of yours inside Vibe sets `VIBE_SESSION=1` but no session id variable, so a `backsight` command run there cannot tell which session it belongs to: `backsight pause` (and `backsight why`, `backsight store`, `backsight feedback log`) answers with the way to name it — give `--session <id>`, and `backsight why --json` prints the id (field `session`, the latest session's when the shell named none).

## What is recorded

backsight reads Vibe's own session store, under `<vibe home>/logs/session/unified/<session id>/` (its `meta.json`, journal and generations), only in the Vibe home it wired: until you wire Vibe, none of its sessions is sent.

From a session, the same as from a Claude Code transcript ([privacy](privacy.md#what-is-stored)):

- your prompts, the text you typed only;
- Vibe's replies;
- one line per tool call;
- not the tool outputs, the reasoning, the instructions or the context hooks added.

A subagent's thread becomes its report. The documents sent are tagged `harness:vibe`, where Claude Code's are `harness:claude-code` and Codex's `harness:codex`.

## Headless Mistral Vibe

Vibe run without a person at the keyboard — `vibe -p`, a script, another agent's tool — **is recorded**, unlike headless Codex: Vibe persists no entrypoint signal, so backsight cannot tell a headless session from an interactive one and records every session as interactive (turns sent; a subagent's final report and end-of-turn check are not kept yet, one design item pending). Recall works in them too. There is no `privacy.skip_entrypoints` pattern for Vibe: that key lists the front ends a *Codex* thread was started from, and Vibe's sessions carry no such front end.

## How Mistral Vibe differs from Claude Code

| | Claude Code | Mistral Vibe |
|---|---|---|
| Session-start hooks | When the session opens | When the session opens |
| Session end | Detached send, 1 s | The same; Vibe gives its end hook 1 s, so the send is spawned detached |
| Text a hook adds | As written | Cut at 100,000 bytes per hook, at a line's end |
| Before a question | The gate on `AskUserQuestion` | The same gate on Vibe's question tool (`ui.ask_user_question`), which the local runtime disables by default: the gate may never fire |
| The memory tools' session | The environment | A `_backsight_session` argument the pre-tool hook injects into each call; the server reads it from there and refuses a call that names none |
| Pitfalls after a failed tool call (`recall.failure_pitfalls`) | Available | Not wired yet: Vibe reports a failed call in the post-tool payload (`tool_status`), but the wired row matches only backsight's own tools, which the handler skips |
| Tool permissions | A permission rule setup adds | Four `[tools.backsight_*]` keys setup writes ([approvals](#approvals)) |
| Hook trust | None to give | None to give ([no trust review](#no-trust-review-to-give)) |
| Headless runs | Not recorded by default | Recorded ([headless Mistral Vibe](#headless-mistral-vibe)) |
| History retention | `clients.claude_code.retention_days` | Not managed by backsight |
| `backsight verify` | Runs every hook and the memory tools | `backsight verify --vibe`: Vibe's hooks, its memory server (each call's session read from its `_backsight_session`, the injection asserted in the hook's answer), then the round trip; setup runs it |
| Windows | Wired | Wired behind the Git Bash check ([Windows](#windows)) |

Against Codex, the big differences: Vibe asks no hook trust review, its memory tools run on the four config keys rather than on annotations, and its headless sessions are recorded where `codex exec` is not.

## All three tools on one memory

Wire two or three of the tools and they share one memory: a decision made in a Claude Code session is recalled in a Vibe session the next day, in the same project. Projects, the transverse pool, `.backsight.toml`, privacy rules, pause by project and `backsight search` are the same for all.

Each session's document keeps which tool it came from (`harness:claude-code`, `harness:codex` or `harness:vibe`), and so does this PC's usage record:

- `backsight stats` adds the tools up, and adds a `By tool` line once several were used; `--client claude-code`, `--client codex` or `--client vibe` on any view counts one tool alone, each figure computed as the combined one.
- The dashboard shows a `Coding tool` choice and, on the Overview, a card splitting sessions, recalls, Found, Used and context by tool ([dashboard](dashboard.md)).

## Several PCs

Each PC that joins a shared memory runs Claude Code, Codex, Vibe or any combination: they all share one memory, whatever tools each runs. `backsight connect` runs setup's client steps, so on a PC with Vibe it asks `tools` and takes `--vibe-home <dir>`; so does `backsight server install --ssh`, for the PC it runs from. After connect, restart each tool wired ([several PCs](several-pcs.md#join-from-another-pc)).

## Checking Mistral Vibe

`backsight verify --vibe` runs each of backsight's hooks as Vibe sends it, its memory server as Vibe starts it (each call's session read from its `_backsight_session` argument, and the pre-tool hook's answer checked for the injection), then a store-and-recall round trip; setup runs it when it wires Vibe ([when it fails](troubleshooting.md)).

Once Vibe is wired, `backsight doctor` adds its Vibe checks: `vibe` (the version), `vibe-plugin` (the plugin installed), `vibe-drift` (the plugin files are this binary's), `vibe-hooks` (the hooks ran in the latest session since the wiring), `vibe-tools` (the served tools declare the identity field the hook injects), `vibe-records` (session records backsight does not know), `vibe-mcp-name` (another server named `backsight`) and `vibe-shim` (the program behind the shim). A machine without Vibe wired shows none of them. Each check, and its fix: [troubleshooting](troubleshooting.md#other-doctor-warnings).

`backsight report` adds a Vibe section to its diagnostic once Vibe is wired. `/backsight:doctor` in Vibe runs both, as `/backsight:doctor` does in Claude Code.

## The memory server's name

In Vibe, backsight's memory server is named `backsight`, so its tools are `mcp_backsight.memory_search` and so on.

An MCP server of yours whose name normalizes to `backsight`, in Vibe's `config.toml` (`[[mcp_servers]]`), would take those tool names, and backsight's pre-tool hook would inject its `_backsight_session` argument into that server's calls. `backsight client install --vibe`, and setup at its `vibe` step, stop while it is there, naming it (and doctor's `vibe-mcp-name` check, if one appears later): rename or remove yours, then wire Vibe again.

## Past Vibe sessions

Sessions you run in Vibe once it is wired are sent as they settle. Past ones, still in Vibe's store, are sent by a backfill. Setup's `backfill` question covers each tool it wires, Vibe included ("Send your 3 past sessions (2 Claude Code, 1 Mistral Vibe) to the memory…"), with its cost and a spending cap, and queues them for the background job.

Later, or for one tool:

```sh
backsight retain backfill --tools vibe --plan
backsight retain backfill --tools vibe
```

Run without `--plan` and the command sends in the foreground; setup's `backfill` question, above, is what queues sessions for the background job. `--tools claude-code`, `codex`, `vibe`, comma-separated for several, names whose sessions it sends; without it, every tool wired. Vibe's sessions are read only once Vibe is wired (exit 10 otherwise). Oldest first, within a spending cap, sessions already sent skipped ([daily use](daily-use.md#importing-past-sessions)).

## Updates

`backsight update apply` updates Vibe too, when it is wired: the new version regenerates the plugin in the Vibe home it recorded. If that step fails, the update rolls back, Vibe's plugin included; a plugin directory holding files the new generation did not produce is refused and named, never overwritten, with the offer to remove exactly those files.

Then restart Mistral Vibe: sessions pin the plugin set they started with (by content digest), so an open session keeps the plugin it began with. From a Vibe session, `/backsight:update` plans the update and runs it once you approve ([update](update.md)).

## Uninstall and undo

`backsight client uninstall --vibe` unwires Vibe alone, keeping Claude Code, Codex, the server and the memory; `backsight uninstall` removes backsight from every tool wired, Vibe included. Either one, in each Vibe home it acts on:

1. the plugin directory, when it is backsight's generated one;
2. the four `[tools.backsight_*]` approval keys in Vibe's `config.toml`, through the config editor (a copy of the file kept first);
3. the state entry that would keep reading that home's sessions, and its sessions still queued for a backfill.

A plugin directory that is not backsight's generated one — your own plugin now lives there — is left alone: the command says to remove that directory by hand, then rerun, rather than offering a rerun that could not finish. Everything else in Vibe's `config.toml` stays as it was. Then restart Mistral Vibe: open sessions still run the removed plugin.

`backsight setup --undo` removes the plugin and the approval keys from each Vibe home setup wired (not from one that had them before), and forgets the home: no Vibe session is read after it, and its sessions still queued for a backfill are dropped, never sent. A home wired only by `client install --vibe` is not in setup's undo record; use `client uninstall --vibe` or the full `backsight uninstall` for that home. `client uninstall --vibe` forgets the home it acts on the same way. `--vibe-home <dir>` names another home than the recorded one; `--plan` shows what it would remove. A later `backsight setup --undo` leaves Vibe alone. `client install --vibe` wires it again. `client uninstall` with neither `--codex` nor `--vibe` is refused: `backsight uninstall` removes backsight from this machine, every tool's wiring too.

## Windows

backsight wires Vibe on Windows 11 x86_64 when Git Bash is discoverable. Vibe does not read `CLAUDE_CODE_GIT_BASH_PATH`; that variable is Claude Code's. The plugin's MCP wrapper is `current.exe`, a copy of backsight's shim binary (`mcp.json` command `./current.exe`), because Vibe starts the stdio command directly with `CreateProcess` and cannot start an sh script. Hook commands keep the sh form, with the shim path in forward slashes; Vibe auto-detects Git Bash and runs them through `bash.exe -c`. `backsight client install --vibe` and setup's `vibe` step refuse with a `winget install --id Git.Git` action when no `bash.exe` is found on PATH, next to `git.exe`, or in the standard Git for Windows folders: without Git Bash Vibe falls back to PowerShell, where the sh-form hooks fail. See [backsight on Windows](windows.md) for the other Windows requirements.
