# C15 — Mistral Vibe 3.2.9 on the machine: what the spike confirmed

Source: a real Mistral Vibe CLI 3.2.9 (the latest stable on PyPI, `mistral-vibe==3.2.9`) run from a clean venv (stock wheel) against a deterministic fake OpenAI-compatible server and a probe MCP stdio server, with a scratch `VIBE_HOME`, on 2026-12-29. The machine's own installed 3.2.9 (same version, different `vibe-rs` binary hash) was checked first and behaves identically — same prompts, same tool set — so every fixture was recorded on the stock wheel. All prompt and tool texts quoted below were verified present in the stock wheel itself (`LH/vibe/_system_instructions.py`, `LH/vibe/_native.abi3.so`, `vibe/core/prompts/cli.md`, `vibe/core/system_prompt.py`, `vibe/app_server/_unified_scratchpad.py`): the product this spike targets is the same product family as the agent that ran it, which is why some strings look familiar. Vibe source read at the wheel content (`vibe/` + `mistralai_vibe_local_harness/`; paths below relative to that root, `LH/` = `mistralai_vibe_local_harness/`). The runtime is the bundled Rust binary `vibe/_bin/vibe-rs` (exec'd by `vibe/cli/launcher.py`); its `cli-rust/` sources are not in the wheel, so CLI flag parsing and a few Core decisions are read from the binary's behavior, not its source. Fixtures: `internal/testdata/vibe/3.2.9/` (paths below relative to it; `runs.json` maps every run to its session id, scenario, policy and config; `fixture-index.json` maps every fixture file to its run(s) with the verification method). Epic: https://github.com/Barben360/backsight/issues/502; block 1: https://github.com/Barben360/backsight/issues/503.

Marks: **observed** = backed by a fixture in `internal/testdata/vibe/3.2.9/`; **source** = read in the wheel with a citation; **observed, not fixtured** = seen during the spike but the capture was not kept (called out explicitly). What a scripted model cannot show is marked **to confirm with a real model**.

## 1. The runtime, and the prompt and tool layers

- `vibe` (console script) execs the bundled Rust TUI `vibe-rs`; `vibe-acp` and `vibe-app-server` are separate entry points (source: `mistral_vibe-3.2.9.dist-info/entry_points.txt`, `vibe/cli/launcher.py`). On a wheel install the launcher points the Rust client at the installed `vibe-app-server` (source: `launcher.py:164-176`). The default runtime of 3.2.9 is the bundled **local harness** (`mistralai_vibe_local_harness`, native Core `_native.abi3.so`): a fresh headless session's `meta.json` records `runtime_path: "session_api"`, `runtime: "local"`, and the effective config carries `experimental_local_runtime_session_api: true` with no user setting (observed: `session/meta.json`, `model/effective-config-basic.json`).
- **Two prompt layers** (observed: `model/system-prompt-sections.txt`, `session/journal/`): the model-facing system prompt (~21 k chars) is composed by the runtime — it opens with the harness text ("You help users get complex tasks done. Act directly and proactively. Find relevant skills with the `skill` tool, discover additional tools with `search_tool_functions`, and call them using `run_typescript`.") and embeds, under `## Use-case instructions`, the **host-composed instructions** that begin "You are Mistral Vibe, a coding agent built by Mistral AI." with an `## Instruction hierarchy` section. The store records those host-composed instructions as `checkpoint_system_instructions` in the journal's `core_input`. Both texts are stock wheel content, verified at their exact sources: the runtime-composed opening only in the native binary (`LH/vibe/_native.abi3.so`, grep-verified — not in any readable Python file), the host-composed instructions in `LH/vibe/_system_instructions.py:32` (the exact delivered string "You are Mistral Vibe, a coding agent built by Mistral AI."; `vibe/core/prompts/cli.md:1` carries a "a CLI coding agent" variant used by another entry point — the delivered text matches `_system_instructions.py`, as the shipped journal shows). A headless run's instructions additionally contain headless wording ("…after this headless run completes…") — observed in `session/journal/`, and the only in-store headless trace (§8).
- **Three tool layers** (observed: `model/tools-offered.json`, `mcp/tool-groups.json`, `model/search-result.txt`): (a) the static model-facing tool list of a headless session — harness tools (`todo, unified_harness_scratchpad, web_fetch, search_tool_functions, run_typescript, wait, read_file, write_file, edit, bash, skill`); (b) the runtime's own declaration in the journal (`checkpoint_capabilities.tool_groups`: builtin groups plus `mcp_<server>` groups with each tool's `exposure`); (c) discovery — MCP tools are **not** in (a); the model finds them via `search_tool_functions` as `mcp_backsight.memory_search` and calls them via `run_typescript` (exposure `programmatic`). The effective config of a scratch run carries `disabled_tools: ["ask_user_question", "cron"]` with no user setting (observed: `model/effective-config-basic.json`) — the local runtime's built-in default disables the question tool and cron; origin read as built-in default, not managed config (`/etc/mistral-vibe/` absent on the machine).

## 2. Hook declaration and delivery

