# Fixtures: Mistral Vibe 3.2.9

Recorded 2026-12-29 on a real Mistral Vibe CLI 3.2.9 (latest stable on PyPI,
`mistral-vibe==3.2.9`), run from a clean venv with the stock wheel against a
deterministic fake OpenAI-compatible server and a probe MCP stdio server, with a
scratch `VIBE_HOME`. The machine's own installed 3.2.9 behaves identically (same
prompts, same tool set — verified); every fixture here comes from the stock-wheel
runs. Research note: `docs/spec/research/C15-vibe-spike.md` (which marks every
claim observed/source and lists what the independent review corrected).
Decision: `docs/spec/decisions/0104-vibe-support.md`. Epic: issue #502, block 1:
issue #503, follow-up: #513.

**Verbatim vs synthetic.** Everything under `hooks/` (payloads), `mcp/`,
`model/` (except `system-prompt-sections.txt`, a derived outline), `session/`,
`approvals/`, `matcher/`, `config/` and `runs.json` is a verbatim capture or a
mechanical derivation (noted per file). Everything under `hooks/answers/` is
**synthetic** — example answers backsight would give, plus the real injector
script `inject_session.py` used by the `inject-real` run. Marker strings
(`BRIEFING-MARKER-123`, `RECALL-MARKER-456`, `DENY-MARKER-789`,
`CREDIT-MARKER-000`) are deliberate test markers, not real memory content.
Session ids, turn ids and timestamps are the runs' own; `tester` is a scrubbed
username; `runs.json` maps every run to its session id, policy and tool keys so
cross-file references can be checked.

## runs.json — the run manifest

Each entry: session id, approval policy, effective `[tools.*]` keys. Use it to
pair fixtures that must come from the same run (e.g. the identity pair:
`mcp/tools-call.hook-injected-session.json`'s `_backsight_session` equals the
`inject-real` session id).

## config/

- `config-base.toml` — scratch `VIBE_HOME/config.toml`: `fake` provider, one
  stdio MCP server named `backsight` (the probe, mirroring backsight's real four
  tools plus `strict_tool` and `failing_tool`), telemetry/connectors off, no
  `[tools.*]` keys.
- `config-keys.toml` — the same plus `[tools.backsight_<tool>] permission =
  "always"` for the four real tools.
- `hooks-default.toml` — tap hooks, one `[[hooks]]` entry per event type.
- `hooks-variants/` — the hook sets used by specific runs: `inject-session`
  (real session-id injection), `strict-inject` (injects into `strict_tool`,
  whose schema lacks the field), `matcher` (four matchers to observe the
  grammar), `context` (additional_context markers), `deny-pretool`,
  `deny-postagent`.

## hooks/ — payloads received on stdin (verbatim)

- `session_start.startup.json` / `session_start.resume.json` — **same session
  id** (`bcd64888-…`, see `runs.json` → `resume`), `source` startup then resume
  (`vibe --resume <id>` continues the same folder).
- `pre_agent.json`, `pre_llm.json`, `post_llm.json`, `post_agent.json` — one turn
  of the `basic` run.
- `pre_tool.mcp.json`, `post_tool.mcp.json` — an MCP call via `run_typescript`
  (`call-search` run): qualified `tool_name` `mcp_backsight.memory_search`,
  composite `tool_call_id`, no `turn_id`/`agent_name`.
