# 0104 — Mistral Vibe support: the same memory in Mistral Vibe as in Claude Code and Codex, on one server

- **Date**: 2026-12-29
- **Status**: proposed (the agent's, after the block-1 spike; the author's acceptance pending; D7 ruled by the author 2026-12-29)
- **Decided by**: the agent, from spike C15 (`docs/spec/research/C15-vibe-spike.md`) and its fixtures (`internal/testdata/vibe/3.2.9/`); every fact cited there is marked observed or source. Epic: https://github.com/Barben360/backsight/issues/502; blocks: issues #503–#512.
- **Amends**: SPEC §4 (the `harness:` tag comes from the client: `harness:vibe` beside `harness:claude-code` and `harness:codex`), §5 (the integration becomes one client of three), §6.2 (the Vibe event map, D3), §7 (the server's session per call, hook-injected for Vibe, D4), as 0085 did for Codex.

## Context

The spike ran a real Mistral Vibe CLI 3.2.9 (latest stable on PyPI) from a clean venv against a fake model and a probe MCP server. The facts that drive the design, all in C15:

- The runtime is the bundled Rust `vibe-rs` with the local harness as default; a headless session's static tools are the harness's, and **MCP tools are not in that list**: the model discovers them via `search_tool_functions` as `mcp_<server>.<tool>` and calls them via `run_typescript` (exposure `programmatic`).
- Hooks are `hooks.toml` `[[hooks]]` entries (nine events), JSON on stdin, JSON answers on stdout; **native plugins can carry hooks** (`ai.mistral.vibe/hooks.toml`), adapted Claude-format plugins cannot (partial map, and they do not run yet); **no Codex-style trust hashes exist**.
- `additional_context` works on `session_start` and `pre_agent` (both land in the user message — observed); `pre_tool` deny blocks a call and rewrites `tool_input` (strictly re-validated against the tool's schema); `post_agent` deny injects the reason as a new user message (the Stop-block equivalent); `post_tool` carries `tool_status` success/failure (failure pitfalls exist, unlike Codex).
- **A stdio `tools/call` carries no `_meta` and no session environment variable exists**; the server process starts in the session workspace with a 4-variable allowlist env. The working identity channel is the `pre_tool` hook's `tool_input` rewrite (observed end-to-end).
- MCP annotations (`readOnlyHint` & co.) are **not honored** for approval; headless denies any `ask`; `[tools.<server>_<tool>] permission = "always"` makes the call run headless (observed both ways).
- The session store is the unified layout (journal + generations + chunks + meta.json); resume continues the same folder (observed); **no headless/entrypoint field is persisted**.

## Decision

### D1 — The client layer
One adapter per client, Vibe third. `internal/harnessid` gains `Vibe = "vibe"` (the `harness:vibe` tag, the statistics `client` field); `internal/harness/vibe*.go` implements the `Adapter` interfaces beside `Claude{}` and `Codex{}`, registered in `known` first, moving to `adapters` once install (block 3) and conversations (block 6) land — the Codex path. `[clients.vibe]` beside `[clients.codex]`; per-client state, stats and dashboard split tolerate three tools. No behaviour change for the existing two.

### D2 — Delivery: a native Vibe plugin, not a hooks.toml edit
backsight's Vibe integration is a **native plugin** `backsight` (manifest `plugin.json`, "Agent Plugins 1.0" + the `ai.mistral.vibe` extension) generated from the same source as the Claude Code plugin and Codex's plugins, installed in the user scope `~/.vibe/plugins/backsight/` (a copy, as Codex's marketplace cache is), carrying:
- `ai.mistral.vibe/hooks.toml` — the hooks (D3);
- `mcp.json` — the memory server, stdio, the shim with `mcp --harness vibe`, `env` holding `BACKSIGHT_HOME` as a **literal** (no `env_vars` forwarding exists on Vibe);
- `skills/` — the six skills.

Rejected, with the spike's evidence: editing the user's `~/.vibe/hooks.toml` (0085 D5's lesson — a file the user owns, its undo and drift; Vibe gives no trust hashes to compensate); an adapted Claude-Code-format plugin (hooks import partially and do not run yet, C15 §2). Notes: Vibe has no per-hook trust review, so nothing to trust on the user's side; sessions pin the plugin set by content digest, so an update takes effect on new sessions; enablement via the manifest's `defaultEnabled` / `enabled_plugins` config; install, update, drift and uninstall are file copies plus config-editor keys (D5), never edits behind Vibe's back. Whether a plugin-provided `mcp.json` server takes the group name `mcp_backsight` from its `mcpServers` key is to be verified in block 3 (the config-file path was observed; the plugin path is source-only).

### D3 — The event map
| backsight event | Vibe event | match | Notes (evidence in C15) |
|---|---|---|---|
| `session-start` | `session_start` | `re:startup\|resume\|clear\|fork` | Guide + briefing via `additional_context` (observed landing in the user message). Fires at the first message; never for subagents. |
| `user-prompt-submit` | `pre_agent` | `main` | Recall via `additional_context`; `main` excludes subagent tasks (their start already gave the guide, D3-sub). |
| `pre-tool-use` (question gate) | `pre_tool` | `re:ui.ask_user_question\|ask_user_question\|ui_ask_user_question` | Wired, but the tool is **disabled by default** in the local runtime (`disabled_tools`) — the gate may never fire; to confirm with it enabled (C15 §7). |
| `post-tool-use` | `post_tool` | `mcp_backsight.*` | Journaling shows and credits; `tool_call_id` is the composite `typescript:…` id; payload has `session_id` but no `turn_id`. |
| `post-tool-use-failure` | `post_tool` | `mcp_backsight.*` + `tool_status = failure` | **Wired on Vibe** (unlike Codex): `post_tool` carries `tool_status`/`tool_error`, so the pitfalls hook has its signal. Block 4 confirms the exact payload shape on a failure. |
| `stop` (end-of-turn credit check) | `post_agent` | `main` | `decision: deny` + the credit reason, **once per turn** (deny-once guard), injects the reason as a user message (observed); `post_llm`/`post_agent` share a 3-retry budget, which bounds the hold. |
| `session-end` | `session_end` | `re:exit\|clear\|other` | Background, output ignored: the detached `retain flush` unchanged. |
| `subagent-start` / `subagent-stop` | no direct event | — | Block 4 design point from C15 §4: short guide via `pre_agent` on the child's first turn (`parent_session_id` set, `agent_name` = child type; a `main` match never fires for subagents, so the guide hook matches the child's agent name or `*`, guarded by `parent_session_id`); the report via `post_agent` `response_text` on the child session. |
| — | `pre_llm`, `post_llm`, `notification` | — | Not wired (too fine-grained / background-only); `notification` `approval_requested` stays observable for doctor. |

Every injected text stays under a per-handler byte cap to be measured in block 4 (Codex's is 9 000 bytes; Vibe's spill/cut behavior was not measured — C15 open point).

### D4 — MCP identity: the hook injects the session into the call
The memory server cannot read a session from `_meta` or its environment on Vibe 3.2.9 (C15 §5). The channel that works, observed end-to-end: backsight's `pre_tool` hook on `mcp_backsight.*` answers `hook_specific_output.tool_input` with the call's arguments **plus `_backsight_session: <the payload's session_id>`**; the four tools' input schemas declare `_backsight_session` as an optional string (the runtime re-validates rewrites strictly — an undeclared field is refused, observed); the server reads the session from the arguments and **fails closed when the field is absent** (hooks not trusted ⇒ no identity ⇒ `memory_credit` refused, short ids unresolved, `memory_store` refused, as Codex's ruling). The hook overwrites any model-supplied value, and `memory_credit` verifies its ids against the shows the `post_tool` hook journaled for that session — a spoofed session id has no journal and is refused. Consequences recorded: the memory tools **require the hooks to run** on Vibe (unlike Codex, where `_meta` carried identity independently); `backsight pause` from inside a Vibe shell has no session variable to read — `--session <id>` only, the id surfaced by `backsight why`/doctor (block 7 UX point). The clean fix is upstream: file a request with Mistral for a session `_meta` on stdio calls (Codex's mechanism); D4 is the interim mechanism, and block 5 re-visits it if upstream lands.

### D5 — Approvals: per-tool config keys, required
Setup writes `[tools.backsight_memory_search]`, `[tools.backsight_memory_read]`, `[tools.backsight_memory_store]`, `[tools.backsight_memory_credit]` each with `permission = "always"` into the user `config.toml` through the config editor (pre-image, journal, undo) — **required on Vibe**, not a fallback: annotations are not honored and headless denies any `ask` (both observed). Uninstall and `setup --undo` remove exactly these keys. The key uses the server name (`backsight_memory_search`), not the group name (`mcp_backsight`) — observed in the effective config.

### D6 — Conversations
Vibe sessions are read from the unified store under the recorded Vibe home, only once Vibe is wired (the Codex recording-consent ruling). Resume continues the same document (observed), a fork is a new document, a subagent's folder is its report (source). **The read path is block 6's to settle with fixtures**: parsing the journal + chunks + projection states, vs the `--output-dir` export, vs an app-server client — C15 §8 lists the layouts; the store format is versioned (`mistral.vibe.unified-session-store/v1`) and the reader must refuse unknown minors rather than misread.

### D7 — Headless filtering: record as interactive, follow-up issue for a signal
No headless/entrypoint field is persisted in the store (C15 §8); the connection-level `entrypoint` and session-create `headless` flag are transient. **Ruled by the author (2026-12-29)**: Vibe sessions are **always recorded as if interactive**; `privacy.skip_entrypoints` gains no Vibe pattern yet (nothing reliable to match); the fragile system-prompt-wording detector is not built. Follow-up issue **#513** tracks finding a reliable signal — upstream request for a persisted entrypoint field, approval settlements recorded `by="headless"`, store minors — and defining the skip pattern and its migration when one exists. Block 6 records everything in the meantime.

### D8 — Minimum version
**3.2.9** (latest stable on PyPI on 2026-12-29): every observed fact was recorded on it; older releases were not run. Setup and doctor refuse an older `vibe`.

### D9 — Texts and skills
Skills invoked `/backsight:<name>` (plugin-namespaced, Vibe's `/plugin:skill` syntax); retro targets `AGENTS.md` (user and project rule files exist, C15 §9); the instruction set gains a version in block 7; user-visible texts name Mistral Vibe, never "harness".

## Tests that must bite
- **Generator** (block 3): the plugin's `ai.mistral.vibe/hooks.toml` passes Vibe's strict plugin validation; every handler's command ends with `hook --harness vibe <event>`; the post-tool matcher is `mcp_backsight.*` and matches `mcp_backsight.memory_search`, not `mcp__backsight__memory_search`.
- **Hook input** (block 4): each fixture of `internal/testdata/vibe/3.2.9/hooks/` decodes; `pre_tool`/`post_tool` leave `TurnID` zero; a payload with `parent_session_id` set gets no prompt recall; the `session_start` fixture pair (startup/resume) decodes with its `source`.
- **Identity** (block 5): a call without the injected field is refused where the session matters; the hook's rewrite reaches the server (fixture `mcp/tools-call.hook-injected-session.json`); a model-supplied `_backsight_session` is overwritten by the hook; an undeclared field in the schema is refused by the runtime (fixture `model/tool-result-pre-tool-deny.txt` shows the strict-validation denial shape).
- **Approvals** (blocks 3, 5): the effective config carries the four `[tools.backsight_*]` keys (fixture `approvals/effective-tools-config.json`); without them a headless call is denied (fixture `approvals/headless-denied.stderr.txt`).
- **Context and stop** (block 4): the `session_start` + `pre_agent` `additional_context` answers land in the user message (fixture `model/messages-context.json`); a `post_agent` deny injects its reason as a user message once (fixture `model/messages-post-agent-deny.json`).
- **Conversations** (block 6): the store fixtures (`session/`) parse; a resume pair is one document; an unknown store minor is refused, never misread.

## Blocks
The epic's table (issues #503–#512) stands, with this decision as block 1's output together with C15 and the fixtures. Block 2 (client layer) can start now; blocks 3–6 run in parallel once it merges. Block 5 owns the upstream identity request (D4); block 6 owns the read-path spike (D6) and records everything per the ruled D7, with #513 tracking the headless-signal work.

## Out of scope
- The `target` runtime (external `mistralai.vibe.harness`) and the ACP/desktop clients beyond what the CLI plugin model gives them.
- Remote/registry plugins and account-scoped features.
- Any Vibe-side memory feature: none was found in 3.2.9 (no equivalent of Codex's own memories); if one appears, an import block follows #287's model.
- Keeping backsight in step with such a feature after an import.

## To confirm with a real model (the author, block 10)
- A real model discovers and calls `mcp_backsight.memory_search` via `search_tool_functions` + `run_typescript` as the guide asks, and answers the post_agent credit nudge with `memory_credit`.
- The question gate with `ask_user_question` enabled.
- Subagents end-to-end (spawn, hook payloads, report) — source-only so far.
- The per-handler injected-text cap on Vibe.
- Tokens per session, for the live-proof budget.
