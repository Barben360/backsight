# 0104 — Mistral Vibe support: the same memory in Mistral Vibe as in Claude Code and Codex, on one server

- **Date**: 2026-12-29
- **Status**: proposed (the agent's, after the block-1 spike; the author's acceptance pending; D7 ruled by the author 2026-12-29; amended after the independent review of 2026-12-29 — fixture blockers B1/B2/M1/M2 fixed, design amendments in D3/D4/D5 marked *pending author sign-off*)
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
**Home and profile** (added after the independent review; C15 §9): the Vibe home is `$VIBE_HOME` when set and non-empty, else `~/.vibe` (source: `vibe/utils/vibe_home.py:8-16`), resolved once at setup or client install and **recorded per client** (the `HomeRecorder` pattern Codex uses), never re-read from the shell; a `--vibe-home` flag overrides. User config `$VIBE_HOME/config.toml`, user hooks `$VIBE_HOME/hooks.toml`, user plugins `~/.vibe/plugins/<name>/`.

### D2 — Delivery: a native Vibe plugin, not a hooks.toml edit
backsight's Vibe integration is a **native plugin** `backsight` (manifest `plugin.json`, "Agent Plugins 1.0" + the `ai.mistral.vibe` extension) generated from the same source as the Claude Code plugin and Codex's plugins, installed in the user scope `~/.vibe/plugins/backsight/` (a copy, as Codex's marketplace cache is), carrying:
- `ai.mistral.vibe/hooks.toml` — the hooks (D3);
- `mcp.json` — the memory server, stdio, the shim with `mcp --harness vibe`, `env` holding `BACKSIGHT_HOME` as a **literal** (no `env_vars` forwarding exists on Vibe);
- `skills/` — the six skills.

Rejected, with the spike's evidence: editing the user's `~/.vibe/hooks.toml` (0085 D5's lesson — a file the user owns, its undo and drift; Vibe gives no trust hashes to compensate); an adapted Claude-Code-format plugin (hooks import partially and do not run yet, C15 §2). Notes: Vibe has no per-hook trust review, so nothing to trust on the user's side; sessions pin the plugin set by content digest, so an update takes effect on new sessions; enablement via the manifest's `defaultEnabled` / `enabled_plugins` config; install, update, drift and uninstall are file copies plus config-editor keys (D5), never edits behind Vibe's back. Whether a plugin-provided `mcp.json` server takes the group name `mcp_backsight` from its `mcpServers` key is to be verified in block 3 (the config-file path was observed; the plugin path is source-only).

### D3 — The event map
Matchers are written as the TOML strings they will be (observed grammar, C15 §3, fixture `matcher/results.json`: fnmatch glob case-insensitive; `re:` full-match regex with plain `|` alternation and escaped dots; a non-match is skipped silently):

| backsight event | Vibe event | match | Notes (evidence in C15) |
|---|---|---|---|
| `session-start` | `session_start` | `session_start` sources (code below) | Guide + briefing via `additional_context` (observed landing in the user message, after the `pre_agent` context — observed order). Fires at the first message (source: SKILL.md; not separately fixtured). Never for subagents. |
| `user-prompt-submit` | `pre_agent` | `"main"` | Recall via `additional_context`; `main` excludes subagent tasks (their start already gave the guide, rows below). |
| `pre-tool-use` (question gate) | `pre_tool` | question tool (code below) | Wired, but the tool is **disabled by default** in the local runtime (`disabled_tools`, observed) — the gate may never fire; to confirm with it enabled (C15 §7). |
| `pre-tool-use` (**identity**, added after the independent review — D4 depends on it) | `pre_tool` | `"mcp_backsight.*"` | Injects `_backsight_session` (and the D4 nonce) into `tool_input` before the call reaches the server (observed end-to-end, C15 §5). Without this row the map omits the handler D4 relies on. |
| `post-tool-use` | `post_tool` | `"mcp_backsight.*"` | Journaling shows and credits; `tool_call_id` is the composite `typescript:…` id; payload has `session_id` but no `turn_id`. |
| `post-tool-use-failure` | `post_tool` | `"mcp_backsight.*"` + `tool_status = "failure"` | **Wired on Vibe** (unlike Codex): `post_tool` carries `tool_status`/`tool_error` (observed failure payload, `hooks/post_tool.failure.json`), so the pitfalls hook has its signal. |
| `stop` (end-of-turn credit check) | `post_agent` | `"main"` | `decision: deny` + the credit reason, **once per turn** (deny-once guard), injects the reason as a user message (observed); `post_llm`/`post_agent` share a 3-retry budget, which bounds the hold. |
| `session-end` | `session_end` | `session_end` reasons (code below) | Background, output ignored: the detached `retain flush` unchanged. |
| `subagent-start` | no direct event | child agent name, guarded by `parent_session_id` | **Amended after the independent review, pending author sign-off.** Short guide via `pre_agent` on the child's first turn: `parent_session_id` is set and `agent_name` is the child's type (source, C15 §4); a `main` match never fires for subagents, so the guide hook matches the child's agent name (or `*`) and checks `parent_session_id` is non-null. No fixture yet — block 4 records it. |
| `subagent-stop` (report + end-of-turn check) | `post_agent` on the child session | child agent name, guarded by `parent_session_id` | **Amended after the independent review, pending author sign-off.** The report gate (SPEC §6.2 SubagentStop) reads `response_text`; the subagent's end-of-turn credit check runs here too — the `main` row above never fires for children, so without this row subagents get no credit check (the review's M9). **Show journaling rule (proposal)**: a child's `post_tool` on `mcp_backsight.*` fires with the child's `session_id` (source: children inherit bindings, all turn events fire in them), so subagent shows are journaled under the child session and `memory_credit` checks against the child's journal — same rule as root sessions, no special case. No fixture yet — block 4 records it. |
| — | `pre_llm`, `post_llm`, `notification` | — | Not wired (too fine-grained / background-only); `notification` `approval_requested` stays observable for doctor (observed payload). |

The exact `match` strings, as TOML (observed grammar, C15 §3, fixture `matcher/results.json`: fnmatch glob case-insensitive; `re:` full-match regex with plain `|` alternation and escaped dots; a non-match is skipped silently):

```toml
# session_start sources
match = "re:startup|resume|clear|fork"
# session_end reasons
match = "re:exit|clear|other"
# question gate (tool disabled by default in the local runtime — see the row above)
match = "re:ui\.ask_user_question|ask_user_question|ui_ask_user_question"
# memory tools (identity injection, journaling, failure pitfalls)
match = "mcp_backsight.*"
# main-session-only rows (recall, credit hold)
match = "main"
```

Every injected text stays under a per-handler byte cap to be measured in block 4 (Codex's is 9 000 bytes; Vibe's spill/cut behavior was not measured — C15 open point).

### D4 — MCP identity: the hook injects the session into the call
The memory server cannot read a session from `_meta` or its environment on Vibe 3.2.9 (C15 §5). The channel that works, observed end-to-end with the payload's real session id (fixture `mcp/tools-call.hook-injected-session.json` + `runs.json`; injector `hooks/answers/inject_session.py`): backsight's `pre_tool` hook on `mcp_backsight.*` (D3 row) answers `hook_specific_output.tool_input` with the call's arguments **plus `_backsight_session: <the payload's session_id>`**; the four tools' input schemas declare `_backsight_session` as an optional string (the runtime re-validates rewrites strictly — an undeclared field is refused, observed fixture `model/tool-result-strict-validation.txt`); the server reads the session from the arguments and **fails closed when the field is absent** (hooks not trusted ⇒ no identity ⇒ `memory_credit` refused, short ids unresolved, `memory_store` refused, as Codex's ruling). Consequences recorded: the memory tools **require the hooks to run** on Vibe (unlike Codex, where `_meta` carried identity independently); `backsight pause` from inside a Vibe shell has no session variable to read — `--session <id>` only, the id surfaced by `backsight why`/doctor (block 7 UX point).

**Spoofing amendment, added after the independent review (M6) — pending author sign-off.** The field is declared in the tool schema, so the *model* can supply it; when hooks do not run, a model-supplied value is indistinguishable from a hook-injected one, and fail-closed-on-absence does not cover it (the journal check guarded only `memory_credit`; `memory_store`, short-id resolution and pause could be pointed at an arbitrary session). Amendment: the hook also injects a **per-call nonce** and writes a nonce→session attestation record to the backsight state directory (`BACKSIGHT_HOME`, which the server reads via its `env`); the server accepts session-scoped operations **only with a valid, fresh, unused nonce** — a model-supplied value without an attestation is refused for every session-scoped decision, not just credit. Residual risk, stated honestly: the attestation store lives in the user's own state directory, so this defends against the model, not against someone who can write that directory (same exposure as the shim itself, as under the other tools). The clean fix remains upstream: a session `_meta` on stdio calls (Codex's mechanism) — follow-up #513 task 4; D4 is the interim mechanism, and block 5 re-visits it if upstream lands.

### D5 — Approvals: per-tool config keys, required
Setup writes `[tools.backsight_memory_search]`, `[tools.backsight_memory_read]`, `[tools.backsight_memory_store]`, `[tools.backsight_memory_credit]` each with `permission = "always"` into the user `config.toml` through the config editor (pre-image, journal, undo) — **required on Vibe under the default policy**, not a fallback: annotations are not honored and headless denies any `ask` (C15 §6). The mechanism is isolated by the observed 2×2 matrix (`approvals/matrix.json`): under `accept-edits` the keys decide (denied without, allowed with); under `auto-approve` the call runs regardless. Uninstall and `setup --undo` remove exactly these keys. The key uses the server name (`backsight_memory_search`), not the group name (`mcp_backsight`) — observed in the effective configs. **Conditionality added after the independent review (M4)**: the keys were observed on the config-file server path; D2 delivers the server through the plugin's `mcp.json`, whose group/key naming is source-only until block 3 verifies it — if the plugin path names keys differently, D5 follows the verified naming.

### D6 — Conversations
Vibe sessions are read from the unified store under the recorded Vibe home, only once Vibe is wired (the Codex recording-consent ruling). Resume continues the same document (observed), a fork is a new document, a subagent's folder is its report (source). **The read path is block 6's to settle with fixtures**: parsing the journal + chunks + projection states, vs the `--output-dir` export, vs an app-server client — C15 §8 lists the layouts; the store format is versioned (`mistral.vibe.unified-session-store/v1`) and the reader must refuse unknown minors rather than misread.

### D7 — Headless filtering: record as interactive, follow-up issue for a signal
No headless/entrypoint field is persisted in the store (C15 §8); the connection-level `entrypoint` and session-create `headless` flag are transient. **Ruled by the author (2026-12-29)**: Vibe sessions are **always recorded as if interactive**; `privacy.skip_entrypoints` gains no Vibe pattern yet (nothing reliable to match); the fragile system-prompt-wording detector is not built. Follow-up issue **#513** tracks finding a reliable signal — upstream request for a persisted entrypoint field, approval settlements recorded `by="headless"`, store minors — and defining the skip pattern and its migration when one exists. Block 6 records everything in the meantime.
**The trade-off, named** (added after the independent review, m8): until #513 lands, headless runs (`vibe -p`, CI, SDK-driven sessions) **will be recorded, briefed and recalled into**, where `privacy.skip_entrypoints` would have excluded them (0085 set exactly such defaults for Codex). Interim mitigations that still apply: recording consent (Vibe sessions are read only for a wired Vibe home, D6), `privacy.exclude_paths` and per-project pause (they filter by scope, not by entrypoint), and the author can unwired Vibe on machines where headless recording is unacceptable.

### D8 — Minimum version and detection
**3.2.9** (latest stable on PyPI on 2026-12-29): every observed fact was recorded on it; older releases were not run. Detection command: `vibe --version`, which prints `vibe 3.2.9` (observed, fixture `model/version.txt`) — setup and doctor refuse an older `vibe` (added after the independent review: the Done-when for block 2 requires the detection command and its output format).

### D9 — Texts and skills
Skills invoked `/backsight:<name>` (plugin-namespaced, Vibe's `/plugin:skill` syntax); retro targets `AGENTS.md` (user and project rule files exist, C15 §9); the instruction set gains a version in block 7; user-visible texts name Mistral Vibe, never "harness".

## Tests that must bite
- **Generator** (block 3): the plugin's `ai.mistral.vibe/hooks.toml` passes Vibe's strict plugin validation; every handler's command ends with `hook --harness vibe <event>`; the post-tool matcher is `mcp_backsight.*` and matches `mcp_backsight.memory_search`, not `mcp__backsight__memory_search`; the identity row's `pre_tool` handler on `mcp_backsight.*` is present (added after the independent review, M3).
- **Hook input** (block 4): each fixture of `internal/testdata/vibe/3.2.9/hooks/` decodes; `pre_tool`/`post_tool` leave `TurnID` zero; the `session_start` fixture pair shares one session id with `source` startup/resume; a payload with `parent_session_id` set gets no prompt recall (fixture to be recorded in block 4 — source-only today, C15 §4).
- **Identity** (block 5): a call without the injected field is refused where the session matters; the hook's rewrite reaches the server with the payload's real session id (fixtures `mcp/tools-call.hook-injected-session.json` + `runs.json`; injector `hooks/answers/inject_session.py`); a model-supplied `_backsight_session` without a nonce attestation is refused (D4 amendment); an undeclared field in the schema is refused by the runtime (fixture `model/tool-result-strict-validation.txt`).
- **Approvals** (blocks 3, 5): the effective config carries the four `[tools.backsight_*]` keys; the 2×2 matrix holds — under `accept-edits`, denied without the keys and allowed with them (fixture `approvals/matrix.json`); under `auto-approve`, allowed either way.
- **Context and stop** (block 4): the `session_start` + `pre_agent` `additional_context` answers land in the user message, in the observed order (fixture `model/messages-context.json`); a `post_agent` deny injects its reason as a user message and the turn continues (fixture `model/messages-post-agent-deny.json`, full message list).
- **Matchers** (blocks 3, 4): the generator's `match` strings behave as the observed grammar — glob fires, `re:` with plain `|` alternation fires, escaped dot fires, non-match skipped (fixture `matcher/results.json`).
- **Conversations** (block 6): the shipped session folder (`session/`, whole) parses; the resume pair is one document (fixtures `hooks/session_start.startup.json` / `.resume.json`, same id); an unknown store minor is refused, never misread.

## Blocks

| Block | Issue | Decided here |
|---|---|---|
| 1 spike, fixtures, this decision | [#503](https://github.com/Barben360/backsight/issues/503) | D1–D9 (this document), C15 |
| 2 client layer | [#504](https://github.com/Barben360/backsight/issues/504) | D1 (incl. home rule), D8 (detection) |
| 3 install, plugin delivery, approvals keys | [#505](https://github.com/Barben360/backsight/issues/505) | D2, D5 (incl. the plugin-path naming verification) |
| 4 hooks | [#506](https://github.com/Barben360/backsight/issues/506) | D3 (incl. the subagent rows and their fixtures) |
| 5 MCP identity | [#507](https://github.com/Barben360/backsight/issues/507) | D4 (incl. the nonce amendment), upstream request (#513 task 4) |
| 6 conversations | [#508](https://github.com/Barben360/backsight/issues/508) | D6 (read path), D7 (ruled: record everything) |
| 7 skills and texts | [#509](https://github.com/Barben360/backsight/issues/509) | D9, D4's pause UX point |
| 8 doctor, report, dashboard | [#510](https://github.com/Barben360/backsight/issues/510) | D3's doctor-observable rows |
| 9 setup and CLI wiring, several PCs | [#511](https://github.com/Barben360/backsight/issues/511) | D1, D2, D5, D8 |
| 10 close: docs, review, live proof, release | [#512](https://github.com/Barben360/backsight/issues/512) | all; the to-confirm list below |
| follow-up: headless signal | [#513](https://github.com/Barben360/backsight/issues/513) | D7, D4's upstream request |

Block 2 can start once the author accepts this decision; blocks 3–6 run in parallel once it merges. The D3 subagent rows and the D4 nonce amendment are **pending author sign-off** — block 4/5 implement them only once ruled.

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