- `post_tool.failure.json` — `call-failing` run: `tool_status: "failure"`,
  `tool_error` set (the probe's `failing_tool` returns a JSON-RPC error).
- `notification.approval_requested.json`, `notification.turn_completed.json` —
  `approve-edits-nokeys` run.
- `session_end.json` — `reason: "exit"`.

## hooks/answers/ — synthetic examples + the real injector

- `*.out.json` — example answers (synthetic): additional_context on
  `session_start`/`pre_agent`, pre_tool deny, pre_tool tool_input rewrite,
  post_agent deny. What each did is evidenced by the `model/` fixtures.
- `inject_session.py` — the **real** pre_tool hook used by the `inject-real`
  run: reads the payload, answers `tool_input` = original args +
  `_backsight_session` = payload's `session_id`. The evidence pair:
  `mcp/tools-call.hook-injected-session.json` (server received the real id) and
  `runs.json` → `inject-real`.

## mcp/ — what the probe server saw (verbatim)

- `initialize.json` — `clientInfo` `mistral-vibe 3.2.9`, protocol `2025-11-25`.
- `tools-call.no-meta.json` — a stdio `tools/call` with **no `_meta`** (keys:
  `id`, `jsonrpc`, `method`, `params` only).
- `tools-call.hook-injected-session.json` — the same call after the real
  injector ran: `_backsight_session` inside `params.arguments`, equal to the
  run's session id.
- `process-env.json` — server process: 4 env vars (allowlist; no `VIBE_HOME`, no
  session variable), `getcwd` = the session workspace.
- `process-pids.json` — two consecutive CLI runs, two pids (new process per run).
- `lazy-start-note.txt` — demand-driven server start, with the evidence per run
  type (and one earlier observation explicitly marked not re-fixtured).
- `descriptors.json` — descriptor cache entry (`logs/mcp-descriptors/unified/v2/`),
  naming version `mistral.vibe.mcp-naming/v1`, annotations preserved.
- `tool-groups.json` — the runtime's journal declaration of the server's tools:
  group `mcp_backsight`, each tool `exposure: "programmatic"`.

## model/ — what the fake model was sent (verbatim unless noted)

- `stream-options.json` — `stream: true` + `stream_options.include_usage: true`.
- `no-usage-refused.stderr.txt` — the refusal when the usage chunk is missing
  (`nousage` run).
- `tools-offered.json` — the static tool list of a headless session (MCP tools
  are NOT in it).
- `system-prompt-sections.txt` — **derived outline**: the section headers of the
  ~21 k-char model-facing system prompt, showing the two layers (runtime-composed
  opening + embedded host-composed instructions under `## Use-case instructions`).
- `effective-config-basic.json` — the `basic` run's effective config subset
  (`disabled_tools: ["ask_user_question","cron"]`,
  `experimental_local_runtime_session_api: true`, `mcp_servers`, …), from the
  run's `export.json`.
- `search-result.txt` — `search_tool_functions` discovering the probe's tools as
  `mcp_backsight.memory_*`.
- `messages-context.json` — the user message carrying both hook contexts, in the
  observed order (prompt, pre_agent context, session_start context).
- `messages-post-agent-deny.json` — the full message list of the request after a
  post_agent deny: the retry user message and the assistant's next answer.
- `tool-result-denied-approval.txt` / `tool-result-allowed.txt` — the model-side
  view of the approvals matrix cells (see `approvals/matrix.json`).
- `tool-result-pre-tool-deny.txt` — a pre_tool deny reaching the model.
- `tool-result-strict-validation.txt` — the runtime's strict re-validation
  refusal when a hook injects a field the tool's schema does not declare
  (`strict-denied` run; the probe never received the call).
- `version.txt` — `vibe --version` output (`vibe 3.2.9`).

## session/ — one whole session folder (verbatim, locks excluded)

The `basic` run's `$VIBE_HOME/logs/session/unified/<id>/`, complete: `CURRENT`,
`meta.json`, `journal/` (hash-chained records incl. `core_input` with
`checkpoint_capabilities` and `checkpoint_system_instructions`), `generations/`
(checkpoint, runtime-state, projection-state, manifest), `chunks/`
(content-addressed), `listing-summary.json`. `layout.txt` lists every file.
Block 6 parses this folder.

## approvals/ — the isolated 2×2 (verbatim + derived)

- `matrix.json` — per cell: policy, the backsight `[tools.*]` keys present,
  whether the call reached the server, the CLI's stderr, the session id. Under
  `accept-edits`: denied without keys, allowed with; under `auto-approve`:
  allowed either way.
- `headless-denied.stderr.txt` — the CLI's denial line (`approve-edits-nokeys`).

## matcher/ — the observed match grammar (derived from verbatim captures)

- `results.json` — for the `matcher` run (a `memory_search` call): glob
  `mcp_backsight.*` fired; `re:memory_search|memory_read` fired (plain `|`
  alternation); `re:mcp_backsight\.memory_search` fired (escaped dot);
  `nomatch` did not fire.
