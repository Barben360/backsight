# C15 — Mistral Vibe 3.2.9 on the machine: what the spike confirmed

Source: a real Mistral Vibe CLI 3.2.9 (the latest stable on PyPI, `mistral-vibe==3.2.9`) run from a clean venv against a deterministic fake OpenAI-compatible server and a probe MCP stdio server, with a scratch `VIBE_HOME`, on 2026-12-29. The machine's own installed 3.2.9 (same version, different `vibe-rs` binary hash) was checked first and behaves identically — same system prompt, same tool set — so every recording was redone on the stock wheel to keep the facts stock. Vibe source read at the wheel content (`vibe/` + `mistralai_vibe_local_harness/`; paths below are relative to that root, `LH/` = `mistralai_vibe_local_harness/`). The runtime is the bundled Rust binary `vibe/_bin/vibe-rs` (exec'd by `vibe/cli/launcher.py`); its `cli-rust/` sources are not in the wheel, so CLI flag parsing and a few Core decisions are read from the binary's behavior, not its source. Fixtures: `internal/testdata/vibe/3.2.9/` (paths below relative to it). Epic: https://github.com/Barben360/backsight/issues/502; block 1: https://github.com/Barben360/backsight/issues/503.

Marks: **observed** = recorded in a fixture; **source** = read in the wheel with a citation; **source+observed** = both. What a scripted model cannot show is marked **to confirm with a real model**.

## 1. The runtime

- `vibe` (console script) execs the bundled Rust TUI `vibe-rs`; `vibe-acp` and `vibe-app-server` are separate entry points (source: `mistral_vibe-3.2.9.dist-info/entry_points.txt`, `vibe/cli/launcher.py`). The default runtime of 3.2.9 is the bundled **local harness** (`mistralai_vibe_local_harness`, native Core `_native.abi3.so`): a fresh headless session's `meta.json` records `runtime_path: "session_api"`, `runtime: "local"`, and the effective config carries `experimental_local_runtime_session_api: true` without any user setting (observed: `session/meta.json`, export config).
- A fresh headless session's system prompt and static tool list are the harness's: prompt beginning "You help users get complex tasks done…", tools `todo, unified_harness_scratchpad, web_fetch, search_tool_functions, run_typescript, wait, read_file, write_file, edit, bash, skill` (observed: `model/tools-offered.json`). **MCP tools are not in that list** (§5).
- `disabled_tools` effective value `["ask_user_question", "cron"]` appeared in a scratch run with no user setting (observed: export config) — the local runtime's built-in default disables the question tool and cron; the question gate (§7) must account for it. Origin read as built-in default, not managed config (`/etc/mistral-vibe/` absent on the machine).

## 2. Hook declaration and delivery

- Hooks live in `hooks.toml`, one `[[hooks]]` table per hook: `name`, `type`, `command`, optional `match`, `timeout` (default 60 s), `strict`, `description` (source: `vibe/core/hooks/models.py:75-106`; observed: `config/hooks.toml` loads and fires).
- Scopes and order: managed (`/etc/mistral-vibe/hooks.toml` + `hooks.d/` on Linux) → project `<root>/.vibe/hooks.toml` (trusted folders only) → user `~/.vibe/hooks.toml` → plugins; first declaration of a `name` wins (source: `vibe/core/hooks/config.py:97-125`, `vibe/core/config/harness_files/_harness_manager.py:250-270`). Run order for one event: managed, project, project plugins, user, user plugins (source: `vibe/app_server/_runtime.py:4693-4707`).
- **Native plugins can carry hooks**: `<plugin>/ai.mistral.vibe/hooks.toml` (≤ 64 KiB, ≤ 128 hooks), requiring the `ai.mistral.vibe` extension in `plugin.json`; plugin hooks run in the session's read-only pinned copy of the plugin with `PLUGIN_ROOT`/`PLUGIN_DATA` set (source: `vibe/core/plugins/_native.py:1743-1830`; the wheel ships a real example, `vibe/plugins/cli/herdr/ai.mistral.vibe/hooks.toml`).
- **Adapted (Claude Code-format) plugins import hooks only partially and they do not run**: the event map is only `PreToolUse→pre_tool`, `PostToolUse→post_tool`, `Stop→post_agent`, synchronous command hooks only; the bundled skill doc states imported hooks "do not run yet: Vibe reports them as a config issue" (source: `vibe/core/plugins/_claude.py:604-690`, `vibe/plugins/builtins/vibe/skills/vibe/SKILL.md` Hooks section).
- **No Codex-style trust hashes**: no `trusted_hash` mechanism exists. What exists: folder trust gating project hooks (`~/.vibe/trusted_folders.toml`), managed hooks always active and unshadowable, plugin enablement via `enabled_plugins`/`disabled_plugins` config, and sessions pinning their plugin set by content digest (`PluginLockV1`) (source: `vibe/core/trusted_folders.py`, `vibe/core/plugins/_enablement.py`, `LH/vibe/_storage.py:955-978`; grep for `trusted_hash`: NOT FOUND).