- Hooks live in `hooks.toml`, one `[[hooks]]` table per hook: `name`, `type`, `command`, optional `match`, `timeout` (default 60 s), `strict`, `description` (source: `vibe/core/hooks/models.py:75-106`; observed: `config/hooks-default.toml` loads and fires).
- Scopes and order: managed (`/etc/mistral-vibe/hooks.toml` + `hooks.d/` on Linux) → project `<root>/.vibe/hooks.toml` (trusted folders only) → user `~/.vibe/hooks.toml` → plugins; first declaration of a `name` wins (source: `vibe/core/hooks/config.py:97-125`, `vibe/core/config/harness_files/_harness_manager.py:250-270`). Run order for one event: managed, project, project plugins, user, user plugins (source: `vibe/app_server/_runtime.py:4693-4707`).
- **Native plugins can carry hooks**: `<plugin>/ai.mistral.vibe/hooks.toml` (≤ 64 KiB, ≤ 128 hooks), requiring the `ai.mistral.vibe` extension in `plugin.json`; plugin hooks run in the session's read-only pinned copy of the plugin with `PLUGIN_ROOT`/`PLUGIN_DATA` set (source: `vibe/core/plugins/_native.py:1743-1830`; the wheel ships a real example, `vibe/plugins/cli/herdr/ai.mistral.vibe/hooks.toml`).
- **Adapted (Claude Code-format) plugins import hooks only partially and they do not run**: the event map is only `PreToolUse→pre_tool`, `PostToolUse→post_tool`, `Stop→post_agent` (source: `vibe/core/plugins/_claude.py:696-704`, `_claude_hook_type`), synchronous command hooks only; import problems are reported as `hooks_invalid` config issues with severity error (source: `_adapt_claude_hook_rule`/`_load_claude_hooks_file` at `vibe/core/plugins/_claude.py:609-695`, `_unsupported_claude_hook` at `:798`); the bundled skill doc states imported hooks "do not run yet: Vibe reports them as a config issue" (source: `vibe/plugins/builtins/vibe/skills/vibe/SKILL.md:981-982` — the sentence is line-wrapped in the file, "…plugins do\nnot run yet…", so a single-line grep misses it). Distinction, verified: `LH/vibe/_foreign_hooks.py` and `compile_foreign_hooks` (`LH/vibe/_hook_config.py:84`) adapt foreign **commands in Vibe's own `hooks.toml`** — the native path, observed working (§3) — not the Claude-plugin import path; both facts coexist.
- **No Codex-style trust hashes**: no `trusted_hash` mechanism exists. What exists: folder trust gating project hooks (`~/.vibe/trusted_folders.toml`), managed hooks always active and unshadowable, plugin enablement via `enabled_plugins`/`disabled_plugins` config, and sessions pinning their plugin set by content digest (`PluginLockV1`) (source: `vibe/core/trusted_folders.py`, `vibe/core/plugins/_enablement.py`, `LH/vibe/_storage.py:955-978`; grep for `trusted_hash`: NOT FOUND).

## 3. The hook wire protocol

Nine events (source: `vibe/core/hooks/models.py:20-29`): turn events `pre_tool`, `post_tool`, `pre_agent`, `post_agent`, `pre_llm`, `post_llm`; host events `notification`, `session_start`, `session_end`. Every hook gets a JSON object on stdin discriminated by `hook_event_name`, with `session_id`, `transcript_path` (the session store folder), `cwd`, `parent_session_id` (fixtures: `hooks/*.json`).

| Event | Extra fields | Evidence |
|---|---|---|
| `session_start` | `source` (`startup`/`resume`/`clear`/`fork`), `agent_name`, `model` | observed: `hooks/session_start.startup.json`, `session_start.resume.json`; `clear`/`fork` source-only |
| `pre_agent` | `agent_name`, `turn_id`, `prompt` (source adds `input_kind` user/context) | observed: `hooks/pre_agent.json` |
| `pre_llm` | `agent_name`, `turn_id`, `model` | observed: `hooks/pre_llm.json` |
| `post_llm` | `agent_name`, `turn_id`, `response_text`, `tool_calls`, `finish_reason`, `usage` | observed: `hooks/post_llm.json` |
| `post_agent` | `agent_name`, `turn_id`, `response_text` | observed: `hooks/post_agent.json` |
| `pre_tool` | `tool_name` (qualified), `tool_call_id`, `tool_input` — **no `turn_id`, no `agent_name`** (source: `LH/vibe/_hook_runner.py:574-630`) | observed: `hooks/pre_tool.mcp.json` |
| `post_tool` | `tool_name`, `tool_call_id`, `tool_input`, `tool_status` (`success`/`failure`), `tool_output`, `tool_output_text`, `tool_error`, `duration_ms` | observed success: `hooks/post_tool.mcp.json`; observed failure: `hooks/post_tool.failure.json` (`tool_status: "failure"`, `tool_error` set) |
| `notification` | `notification_type` (`approval_requested`/`question_asked`/`turn_completed`/`turn_failed`), `message`, `agent_name`, `tool_name` (approval only) | observed: `hooks/notification.approval_requested.json`, `notification.turn_completed.json`; `question_asked`/`turn_failed` source-only |
| `session_end` | `reason` (`exit`/`clear`/`other`) | observed `exit`: `hooks/session_end.json`; `clear`/`other` source-only |

