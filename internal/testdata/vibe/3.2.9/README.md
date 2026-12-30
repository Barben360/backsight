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
`approvals/` (except `matrix.json`, derived), `config/` (captures and
templates), `harness/` (the scripts as run) and `runs.json` is a verbatim
capture or a mechanical derivation (noted per file in `fixture-index.json`).
Everything under `hooks/answers/` is **synthetic** — example answers backsight
would give, plus the real injector script `inject_session.py` used by the
`inject-real` run. Marker strings (`BRIEFING-MARKER-123`, `RECALL-MARKER-456`,
`DENY-MARKER-789`, `CREDIT-MARKER-000`) are deliberate test markers, not real
memory content. Session ids, turn ids and timestamps are the runs' own;
`tester` is a scrubbed username.

**Attribution.** `fixture-index.json` maps every fixture file to the run(s) it
was captured or derived from, with the verification method (payload session_id,
content match, derived). `runs.json` maps every run to its session id, scenario,
policy, hooks variant and config template so cross-file references can be
checked.

## runs.json — the run manifest

Each entry: `scenario` (the fake-model scenario), `policy` (approval policy),
`hooks_variant` (which `config/hooks-variants/` set ran, or `default`),
`config_template` (which `config/` template the run started from),
`session_id`, and `effective_tool_keys` — **every** `[tools.*]` key in the run's
effective config, policy defaults included (under `accept-edits` the policy
itself sets `edit`/`write_file` to `always`, which is why
`approve-edits-nokeys` lists them). This is a different scope from
`approvals/matrix.json`'s `backsight_tools_keys`, which lists only the four
`backsight_*` keys. The four matrix cells also carry `effective_config` and
`run_config` pointers (see `config/`).

## config/ — templates and per-run records