## 3. The hook wire protocol

Nine events (source: `vibe/core/hooks/models.py:20-29`): turn events `pre_tool`, `post_tool`, `pre_agent`, `post_agent`, `pre_llm`, `post_llm`; host events `notification`, `session_start`, `session_end`. Every hook gets a JSON object on stdin discriminated by `hook_event_name`, with `session_id`, `transcript_path` (the session store folder), `cwd`, `parent_session_id` (fixtures: `hooks/*.json`).

| Event | Extra fields (observed fixtures; source `LH/vibe/_hook_runner.py`, `vibe/app_server/_unified_harness_backend_adapter.py`) |
|---|---|
| `session_start` | `source` (`startup`/`resume`/`clear`/`fork`), `agent_name`, `model` |
| `pre_agent` | `agent_name`, `turn_id`, `prompt` (source adds `input_kind` user/context) |
| `pre_llm` | `agent_name`, `turn_id`, `model` |
| `post_llm` | `agent_name`, `turn_id`, `response_text`, `tool_calls`, `finish_reason`, `usage` |
| `post_agent` | `agent_name`, `turn_id`, `response_text` |
| `pre_tool` | `tool_name` (qualified), `tool_call_id`, `tool_input` — **no `turn_id`, no `agent_name`** (source: `_hook_runner.py:574-630`) |
| `post_tool` | `tool_name`, `tool_call_id`, `tool_input`, `tool_status` (`success`/`failure`), `tool_output`, `tool_output_text`, `tool_error` — **failure information exists, unlike Codex** |
| `notification` | `notification_type` (`approval_requested`/`question_asked`/`turn_completed`/`turn_failed`), `message`, `agent_name`, `tool_name` (approval only) |
| `session_end` | `reason` (`exit`/`clear`/`other`) |

