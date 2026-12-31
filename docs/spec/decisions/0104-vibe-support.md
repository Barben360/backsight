# 0104 — Mistral Vibe support: the same memory in Mistral Vibe as in Claude Code and Codex, on one server

- **Date**: 2026-12-29
- **Status**: proposed (the agent's, after the block-1 spike; the author's acceptance of the whole decision pending his PR review; D7 ruled by the author 2026-12-29; amended after two independent review rounds of 2026-12-29 — fixture blockers B1/B2/M1/M2 fixed in round 1; round 2: the D4 nonce amendment dropped and the threat model restated (M-A), the D3 subagent rows rewritten as an explicit SPEC §6.2 deviation list (M-B), the approvals evidence completed (M-C), citations corrected (M-D/M-E, minors); round 3: converged, no blockers or unfixed majors; **the D3 subagent deviation list, the D4 restated threat model and the D5 conditionality were ruled by the author 2026-12-29**)
- **Decided by**: the agent, from spike C15 (`docs/spec/research/C15-vibe-spike.md`) and its fixtures (`internal/testdata/vibe/3.2.9/`); every fact cited there is marked observed or source. Epic: https://github.com/Barben360/backsight/issues/502; blocks: issues #503–#512.
- **Amends**: SPEC §4 (the `harness:` tag comes from the client: `harness:vibe` beside `harness:claude-code` and `harness:codex`), §5 (the integration becomes one client of three), §6.2 (the Vibe event map, D3), §7 (the server's session per call, hook-injected for Vibe, D4), as 0085 did for Codex.

## Context

The spike ran a real Mistral Vibe CLI 3.2.9 (latest stable on PyPI) from a clean venv against a fake model and a probe MCP server. The facts that drive the design, all in C15:

- The runtime is the bundled Rust `vibe-rs` with the local harness as default; a headless session's static tools are the harness's, and **MCP tools are not in that list**: the model discovers them via `search_tool_functions` as `mcp_<server>.<tool>` and calls them via `run_typescript` (exposure `programmatic`).
- Hooks are `hooks.toml` `[[hooks]]` entries (nine events), JSON on stdin, JSON answers on stdout; **native plugins can carry hooks** (`ai.mistral.vibe/hooks.toml`), adapted Claude-format plugins cannot (partial map, and they do not run yet); **no Codex-style trust hashes exist**.
- `additional_context` works on `session_start` and `pre_agent` (both land in the user message — observed); `pre_tool` deny blocks a call and rewrites `tool_input` (hook rewrites strictly re-validated against the tool's schema — but model-originated arguments are not, observed); `post_agent` deny rejects the completion and injects the reason as a new user message (the Stop-block equivalent); `post_tool` carries `tool_status` success/failure (failure pitfalls exist, unlike Codex).
- **A stdio `tools/call` carries no `_meta` and no session environment variable exists**; the server process starts in the session workspace with a 4-variable allowlist env. The working identity channel is the `pre_tool` hook's `tool_input` rewrite (observed end-to-end). Model-originated arguments bypass strict schema validation (only hook rewrites are re-validated) — observed, so the server validates session-scoped decisions itself.
- MCP annotations (`readOnlyHint` & co.) are **not honored** for approval; headless denies any `ask`; `[tools.<server>_<tool>] permission = "always"` makes the call run headless (observed both ways).
- The session store is the unified layout (journal + generations + chunks + meta.json); resume continues the same folder (observed); **no headless/entrypoint field is persisted**.

## Decision

### D1 — The client layer
One adapter per client, Vibe third. `internal/harnessid` gains `Vibe = "vibe"` (the `harness:vibe` tag, the statistics `client` field); `internal/harness/vibe*.go` implements the `Adapter` interfaces beside `Claude{}` and `Codex{}`, registered in `known` first, moving to `adapters` once install (block 3) and conversations (block 6) land — the Codex path. `[clients.vibe]` beside `[clients.codex]`; per-client state, stats and dashboard split tolerate three tools. No behaviour change for the existing two.
**Home and profile** (added after the independent review; C15 §9): the Vibe home is `$VIBE_HOME` when set and non-empty, else `~/.vibe` (source: `vibe/utils/vibe_home.py:8-16`), resolved once at setup or client install and **recorded per client** (the `HomeRecorder` pattern Codex uses), never re-read from the shell; a `--vibe-home` flag overrides. User config `$VIBE_HOME/config.toml`, user hooks `$VIBE_HOME/hooks.toml`, user plugins `~/.vibe/plugins/<name>/`.

### D2 — Delivery: a native Vibe plugin, not a hooks.toml edit
backsight's Vibe integration is a **native plugin** `backsight` (manifest `plugin.json`, "Agent Plugins 1.0" + the `ai.mistral.vibe` extension) generated from the same source as the Claude Code plugin and Codex's plugins, installed in the user scope `~/.vibe/plugins/backsight/` (a copy, as Codex's marketplace cache is), carrying:
- `ai.mistral.vibe/hooks.toml` — the hooks (D3);
- `mcp.json` — the memory server, stdio, the shim with `mcp --harness vibe`, `env` holding `BACKSIGHT_HOME` as a **literal** (stdio `env` is a literal dict; no environment-variable forwarding exists for stdio servers, C15 §5);
- `skills/` — the six skills.

Rejected, with the spike's evidence: editing the user's `~/.vibe/hooks.toml` (0085 D5's lesson — a file the user owns, its undo and drift; Vibe gives no trust hashes to compensate); an adapted Claude-Code-format plugin (hooks import partially — event map `PreToolUse`/`PostToolUse`/`Stop` only — and imported hooks do not run yet, reported as config issues, C15 §2 with the exact citations). Notes: Vibe has no per-hook trust review, so nothing to trust on the user's side; sessions pin the plugin set by content digest, so an update takes effect on new sessions; enablement via the manifest's `defaultEnabled` / `enabled_plugins` config; install, update, drift and uninstall are file copies plus config-editor keys (D5), never edits behind Vibe's back. **Verified in block 3** (fixtures `internal/testdata/vibe/3.2.9/plugin-path/`, runs `b3-*` in `runs.json`): a plugin-provided `mcp.json` server **does** take the group name `mcp_backsight` from its `mcpServers` key — the hook `tool_name` is `mcp_backsight.<tool>`, `search_tool_functions` lists `mcp_backsight.*`, and the source-derived alias group (`plugin_<blake2s-digest>_<source>`, which renames the server at config level only) is undefined for calls. Also verified there: plugin hooks run from the session's pinned read-only copy (`PLUGIN_ROOT` under `logs/session/plugins/packages/<digest>/`, `PLUGIN_DATA` under `plugin-data/<install-key>/`); the plugin's MCP server starts once at Vibe startup (catalog discovery) plus per session from the pinned copy; and `mcp.json`'s `command` cannot be an absolute path — a bare executable (PATH) or a `./` wrapper inside the plugin root both work, the wrapper's exec bit surviving pinning. **Implementation note (block 3, pending author sign-off)**: the generated plugin ships a small `./` wrapper script inside the plugin root that execs the shim `<data>/bin/backsight` with `mcp --harness vibe`, so the server does not depend on the launching environment's PATH; the plugin tree is already machine-specific (the `BACKSIGHT_HOME` literal and the shim path embedded in the hooks, the wrapper and the skills). **Windows form — ruled by the author 2026-12-31** (dc5c8ab7, 755422be): **(a)** the MCP wrapper is a copy of the shim binary named `current.exe` inside the plugin root, and `mcp.json`'s `command` is `./current.exe`, because Vibe 3.2.10 spawns the stdio command directly with `CreateProcess` (`_mcp_command.py`), independently of any shell, and cannot start an sh script; Unix keeps the sh wrapper. **(b)** hook commands keep the sh form with the shim path in forward slashes and run through Git Bash: Vibe 3.2.10 auto-detects the hook shell via `host_command_environment_mode()` (`vibe/utils/platform.py`) — `git_bash` when a `bash.exe` is discoverable, `powershell` otherwise, verified by executing it on the Windows VM — so no `command_environment` config edit is needed. **(c)** the Windows install refuses with a `NeedsUser` error when `harness.VibeGitBash` discovers no Git Bash (action: `winget install --id Git.Git`), because Vibe would otherwise fall back to PowerShell and the sh-form hooks would fail.

**Windows plan mode** (cdd1ca1d): on a first install, `client install --vibe --plan` reports the plugin step without requiring the shim binary on disk — the shim step has not run, a plan writes nothing, and there is no existing tree to compare; the real install still refuses to generate the Windows wrapper without the shim bytes.

**Implementation note (block 9, the CI chain, pending author sign-off)**: the chain (scripts/vibe/chain.sh, a real Vibe 3.2.9 in a container) found D2's `env` literal unstartable as first implemented: it held the **data directory**, and paths.Resolve rebuilds every directory from BACKSIGHT_HOME, so the server looked for its config in `<data>/config` and exited ("no config at …: run backsight setup"; Vibe reports "MCP server 'backsight' could not be connected"). The literal is now the **home root** the install resolved (the BACKSIGHT_HOME value; `Integration.Home`), which the chain proves end to end. Two consequences, both observed in the chain's container (the server's environment dumped from inside the wrapper): **Vibe does forward HOME, PATH and TERM to a stdio server** (the MCP SDK's inherited set; C15 §5's "no forwarding" holds for BACKSIGHT_HOME itself, which is not in that set), so **with the default home no literal is written** and the server resolves from the forwarded HOME — this bends D2's letter ("`env` holding BACKSIGHT_HOME as a literal") for the default-home case and needs the author's sign-off; and `paths.Default` no longer asks for a home directory when BACKSIGHT_HOME is set (its contract already was "BACKSIGHT_HOME puts everything under one absolute directory"). Known limit, not ruled: a home moved by XDG variables (XDG_DATA_HOME & co.) is neither forwarded nor written, so such an install's server resolves the default XDG directories — to rule if it ever matters. The same holds for BACKSIGHT_STATE_DIR: the install writes only the home root into the server's env (Vibe's MCPEnv), so a state directory moved by BACKSIGHT_STATE_DIR does not reach the Vibe-started server either.

### D3 — The event map
Matchers are written as the TOML strings they will be (observed grammar, C15 §3, fixture `matcher/results.json`: fnmatch glob — case-insensitive per source only, `LH/vibe/_hook_matcher.py:14,128-129`, the fixtures exercise lowercase names; `re:` full-match regex with plain `|` alternation and escaped dots; a non-match is skipped silently):

| backsight event | Vibe event | match | Notes (evidence in C15) |
|---|---|---|---|
| `session-start` | `session_start` | `session_start` sources (code below) | Guide + briefing via `additional_context` (observed landing in the user message, after the `pre_agent` context — observed order). Fires at the first message (source: SKILL.md; not separately fixtured). Never for subagents. |
| `user-prompt-submit` | `pre_agent` | `"main"` | Recall via `additional_context`; `main` excludes subagent tasks (their start already gave the guide, rows below). |
| `pre-tool-use` (question gate) | `pre_tool` | question tool (code below) | Wired, but the tool is **disabled by default** in the local runtime (`disabled_tools`, observed) — the gate may never fire; to confirm with it enabled (C15 §7). |
| `pre-tool-use` (**identity**, added after the independent review — D4 depends on it) | `pre_tool` | `"mcp_backsight.*"` | Injects `_backsight_session` into `tool_input` before the call reaches the server (observed end-to-end, C15 §5). Without this row the map omits the handler D4 relies on. |
| `post-tool-use` | `post_tool` | `"mcp_backsight.*"` | Journaling shows and credits; `tool_call_id` is the composite `typescript:…` id; payload has `session_id` but no `turn_id`. |
| `post-tool-use-failure` | `post_tool` | `"mcp_backsight.*"` + `tool_status = "failure"` | **Inert on Vibe** (known limit, pending author sign-off — see the as-built below): `post_tool` carries `tool_status`/`tool_error` (observed failure payload, `hooks/post_tool.failure.json`), but the wired row matches only `mcp_backsight.*`, which the handler skips as own_tool, so the pitfalls hook never fires on Vibe. |
| `stop` (end-of-turn credit check) | `post_agent` | `"main"` | `decision: deny` + the credit reason, **once per turn** (deny-once guard): the deny **rejects the completion** — the rejected answer is neither printed nor re-sent — and injects the reason as a new user message; the turn continues and the model answers again (observed, C15 §3). `post_llm`/`post_agent` share a per-turn budget of 3 retries (source: `LH/vibe/_local_actions.py:500,1845-1891`), which bounds the hold. |
| `session-end` | `session_end` | `session_end` reasons (code below) | Background, output ignored: the detached `retain flush` unchanged. |
| `subagent-start` | no direct event | child agent name, guarded by `parent_session_id` | **Amended after review round 2, ruled by the author 2026-12-29 — see the SPEC §6.2 deviation list below.** Short guide via `pre_agent` on the child's first turn: `parent_session_id` is set and `agent_name` is the child's type (source, C15 §4); a `main` match never fires for subagents, so the guide hook matches the child's agent name (or `*`) and checks `parent_session_id` is non-null. No fixture yet — block 4 records it. |
| `subagent-stop` (report + end-of-turn check) | `post_agent` on the child session | child agent name, guarded by `parent_session_id` | **Amended after review round 2, ruled by the author 2026-12-29 — see the deviation list below.** The report gate (SPEC §6.2 SubagentStop) reads `response_text`; the subagent's end-of-turn credit check runs here too — the `main` row above never fires for children, so without this row subagents get no credit check. Show journaling and the report document id follow the deviation list (the child `session_id` replaces `agent_id`). No fixture yet — block 4 records it. |
| — | `pre_llm`, `post_llm`, `notification` | — | Not wired (too fine-grained / background-only); `notification` `approval_requested` stays observable for doctor (observed payload). |

**SPEC §6.2 subagent semantics — the explicit deviation list on Vibe** (added after review round 2, M-B; **ruled by the author 2026-12-29**). SPEC §6.2 (SubagentStart/SubagentStop rows) defines, for Claude Code and Codex: (a) every subagent recorded running in the session state (`subagents`) until its stop, 12 h prune, with the feedback journal position (`subagent_from`); (b) skip-listed types get a short guide + top 2 briefing items ≤ 600 chars; (c) internal helper agents leave the state at once, real subagents only after their end-of-turn check, a blocked subagent stays listed and its next stop is checked from its start; (d) skipped for a headless parent; (e) the report gate (≥ `hooks.subagent_report_min_chars` chars, default 400, or a URL/issue/PR/commit reference) queues the report as document `subagent:<session>:<agent_id>` (strategy `subagent`, tags project + `source:subagent` + `agent:<type>`); (f) the end-of-turn check runs by `agent_id` from `subagent_from`; (g) PostToolUse journal lines carry `agent_id` and shows are filtered per turn + agent. On Vibe each element maps as follows:

- **(a) recording + prune + `subagent_from` — kept, re-triggered.** Vibe has no SubagentStart/SubagentStop events; the child's first `pre_agent` (with `parent_session_id` set) is the start signal and the child's `post_agent` the stop signal (source, C15 §4). The session-state recording, the 12 h prune and the `subagent_from` journal position are backsight-side mechanics, unchanged; only the trigger events differ.
- **(b) skip-listed types — amended.** The skip list (`Explore`, `statusline-setup`, `claude-code-guide`) is Claude-Code-specific; Vibe's agent types are enumerated from `checkpoint_capabilities` in block 4 and the skip list re-based on them. The short-guide + top-2-items ≤ 600 chars rule is kept.
- **(c) helper/blocked semantics — kept.** Backsight-side; the end-of-turn check runs on the child's `post_agent`, whose deny rejects the completion and injects the reason (C15 §3) — the Vibe equivalent of the Stop block. SPEC's real-subagent test (transcript existence) maps to the child's own store folder on Vibe (C15 §4: subagents are distinct sessions with their own store folder); Vibe payloads carry no `agent_transcript_path`.
- **(d) headless-parent skip — not applicable under D7.** No headless signal exists on Vibe 3.2.9 (all sessions recorded as interactive); if #513 lands a signal, this skip is re-applied.
- **(e) report gate + document id — gate kept, id amended.** Vibe payloads carry no `agent_id` field; the child's `session_id` identifies the subagent (one session per subagent, C15 §4), so the document id becomes `subagent:<parent-session>:<child-session>` and the `agent:<type>` tag comes from the payload's `agent_name`. (The persisted `listing-summary.json` metadata also carries `parent_session_id`/`subagent_spawn_key`, observed — a possible cross-check for block 6.)
- **(f) end-of-turn check — amended to by child `session_id`.** The check reads the child session's journal from its `subagent_from` position.
- **(g) show journaling — amended, and explicitly not "no special case".** SPEC §6.2 has PostToolUse lines carry `agent_id` with shows filtered per turn + agent; on Vibe a child's `post_tool` payload carries the child's `session_id` (no `agent_id`, no `turn_id`), so subagent shows are journaled under the child session and `memory_credit` checks against the child's journal: per-child-session filtering replaces per-agent filtering, and the journal line's agent identity is the child session id.

All of (a)–(g) are source-only on Vibe (no fixture yet) — block 4 records the payloads and confirms each mapping.

The exact `match` strings, as TOML (observed grammar, C15 §3, fixture `matcher/results.json`: fnmatch glob — case-insensitive per source only; `re:` full-match regex with plain `|` alternation and escaped dots; a non-match is skipped silently):

```toml
# session_start sources
match = "re:startup|resume|clear|fork"
# session_end reasons
match = "re:exit|clear|other"
# question gate (tool disabled by default in the local runtime — see the row above)
match = "re:ui\\.ask_user_question|ask_user_question|ui_ask_user_question"
# memory tools (identity injection, journaling, failure pitfalls)
match = "mcp_backsight.*"
# main-session-only rows (recall, credit hold)
match = "main"
```

Every injected text stays under a per-handler byte cap to be measured in block 4 (Codex's is 9 000 bytes; Vibe's spill/cut behavior was not measured — C15 open point).

### D4 — MCP identity: the hook injects the session into the call
The memory server cannot read a session from `_meta` or its environment on Vibe 3.2.9 (C15 §5). The channel that works, observed end-to-end with the payload's real session id (fixtures `mcp/tools-call.hook-injected-session.json` + `hooks/pre_tool.inject-real.json` — the payload the injector read — + `runs.json`; injector `hooks/answers/inject_session.py`): backsight's `pre_tool` hook on `mcp_backsight.*` (D3 row) answers `hook_specific_output.tool_input` with the call's arguments **plus `_backsight_session: <the payload's session_id>`**; the four tools' input schemas declare `_backsight_session` as an optional string (the runtime re-validates **hook rewrites** strictly — an undeclared field is refused, observed fixture `model/tool-result-strict-validation.txt`); the server reads the session from the arguments and **fails closed when the field is absent** (hooks not trusted ⇒ no identity ⇒ `memory_credit` refused, short ids unresolved, `memory_store` refused, as Codex's ruling). Consequences recorded: the memory tools **require the hooks to run** on Vibe (unlike Codex, where `_meta` carried identity independently); `backsight pause` from inside a Vibe shell has no session variable to read — `--session <id>` only, the id surfaced by `backsight why`/doctor (block 7 UX point; a shell command can detect it runs inside Vibe via the constant `VIBE_SESSION=1` marker, C15 §5, but that marker carries no session id).

**Threat model, restated after review round 2 (M-A) — ruled by the author 2026-12-29; the round-1 nonce-attestation amendment is dropped.** The field is declared in the tool schema, so the *model* can supply it, and model-originated arguments are **not** schema-validated (only hook rewrites are — observed, C15 §3, fixture `model/messages-model-extra-args.json`), so the server cannot rely on validation to strip model-supplied fields. When hooks run, the hook overwrites any model-supplied value; when hooks do not run, a model-supplied value is indistinguishable from a hook-injected one, and fail-closed-on-absence does not cover it. The honest statement: **on Vibe, session identity is best-effort attribution, not a security boundary against a deliberately malicious model.** The model's static toolset includes `bash`/`read_file`/`write_file`/`edit` (observed, `model/tools-offered.json`), so a malicious model can read the backsight state directory, replay values, or spawn its own server instance — on any platform, Codex included, whose model also has shell. The round-1 amendment (a per-call nonce with a nonce→session attestation record in the state directory) is **dropped**: it adds a state-directory write and a replay surface without closing the shell-equipped-model hole — the model can read the attestation store too — and it left the hook's own `BACKSIGHT_HOME` source unspecified. What the mechanism does prevent: **accidental** cross-session attribution — fail-closed-on-absence (no hooks ⇒ no identity ⇒ session-scoped operations refused) and the hook's overwrite of casual model-supplied values when hooks run. The clean fix remains upstream: a session `_meta` on stdio calls (Codex's mechanism) — follow-up #513 task 4; D4 is the interim mechanism, and block 5 re-visits it if upstream lands.

### D5 — Approvals: per-tool config keys, required
Setup writes `[tools.backsight_memory_search]`, `[tools.backsight_memory_read]`, `[tools.backsight_memory_store]`, `[tools.backsight_memory_credit]` each with `permission = "always"` into the user `config.toml` through the config editor (pre-image, journal, undo) — **required on Vibe under the default policy**, not a fallback: annotations are not honored and headless denies any `ask` (C15 §6). The mechanism is isolated by the observed 2×2 matrix (`approvals/matrix.json`; the four cells' effective configs `config/effective-*.json` and mutated configs `config/run-*.toml`; command record `harness/matrix.sh`): under `accept-edits` the keys decide (denied without, allowed with); under `auto-approve` the call runs regardless. Uninstall and `setup --undo` remove exactly these keys. The key uses the server name (`backsight_memory_search`), not the group name (`mcp_backsight`) — observed in the effective configs. **Conditionality added after the independent review (M4), ruled by the author 2026-12-29**: the keys were observed on the config-file server path; D2 delivers the server through the plugin's `mcp.json`, whose group/key naming is source-only until block 3 verifies it — if the plugin path names keys differently, D5 follows the verified naming. **Verified in block 3** (fixtures `plugin-path/`, runs `b3-keys-none`/`b3-keys-ruled`/`b3-keys-alias`): the plugin path names keys **the same** — under `accept-edits` the call is denied without a key (after pre_tool fired), allowed with `[tools.backsight_memory_search]`, and still denied with the alias-form key (negative control) — so the conditionality is not triggered and D5 stands as ruled.

### D6 — Conversations
Vibe sessions are read from the unified store under the recorded Vibe home, only once Vibe is wired (the Codex recording-consent ruling). Resume continues the same document (observed), a fork is a new document, a subagent's folder is its report (source). **The read path is block 6's to settle with fixtures**: parsing the journal + chunks + projection states, vs the `--output-dir` export, vs an app-server client — C15 §8 lists the layouts; the store format is versioned (`mistral.vibe.unified-session-store/v1`) and the reader must refuse unknown minors rather than misread.

### D7 — Headless filtering: record as interactive, follow-up issue for a signal
No headless/entrypoint field is persisted in the store (C15 §8); the connection-level `entrypoint` and session-create `headless` flag are transient. **Ruled by the author (2026-12-29)**: Vibe sessions are **always recorded as if interactive**; `privacy.skip_entrypoints` gains no Vibe pattern yet (nothing reliable to match); the fragile system-prompt-wording detector is not built. Follow-up issue **#513** tracks finding a reliable signal — upstream request for a persisted entrypoint field, approval settlements recorded `by="headless"`, store minors — and defining the skip pattern and its migration when one exists. Block 6 records everything in the meantime.
**The trade-off, named** (added after the independent review, m8): until #513 lands, headless runs (`vibe -p`, CI, SDK-driven sessions) **will be recorded, briefed and recalled into**, where `privacy.skip_entrypoints` would have excluded them (0085 set exactly such defaults for Codex). Interim mitigations that still apply: recording consent (Vibe sessions are read only for a wired Vibe home, D6), `privacy.exclude_paths` and per-project pause (they filter by scope, not by entrypoint), and the author can unwired Vibe on machines where headless recording is unacceptable.

### D8 — Minimum version and detection
**3.2.9 on Unix** (latest stable on PyPI on 2026-12-29): every observed Unix fact was recorded on it; older releases were not run. **3.2.10 on Windows** (amended after PR #515's independent review): every Windows fact was verified on 3.2.10, and 3.2.9's hook-shell behavior there is unverified. Detection command: `vibe --version`, which prints `vibe 3.2.9` (observed, fixture `model/version.txt`) — setup, `client install --vibe` and doctor refuse a `vibe` older than the platform's minimum (the detection command and its output format are block 2's Done-when).

### D9 — Texts and skills
Skills invoked `/backsight:<name>` (plugin-namespaced, Vibe's `/plugin:skill` syntax); retro targets `AGENTS.md` (user and project rule files exist, C15 §9); the instruction set gains a version in block 7; user-visible texts name Mistral Vibe, never "harness".

## Tests that must bite
- **Generator** (block 3): the plugin's `ai.mistral.vibe/hooks.toml` passes Vibe's strict plugin validation; every handler's command ends with `hook --harness vibe <event>`; the post-tool matcher is `mcp_backsight.*` and matches `mcp_backsight.memory_search`, not `mcp__backsight__memory_search`; the identity row's `pre_tool` handler on `mcp_backsight.*` is present (added after the independent review, M3).
- **Hook input** (block 4): each fixture of `internal/testdata/vibe/3.2.9/hooks/` decodes; `pre_tool`/`post_tool` leave `TurnID` zero; the `session_start` fixture pair shares one session id with `source` startup/resume; a payload with `parent_session_id` set gets no prompt recall (fixture recorded in block 4: `hooks/pre_agent.subagent.json`, run `b4-sub`).
- **Identity** (block 5): a call without the injected field is refused where the session matters; the hook's rewrite reaches the server with the payload's real session id (fixtures `mcp/tools-call.hook-injected-session.json` + `hooks/pre_tool.inject-real.json` + `runs.json`; injector `hooks/answers/inject_session.py`); a model-supplied `_backsight_session` is overwritten by the hook when hooks run, and when hooks do not run the server cannot distinguish it — accepted residual risk, stated in D4 (best-effort attribution, not a security boundary); model-originated arguments bypass strict schema validation, so the server validates session-scoped decisions itself (fixture `model/messages-model-extra-args.json`); an undeclared field in a **hook rewrite** is refused by the runtime (fixture `model/tool-result-strict-validation.txt`).
- **Approvals** (blocks 3, 5): the effective config carries the four `[tools.backsight_*]` keys; the 2×2 matrix holds — under `accept-edits`, denied without the keys and allowed with them (fixture `approvals/matrix.json`); under `auto-approve`, allowed either way.
- **Context and stop** (block 4): the `session_start` + `pre_agent` `additional_context` answers land in the user message, in the observed order (fixture `model/messages-context.json`); a `post_agent` deny rejects the completion — the rejected answer is neither printed nor re-sent — injects its reason as a user message and the turn continues (fixtures `model/messages-post-agent-deny.json`, full untruncated list, and `model/post-agent-deny-stdout.txt`).
- **Matchers** (blocks 3, 4): the generator's `match` strings behave as the observed grammar — glob fires, `re:` with plain `|` alternation fires, escaped dot fires, non-match skipped (fixture `matcher/results.json`).
- **Conversations** (block 6): the shipped session folder (`session/`, whole) parses; the resume pair is one document (fixtures `hooks/session_start.startup.json` / `.resume.json`, same id); an unknown store minor is refused, never misread.

## Blocks

| Block | Issue | Decided here |
|---|---|---|
| 1 spike, fixtures, this decision | [#503](https://github.com/Barben360/backsight/issues/503) | D1–D9 (this document), C15 |
| 2 client layer | [#504](https://github.com/Barben360/backsight/issues/504) | D1 (incl. home rule), D8 (detection) |
| 3 install, plugin delivery, approvals keys | [#505](https://github.com/Barben360/backsight/issues/505) | D2, D5 (incl. the plugin-path naming verification) |
| 4 hooks | [#506](https://github.com/Barben360/backsight/issues/506) | D3 (incl. the subagent deviation list and their fixtures) |
| 5 MCP identity | [#507](https://github.com/Barben360/backsight/issues/507) | D4 (restated threat model), upstream request (#513 task 4) |
| 6 conversations | [#508](https://github.com/Barben360/backsight/issues/508) | D6 (read path), D7 (ruled: record everything) |
| 7 skills and texts | [#509](https://github.com/Barben360/backsight/issues/509) | D9, D4's pause UX point |
| 8 doctor, report, dashboard | [#510](https://github.com/Barben360/backsight/issues/510) | D3's doctor-observable rows |
| 9 setup and CLI wiring, several PCs | [#511](https://github.com/Barben360/backsight/issues/511) | D1, D2, D5, D8 |
| 10 close: docs, review, live proof, release | [#512](https://github.com/Barben360/backsight/issues/512) | all; the to-confirm list below |
| follow-up: headless signal | [#513](https://github.com/Barben360/backsight/issues/513) | D7, D4's upstream request |

Block 2 can start once the author accepts this decision; blocks 3–6 run in parallel once it merges. The D3 subagent deviation list, the D4 restated threat model and the D5 conditionality were **ruled by the author 2026-12-29** — blocks 4/5 implement them as written.

## Block 4 implementation notes (2026-12-30, issue #506)

Recorded on the same stock wheel and fake model (the `b4-*` runs of
`internal/testdata/vibe/3.2.9/runs.json`; evidence in `model/hook-output-cap.txt`
and the fixtures named below). Items that amend ruled text are marked
**pending author sign-off**.

- **The cap is measured** (the D3 open point above). 200 KB of
  `additional_context` lands verbatim in the user message, in the order
  prompt → pre_agent context → session_start context (`b4-huge`: 404,037-char
  user message, all 4,000 markers); a ~1 MB user message makes Core
  **auto-compact** before the first real request and the injected text is
  summarized away (`b4-n9800`, answer 999,650 bytes — the script's stdout is
  102·N + 50: a summarizer request reading a `<conversation_transcript>`
  wrapper with the middle elided, then the real request carrying only the
  compaction notice, the raw prompt and a lossy `<compaction_summary>`;
  journal checkpoint `trigger: "automatic"`); at ≥ 1,000,000 bytes of hook
  stdout `_read_capped` truncates the answer, the JSON stops parsing and the
  hook fails open, dropping the text silently (`b4-n9900` 1,009,850 bytes,
  `b4-n10000` 1,020,050, `b4-n10400` 1,060,850, `b4-hugexl`;
  `_MAX_HOOK_OUTPUT_BYTES`, `_hook_process.py:20`). **VibeTextMax = 100,000
  bytes** per injected text, banner included, cut at the last fitting line
  then `"\n…"` (Codex's `fitCodex` pattern) — **pending author sign-off**.
  The committed parameterized scripts (`harness/b4/huge_context_n.sh <tag>
  <lines>`, per-rung `hooks-hugen-<n>.toml`) re-ran as `b4-n9800-r2`,
  `b4-n9900-r2`, `b4-huge-r2` and reproduced each rung.
- **`post_agent` fires once per assistant text message**, not once per turn: a
  tool-call message fires none, and a turn extended by a steer fires again
  (`b4-sub`: two identical post_agent payloads, same `turn_id`). The stop row
  therefore runs once per completion — each is a stop opportunity. The
  per-turn retry budget is confirmed: `_MAX_POST_AGENT_RETRIES = 3`
  (`LH/vibe/_local_actions.py:498-500`), past which a retry is force-accepted
  (`b4-deny`: 4 requests, 4 denies, the last answer committed; fixture
  `model/post-agent-deny-retries.json`).
- **The deny semantics are confirmed** (the "Context and stop" row): the
  rejected answer is neither printed nor re-sent, the reason is injected as a
  user message and the turn continues (`b4-deny`; fixtures
  `model/messages-post-agent-deny.json`, `model/post-agent-deny-retries.json`,
  `model/post-agent-deny-stdout.txt`).
- **Subagent payloads are recorded** (the deviation list's "no fixture yet"):
  `hooks/pre_agent.subagent.json`, `hooks/post_agent.subagent.json`,
  `hooks/pre_tool.spawn.json`, `model/agent-types.json` (`b4-sub`). Confirmed:
  a child session fires pre_agent/post_agent only (no session_start, no
  session_end); its `session_id` is its own (`child-…` prefixed),
  `parent_session_id` the parent's, `agent_name` the child's type
  (`explore`), turn ids namespaced `<child-session>:turn:<n>`; the parent
  receives the child's completion as a user message
  `Runtime notification: {"id":"subagent:<child-session>:<agent>:<turn>:<status>",…}`
  merged with the child's final text. Agent types enumerated from
  `checkpoint_capabilities`: `explore` (the built-in profiles are `default`
  and `explore`, `vibe/core/agents/models.py`'s `BUILTIN_AGENTS`).
  **The skip-list re-basing (deviation (b)) proposes re-basing
  `hooks.subagent_skip` on Vibe's types (`explore` for the built-in helper) —
  pending author sign-off**; block 4 maps `agent_name` to `AgentName` only,
  so the skip list does not fire on Vibe yet.
- **The subagent handler mechanics split** (the scoping note on #506): block 4
  delivers the wire layer, the recordings, and the guards that need no
  conversation reading — the prompt handler skips a payload with
  `parent_session_id` set (no recall), the subagent-start row's parent guard
  (the `*` matcher fires on main turns too) with the guide answered only on
  the child's first pre_agent (dedupe mark `SubagentGuided` in the child's own
  state), the question gate, machine-written prompts, and the cap. The
  mechanics that read the child's conversation — report attribution, per-child
  journal filtering, the end-of-turn check from the child's journal position,
  and the (a) recording re-keyed to the parent's state — are designed with the
  block-6 read path (D6) — **pending author sign-off**.
- **`input_kind`** (new, source + observed): `RustTurnInputKind` is
  `Literal["user", "context"]` (`protocol.py:1318`). A turn that starts on
  context queued while idle fires pre_agent with `input_kind: "context"`,
  `prompt: ""` and `context: <the machine text>`; a steered context extends
  the running turn and fires no pre_agent. Decoded into `HookInput.InputKind`;
  the prompt handler skips a context turn as machine-written.
- **Tool names**: model-facing names are unqualified (`read_file`); hook
  payloads carry the qualified protocol name of the executed tool, inner
  sandbox calls included (`agents.spawn` inside `run_typescript`; the outer
  call fires no hook). `memoryToolRE` now matches both the `mcp__…__memory_*`
  and the `mcp_backsight.memory_*` forms, so post-tool-use journaling works on
  Vibe.
- **A post_tool's result text** is `tool_output_text` (`tool_output` is null on
  an MCP call, `hooks/post_tool.mcp.json`); `DecodeHook` maps it to
  `ToolResponse`, falling back to the structured `tool_output`.
- **The question tool** is absent from the local runtime by default (confirmed:
  `tools.ui` undefined in a headless run's sandbox, `b4-ask`; the recorded
  effective config lists `ask_user_question` in `disabled_tools`).
  `QuestionTool` returns the qualified `ui.ask_user_question`
  (`_provided_tools.py`'s `USER_QUESTION`); the gate may never fire — the
  to-confirm item below stays for block 10.
- **Pairing**: `PairsBySession` true (the hook records the live record under
  the payload's session id, where the server finds it from the call's injected
  identity, D4), `PairsByPID` false (no pid variable reaches a Vibe hook's
  environment — the recorded hook env carries `VIBE_HOME`,
  `VIBE_APP_SERVER_BIN` and `VIBE_AUTH_MECHANISM` beside the scrubbed
  environment).

- **Known edges left for blocks 6/10** (review round 1; not changed in block 4
  because they alter shared behavior or need the read path):
  - `stop()` clears `TurnSearched` whenever a post_agent firing returns no
    block; on Vibe an intermediate assistant text message can clear it
    mid-turn (post_agent fires per message), narrowing the question gate's
    "searched since the turn start" condition to `SearchedPromptID == n`.
    Revisit with block 6/10.
  - The gate's zero state: `GatedPrompt == n` reads "already_gated" at
    `n == 0` (a session with no counted prompt — on Vibe a child's, whose
    prompts are never counted), so a question before any prompt is allowed
    without ever denying. Pre-existing on every harness, unpinned by tests,
    unreachable on Vibe while the question tool is disabled; changing it
    alters shared Claude/Codex behavior, so it needs author sign-off —
    revisit when the gate is confirmed with the tool enabled (block 10).
  - The AgentID-keyed mechanics spots for block 6's checklist (Vibe child
    payloads never populate `AgentID`): `postToolUse`'s
    `subagent := h.in.AgentID != ""` flag, `subagentStarted`/`subagentStopped`
    (the `Subagents`/`SubagentFrom` maps), and the subagent telemetry fields.
    **Done in block 6** — see the block-6 implementation notes below (the
    child-session key replaces agent_id; the fork guard amendment and the
    remaining design item are pending author sign-off).

## Block 5 implementation notes (2026-12-30, issue #507)

No new recordings: block 1's identity fixtures (`mcp/tools-call.hook-injected-session.json`,
`hooks/pre_tool.inject-real.json`, `hooks/answers/inject_session.py`) are the
end-to-end evidence; block 5 wires them into the server and the hook. Items
that touch ruled text are marked **pending author sign-off**.

- **The interface gained the arguments channel**: `MCPCallSession(meta, args,
  getenv)` — the call's `_meta`, its arguments (raw JSON on the wire, nil
  when absent or not an object) and the server's environment. Each harness
  reads the sources it trusts and ignores the others: Claude Code its
  environment, Codex its `_meta`, Vibe the arguments. **A model-supplied
  argument never overrides a harness's own channel** — pinned for Codex at
  both levels (`TestCodexCallSessionIgnoresTheInjectedArgument`,
  `TestACodexCallIgnoresTheInjectedArgument`): a call whose `_meta` names A
  and whose arguments name B files under A.
- **The server reads the raw arguments**, not the typed structs
  (`forCall` unmarshals `req.Params.Arguments`; the structs' `Session`
  field is never read). The four args structs declare `_backsight_session`
  as an optional string so the runtime's strict re-validation of hook
  rewrites accepts it (D4) — and so the Go SDK's own validation accepts
  it: observed in the new tests, the SDK refuses an undeclared property
  and a wrong-typed value **before the handler** ("unexpected additional
  properties", "want string"), which is fail-closed all the same.
- **The field carries no served description** — the static context's cap
  is ruled (0103: 5 650 characters) and four descriptions would break it;
  D4 rules the declaration, not a wording. The model sees the property
  undescribed; the ruled threat model already covers model-supplied
  values (overwritten when hooks run, best-effort attribution otherwise).
  **If the author wants a wording, the cap amendment is his to rule** —
  pending author sign-off, flagged on #507.
- **The injector** (`injectSession`, wired after the question gate in the
  pre-tool-use handler — a Block or Deny wins over the rewrite, HookOutput's
  contract): Vibe only, `mcp_backsight.*` only, object arguments only; it
  sets `_backsight_session` to the payload's own session id, **overwriting
  any model-supplied value**, and re-marshals every other argument
  value-preserving (number literals byte-exact, `UseNumber`).
  `EncodeHook` emits it as `hook_specific_output.tool_input` (raw JSON).
  Another harness's pre-tool-use answers nothing (pinned with the fake
  adapter); a non-memory tool, absent or non-object arguments are left
  alone — the server fails closed on the absent field.
- **Known edge, safe direction**: the rewrite echoes the model's arguments
  plus one field, so a pathological ~1 MB argument object would push the
  answer past the 1,000,000-byte hook-stdout cap (block 4's measurement)
  and the runtime would drop it fail-open — the call then reaches the
  server without the **injected** field and is **refused** where the
  session matters (a model-supplied value of its own would stand, per the
  threat model above). `fitVibe` does not cut `ToolInput`: cutting JSON
  would corrupt it.
- **For blocks 8/9's checklist** (the scoping note's §3 deferral): the
  injector's prefix match covers any `mcp_backsight.*` tool — a user's own
  MCP server named `backsight` included — so the name-clash check (setup
  refuses, doctor warns) must cover the injection surface too, not only
  the server name.
- **Tests that bite** (new): `internal/harness/vibe_mcp_test.go` (the
  ledger move, valid/absent/invalid argument, meta and environment never
  read even when they name valid sessions); `internal/cli/mcp_vibe_test.go`
  (the recorded fixture's id resolves — its shows, short ids, record's
  project; two sessions on one server never see each other's shows, turns,
  projects or pauses, recall lines under `harness:vibe`; a call without a
  valid field fails closed — credit refused, short ids unresolved, store
  refused with the no-session reason, no recall journaled, telemetry
  `live:"none"`, whatever the by-pid record, environment or start session
  hold; a valid but unrecorded session keeps its own — Codex's ruling;
  the served schemas declare the optional string and carry the recorded
  approval hints; the injector overwrites, preserves, and stays silent
  where it must); `TestShellSessionIgnoresVibesMarker` (a Vibe shell's
  constant `VIBE_SESSION=1` — a valid id's shape — names no session;
  the shell UX that surfaces the id is block 7's, D4).

## Block 6 implementation notes (2026-12-30, issue #508)

Two commitments landed: the read path (D6, settled with the b6-* fixtures)
and the subagent mechanics the known edges deferred to this block. Items
that touch ruled text are marked **pending author sign-off**.

- **The read path is the unified store read directly** — not the
  `--output-dir` export (a copy written on exit behind a flag the user must
  pass) and not an app-server client. The content stream (the Conversations
  contract: every offset an offset into the stream, never into a file) is
  the current generation's **projection timeline**: `CURRENT` →
  `generations/<n>/manifest.json` → `projection_state.chunks[]`, each chunk
  a JSON array of entries, the stream those entries in manifest order, one
  compacted JSON object per line. The manifest names **bare digests**; the
  files are `<digest>.json` or `<digest>.json.gz` (gzip from minor 11,
  named by the digest of the uncompressed bytes), decompressed capped at
  `vibeStreamMax` = 1 GiB, as Codex caps a rollout at `rolloutMax`. **The
  store's names are data, not path sources**: CURRENT's generation
  (digits only) and the manifest's chunk names (the bare 64-hex digest of
  the wheel's `_CHUNK_FILE_PATTERN`) are validated before they are joined
  into paths, so a corrupted or hostile store cannot read outside its
  folder (`TestVibeRefusesEscapingStoreNames`, verified to fail without
  the check). Minors
  10 (what 3.2.9 writes) and 11 are read; **minor 12 (the append-only log
  layout, `LH/vibe/_storage.py`'s `_LOG_LAYOUT_MINOR`) is refused** — D6 rules
  refusing unknown minors rather than misreading, and reading 12 is the
  author's to rule later (flagged on #508).
- **The projection carries the attribution contract** (scope row 4):
  `type:"message"` role user — the user's own text only; the context hooks
  added lives in separate `notice` entries and in checkpoint parts marked
  `_meta.vibe.hookContext` / `vibe.injected`, which `joinVibeText` skips
  (verified on the b4-huge store: the user message holds one part, the
  prompt; 200 KB of hook context in notices, counted never turned). Role
  assistant reads as a reply when its `outcome.type` is "committed" or was
  left out (the wheel restores such an entry settled — see the round-1
  bullet; discarded ones skipped); `type:"effect"` with `detail.kind:"tool"`
  reads as one action with its name and input, its id preferring the
  entry's `toolCallId` (the id the hook payloads carry — block 5's
  correlation), the answer in `state.output` never read. Notices count as
  unknown, bad JSON as bad lines, unknown types counted — never fatal
  (doctor's row). Timestamps from `createdAt` (ms epoch), the cwd from
  `meta.json`'s `environment.working_directory`, else the listing-summary's
  `entry.metadata.cwd` (a child folder carries no meta.json), `Record.UUID` a
  UUID-shaped sha256 of the compacted line; `Size` cached by CURRENT's
  size+mtime.
- **Findings that correct C15** (addendum there): the root's `meta.json`
  `child_sessions` stays **empty even after a spawn** (observed, b4-sub) —
  children are found through their own `listing-summary.json`
  `parent_session_id`, which is what `Subagents(path)` reads; a child
  folder carries **no `meta.json`** (its identity lives in
  listing-summary: `parent_session_id`, `root_session_id`,
  `subagent_spawn_key`, `subagent_template_digest`); a fork's metadata
  carries `parent_session_id` = its source (source; C15 §4 recorded it) —
  see the subagent items below. `AgentType` returns "" (no agent-type
  field is persisted; known edge, flagged on #508). The **fork row is
  source-only**: no CLI flag or slash command drives a fork, only
  `app_server/session/fork` (`LH/vibe/_host.py:1978`) — options offered on #508
  (drive the app-server later, block 10's live proof, or the author rules
  source-only); no synthetic fork folder was fabricated.
- **Fixtures** (`internal/testdata/vibe/3.2.9/`, index entries appended
  line-preserving, originals verified byte-identical): `session-resume/`
  (the whole b6-resume store, two turns one folder — resume continues the
  same document, pinned), `session-toolcall/` (the whole b3-callruled
  store — the memory_search call reads as one action correlated by
  toolCallId, the eight hook notices counted), `session-sub/` (the b4-sub
  root and child as siblings — the root lists as a conversation, the
  child is the report `Subagents` finds and reads as its own conversation),
  `session-huge/` (**minimal derived**, marked: only the files the reader
  reads — the attribution contract on recorded evidence), `session-gzip/`
  (**derived** from `session/`, marked: CURRENT's minor bumped to 11 and
  the projection chunk replaced by its gzip form under the same digest
  name — reads identically from 0 and mid-stream). `runs.json`'s
  "b6-resume" entry re-dumps byte-identical for the originals; the command
  record `harness/b6/run_b6_resume.sh` is committed.
- **Recording consent is opt-in like Codex's** (the Codex recording-consent
  ruling): `conversations(home, a)` returns nil for a HomeRecorder whose
  tool is not wired, so an unwired machine lists, surveys and flushes
  nothing of `~/.vibe` whatever it holds — `internal/cli/vibe_optin_test.go`
  pins both sides (unwired reads nothing; wired lists, surveys and flushes
  with a cursor, the flush loop reading the store end-to-end). The
  `client install --vibe` flag that records the state entry, and
  `client uninstall --vibe` forgetting the home (scope row 5), are block
  9's #511.
- **The subagent mechanics** (the known-edges checklist): `subagentKey()`
  — Claude Code's and Codex's `agent_id`, on Vibe the child's own session
  id — now keys `postToolUse`'s subagent flag (a child's search marks no
  seen set, no searched flag; telemetry names it a subagent's) and the
  `Subagents`/`SubagentFrom` maps in `subagentStarted`/`subagentStopped`/
  `subagentFrom`. The record lands in the payload's own session's state:
  the parent's for Claude Code and Codex, **the child's own for Vibe** —
  per-child-session isolation replaces the per-agent maps' role there
  (deviation (g)), and the parent's state records nothing (pinned by
  test). **The scoping note's "(a) recording re-keyed to the parent's
  state" proposal is settled the other way — pending author sign-off**:
  on Vibe the child's calls reach the server under the child's own session
  id (D4's injected argument), so recording in the parent's state would
  only make the main agent's `shownWhole` conservative (whole texts
  instead of the id-only shorthand) for no correctness gain; the child's
  own state carries its running record and journal mark instead.
- **A fork is a main session, not a subagent — the ruled guard is amended,
  pending author sign-off** (flagged on #508). C15 §4 recorded the fact
  and the D3 guard missed it: a fork's metadata carries
  `parent_session_id` = its source (the wheel's `LH/vibe/_host.py` fork path), so
  a fork's payloads name a parent session and the ruled
  `parent_session_id` guard misclassified them — no recall on a fork's
  prompts, the subagent guide on its first turn. The wheel's own
  discriminator (`main_session`, read from the metadata's
  `subagent_spawn_key` — `LH/vibe/_host.py:4511`, `LH/vibe/_local_actions.py`'s
  `_is_subagent`) is not in the payload; what is: the child's session id
  prefix — the wheel derives every child id as `child-<24 hex>`
  (`LH/vibe/_subagents/_operations.py`'s `child_session_id`), and root/fork ids
  are UUID-shaped (`LH/vibe/_session_id.py`'s `generate_session_id`).
  `vibeChild()` (Vibe + parent set + `child-` prefix) now guards
  `userPrompt`, `subagentStart` and `subagentStop` (which had none); three
  tests pin it, all verified to fail on the previous code.
- **Still pending author sign-off, one design item** (flagged on #508):
  the child's journal agent identity (deviation (g)'s "the journal line's
  agent identity is the child session id"), the per-child end-of-turn
  check from the child's journal position (deviation (f)) and report
  attribution (deviation (e)'s document id) — they re-key the child's
  lines in the settle/credit ledger (`feedback/settle.go` keys a
  subagent's lines by session|agent and expects stop and credit events
  under the same key, which only the end-of-turn check writes), so they
  land together, with the read path now available to attribute from. The
  skip-list re-basing on Vibe's types (deviation (b)) stays pending as
  ruled.
- **Review round 1 (independent reviewer, CONVERGED with one minor and
  six nits) — all addressed**: the store-minor **floor** is now refused
  too (`vibeOldestMinor` = 10; minors below it — including an absent
  `store_format_minor`, which decodes as 0 — are unknown to this reader,
  and D6 refuses unknown minors rather than misreading; the wheel
  restores pre-delta absent-minor pointers as 1, `LH/vibe/_storage.py`'s
  `CurrentPointerV1`, and reading them is the author's to rule later);
  a child folder's **cwd** now falls back to its listing-summary's
  `entry.metadata.cwd` (child folders carry no meta.json); an assistant
  entry whose **outcome was left out** keeps reading as a reply — the
  wheel restores such an entry settled, "a published entry is never
  retracted" (`LH/vibe/_projection.py`'s rebase docstring), so the lenient
  reading is the wheel's own, now pinned by test; the `vibeSizes` cache
  keeps Codex's no-eviction pattern with the justification recorded in
  its comment (Open reads fresh, so only the Size hint can be stale); the
  wheel-source citations are disambiguated with the `LH/` prefix (two
  `_host.py` files exist in the wheel, in `vibe/app_server/` and
  `LH/vibe/`); the stale "off until its blocks land" comment in
  `vibe.go` is updated; the shadowing local in `subagentStart` is
  renamed.

## Block 7 implementation notes (2026-12-30, issue #509)

The wording dispatch gains its third client. The wheel evidence behind
each choice is recorded in C15's block-7 addendum; items that touch
ruled text are marked **pending author sign-off**.

- **SkillsFor is a three-way dispatch** (Claude Code / Codex / Mistral
  Vibe). Vibe reads SKILL.md as plain instructions like Codex: the wheel
  parses `allowed-tools` (whitespace split,
  `vibe/core/skills/models.py`'s `parse_allowed_tools`) but **never
  enforces them** — the skill tool (`LH/vibe/_skill_tools.py`'s
  `execute_skill_tool`) only returns the body, and the readers of
  `allowed_tools` only carry or serialize it (loaders
  `vibe/core/plugins/_native.py:1536`, `models.py:177`, the format
  adapters `_foreign.py:938`/`_kimi.py:115`/`_compatibility.py:84`,
  serialization `_native.py:2798`, inspection `inspection.py:399` — full
  list in C15's block-7 addendum); no approval decision reads it. So Vibe's rendering
  emits no allowed-tools and no argument-hint, and every guarantee rides
  in the text (scope row 4 settled: Vibe enforces none, the text carries
  all): pause resumes only on the user's own words, doctor asks before
  any command that changes the install, update apply only once the user
  agreed to the plan. No `$ARGUMENTS`, no `!` preload lines (the
  invocation injects the body as context,
  `vibe/app_server/_skill_invocation.py`), no sandbox paragraph (no
  equivalent Vibe sandbox is evidenced).
- **Vibe's own words where they differ from Codex's**: the retro
  promotes into the project's `AGENTS.md` or the `AGENTS.md` in Mistral
  Vibe's home (`~/.vibe` by default, C15 §9); the update skill asks the
  user to restart Mistral Vibe (a session pins its plugin set by content
  digest, C15 §9, so the next session runs the updated one).
- **SkillRef is `/backsight:<name>`** — the plugin namespace, the
  generated plugin being named `backsight` (D9 ruled). The string equals
  Claude Code's, so the first-session notice and the update line share
  the default branch; only Codex's branch rewrites them.
- **DriftLineFor's Vibe branch** names `backsight client install --vibe`
  — the flag lands in block 9 (#511, which this block precedes), and the
  line is unreachable before it exists (drift detection needs a recorded
  Vibe home, which only that install creates). **Pending author
  sign-off** if he prefers the branch deferred to block 9 (scoping note
  on #509).
- **Texts() implemented**: the profile flag names Vibe's home
  (`$VIBE_HOME`, else `~/.vibe` — the `--vibe-home` flag itself is block
  9's), the install command `pip install mistral-vibe` (PyPI name,
  C15 §1), the why names the plugin. The ledger moves Texts from stubs
  to done.
- **The pause UX point (D4, scope row 5)**: `noShellSession` gains the
  Vibe branch — a Vibe shell sets no session variable (the constant
  `VIBE_SESSION=1` marker carries no id, C15 §5), so the message says so
  and names where the id is found: `backsight why --json`, whose output
  always carries the session field, with the latest-session fallback
  stated (in a shell that named none, `why` falls back to the latest
  session). The static `--session` flag helps are unchanged (they name
  the defaults that exist on Claude/Codex; the Vibe case is answered by
  the no-session message) — flagged on #509 in case he wants them
  reworded too. **Known edge, pending author sign-off**: `why`'s text
  output omits the id when the session injected nothing ("no injection
  recorded for this session"); making `whyText` lead with `session <id>`
  whenever one was resolved is a shared change and needs his sign-off —
  the Vibe message points at `--json` meanwhile (review round 1).
- **Version v32 → v33** with its history line; `wordingHash()` includes
  Vibe's notice and skills from v33 on, and the new hash is recorded in
  `wordings` — the recorded-expectation mechanism the done-when names.
- **Tests that bite** — the wording tests verified to fail without their
  fix: `TestVibeSkillFilesAreVibes` and `TestVibeTextsNameVibe` (new
  `internal/harness/vibe_texts_test.go`), `TestVibeSkillsMirrorClaudes`,
  `TestPauseSaysWhatToDoInAVibeShell`, and the « vibe drift » row of
  `TestSessionLinesPerClient`. Shared-default pins (pass on the old code
  by design, guarding the shared string): the Vibe rows of
  `TestSkillRefPerClient` and the « vibe notice »/« vibe update » rows of
  `TestSessionLinesPerClient` — Vibe shares Claude Code's ref string, so
  the old default already returned them. `TestPauseSaysWhatToDoInClaudeCodeStartedFromCodex`
  now scrubs `VIBE_SESSION` and sets it in its first phase (the
  Claude-from-Codex branch must still win — branch-order pin, review
  round 1) and expects the three-tool default message.
  `publictext_test.go` passes over the new user-visible strings.

## Block 8 implementation notes (2026-12-30, issue #510)

Doctor, report, stats and dashboard. Items that touch ruled text or name
ahead of a later block are marked **pending author sign-off**.

- **The eight `vibe-*` checks** (`internal/doctor/vibe.go`), gated like
  Codex's on the state entry (`ClientOf(vibe)` with a non-empty
  `PluginVersion`) — a machine without Vibe wired shows none of them. The
  entry's `PluginVersion`/`WiredAt`/`ShimSHA256` recording is block 9's
  (`client install --vibe`); block 8's tests fabricate the entry, as the
  Codex doctor tests do.
- **Deviations from the Codex template, with the evidence**:
  - `vibe-plugin`: Vibe has no plugin list command (D2) — installed is the
    generated directory (`vibeOurs`), enabled is the user `config.toml`'s
    `enabled_plugins`/`disabled_plugins` plus the manifest's
    `extensions["ai.mistral.vibe"].defaultEnabled` (wheel:
    `vibe/core/plugins/_enablement.py` — the highest layer listing a plugin
    decides, an off wins within one layer; `vibe/core/plugins/_native.py`'s
    descriptor build — the default lives in the **extension**, default
    True, not a top-level manifest key). **Known edge**: only the user
    layer is read; a project or managed layer that turns the plugin off is
    not read (backsight's own edits live in the user layer) — it surfaces
    as the heartbeat failing instead.
  - `vibe-hooks`: the heartbeat only — Vibe has no per-hook trust review
    (C15 §2), so there is no untrusted-hooks branch. Judged only with a
    recorded wiring time. **Pending author sign-off** on the margins: no
    Codex-style grace (Vibe fires `session_start` when the session starts,
    block 4's fixtures, unlike Codex's first prompt), a one-minute slack
    (`vibeHeartbeatSlack`) covering the store write and clock jitter; the
    latest session is read from the unified store's `listing-summary.json`
    (`entry.session.createdAt`, epoch milliseconds), root sessions only,
    the scan bounded at 64 newest-modified folders (Codex's `latestScan`
    pattern).
  - `vibe-tools`: not an annotations check — Vibe does not honor
    annotations (D5); what it strictly re-validates is the hook rewrite
    against the served input schema (D4), so the check verifies each of
    the four memory tools declares `_backsight_session`. The probe
    (`servedInputSchemas`, cli) lists the real server's tools over an
    in-memory connection with the Vibe adapter.
  - `vibe-records`: `codex-rollouts`' pattern with client `vibe`; the
    flush path emits `transcript_unknown` generically from the reader's
    stats, so block 6's reader already feeds it.
  - `vibe-mcp-name`: covers the injection surface (the note on #510): any
    user `[[mcp_servers]]` name that **normalizes** to `backsight` (the
    wheel's `normalize_mcp_server_name` ported as
    `vibecfg.NormalizeServerName`) would take the `mcp_backsight.*` tool
    names, and the pre-tool hook injects `_backsight_session` into their
    calls' rewrites (the injector matches the literal prefix,
    case-sensitively). **Known edge**: reads the user `config.toml` only.
  - `vibe`, `vibe-drift`, `vibe-shim`: as Codex's, on Vibe's adapter
    methods.
- **The fix texts name `backsight client install --vibe`** — the flag lands
  in block 9 (#511, which this block precedes), and the checks are
  unreachable before it exists (they need the state entry only that
  install records). Enforced by a new `pendingFlags` mechanism in the cli
  tests (the `docsPending` pattern extended to flags:
  `docs_commands_test.go`'s `checkMention` accepts a listed flag while
  missing, `doctor_advice_test.go` declares `client install --vibe` and
  fails once it is built until the entry is removed). **Pending author
  sign-off**, as block 7's `DriftLineFor` branch was.
- **Report**: a `report.Vibe` section (the command's version, the
  integration's, home, config, sessions, plugin directory), gated on the
  entry, a home outside the user's scrubbed as `<vibe>`, and the versions
  line naming Mistral Vibe next to Codex's.
- **Stats and dashboard** were already plumbed by block 2
  (`views.ClientValues`, `metrics.ClientIDs`, the dashboard's `client=`
  plumbing and the API's `views.FromValues` are id-agnostic); block 8 adds
  the proofs the done-when names: `TestOverviewSplitsByThreeTools`
  (metrics), `TestStatsByClientThreeTools` (cli), and
  `TestThreeToolsSplitOnTheOverview` (dashboard) — the last on generated
  recorded data, with `indexgen.Spec.Vibe` giving every 2-mod-4 session to
  Mistral Vibe (disjoint from Codex's 0-mod-4, the draws unchanged) and
  the combined figures asserted equal to the three filtered figures' sum.
  The `--client` help's "(default both)" is reworded "(default all)" — a
  shared help text, **pending author sign-off** (review round 1, NIT-2).
- **New adapter methods** (`internal/harness/vibe_doctor.go`,
  ledger-declared in its own test file): `PluginEnabled`, `LatestSession`.
  **New vibecfg reads**: `PluginLists`, `MCPServerNames`,
  `NormalizeServerName`.
- **Enforced conventions satisfied**: `docs/troubleshooting.md` names all
  eight checks (`TestTroubleshootingNamesEveryDoctorCheck`);
  `internal/metrics/copy.go`'s `doctorNames` gained the eight plain names
  (`TestDoctorNamesCoverEveryCheck` — `vibe-hooks` is named "Mistral Vibe
  session start", avoiding the internal word "hooks"); the publictext scan
  passes over every new literal; the doctor-advice scan passes over the
  fix texts via `pendingFlags`.
- **Tests that bite** — mutation-checked this block, each mutation making
  its test fail: nine doctor-check mutations (heartbeat error, name clash,
  tools field, plugin disabled, gating, records client filter, shim
  mismatch, drift, version floor), three adapter mutations
  (`PluginEnabled`'s disabled list and manifest default, `LatestSession`'s
  until bound), three report mutations (gating, `<vibe>` scrub, versions
  line), two stats/dashboard mutations (`indexgen`'s Vibe rows,
  `metrics.ClientIDs` without Vibe). End-to-end through the real probes:
  `TestServedInputSchemasAreTheServersOwn` and `TestDoctorOnAVibeInstall`
  (cli), the latter running all eight checks green on a fabricated wired
  machine.
- **Review round 1** (independent reviewer, fresh context): CONVERGED with
  four NITs, all fixed in the round-1 fix commit — the file-map comment in
  `vibe.go` now lists `vibe_doctor.go`; the shared `--client` help reword
  marked pending sign-off above; `TestVibeToolsCheck`/`TestVibeShimCheck`
  assert the fix texts on their fault paths; `checkVibeName` names every
  clashing server, not just the last (multi-clash test added).

## Block 9 implementation notes (2026-12-30, issue #511)

Setup, verify, update, connect and the CI chain — every command that
names a tool names Vibe too. Items that touch ruled text or a shared
text are marked **pending author sign-off**.

- **`client install --vibe` / `client uninstall --vibe`**
  (`internal/cli/client_vibe.go`): the file-copy install D2 rules (the
  whole plugin directory is backsight's; a foreign directory or extra
  files are refused, never overwritten), the home resolved flag →
  recorded → shell and recorded in the state entry, `refuseVibeMove`
  (a moved home is refused, not silently re-pointed), `vibeNameClash`
  (a user `[[mcp_servers]]` name normalizing to `backsight` is
  refused, as block 8's doctor check reads it). **Pending author
  sign-off**: the extra-files Conflict answers exit 10 (NeedsUser)
  with a `rm -- <quoted files>` action — a new action pattern, where
  Codex's conflicts stay Blocked.
- **`verify --vibe`** (`internal/cli/verify_vibe.go`): every hook row
  as Vibe sends it (subagent rows need both the `child-` prefix and a
  parent session id), the memory server as `mcp --harness vibe` with
  one call naming its session in `_backsight_session` (noted) and one
  naming none (refused), then the store-and-recall round trip. **Known
  gap, follow-up candidate**: verify drives the server with its own
  environment, not the plugin's `mcp.json` env — the chain (below)
  found the env literal bug verify could not see.
- **Setup's three-way tools answer** (`questions.go`, `setup_vibe.go`):
  `claude-code`, `codex`, `vibe` or any combination, comma-separated,
  canonical order, the legacy `both` alias expanded; the default is
  all tools found, the options are the found ones; asked when Codex or
  Vibe is found; each tool's steps skipped when not picked;
  `--vibe-home`; the preflight gains a `vibe` check (pip install
  strings); backfill covers each wired tool and names them.
  **Pending author sign-off**: the comma-list answer format and the
  `both` alias, the found-based default and options, and
  `backfillStepArgs` emitting the canonical form instead of `both`.
- **`update apply`** regenerates Vibe's integration when wired and
  rolls it back on failure. **Pending author sign-off**: the
  refused-rule — a child exit 10/2 wrote nothing, so the vibe wiring
  is left untouched and no rollback re-run happens.
- **`connect` / `server install --ssh`** take `--vibe-home`; the
  restart hints name the tools wired (`openSessionStep` list-based,
  the existing strings byte-identical). **Pending author sign-off**:
  `verifyToolPrefix` names Claude Code too when several tools ran
  (it was unnamed before).
- **The CI chain** (`scripts/vibe/`, job `vibe-chain`): a real Vibe
  3.2.9 in a container against a scripted fake model and the scratch
  server, ten checked steps — setup, verify, a `-p` turn storing a
  memory with no approval prompt, recall, credit and the stop hook's
  hold, flush, the cross-tool recall, update, undo, uninstall. Green
  locally; re-introducing the mcp.json env bug fails it cleanly at
  the session step. Findings recorded in D2's note above (the env
  literal is the home root; Vibe forwards HOME/PATH/TERM/LC_CTYPE but not
  BACKSIGHT_HOME; no headless entrypoint is persisted, so `-p`
  sessions are checked and flushed like interactive ones). **Shape
  decision**: the cross-tool check drives the other two tools' own
  `backsight mcp --harness <tool>` servers with their session
  identities (Codex's `_meta.sessionId`, Claude Code's
  `CLAUDE_CODE_SESSION_ID`) — their CLIs are not in the image — plus
  the reverse direction (a Codex-harness store recalled in a real
  Vibe turn).
- **Tests that bite** — mutation-checked per slice, each mutation
  making its test fail: verify 10/10, setup 17/17, update apply 8/8,
  connect 10/10, the env fix 4/4, the review round 1 fixes 10/10
  (below), plus the chain's own bite (the env bug re-introduced fails
  the session step with the server's connection error as evidence).
- **Enforced conventions satisfied**: the publictext scan passes over
  every new literal; the docs-commands scan over the new flags;
  `scripts/workflows_test.go` conventions hold for the `vibe-chain`
  job (pinned actions, go 1.27.5, docs-only gate listed, stack-job
  disk check extended to `vibe/run`).

### Review round 1 (independent reviewer, 2026-12-30) and its resolutions

The independent reviewer found 2 blockers, 1 major, 4 minors and 5
nits; every one is addressed in ee520028, each fix mutation-checked
(10/10 mutations make their test fail) and the chain re-run green
end to end with the new coverage:

- **BLOCKER — the full uninstall left every Vibe trace behind**:
  `runUninstall` gains section 3c (mirroring Codex's 3b): each wired
  Vibe home is unwired through `removeVibe` and the new
  `forgetVibeHome` (the state entry, its queued backfill sessions,
  the setup record), with the Mistral Vibe restart hint.
  `TestUninstallUnwiresVibe` pins it, and the chain now re-wires Vibe
  (`client install --vibe`) before the full uninstall, asserting the
  uninstall's own done `vibe <dir>` step and the state entry gone —
  the section runs end to end against a real Vibe.
- **BLOCKER (stale diff)**: the reviewer's patch predated d4b364c7 and
  omitted the doctor's `Recorded.Home` wiring; that fix was already
  committed. The round also exposed that d4b364c7 had broken
  `TestDoctorOnAVibeInstall` — its `wireVibe` fixture installed
  without the home root the drift check now rebuilds with; the
  fixture now names it.
- **MAJOR — a POSIX literal in the paths test**: now a tempdir root
  with every home variable cleared, OS-native.
- **MINOR — dead `ConfigRuns` loop** in `forgetVibeInRecord`: removed
  (no flow records a `client install --vibe` run there).
- **MINOR — an unfinishable rerun offer on a foreign plugin
  directory**: a typed `harness.ForeignPluginError`; both uninstalls
  say "remove that directory by hand, then rerun" instead, with tests
  (including that the rerun after the hand removal finishes).
- **MINOR — verify did not assert the pre_tool injection itself**:
  `runVerifyHook` takes an optional answer inspector and `verify
  --vibe` decodes the pre_tool answer, asserting
  `hook_specific_output.tool_input._backsight_session` names the
  payload's session and the call's own arguments survive; a
  blind-hook test (the shim running the supervisor in Claude Code's
  mode, which injects nothing) proves the check fails without it.
- **MINOR — BACKSIGHT_STATE_DIR** reaches no Vibe server env either:
  noted in D2's known-limit note above.
- **NITS — the chain's silent `set -e` exits and `grep -q` SIGPIPE
  pipes** (guarded extractions, herestrings), **`mcp_call.py`'s
  deadline-less readline** (a pump thread, 60 s per answer),
  **`prepare.sh` not waiting for the fake model** (a `/v1/models`
  loop), **an empty tools answer** (`,,` refused: a non-empty answer
  whose canonical form is empty names no tool), **the `rm --` action
  offered in a `--plan`** (gated on `!plan`; a plan offers no action).
- **Reviewer risk suggestions, not implemented**: a mutation proving
  update rollback still runs when a post-write step exits 10/2, and
  one chain run without BACKSIGHT_HOME (the default-home no-literal
  path end to end) — the reviewer accepted both as block-10
  conformance-review candidates, neither required for convergence.

### Review round 2 (2026-12-30): CONVERGED

The reviewer verified all twelve round-1 findings resolved in the
code at ef17fde8, confirmed the round-1 BLOCKER 2 was a stale-diff
artifact, found no new blocker or major in the fixes, and returned
**CONVERGED**. Its one residual NIT — `setup --undo`'s blanket
Resume on a foreign plugin directory, the same unfinishable-rerun
wording as round 1's MINOR 2 in the third `removeVibe` path — is
fixed in 37f76008 (the same hand-removal wording, no Resume;
`TestSetupUndoForeignVibePluginDir`, mutation-checked), and the two
risk suggestions stand as block-10 candidates per its own verdict.

## As built (block 10, issue #512, 2026-12-30/31)

Blocks 1–9 are merged into `feat/mistral-vibe` (epic #502) and this block (10) closes it. Per decision: what was built, and every difference from the text above. **Pending author sign-off** marks what still needs the author's ruling; the full cumulative list is in each block's notes above.

- **D1 — built as decided.** `harnessid.Vibe = "vibe"`; `internal/harness/vibe*.go` implements the Adapter interfaces beside `Claude{}` and `Codex{}`; `[clients.vibe]` parses (an empty table, no key yet, as `[clients.codex]`); stats, dashboard and per-client state tolerate three tools. The home rule is as decided: `$VIBE_HOME` else `~/.vibe`, resolved once and recorded per client, `--vibe-home` overriding; every later command uses the recorded home.
- **D2 — built with three differences, plus the Windows form ruled above.** (1) The plugin ships a small `./` wrapper script inside the plugin root (`mcp.json`'s `command` cannot be an absolute path) — block 3's note, **pending author sign-off**. (2) The `env` literal is the **home root**, not the data directory: the chain found the first implementation (the data directory) unstartable, because `paths.Resolve` rebuilds every directory from BACKSIGHT_HOME (block 9, fe61b02b, with the doctor's drift check rebuilding with `Recorded.Home` too, d4b364c7). (3) **With the default home no literal is written at all**: Vibe forwards HOME, PATH, TERM and LC_CTYPE to a stdio server (the MCP SDK's inherited set; the recorded server env is exactly HOME, LC_CTYPE, PATH, TERM), so the server resolves from the forwarded HOME — this bends D2's letter ("`env` holding BACKSIGHT_HOME as a literal") for the default-home case, **pending author sign-off**. Known limits, not ruled: a home moved by XDG variables, and a state directory moved by BACKSIGHT_STATE_DIR, reach no Vibe-started server either. Both risky changes are proven end to end (block 10): the update path that re-writes the plugin by the tripwire test `TestUpdateApplyPostWriteVibeFailureRollsBack` (727e4df3, mutation-killed — reclassifying the post-write state-recording failure in `client_vibe.go` from partial to NeedsUser makes the update exit 10 without rolling Vibe back, and the test fails; the refused-rule is coupled to exit codes, and every current exit-10/2 path in `clientInstallVibe` precedes the plugin write, so a post-write failure today exits 40 and rolls back), and the default-home path by the default-home proof (ddc6edcb): `DEFAULT_HOME=1 HARNESS_CMD=/opt/harness/default_home.sh scripts/vibe/run.sh`, 4/4 PASS, DH_RC=0 — setup on the XDG default home with mcp.json carrying no env literal, `verify --vibe` 10 checks ok at the time (11 since 8befa7b7 added the question-gate check), a real `env -i` `vibe -p` turn storing a memory with no approval prompt, and a search showing a memory built from that note. **Windows follows the ruled form** (dc5c8ab7, 755422be): generation, `client install --vibe` and setup's `vibe` step support Windows behind the Git Bash presence check; a first-install plan needs no shim binary on disk (cdd1ca1d).
- **D3 — built as decided, with the byte cap measured and two records from block 10's spec-conformance review.** The event map is as written (the nine backsight events over Vibe's rows). (i) The `tool_status` guard the wiring assumes (vibe_plugin.go's note and harness.go's HookInput comment: Vibe's hooks.toml cannot filter a row on `tool_status`, so both post_tool rows fire on every matching call and the handler filters on the payload) is now **enforced in the handlers** (block 10, 6edc2b56, mutation-checked 2/2): `postToolUse` skips a failed call — it journaled shows and credits from error text and set the question gate's searched flags — and the failure handler skips a non-failure payload. (ii) The pitfalls hook stays **inert on Vibe**: the wired failure row matches only `mcp_backsight.*`, which `toolFailure` skips as own_tool, and no row matches other tools — **known limit, pending author sign-off** (widening the row's matcher is a D3 match-column re-rule; Vibe has no native failure event, so a widened row would fire on every tool call; the user docs that claimed it works are corrected in block 10). The subagent deviation list: (a)–(d) built as ruled; **(e) the report note, (f) the child's end-of-turn check and (g)'s journal-line agent identity are not built on Vibe — one design item, pending author sign-off** (block 6's notes: they re-key the child's lines in the settle/credit ledger and land together; docs/vibe.md named them as built and is corrected in block 10). The per-handler byte cap the decision left "to be measured in block 4" is **VibeTextMax = 100,000 bytes** (Codex's is 9,000) — **pending author sign-off**. The skip list re-based on Vibe's agent types (block 4) — **pending author sign-off**.
- **D4 — built as decided.** The `pre_tool` hook injects `_backsight_session` into `tool_input` (value-preserving, number literals byte-exact, a model-supplied value overwritten); the server reads each call's session from it and refuses a call naming none; the threat model stands as ruled (best-effort attribution, not a security boundary). Two additions: `verify --vibe` asserts the injection in the hook's answer itself (block 9, review round 1), and the served schemas declare the field — its description against 0103's cap is **pending author sign-off** (block 5).
- **D5 — built as decided.** The four `[tools.backsight_*] permission = "always"` keys go through the config editor (pre-image, journal, undo). New patterns from the reviews: a plugin-directory conflict naming files this generation did not produce answers exit 10 with a `rm -- <files>` action (block 9) — **pending author sign-off**; a plan offers no action; a foreign plugin directory gets "remove that directory by hand, then rerun" instead of a rerun offer (review rounds 1–2, all three `removeVibe` paths).
- **D6 — built as decided.** The read path block 6 settled: the unified store read directly (journal + chunks + projection states), not the `--output-dir` export and not an app-server client; resume continues the same document, a fork is a new one, a subagent's folder is its report; documents tagged `harness:vibe`.
- **D7 — built as ruled.** Every Vibe session is recorded as interactive; `privacy.skip_entrypoints` gains no Vibe pattern; #513 tracks a reliable signal. The trade-off is named in the user docs (docs/vibe.md, docs/privacy.md).
- **D8 — built with the Windows minimum amended.** 3.2.9 on Unix and 3.2.10 on Windows; detection `vibe --version`; setup, `client install --vibe` and doctor refuse a vibe older than the platform's minimum; Windows is supported behind D2's Git Bash presence check (755422be).
- **D9 — built as decided.** Skills invoked `/backsight:<name>`; retro targets AGENTS.md; texts name Mistral Vibe, never "harness"; the instruction set versioned in block 7. Built fact: the skills ship as plain instructions — the wheel parses `allowed-tools` but never enforces it, so none is emitted and every guarantee rides in the text.
- **Beyond the decision text.** The CI chain (`scripts/vibe/`, the `vibe-chain` job): a real Vibe 3.2.9 in a container against a scripted fake model and the scratch server, ten checked steps (setup, verify, session, recall, credit, flush, cross, update, undo, uninstall), green locally and wired into CI; it re-wires Vibe before the full uninstall so the uninstall's own Vibe section (3c, added by review round 1's BLOCKER) runs end to end. The user docs: docs/vibe.md and the three-tool sweep of every other document (block 10).
- **Tests that must bite — status.** Every bullet's fixtures exist and the tests bite, mutation-checked per block (verify 10/10, setup 17/17, update apply 8/8, connect 10/10, the env fix 4/4, the review-round-1 fixes 10/10, the tool_status guards 2/2 in block 10); the chain adds the end-to-end bite (the env bug re-introduced fails the session step with the server's connection error as evidence). The mutation scripts themselves are ephemeral review evidence — one-off scripts run against throwaway trees, their counts and results posted in each block's issue comments — and are not committed (spec-conformance review n3, justified).
- **Still open.** The to-confirm list below (the author, with a real model), #513 (the headless signal), and the pending sign-offs marked above and in each block's notes.

## Out of scope
- The `target` runtime (external `mistralai.vibe.harness`) and the ACP/desktop clients beyond what the CLI plugin model gives them.
- Remote/registry plugins and account-scoped features.
- Any Vibe-side memory feature: none was found in 3.2.9 (no equivalent of Codex's own memories); if one appears, an import block follows #287's model.
- Keeping backsight in step with such a feature after an import.

## To confirm with a real model (the author, block 10)
- A real model discovers and calls `mcp_backsight.memory_search` via `search_tool_functions` + `run_typescript` as the guide asks, and answers the post_agent credit nudge with `memory_credit`.
- The question gate with `ask_user_question` enabled.
- Subagents end-to-end (spawn, report, end-of-turn check) — hook payloads recorded in block 4, the report mechanics with block 6's read path.
- Tokens per session, for the live-proof budget.
