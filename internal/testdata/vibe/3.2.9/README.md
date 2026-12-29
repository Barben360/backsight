# Fixtures: Mistral Vibe 3.2.9

Recorded 2026-12-29 on a real Mistral Vibe CLI 3.2.9 (the latest stable on PyPI,
`mistral-vibe==3.2.9`, wheel sha256 of `vibe/_bin/vibe-rs`
`179bbaf27ca6b60fbf7738ec34d5ce96fc6041eb81ea4a729e323fc0f2297ee0`), run from a
clean venv against a deterministic fake OpenAI-compatible server and a probe MCP
stdio server, with a scratch `VIBE_HOME`. The machine's own installed 3.2.9
behaves identically (same system prompt, same tool set); the stock wheel was used
for every recording. Research note: `docs/spec/research/C15-vibe-spike.md`.
Decision: `docs/spec/decisions/0104-vibe-support.md`. Epic: issue #502, block 1:
issue #503.

Every file is a verbatim capture unless the README of the research note says
otherwise. Session ids, turn ids and timestamps are the run's own; `tester` is a
scrubbed username.

## config/

- `config.toml` — the scratch `VIBE_HOME/config.toml`: a `fake` provider pointing
  at the fake model, one stdio MCP server named `backsight` (the probe), telemetry
  and connectors off. No `[tools.*]` permissions.
- `config-with-tools-permissions.toml` — the same plus
  `[tools.backsight_<tool>] permission = "always"` for the probe's three tools.
- `hooks.toml` — the tap hooks: one `[[hooks]]` entry per event type, each
  recording its stdin JSON and environment.

## hooks/ — payloads received on stdin, one per event

- `session_start.startup.json`, `session_start.resume.json` — the same session id
  in both; `source` is `startup` then `resume` (`vibe --resume <id>` continues the
  same session folder).
- `pre_agent.json`, `pre_llm.json`, `post_llm.json`, `post_agent.json` — one turn.
- `pre_tool.mcp.json`, `post_tool.mcp.json` — an MCP tool call made through
  `run_typescript`: `tool_name` is the qualified `mcp_backsight.memory_search`,
  `tool_call_id` is the composite `typescript:3:call_fake_ts:0:tool:0`, and
  `post_tool` carries `tool_status`/`tool_output`. Neither carries `turn_id` or
  `agent_name`.
- `notification.approval_requested.json`, `notification.turn_completed.json`.
- `session_end.json` — `reason: "exit"`.

## hooks/answers/ — the answers backsight would give, and what they did

- `session_start.additional_context.out.json` / `pre_agent.additional_context.out.json`
  — both texts landed in the same user message, after the prompt
  (`model/messages-context.json`).
- `pre_tool.deny.out.json` — the call never reached the MCP server, `post_tool`
  did not fire, and the model saw the reason as a ToolError
  (`model/tool-result-pre-tool-deny.txt`).
- `pre_tool.tool_input_rewrite.out.json` — the rewritten arguments reached the
  server (`mcp/tools-call.hook-injected-session.json`); the tool's input schema
  must declare the injected field, the runtime re-validates strictly.
- `post_agent.deny.out.json` — the reason was injected as a new user message
  (`model/messages-post-agent-deny.json`), the Stop-block equivalent.

## mcp/ — what the probe server saw

- `initialize.json` — `clientInfo` `mistral-vibe 3.2.9`, protocol `2025-11-25`.
- `tools-call.no-meta.json` — a stdio `tools/call` with **no `_meta`**: top-level
  keys are only `id`, `jsonrpc`, `method`, `params`.
- `tools-call.hook-injected-session.json` — the same call after a pre_tool hook
  rewrote `tool_input`: the session field arrives inside `params.arguments`.
- `process-env.json` — the server process: 4 environment variables (an allowlist;
  no `VIBE_HOME`, no session variable), `getcwd` = the session workspace.
- `descriptors.json` — the descriptor cache entry
  (`logs/mcp-descriptors/unified/v2/`), naming version
  `mistral.vibe.mcp-naming/v1`, annotations preserved.
- `tool-groups.json` — the runtime's declaration of the server's tools in the
  session journal: group `mcp_backsight`, each tool `exposure: "programmatic"`.

## model/ — what the fake model was sent

- `stream-options.json` — Vibe requests `stream: true` with
  `stream_options.include_usage: true`; a reply without a usage chunk is refused.
- `tools-offered.json` — the static tool list of a headless session (harness
  tools; MCP tools are NOT in it).
- `search-result.txt` — `search_tool_functions` discovering the probe's tools as
  `mcp_backsight.memory_store` / `mcp_backsight.memory_search`.
- `messages-context.json` — the user message carrying both hook contexts.
- `messages-post-agent-deny.json` — the retry user message after a post_agent deny.
- `tool-result-denied-approval.txt` — headless denial under the default policy
  (`approvals/headless-denied.stderr.txt` has the CLI's own line).
- `tool-result-allowed.txt` — the same call with `[tools.*] permission = "always"`.
- `tool-result-pre-tool-deny.txt` — the model-side view of a pre_tool deny.

## session/ — the on-disk session store (`$VIBE_HOME/logs/session/unified/<id>/`)

- `layout.txt` — every file of one session folder.
- `meta.json` — the app-server metadata (parent/child links, title, usage…).
- `journal-sample.jsonl` — the first records of the hash-chained recovery journal
  (`core_input` carries `checkpoint_capabilities`: hook bindings, tool groups,
  agent types).
- `listing-summary.json` — the session listing entry.

## approvals/

- `headless-denied.stderr.txt` — the CLI's denial line under the default policy
  (`accept-edits`) in a headless run, without per-tool permissions.
- `effective-tools-config.json` — the parsed `[tools.*]` keys from a run with
  `permission = "always"` (the call then runs headless).