Answers (source: `LH/vibe/_hook_runner.py:433-447` + per-event interpreters; observed for each row): exit 0 with empty stdout = pass; exit 0 with a JSON object = act on `decision` (`allow`/`deny` + `reason`), `system_message`, and `hook_specific_output` (`additional_context` on `session_start`/`pre_agent`/`post_tool`, `prompt` rewrite on `pre_agent`, `tool_input` rewrite on `pre_tool`, `hide_message` on `pre_agent`+deny). **No exit-code semantics** (unlike Codex's exit 2): any non-zero exit, timeout or invalid JSON is a hook *failure*, fail-open with a warning unless `strict = true` (only on the five turn events), which escalates to a block. `notification` and `session_end` run in the background, output ignored.

Observed behaviors (fixtures):
- `additional_context` on `session_start` and on `pre_agent` **both land in the same user message**, after the prompt text (`model/messages-context.json`) — the briefing and the per-prompt recall both work.
- `pre_tool` `decision: deny` **prevents the call from reaching the MCP server**, `post_tool` does not fire, and the model sees the reason as a ToolError (`model/tool-result-pre-tool-deny.txt`, probe log empty).
- `pre_tool` `hook_specific_output.tool_input` **rewrites the arguments the server receives** (`mcp/tools-call.hook-injected-session.json`); the runtime re-validates the rewrite against the tool's input schema **strictly** (additional properties refused: observed denial "Additional properties are not allowed ('_backsight_session' was unexpected)"), so the tool's schema must declare any injected field.
- `post_agent` `decision: deny` **injects `reason` as a new user message** and the turn continues (`model/messages-post-agent-deny.json`) — the Stop-block equivalent for the end-of-turn credit check; `post_llm` and `post_agent` share a budget of 3 retries per turn (source: SKILL.md Hooks section).
- Execution: `sh -c` in the session cwd (**not a login shell**, unlike Codex's `$SHELL -lc`), env = host base env + hook env, plugin hooks add `PLUGIN_ROOT`/`PLUGIN_DATA`; default timeout 60 s, the process group is killed on timeout; stdout/stderr capped at 1 MB each (source: `LH/vibe/_hook_process.py`, `vibe/app_server/_hook_process.py`).
- Matchers: fnmatch glob (case-insensitive) or `re:` full-match regex; tool candidates include the qualified name, the leaf and the underscore-joined form; agent-scoped events match the agent config name, with the reserved alias `main` matching root sessions and forks but never subagents (source: `LH/vibe/_hook_matcher.py`).

## 4. Subagents and forks

- Subagents are distinct sessions with their own store folder; hook payloads inside one carry `session_id` = the child, `parent_session_id` = the parent, `agent_name` = the child's agent type; children inherit the parent's hook bindings and all six turn events fire in them (source: `LH/vibe/_subagents/_models.py:90-99`, `LH/vibe/_session.py:376-379`, `LH/vibe/_host.py:4502-4516`).
- `session_start`/`session_end` fire for **main sessions only, never for subagents**; `notification` `turn_completed`/`turn_failed` are main-only, but `approval_requested`/`question_asked` also fire for subagent callbacks (source: `vibe/app_server/_host_hooks.py:9-15`, adapter `:15612-15650`).
- Forks get a new session id keeping the source's last 12-hex suffix, `parent_session_id` set, but count as main for matching (source: `LH/vibe/_session_id.py:39-48`, `LH/vibe/_local_actions.py:328-332`).
- Resume continues the **same session id and folder** (observed: `hooks/session_start.startup.json` vs `session_start.resume.json`, same id, `source` changed; source: `vibe/app_server/protocol.py` `session/resume`).

## 5. MCP servers: config, naming, identity, process

- Config: `[[mcp_servers]]` array of tables merged by `name`, discriminated by `transport` (`stdio` with `command`/`args`/`env`/`cwd`; `http`/`streamable-http` with `url`/`auth`) (source: `vibe/core/config/models.py:469-757`, `vibe_schema.py:1123-1131`; observed: `config/config.toml` loads and the probe is discovered). **`env_vars` forwarding does not exist** — only literal `env` values (source: NOT FOUND anywhere), so a non-default backsight home must be written as a literal into the server's `env` at install time.
- Naming (source: `LH/vibe/_mcp_naming.py`, `vibe/app_server/_mcp_naming.py`; observed): the tool **group** is `mcp_<sanitized server name>` (`mcp_backsight`); the model discovers tools through **`search_tool_functions`** as `mcp_backsight.memory_search` etc. (`model/search-result.txt`) and calls them through **`run_typescript`** (the programmatic channel; the journal declares each tool `exposure: "programmatic"`, `mcp/tool-groups.json`); hook payloads carry the qualified dot name `mcp_backsight.memory_search` (`hooks/pre_tool.mcp.json`); the per-tool config key is `<server>_<tool>` (`backsight_memory_search`, §6). No `mcp__server__tool` scheme exists (source: grep NOT FOUND).
- **Identity per call — the hard fact**: a stdio `tools/call` carries **no `_meta` at all** (observed: `mcp/tools-call.no-meta.json`, top-level keys `id/jsonrpc/method/params`; source: `LH/vibe/_mcp_transport.py:504-510`). HTTP calls carry `_meta` `{ai.mistral/session_id}` **only for `mistral.ai` hosts** — "Third-party MCP servers never receive the session id" (source: `LH/vibe/_mcp_transport.py:133-148`). **No session-identity environment variable exists** for shell commands, hooks or MCP servers (source: grep `VIBE_SESSION_ID` NOT FOUND; observed: `mcp/process-env.json`, 4 allowlist variables, no `VIBE_HOME`).
- **The working identity channel** (observed): the `pre_tool` hook payload carries `session_id`, and its `tool_input` rewrite reaches the server inside `params.arguments` (`mcp/tools-call.hook-injected-session.json`) — provided the tool's input schema declares the field (strict re-validation, §3). The hook overwrites the field from its own payload, so a model-supplied value is replaced; a call without the hook (hooks not trusted) fails closed server-side.
- Process model: one probe process per CLI run observed (two consecutive runs, two pids); the server's `getcwd` is the **session workspace** (`mcp/process-env.json`) — project-level attribution works server-side. Source: `MCPStdioPool` shares one process per server+client identity across sessions/hosts within one app server, keyed by config+env+cwd+`principal_scope` (content of `principal_scope`: NOT FOUND) (`LH/vibe/_mcp_pool.py:376-380,589-615`). MCP stdio servers start **lazily** (descriptor cache miss or first use), not at session start (observed: a run with a warm descriptor cache started no probe process).
- Handshake: `clientInfo` `mistral-vibe 3.2.9`, protocol `2025-11-25` (observed: `mcp/initialize.json`).

## 6. Approvals

- **MCP tool annotations are not honored for ordinary agent calls**: `readOnlyHint` is read only for vibe-bot local tools; `destructiveHint`/`openWorldHint`/`idempotentHint` do not occur in the source at all (source: grep across the wheel; observed consistently: the probe's `memory_search` carries `readOnlyHint: true` and was still denied, §below).
- Headless (`vibe -p`) cannot ask: any `ask` becomes a deny settled `by="headless"` (source: `vibe/app_server/approvals/gate.py:661-714`; observed: `approvals/headless-denied.stderr.txt` — "Tool call denied: mcp_backsight.memory_search (needs approval, which a headless run cannot give)"; the model sees "Tool execution denied by approval callback", `model/tool-result-denied-approval.txt`; an `approval_requested` notification fires, `hooks/notification.approval_requested.json`).
- **The working mechanism is per-tool config**: `[tools.<server>_<tool>] permission = "always"` — with it, the same call runs headless under the default policy (`accept-edits`) (observed: `config/config-with-tools-permissions.toml`, `approvals/effective-tools-config.json`, `model/tool-result-allowed.txt`, probe log with the call). The default policy is `accept-edits`, applied in programmatic mode too (source: `vibe_schema.py:1192-1199`).

## 7. The question tool

- Exact name `ask_user_question`, qualified `ui.ask_user_question`; a `notification` `question_asked` fires when the question opens (source: `LH/vibe/_runtime.py:7835-7840`, `vibe/app_server/_host_hooks.py:127-146`). Whether `pre_tool`/`post_tool` fire around this provided-tool call is decided inside the native Core (source: NOT FOUND in readable Python). **In the default local runtime the tool is disabled** (`disabled_tools: ["ask_user_question", "cron"]`, §1) — the question gate's target must be confirmed with it enabled. **To confirm with a real model.**

## 8. The session store

- Root `$VIBE_HOME/logs/session` (`session_logging.save_dir`); current writer layout `unified/<session_id>/` with `CURRENT`, `meta.json`, `journal/<seq>.jsonl` (hash-chained recovery records: `command_reserved`, `core_input`, `action_intent`, `action_result`, `projection_delta`, `receipt_succeeded`, …), `generations/<n>/{checkpoint,runtime-state,projection-state,manifest}.json`, `chunks/<sha256>.json` (content-addressed transcript chunks), `listing-summary.json` (observed: `session/layout.txt`, `session/journal-sample.jsonl`; source: `LH/vibe/_storage.py`, `vibe/app_server/_session_data_store.py`). Store format `mistral.vibe.unified-session-store/v1` minor 10 written; the append-only log layout (minor 12) is read-only in this build (source: `_storage.py:155-186`).
- `core_input` records carry `checkpoint_capabilities`: hook bindings, tool groups (§5), agent types, skills (observed: `session/journal-sample.jsonl`, `mcp/tool-groups.json`).
- **No headless/entrypoint field exists in the persisted metadata** (source: `SessionMetadataV1`, `LH/vibe/_storage.py:1016-1046`, and `vibe/core/types.py` `SessionMetadata`: NOT FOUND). The connection-level `ClientInfo.entrypoint` (`cli`/`acp`/`desktop`/`vscode`/`programmatic`/`unknown`) and the session-create `headless` flag are transient protocol fields (source: `vibe/utils/__init__.py:8-10`, `vibe/app_server/protocol.py:524`). The only in-store trace of a headless run observed is the **system-prompt wording** ("…after this headless run completes…") inside the recorded instructions — fragile, not a flag. **`privacy.skip_entrypoints` has no reliable store-side signal on 3.2.9** — an open problem for the decision (0104 D7).
- Resume appends to the same folder (§4); fork writes a new folder with parent links (source); subagent folders sit beside the root's, listed in the root's `meta.json` `child_sessions` (source: `vibe/core/types.py:158`).
- `--output-dir <dir>` writes `export.json` (effective config, outcome, usage) plus a copy of the session folder on every exit (observed throughout; source: CLI help) — a possible supported read path for backsight, to weigh in block 6 against parsing the store directly.

## 9. Plugins, skills, rule files

- Native manifest `plugin.json` ("Agent Plugins 1.0", `$schema` `https://agent-plugins.org/schemas/1.0.0/plugin.schema.json`) plus the `ai.mistral.vibe` extension; contributions: `skills/`, `mcp.json`, `ai.mistral.vibe/hooks.toml`, knowledge, agents, libraries, connectors (source: `vibe/core/plugins/_native.py`). Locations: `~/.vibe/plugins/<name>/` (user), `<root>/.vibe/plugins/<name>/` (project, trusted only), builtin, remote (account-scoped). Enablement via config + manifest `defaultEnabled`; sessions pin the set by content digest (§2).
- Skills: `SKILL.md` + YAML frontmatter; invocation `/name` or `/plugin-name:skill-name`; model invocation through the `skill` tool (source: `vibe/core/skills/`, `vibe/app_server/_skill_invocation.py`).
- Rule files: `$VIBE_HOME/AGENTS.md` + project `AGENTS.md` up the trust chain at start, subdirectory `AGENTS.md` injected lazily into `read_file` results (1 MiB budget) (source: `vibe/core/config/harness_files/_harness_manager.py:372-454`, `vibe/app_server/_agents_md_hooks.py`) — retro targets work as `AGENTS.md`.
- `vibe/core/imports/` imports Claude Code **projects and sessions**, not plugins; plugin "import" is the format-adapter path (§2) (source: `vibe/core/imports/adapters/claude_home.py`, `vibe/core/plugins/_claude.py`).

## 10. Headless running notes (for the harness scripts)

- The keyring blocks ~60 s on a headless machine (D-Bus); `VIBE_TEST_DISABLE_KEYRING=1` skips it (source: `vibe/utils/keyring.py:33,44-46`; observed: without it a run hangs past 90 s).
- Vibe requests `stream: true` with `stream_options.include_usage: true`; a reply without a final usage chunk is refused ("the server returned no token usage") (observed: `model/stream-options.json`).
- Connectors try to load from the Mistral platform at startup (401 with a dummy key); `enable_connectors = false` silences it (observed).
- A hosted machine may export `VIBE_APP_SERVER_BIN` & friends; the launcher reads them (`vibe/cli/launcher.py:36-56`) — spike runs scrub the environment (`env -i`). On this machine the outcome was identical either way (§1).

## 11. Minimum version

**3.2.9** — the latest stable on PyPI on 2026-12-29; every observed fact above was recorded on it. Older versions were not run; nothing older is claimed.

## Open problems for the decision (0104)

1. **Session identity for the memory server** — solved on 3.2.9 by hook-injected `tool_input` (§5), with its threat model to write down; the clean fix is upstream (session `_meta` on stdio calls, as Codex has).
2. **Headless filtering** — no store-side signal (§8); options and a default to rule in 0104 D7.
3. **The transcript read path** for block 6 — parse the unified store (journal + chunks + projections) vs the `--output-dir` export vs an app-server client; to be settled with fixtures in block 6.
4. **The question gate** — target tool disabled by default in the local runtime (§7).

## To confirm with a real model (the author)

- Whether a real model discovers and calls `mcp_backsight.memory_search` through `search_tool_functions` + `run_typescript` as the guide asks, and when it calls `memory_credit` after a post_agent deny nudge.
- The question gate with `ask_user_question` enabled.
- Subagent runs end-to-end (spawn, hook payloads, report) — source-only so far (§4).
- Tokens per session, for the live-proof budget.