- `config-base.toml` — **template**: scratch `VIBE_HOME/config.toml`: `fake`
  provider, one stdio MCP server named `backsight` (the probe, mirroring
  backsight's real four tools plus `strict_tool` and `failing_tool`),
  telemetry/connectors off, no `[tools.*]` keys. `harness/run.sh` sets
  `default_approval_policy` in a copy of this file per run (sed) and passes
  `--approval-policy` on the command line — the template's own policy line is
  not what a run used.
- `config-keys.toml` — **template**: the same plus `[tools.backsight_<tool>]
  permission = "always"` for the four real tools (this file is
  `config-base.toml` plus those four tables and one blank line).
- `effective-<cell>.json` — the four approval cells' **effective configs**
  (verbatim subsets of each run's `export.json`): what policy and `[tools.*]`
  keys the run actually ran with.
- `run-<cell>.toml` — the four cells' **mutated `config.toml`** after run.sh
  set the policy (verbatim): the input each run actually read.
- `hooks-default.toml` — template: tap hooks, one `[[hooks]]` entry per event
  type (the `default` hooks variant).
- `hooks-variants/` — templates: the hook sets named by `runs.json`'s
  `hooks_variant`: `inject-session` (real session-id injection), `strict-inject`
  (injects into `strict_tool`, whose schema lacks the field), `matcher` (four
  matchers to observe the grammar), `context` (additional_context markers),
  `deny-pretool`, `deny-postagent`.

## harness/ — the command record

The spike harness scripts as run (`fake_model.py`, `probe_mcp.py`, `run.sh`,
`collect.sh`, `matrix.sh`, `tap.sh`, `deny-once.sh`) — see `harness/README.md`.
`matrix.sh` is the exact invocation list of the runs (20 `collect.sh` runs
plus the manual `resume` — 21 entries in `runs.json`); `run.sh` shows the
per-run environment scrub, policy mutation and `--approval-policy` flag.

## hooks/ — payloads received on stdin (verbatim)

- `session_start.startup.json` / `session_start.resume.json` — **same session
  id** (`bcd64888-…`, see `runs.json` → `basic`/`resume`), `source` startup then
  resume (`vibe --resume <id>` continues the same folder).
- `pre_agent.json`, `pre_llm.json`, `post_llm.json`, `post_agent.json` — one turn
  of the `basic` run.
- `pre_tool.mcp.json`, `post_tool.mcp.json` — an MCP call via `run_typescript`
  (`call-search` run): qualified `tool_name` `mcp_backsight.memory_search`,
  composite `tool_call_id`, no `turn_id`/`agent_name`.
- `pre_tool.inject-real.json` — the `pre_tool` payload of the `inject-real` run
  itself (the payload the real injector read).
- `post_tool.failure.json` — `call-failing` run: `tool_status: "failure"`,
  `tool_error` set (the probe's `failing_tool` returns a JSON-RPC error).
- `notification.approval_requested.json`, `notification.turn_completed.json` —
  `approve-edits-nokeys` run.
- `session_end.json` — `reason: "exit"` (`basic` run).
- `pre_agent.subagent.json`, `post_agent.subagent.json` — the `b4-sub` run's
  **child** payloads (block 4): `parent_session_id` set to the parent's id,
  `session_id` the child's own (`child-…` prefixed), `agent_name` the child's
  type (`explore`), turn id namespaced `<child-session>:turn:1`. A child
  session fires pre_agent/post_agent only — no session_start, no session_end.
- `pre_tool.spawn.json` — the `b4-sub` run's parent `pre_tool` for the
  built-in `agents.spawn` call made inside `run_typescript`: hook `tool_name`
  is the qualified protocol name of the executed tool (inner sandbox calls
  fire hooks; the outer `run_typescript` call fires none), composite
  `tool_call_id`, no `turn_id`/`agent_name`.

## hooks/answers/ — synthetic examples + the real injector

- `*.out.json` — example answers (synthetic): additional_context on
  `session_start`/`pre_agent`, pre_tool deny, pre_tool tool_input rewrite,
  post_agent deny. What each did is evidenced by the `model/` fixtures.
- `inject_session.py` — the **real** pre_tool hook used by the `inject-real`
  run: reads the payload, answers `tool_input` = original args +
  `_backsight_session` = payload's `session_id`. The evidence pair:
  `mcp/tools-call.hook-injected-session.json` (server received the real id),
  `hooks/pre_tool.inject-real.json` (the payload it read) and `runs.json` →
  `inject-real`.

## mcp/ — what the probe server saw (verbatim)

- `initialize.json` — `clientInfo` `mistral-vibe 3.2.9`, protocol `2025-11-25`.
- `tools-call.no-meta.json` — a stdio `tools/call` with **no `_meta`** (keys:
  `id`, `jsonrpc`, `method`, `params` only). Its arguments also show that
  **model-originated calls are not schema-validated**: `fact`/`id`/`ids` are not
  declared in the probe's `memory_search` schema (`query` + `_backsight_session`
  only), yet the call reached the server and succeeded (the model-side result is
  in `model/messages-model-extra-args.json`). The identical call appears in
  several runs — see `fixture-index.json`.
- `tools-call.hook-injected-session.json` — the same call after the real
  injector ran: `_backsight_session` inside `params.arguments`, equal to the
  run's session id.
- `process-env.json` — server process at start: 4 env vars (allowlist; no
  `VIBE_HOME`, no session variable), `getcwd` = the session workspace
  (`call-search` run; every run logs its own at start).
- `process-pids.json` — two **separate** CLI runs (`proc1`/`proc2`), two pids:
  a new server process per CLI run. This does not exercise cross-session
  process sharing within one app server (source-only, `LH/vibe/_mcp_pool.py`).
- `lazy-start-note.txt` — demand-driven server start, with the evidence per run
  type (and one earlier observation explicitly marked not re-fixtured).
- `descriptors.json` — descriptor cache entry (`logs/mcp-descriptors/unified/v2/`),
  naming version `mistral.vibe.mcp-naming/v1`, annotations preserved.
- `tool-groups.json` — the runtime's journal declaration of the server's tools
  (derived from the `basic` session journal): group `mcp_backsight`, each tool
  `exposure: "programmatic"`.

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
  `mcp_backsight.memory_*` (`search` run).
- `messages-context.json` — the user message carrying both hook contexts, in the
  observed order (prompt, pre_agent context, session_start context).
- `messages-post-agent-deny.json` — the **full, untruncated** message list of the
  request made after a `post_agent` deny (`deny-postagent` run): system, the
  prompt, and the injected retry user message. The rejected assistant answer is
  **not** re-sent in this list (the deny rejects the completion); the model's
  next answer is evidenced by `post-agent-deny-stdout.txt`.
- `post-agent-deny-stdout.txt` — the `deny-postagent` run's stdout: only the
  final answer ("hello from the fake model (request 1)" — the fake model's
  counter is 0-based, so this is its second answer; the first was rejected by
  the deny and never printed).
- `messages-model-extra-args.json` — the full message list of the request after
  a model-originated call carrying undeclared arguments (`call-search` run):
  the assistant's `run_typescript` call and the **successful** tool result
  ("probe result for memory_search"), proving model-originated arguments bypass
  strict schema validation (only hook rewrites are strictly re-validated).
- `tool-result-denied-approval.txt` / `tool-result-allowed.txt` — the model-side
  view of the approvals matrix cells (`approve-edits-nokeys` /
  `approve-edits-keys`; see `approvals/matrix.json`).
- `tool-result-pre-tool-deny.txt` — a pre_tool deny reaching the model.
- `tool-result-strict-validation.txt` — the runtime's strict re-validation
  refusal when a **hook** injects a field the tool's schema does not declare
  (`strict-denied` run; the probe never received the call).
- `agent-types.json` — the `b4-sub` run's `checkpoint_capabilities`
  `agent_types`, verbatim from the session journal chunk: the agent-type
  enumeration 0104 D3's deviation (b) defers to block 4 (`explore`,
  "Read-only subagent for codebase exploration"; the built-in profiles are
  `default` and `explore`, `vibe/core/agents/models.py`'s BUILTIN_AGENTS).
- `post-agent-deny-retries.json` — the `b4-deny` run (block 4): every
  request's non-system messages, verbatim. The denied answer is never
  re-sent, each deny injects its reason as a new user message and the turn
  continues; the per-turn retry budget is 3
  (`_MAX_POST_AGENT_RETRIES`, `LH/vibe/_local_actions.py:498-500`), past
  which the completion is force-accepted (the run's stdout is request 3's
  answer).
- `hook-output-cap.txt` — the block-4 injected-text cap measurement: 200 KB
  lands verbatim, ~1 MB auto-compacts the session away, ≥ 1,000,000 bytes
  of hook stdout is truncated and dropped silently; hence `VibeTextMax`.
- `version.txt` — `vibe --version` output (`vibe 3.2.9`).

## session/ — one whole session folder (verbatim, locks excluded)

The `basic` run's `$VIBE_HOME/logs/session/unified/<id>/` (session `bcd64888-…`,
also continued by `resume`), complete: 19 store files + `layout.txt` (20
entries): `CURRENT`, `meta.json`, `journal/` (hash-chained records incl.
`core_input` with `checkpoint_capabilities` and `checkpoint_system_instructions`),
`generations/` (checkpoint, runtime-state, projection-state, manifest),
`chunks/` (content-addressed), `listing-summary.json`. `layout.txt` lists every
file. Block 6 parses this folder.

## session-resume/ — one whole session folder, two turns (verbatim)

The `b6-resume` run's `$VIBE_HOME/logs/session/unified/b6e50000-…/`: started
under `--session-id`, then continued by `--resume <id>` with a second prompt —
TWO turns in ONE folder (journal segments `0000000000000009` and
`0000000000000017`, generations `0000000000000008` and `0000000000000016`;
the current generation's projection timeline holds both turns). 21 store
files, no `layout.txt`. Recorded by `harness/b6/run_b6_resume.sh` (the
command record, as run); block 6's resume-is-one-document test reads it.

## session-toolcall/ — one whole session folder with a tool call (verbatim)

The `b3-callruled` run's store (session `b5d8e80f-…`): the model called
`mcp_backsight.memory_search` through `run_typescript`; the projection
timeline holds the call as one `effect` entry (`detail.kind: "tool"`,
`toolName`, `input`) whose `state.output` is the answer — never read. 20
store files. Block 6's tool-call test reads it.

## session-sub/ — a root and its subagent child, side by side (verbatim)

The `b4-sub` run's unified store as two sibling folders: the root
`1da1eefb-…` and the child `child-64fc…`. The root's `meta.json`
`child_sessions` stays **empty** — the child is found by its own
`listing-summary.json` (`parent_session_id`, `root_session_id`,
`subagent_spawn_key`); the child folder has **no `meta.json`**. 43 store
files. Block 6's subagent tests read them.

## session-huge/ — the redaction evidence, minimal derived

Only the files the reader reads, from the `b4-huge` store (session
`bf3b6424-…`): `CURRENT`, `meta.json`, `listing-summary.json`, the
generation-15 `manifest.json` and the projection chunk `836f55cf…` (the
user message holds **only** the prompt; the 200 KB of hook context lives
in `notice` entries and in the checkpoint chunks, which are **not**
shipped — the full 1.4 MB store stays in the spike stash). **Derived**
(omission), marked in `fixture-index.json`. Block 6's redaction test
reads it.

## session-gzip/ — a gzip-chunk store, derived

A copy of `session/` with `CURRENT`'s minor bumped to 11 and the
projection chunk `7806e097…` replaced by its gzip form under the same
digest name (the digest is of the uncompressed bytes, `_storage.py`'s
naming invariant); every other file verbatim. **Derived**, marked in
`fixture-index.json`. Block 6's gzip test reads it from 0 and mid-stream
and compares with `session/`.

## approvals/ — the isolated 2×2 (verbatim + derived)

- `matrix.json` — **derived** from the four cells' probe logs, stderr and
  effective configs: per cell, policy, the backsight `[tools.*]` keys present
  (`backsight_tools_keys` — only the four backsight keys, a different scope from
  `runs.json`'s `effective_tool_keys`), whether the call reached the server, the
  CLI's stderr, the session id. Under `accept-edits`: denied without keys,
  allowed with; under `auto-approve`: allowed either way. The cells' effective
  configs and mutated configs are in `config/`.
- `headless-denied.stderr.txt` — the CLI's denial line (`approve-edits-nokeys`).

## matcher/ — the observed match grammar (derived from verbatim captures)

- `results.json` — for the `matcher` run (a `memory_search` call): glob
  `mcp_backsight.*` fired; `re:memory_search|memory_read` fired (plain `|`
  alternation); `re:mcp_backsight\.memory_search` fired (escaped dot);
  `nomatch` did not fire. Case-insensitivity of the glob dialect is
  source-only (`LH/vibe/_hook_matcher.py`), not exercised by these fixtures.

## plugin-path/ — the block-3 plugin-path naming verification (issue #505)

The verification 0104 D2 deferred to block 3, run on the same stock wheel with
the same fake model and probe: a native plugin `backsight` in the scratch
`VIBE_HOME` carries the server (`mcp.json`) and the hooks
(`ai.mistral.vibe/hooks.toml`), with no `[[mcp_servers]]` and no user
`hooks.toml`. Result: every ruled name holds on the plugin path — tool group
`mcp_backsight`, hook `tool_name` `mcp_backsight.<tool>`, approval keys
`[tools.backsight_*]` — so D5's M4 conditionality is not triggered. Also
verified: plugin hooks run from the session's pinned read-only copy, the
plugin's MCP server starts once at Vibe startup plus per session, `mcp.json`'s
command cannot be an absolute path (a `./` wrapper inside the plugin root
works and survives pinning), and `run_typescript`-mediated calls carry a
compound `tool_call_id`. See `plugin-path/README.md` for the run table and
evidence map; the runs are the `b3-*` entries of `runs.json`.

`plugin-path/generated/` records the follow-up verification with backsight's
own generator: the plugin `Vibe.Install` writes (shipped verbatim in
`generated/tree/`) loads in a real Vibe 3.2.9 with no config issues, its
hooks register, its server starts through the generated wrapper, and the
ruled approval keys gate the real tools (denied without them under
`accept-edits`, allowed with them). The runs are the `gen-*` entries of
`runs.json`.

## block 4 recordings (issue #506)

The `b4-*` entries of `runs.json` are block 4's runs on the same stock wheel
and fake model, with user `hooks.toml` variants under `harness/b4/` (the run
script `run_b4.sh`, the tap and huge-answer hook scripts): the subagent spawn
(`b4-sub`), the post_agent deny ladder (`b4-deny`), the question-tool probe
(`b4-ask`) and the injected-text cap ladder (`b4-huge`, `b4-hugexl`,
`b4-n9800`, `b4-n9900`, `b4-n10000`, `b4-n10400`). Their evidence is the
fixtures named above plus `model/hook-output-cap.txt`, which states the
measured behavior and the cap it rules into `EncodeHook`. Unlike the block-1
runs, these carry no MCP server (the config template's `[[mcp_servers]]` tail
is stripped) — they measure the hook wire layer alone.

The cap ladder's scripts are parameterized (`huge_context_n.sh <tag> <lines>`,
one `hooks-hugen-<n>.toml` per rung) and were re-run after review round 1 as
`b4-n9800-r2`, `b4-n9900-r2` and `b4-huge-r2`, reproducing each rung (see
`model/hook-output-cap.txt`).