Answers (source: `LH/vibe/_hook_runner.py:433-447` + per-event interpreters): exit 0 with empty stdout = pass; exit 0 with a JSON object = act on `decision` (`allow`/`deny` + `reason`), `system_message`, and `hook_specific_output` (`additional_context` on `session_start`/`pre_agent`/`post_tool`, `prompt` rewrite on `pre_agent`, `tool_input` rewrite on `pre_tool`, `hide_message` on `pre_agent`+deny — the last two source-only, no fixture). **No exit-code semantics** (unlike Codex's exit 2): any non-zero exit, timeout or invalid JSON is a hook *failure*, fail-open with a warning unless `strict = true` (only on the five turn events), which escalates to a block. `notification` and `session_end` run in the background, output ignored (source).

Observed behaviors (each backed by a fixture):
- `additional_context` on `session_start` and on `pre_agent` **both land in the same user message**, after the prompt text (`model/messages-context.json`). **Observed order**: prompt, then the `pre_agent` context, then the `session_start` context — block 4 must not assume briefing-before-recall order.
- `pre_tool` `decision: deny` **prevents the call from reaching the MCP server**, `post_tool` does not fire, and the model sees the reason as a ToolError (`model/tool-result-pre-tool-deny.txt`; the `deny-pretool` run's probe log has no `tools/call` — probe logs are per-run captures, call counts are summarized in `approvals/matrix.json`, attributions in `fixture-index.json`).
- `pre_tool` `hook_specific_output.tool_input` **rewrites the arguments the server receives** (`mcp/tools-call.hook-injected-session.json`); the runtime re-validates the rewrite against the tool's input schema **strictly** — an undeclared field is refused with "Additional properties are not allowed ('_backsight_session' was unexpected). Allowed fields: query. The tool did not run." (`model/tool-result-strict-validation.txt`, probe log without the call). So the tool's schema must declare any injected field. **Model-originated arguments are not strictly validated** — only hook rewrites are: a scripted call passed `fact`/`id`/`ids` (undeclared in `memory_search`'s schema, which declares only `query` + `_backsight_session`) through `run_typescript`, and the call reached the server and succeeded (`mcp/tools-call.no-meta.json` for the call, `model/messages-model-extra-args.json` for the successful tool result). The server cannot rely on schema validation to strip model-supplied fields.
- `post_agent` `decision: deny` **rejects the completion and injects `reason` as a new user message**: the rejected answer is neither printed nor re-sent — the next request's message list is [system, prompt, retry message], without the assistant answer (`model/messages-post-agent-deny.json`, full untruncated list), and the run's stdout shows only the final answer (`model/post-agent-deny-stdout.txt`; the fake model's counter is 0-based, so "request 1" is its second answer). The turn continues and the model answers again. `post_llm` and `post_agent` share a per-turn budget of 3 retries (source: `LH/vibe/_local_actions.py:500`, `_MAX_POST_AGENT_RETRIES = 3`; the review loop at `:1845-1891` — a retry also needs a model call left before `max_iterations`, `:1887-1891`).
- Execution: `sh -c` in the session cwd (**not a login shell**, unlike Codex's `$SHELL -lc`), env = host base env + hook env, plugin hooks add `PLUGIN_ROOT`/`PLUGIN_DATA`; default timeout 60 s, the process group is killed on timeout; stdout/stderr capped at 1 MB each (source: `LH/vibe/_hook_process.py`, `vibe/app_server/_hook_process.py`).
- Matchers (source: `LH/vibe/_hook_matcher.py`; **observed grammar**: `matcher/results.json`): fnmatch glob (`mcp_backsight.*` fires; **case-insensitive per source only** — `LH/vibe/_hook_matcher.py:14,128-129` lowercases both sides, but the fixtures exercise lowercase names only, so case-insensitivity is not observed); `re:` full-match regex with **plain `|` alternation** (`re:memory_search|memory_read` fires) and escaped dots (`re:mcp_backsight\.memory_search` fires); a non-matching pattern is skipped silently (`nomatch` does not fire). Tool candidates include the qualified name, the leaf and the underscore-joined form; agent-scoped events match the agent config name, with the reserved alias `main` matching root sessions and forks but never subagents (source).

## 4. Subagents, forks, resume

- Subagents are distinct sessions with their own store folder; hook payloads inside one carry `session_id` = the child, `parent_session_id` = the parent, `agent_name` = the child's agent type; children inherit the parent's hook bindings and all six turn events fire in them (**source-only**, no fixture: `LH/vibe/_subagents/_models.py:90-99`, `LH/vibe/_session.py:376-379`, `LH/vibe/_host.py:4502-4516`).
- `session_start`/`session_end` fire for **main sessions only, never for subagents**; `notification` `turn_completed`/`turn_failed` are main-only, but `approval_requested`/`question_asked` also fire for subagent callbacks (source: `vibe/app_server/_host_hooks.py:9-15`, `vibe/app_server/_unified_harness_backend_adapter.py:15612-15650`).
- Forks get a new session id keeping the source's last 12-hex suffix, `parent_session_id` set, but count as main for matching (source: `LH/vibe/_session_id.py:39-48`, `LH/vibe/_local_actions.py:328-332`).
- Resume continues the **same session id and folder** (observed: `hooks/session_start.startup.json` and `hooks/session_start.resume.json` share session id `bcd64888-…`, `source` changed; `runs.json`; source: `vibe/app_server/protocol.py` `session/resume`).

## 5. MCP servers: config, naming, identity, process

- Config: `[[mcp_servers]]` array of tables merged by `name`, discriminated by `transport` (`stdio` with `command`/`args`/`env`/`cwd`; `http`/`streamable-http` with `url`/`auth`) (source: `vibe/core/config/models.py:469-757`, `vibe_schema.py:1123-1131`; observed: `config/config-base.toml` loads and the probe is discovered). **No environment-variable forwarding exists for stdio servers**: `env` is a literal `dict[str, str]` (source: `vibe/core/config/models.py:701-705`, `MCPStdio.env`), and no config field forwards env vars to a stdio server. HTTP/API host sources have an `auth_header_env_vars` field (source: `vibe/app_server/_target_mcp.py:410,1387` and the target runtime's `session_api/app_server/session/models/configuration.py`) — auth header names only, not general env forwarding. So a non-default backsight home must be written as a literal into the server's `env` at install time.
- Naming (source: `LH/vibe/_mcp_naming.py`, `vibe/app_server/_mcp_naming.py`; observed): the tool **group** is `mcp_<sanitized server name>` (`mcp_backsight`, `mcp/tool-groups.json`); the model discovers tools through **`search_tool_functions`** as `mcp_backsight.memory_search` etc. (`model/search-result.txt`) and calls them through **`run_typescript`** (each tool declared `exposure: "programmatic"`); hook payloads carry the qualified dot name `mcp_backsight.memory_search` (`hooks/pre_tool.mcp.json`); the per-tool config key is `<server>_<tool>` (`backsight_memory_search`, §6). No `mcp__server__tool` scheme exists (source: grep NOT FOUND).
- **Identity per call — the hard fact**: a stdio `tools/call` carries **no `_meta` at all** (observed: `mcp/tools-call.no-meta.json`, top-level keys `id/jsonrpc/method/params`; source: `LH/vibe/_mcp_transport.py:504-510`). HTTP calls carry `_meta` `{ai.mistral/session_id}` **only for `mistral.ai` hosts** — "Third-party MCP servers never receive the session id" (source: `LH/vibe/_mcp_transport.py:133-148`). **No session-identity environment variable exists** for hooks or MCP servers (observed: `mcp/process-env.json`, 4 allowlist variables, no `VIBE_HOME`; both `_hook_process.py` grepped clean). One marker exists for **shell commands only**: `VIBE_SESSION=1` (source: `vibe/core/utils/shell.py:12`, `VIBE_SESSION_ENV` — "Lets a command or script tell it was started by Vibe"; applied at `:88-93` and `vibe/app_server/_runtime.py:3739-3746`) — a constant carrying no session id, so not an identity signal; it explains the `allowed_environment_names: ["VIBE_SESSION"]` entry in the shipped `runtime-state.json`. (Review round 3, N1: an earlier draft of this note grepped `VIBE_SESSION_ID`, which misses this marker — corrected.)
- **The working identity channel** (observed end-to-end with the real id): the `pre_tool` hook payload carries `session_id`, and its `tool_input` rewrite reaches the server inside `params.arguments` — `mcp/tools-call.hook-injected-session.json` carries `_backsight_session` **equal to the run's session id** (`runs.json` → `inject-real`), produced by the real injector `hooks/answers/inject_session.py` reading the run's own payload (`hooks/pre_tool.inject-real.json`). The tool's schema must declare the field (strict re-validation of hook rewrites, §3). The hook overwrites any model-supplied value when hooks run; a call without the hook fails closed server-side. Model-originated arguments are not schema-validated (§3), so the server cannot rely on validation to strip model-supplied fields. The threat model — best-effort attribution, not a security boundary against a shell-equipped model — is stated in 0104 D4.
- Process model: one probe process per CLI run observed (`mcp/process-pids.json`: two **separate** CLI runs, pids 498628/498804 — this does not exercise cross-session sharing within one app server); the server's `getcwd` is the **session workspace** (`mcp/process-env.json`, captured from the `call-search` run; every run logs its own at start) — project-level attribution works server-side. Start is demand-driven (`mcp/lazy-start-note.txt`): discovery at session start when the descriptor cache is cold (the basic run's own probe log shows process-env + initialize + tools/list; the shipped `process-env.json` capture is from `call-search`, see `fixture-index.json`), on first tool use otherwise; an earlier run with a warm cache and no tool use started no server (observed, not fixtured). Source: `MCPStdioPool` shares one process per server+client identity across sessions/hosts within one app server, keyed by config+env+cwd+`principal_scope` (`LH/vibe/_mcp_pool.py:376-380,589-615`) — cross-session sharing is **source-only**, not exercised by the fixtures; `principal_scope` plumbing exists (`LH/vibe/_host.py:993,1185,1232-1233`, `LH/vibe/_mcp_pool.py:410`, `vibe/app_server/mcp_catalog.py:137-157`) but the concrete value's source was not determined (to confirm).
- Handshake: `clientInfo` `mistral-vibe 3.2.9`, protocol `2025-11-25` (observed: `mcp/initialize.json`).

## 6. Approvals

- **MCP tool annotations are not honored for ordinary agent calls**: `readOnlyHint` is read only for vibe-bot local tools; `destructiveHint`/`openWorldHint`/`idempotentHint` do not occur in the source at all (source: grep across the wheel; observed consistently: the probe's `memory_search` carries `readOnlyHint: true` and was still denied under `accept-edits` without keys, §matrix).
- Headless (`vibe -p`) cannot ask: any `ask` becomes a deny settled `by="headless"` (source: `vibe/app_server/approvals/gate.py:661-714`; observed: `approvals/headless-denied.stderr.txt` — "Tool call denied: mcp_backsight.memory_search (needs approval, which a headless run cannot give)"; the model sees "Tool execution denied by approval callback", `model/tool-result-denied-approval.txt`; an `approval_requested` notification fires, `hooks/notification.approval_requested.json`).
- **The mechanism, isolated by a 2×2 matrix** (observed: `approvals/matrix.json`; templates `config/config-base.toml` vs `config/config-keys.toml` — `harness/run.sh` sets the policy per run and passes `--approval-policy`, the command record is `harness/matrix.sh`; the four cells' effective configs `config/effective-*.json` and mutated configs `config/run-*.toml`): under the default policy `accept-edits`, **without** `[tools.backsight_*] permission = "always"` the call is denied (0 calls reach the server); **with** the keys it runs (1 call). Under `auto-approve` the call runs with or without keys. So the per-tool keys are what make memory tools work headless under the default policy; `auto-approve` masks the need. The default policy is `accept-edits`, applied in programmatic mode too (source: `vibe_schema.py:1192-1199`). The key uses the server name (`backsight_memory_search`), not the group name — observed in the effective configs.

## 7. The question tool

- Exact name `ask_user_question`, qualified `ui.ask_user_question`; a `notification` `question_asked` fires when the question opens (source: `LH/vibe/_runtime.py:7829-7834`, `vibe/app_server/_host_hooks.py:127-146`). Whether `pre_tool`/`post_tool` fire around this provided-tool call is decided inside the native Core (source: NOT FOUND in readable Python). **In the default local runtime the tool is disabled** (`disabled_tools: ["ask_user_question", "cron"]`, observed: `model/effective-config-basic.json`) — the question gate's target must be confirmed with it enabled. **To confirm with a real model.**

## 8. The session store

- Root `$VIBE_HOME/logs/session` (`session_logging.save_dir`); current writer layout `unified/<session_id>/` — **shipped whole** in `session/` (20 entries: 19 store files + `layout.txt`): `CURRENT`, `meta.json`, `journal/<seq>.jsonl` (hash-chained recovery records: `command_reserved`, `core_input`, `action_intent`, `action_result`, `projection_delta`, `receipt_succeeded`, …), `generations/<n>/{checkpoint,runtime-state,projection-state,manifest}.json`, `chunks/<sha256>.json` (content-addressed transcript chunks), `listing-summary.json` (observed: `session/layout.txt` and the folder itself; source: `LH/vibe/_storage.py`, `vibe/app_server/_session_data_store.py`). Store format `mistral.vibe.unified-session-store/v1` minor 10 written; the append-only log layout (minor 12) is read-only in this build (source: `_storage.py:155-186`).
- `core_input` records carry `checkpoint_capabilities`: hook bindings, tool groups (§5), agent types, skills, and `checkpoint_system_instructions` (the host-composed prompt layer, §1) (observed: `session/journal/`).
- **No headless/entrypoint field exists in the persisted metadata** (source: `SessionMetadataV1`, `LH/vibe/_storage.py:1016-1046`, and `class SessionMetadata` at `vibe/core/types.py:133`; the shipped `session/meta.json` and `listing-summary.json` show the actual field sets). What **is** persisted, noted for #513: `listing-summary.json`'s `entry.metadata` carries `agent_name`, `approval_policy`, `active_model`, `cwd`, `root_session_id`, `parent_session_id` and `subagent_spawn_key` (observed: `session/listing-summary.json`; the basic session's `agent_name` is `auto-approve` — policy names are written into `agent_name`). None of these is a headless/entrypoint signal. The connection-level `ClientInfo.entrypoint` (`cli`/`acp`/`desktop`/`vscode`/`programmatic`/`unknown`) and the session-create `headless` flag are transient protocol fields (source: `vibe/utils/__init__.py:8-10`, `vibe/app_server/protocol.py:524`). The only in-store trace of a headless run is the **system-prompt wording** ("…after this headless run completes…") inside the recorded instructions (observed: `session/journal/`) — fragile, not a flag. **`privacy.skip_entrypoints` has no reliable store-side signal on 3.2.9** — ruled in 0104 D7 (record as interactive; follow-up #513).
- Resume appends to the same folder (§4); fork writes a new folder with parent links (source); subagent folders sit beside the root's — **corrected in block 6 (observed, b4-sub): the root's `meta.json` `child_sessions` stays `[]` even after a spawn, a child is found through its own `listing-summary.json` `parent_session_id`, and a child folder carries no `meta.json`** (the source claim, `vibe/core/types.py:158`, does not hold on 3.2.9; see the block-6 addendum).
- `--output-dir <dir>` writes `export.json` (effective config, outcome, usage) plus a copy of the session folder on every exit (observed throughout — the per-run effective configs `config/effective-*.json` and `model/effective-config-basic.json` come from these exports; source: CLI help) — a possible supported read path for backsight, to weigh in block 6 against parsing the store directly.

## 9. Plugins, skills, rule files

- Native manifest `plugin.json` ("Agent Plugins 1.0", `$schema` `https://agent-plugins.org/schemas/1.0.0/plugin.schema.json`) plus the `ai.mistral.vibe` extension; contributions: `skills/`, `mcp.json`, `ai.mistral.vibe/hooks.toml`, knowledge, agents, libraries, connectors (source: `vibe/core/plugins/_native.py`). Locations: `~/.vibe/plugins/<name>/` (user), `<root>/.vibe/plugins/<name>/` (project, trusted only), builtin, remote (account-scoped). Enablement via config + manifest `defaultEnabled`; sessions pin the set by content digest (§2).
- Skills: `SKILL.md` + YAML frontmatter; invocation `/name` or `/plugin-name:skill-name`; model invocation through the `skill` tool (source: `vibe/core/skills/`, `vibe/app_server/_skill_invocation.py`).
- Rule files: `$VIBE_HOME/AGENTS.md` + project `AGENTS.md` up the trust chain at start, subdirectory `AGENTS.md` injected lazily into `read_file` results (1 MiB budget) (source: `vibe/core/config/harness_files/_harness_manager.py:372-454`, `vibe/app_server/_agents_md_hooks.py`) — retro targets work as `AGENTS.md`.
- `vibe/core/imports/` imports Claude Code **projects and sessions**, not plugins; plugin "import" is the format-adapter path (§2) (source: `vibe/core/imports/adapters/claude_home.py`, `vibe/core/plugins/_claude.py`).
- Home resolution (source: `vibe/utils/vibe_home.py:8-16`): `VIBE_HOME` when set, else `~/.vibe`; user config `$VIBE_HOME/config.toml` (+ `config.d/`), project config `<root>/.vibe/config.toml` (trusted only), managed `/etc/mistral-vibe/` on Linux.

## 10. Headless running notes (for the harness scripts)

- The keyring blocks ~60 s on a headless machine (D-Bus); `VIBE_TEST_DISABLE_KEYRING=1` skips it (source: `vibe/utils/keyring.py:31` `_DISABLE_KEYRING_ENV_VAR`, `:36` `SECURITY_TIMEOUT_SECONDS = 60`, used at `:180`; observed during harness setup, not fixtured — every fixtured run sets it).
- Vibe requests `stream: true` with `stream_options.include_usage: true` (observed: `model/stream-options.json`); a reply without a final usage chunk is refused — "The provider reply is unusable: the server returned no token usage…" (observed: `model/no-usage-refused.stderr.txt`, scenario `nousage`).
- Connectors try to load from the Mistral platform at startup (401 with a dummy key — observed during harness setup, not fixtured); `enable_connectors = false` silences it (all fixtured configs set it).
- A hosted machine may export `VIBE_APP_SERVER_BIN` & friends; the launcher reads them (`vibe/cli/launcher.py:36-56`) — spike runs scrub the environment (`env -i`). All prompt/tool texts were verified present in the stock wheel (§1), so the scrubbed runs and the machine's own install agree.

## 11. Minimum version and detection

**3.2.9** — the latest stable on PyPI on 2026-12-29; every observed fact above was recorded on it. Older versions were not run; nothing older is claimed. Detection command: `vibe --version` prints `vibe 3.2.9` (observed: `model/version.txt`).

## Independent review (2026-12-29) and corrections

An independent reviewer (fresh context, read-only) reviewed the first version of this note, 0104 and the fixtures. Its blockers and majors were verified and fixed:
- **B1** resume fixtures paired from two different sessions → re-recorded from one session (`hooks/session_start.*.json` now share an id).
- **B2** approvals experiment confounded (policy and keys varied together in the config fixtures) → re-recorded as a 2×2 matrix with per-run effective configs (`approvals/matrix.json`).
- **M1** the identity fixture carried a placeholder value → re-recorded with the payload's real session id (`mcp/tools-call.hook-injected-session.json` + `runs.json`; injector `hooks/answers/inject_session.py`).
- **M2** several "observed" marks had no fixture → re-captured (strict-validation denial, usage-chunk refusal, effective config, process pids) or explicitly marked *observed, not fixtured* / source-only above.
- **M7/M8** fixture gaps (failure payload, real four tools, full session folder) → filled (`hooks/post_tool.failure.json`, probe mirrors the real four tools, `session/` shipped whole).
- Design amendments in 0104 (D3 identity row and subagent rows, D4 threat model, D5 conditionality, D1 home rule, D8 detection) were marked there as pending the author's sign-off; the D3 deviation list, the D4 restated threat model and the D5 conditionality were **ruled by the author 2026-12-29** (see the round-3 section below).
- The reviewer could not verify source-only citations (the wheel is not in the repo) or the diff itself (no git in its sandbox); those remain source-cited above.

## Independent review, round 2 (2026-12-29) and corrections

A second independent reviewer (fresh context, read-only) re-reviewed the fixed version. No blockers; five majors and twelve minors were verified and fixed:

- **M-A** the D4 nonce attestation amendment was unsound (the model's static toolset includes `bash`/`read_file`/`write_file`/`edit`, so it can read the state directory and replay nonces) → the nonce amendment is **dropped**; D4 now states honestly that on Vibe session identity is best-effort attribution, not a security boundary against a shell-equipped model (which can defeat any client-side scheme on any platform, Codex included), and what the mechanism does prevent (accidental cross-session attribution).
- **M-B** the D3 subagent rows silently deviated from SPEC §6.2 → rewritten as an explicit deviation list (each SPEC §6.2 element: kept / amended / not applicable, with the Vibe payload rationale).
- **M-C** the approvals matrix's policy-axis inputs were not inspectable (shipped configs are templates; run.sh mutates the policy per run) → the four cells' effective configs and mutated configs are now shipped (`config/effective-*.json`, `config/run-*.toml`) plus the harness scripts as the command record (`harness/`).
- **M-D** the "imported hooks do not run yet" quote was reported not found → verified present at `SKILL.md:981-982` (line-wrapped, so a single-line grep misses it); citations corrected (`_claude.py:696-704` for the event map, `:609-695,798` for the config-issue reporting) and the `_foreign_hooks.py` distinction documented (native hooks.toml commands vs the Claude-plugin import path).
- **M-E** two C15 §8 sentences were false → corrected: `class SessionMetadata` exists at `vibe/core/types.py:133`, and `listing-summary.json`'s `entry.metadata` DOES carry `agent_name`/`approval_policy`/`parent_session_id`/`subagent_spawn_key` (noted for #513); the substantive conclusion (no headless/entrypoint field) stands.
- **Minors m1–m12, nits n1–n3** fixed: post_agent deny mechanics documented precisely (rejects the completion; rejected answer neither printed nor re-sent; stdout fixture added; messages fixture untruncated; retry budget cited to `_local_actions.py:500,1845-1891`); model-originated arguments documented as bypassing strict schema validation (fixtures `mcp/tools-call.no-meta.json` + `model/messages-model-extra-args.json`); `principal_scope`/`env_vars` NOT-FOUND claims reworded with the verified plumbing; keyring and adapter citations corrected; prompt-text citations corrected (opening text only in `_native.abi3.so`; host-composed string at `_system_instructions.py:32`); matcher case-insensitivity marked source-only; `fixture-index.json` added (every fixture → its run(s), verified); `process-pids.json` reworded (two separate CLI runs, not pool-sharing evidence; runs renamed proc1/proc2); runs.json key scopes explained (`effective_tool_keys` vs matrix's `backsight_tools_keys`); `hooks/pre_tool.inject-real.json` added; session folder count corrected (20 entries = 19 store files + layout.txt).

## Independent review, round 3 (2026-12-29) — convergence

A third independent reviewer (fresh context, read-only) verified every round-2 fix (all FIXED, with evidence), re-verified the round-1 fixes, byte-verified the working tree against the diff (36/36 git blob hashes), programmatically audited the fixtures (effective configs vs matrix vs runs.json; payload session_id attributions; the identity triple `pre_tool.inject-real.json` = `runs.json` inject-real = `_backsight_session`), spot-checked ~45 further source citations against the wheel (all exact except the N2 line-range drift, fixed below), and checked privacy (clean). Verdict: **converged — no blockers, no unfixed majors; done-when (a)(b)(c) all YES**. The three design amendments were assessed SOUND (D4 restated threat model, D3 deviation list, D5 conditionality) and **ruled by the author 2026-12-29**. New findings, all fixed in the follow-up commit: **N1** (minor) — the `VIBE_SESSION=1` shell-command marker existed but the grep evidence missed it (§5 corrected; it is a constant, not an identity, and explains `allowed_environment_names`; 0104 D4's pause note nuanced); **N2–N7** (nits) — a citation line range (§7), a `matrix.sh` comment, the run count in README, the "line-exact" wording, the `descriptors.json` attribution, and the real-subagent signal in 0104 D3(c).

## Block 4 addendum (2026-12-30, issue #506) — observed on the same stock wheel

New observations, each marked observed (run `b4-*` of
`internal/testdata/vibe/3.2.9/runs.json`) or source:

1. **Injected-text cap** (observed, `model/hook-output-cap.txt`): 200 KB of
   `additional_context` lands verbatim (`b4-huge`); a ~1 MB user message
   triggers Core's **automatic compaction** before the first real request and
   the text is summarized away (`b4-n9800`); ≥ 1,000,000 bytes of hook stdout
   is truncated by `_read_capped` and the hook fails open, dropping the text
   silently (`b4-n9900`…`b4-hugexl`; source: `_MAX_HOOK_OUTPUT_BYTES = 1_000_000`,
   `_hook_process.py:20,83-93`). No spill-to-file exists on Vibe.
2. **post_agent fires per assistant text message** (observed, `b4-sub`): a
   tool-call message fires none; a steer-extended turn fires again with the
   same `turn_id`. Retry budget 3 per turn, then force-accept (observed
   `b4-deny`; source: `_MAX_POST_AGENT_RETRIES`, `_local_actions.py:498-500`).
3. **Subagent payloads** (observed, `b4-sub`; fixtures `hooks/*.subagent.json`,
   `hooks/pre_tool.spawn.json`, `model/agent-types.json`): child `session_id`
   `child-…`-prefixed and its own, `parent_session_id` the parent's,
   `agent_name` the child's type, turn ids `<child-session>:turn:<n>`; child
   sessions fire no session_start/session_end; the parent gets a
   `Runtime notification:` user message (id `subagent:<child>:<agent>:<turn>:<status>`)
   merged with the child's final text. Agent types from
   `checkpoint_capabilities`: `explore` only (source: built-in profiles
   `default` + `explore`, `vibe/core/agents/models.py`).
4. **input_kind** (source + observed): `Literal["user", "context"]`
   (`protocol.py:1318`); a context-queued turn fires pre_agent with
   `prompt: ""` and `context: <machine text>`; a steer fires no pre_agent.
5. **Tool names** (observed): model-facing names unqualified; hook payloads
   carry the qualified name of the executed tool, inner sandbox calls
   included (`agents.spawn`); the outer `run_typescript` call fires no hook.
   A post_tool's result text is `tool_output_text` (`tool_output` null on MCP
   calls).
6. **Question tool** (observed, `b4-ask`): `tools.ui` undefined in a headless
   run's sandbox, no question tool in the model's list; qualified name
   `ui.ask_user_question` (source: `_provided_tools.py`'s `USER_QUESTION`).
7. **Hook env** (observed): no pid variable reaches a Vibe hook (`VIBE_HOME`,
   `VIBE_APP_SERVER_BIN`, `VIBE_AUTH_MECHANISM` only).

## Block 6 addendum (2026-12-30, issue #508) — the read path settled, same stock wheel

1. **The content stream is the projection timeline** (settled with the
   b6-* fixtures): `CURRENT` → `generations/<n>/manifest.json` →
   `projection_state.chunks[]`; the manifest names **bare digests**, the
   files are `<digest>.json` / `<digest>.json.gz` (gzip from minor 11,
   named by the digest of the uncompressed bytes, `LH/vibe/_storage.py`'s
   `_CHUNK_FILE_PATTERN`). Minors 10 and 11 read; 12 (the append-only log
   layout, `_LOG_LAYOUT_MINOR`) refused — never misread.
2. **Projection entries** (observed, the b3-callruled / b4-sub / b4-huge
   stores): `type:"message"` role user carries only the user's own text
   (hook context lives in separate `notice` entries and in checkpoint
   parts marked `_meta.vibe.hookContext` / `vibe.injected` —
   `LH/vibe/_projection.py:143`'s `INJECTED_META_KEY`); role assistant carries
   `outcome.type` ("committed" / "discarded", `LH/vibe/_projection.py:1362,1534`);
   `type:"effect"` with `detail.kind:"tool"` carries `toolName`, `input`
   and a top-level `toolCallId` (e.g. `typescript:3:call_fake_ts:0:tool:0`),
   the answer in `state.output`. `createdAt` is ms epoch on every entry.
3. **Child folders** (observed, b4-sub): no `meta.json`; identity in
   `listing-summary.json` `entry.metadata` (`parent_session_id`,
   `root_session_id`, `subagent_spawn_key`, `subagent_template_digest`,
   `agent_name: null`); the root's `meta.json` `child_sessions` stays `[]`
   even after the spawn (§8 corrected above). Child session ids are
   `child-<24 hex>` (source: `LH/vibe/_subagents/_operations.py`'s
   `child_session_id`); root and fork ids are UUID-shaped
   (`LH/vibe/_session_id.py`'s `generate_session_id`).
4. **A fork's metadata carries `parent_session_id` = its source** (source:
   `LH/vibe/_host.py`'s fork path, `SessionMetadataV1(...,
   parent_session_id=source_session_id, ...)`; §4 recorded it) — so a
   fork's hook payloads name a parent session, and the wheel's own
   subagent discriminator is `main_session` (read from the metadata's
   `subagent_spawn_key`, `LH/vibe/_host.py:4511`, `LH/vibe/_local_actions.py:894-896`),
   which is not in the payload. Block 6's handler guard therefore keys on
   the child- prefix, not the parent field (0104's block-6 notes).
5. **No fork drive exists outside the app-server**: no CLI flag or slash
   command; only `app_server/session/fork` (`LH/vibe/_host.py:1978`,
   `LH/session_api/app_server/session/procedures/session.py:455`). The fork
   fixture row is source-only (options offered on #508: drive the
   app-server later, block 10's live proof, or the author rules
   source-only).

## Block 7 addendum (2026-12-30, issue #509) — the skill runtime, read in the wheel source

1. **allowed-tools is parsed but never enforced** (source):
   `vibe/core/skills/models.py`'s `parse_allowed_tools` splits a string on
   whitespace (or takes a list) into `SkillMetadata.allowed_tools`, which
   the loaders carry (`_native.py:1536`, `models.py:177`'s
   `SkillInfo.from_metadata`, the format adapters `_foreign.py:938` and
   `_kimi.py:115`, `_compatibility.py:84`) and the inspection/serialization
   paths read (`_native.py:2798`, `inspection.py:399`). **No approval or
   enforcement decision in the local runtime reads a skill's
   allowed_tools** — the skill tool itself
   (`LH/vibe/_skill_tools.py`'s `execute_skill_tool`) only returns the
   skill body. Consequence for backsight's rendering: emit none, and
   carry every guarantee in the text (as Codex does).
2. **No `$ARGUMENTS` substitution, no `!` command preload** (source):
   the invocation injects the skill body as context blocks
   (`vibe/app_server/_skill_invocation.py`); the skill tool takes only
   `name`. The model runs any command the body names itself.
3. **Invocation** (source, §9): `/name` or `/plugin-name:skill-name`;
   backsight's generated plugin is named `backsight`, so its skills are
   `/backsight:<name>`.
4. **Sessions pin the plugin set by content digest** (§9): an updated
   plugin loads in the next session, not the running one — the update
   skill's wording says to restart Mistral Vibe.

## Open problems for the decision (0104)

1. **Session identity for the memory server** — solved on 3.2.9 by hook-injected `tool_input` (§5), with the threat model restated in 0104 D4 (best-effort attribution, not a security boundary; **ruled by the author 2026-12-29**); the clean fix is upstream (session `_meta` on stdio calls, as Codex has; follow-up in #513 task 4).
2. **Headless filtering** — ruled in 0104 D7 (record as interactive); #513 tracks a reliable signal.
3. **The transcript read path** for block 6 — **settled in block 6** (addendum above): the unified store read directly, the projection timeline as the content stream; minors 10/11 read, 12 refused.
4. **The question gate** — target tool disabled by default in the local runtime (§7).
5. **Subagent payloads** — recorded in block 4 (addendum above); block 6 re-keyed the AgentID-keyed mechanics to the child session id and fixed the fork guard (0104's block-6 notes); the report/end-of-turn mechanics remain one design item, pending author sign-off.

## To confirm with a real model (the author)

- Whether a real model discovers and calls `mcp_backsight.memory_search` through `search_tool_functions` + `run_typescript` as the guide asks, and when it calls `memory_credit` after a post_agent deny nudge.
- The question gate with `ask_user_question` enabled.
- Subagent runs end-to-end (spawn, report) — hook payloads recorded in block 4 (addendum above).
- Tokens per session, for the live-proof budget.
