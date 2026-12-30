# generated/ — the generated plugin, loaded by a real Vibe 3.2.9

Recorded 2026-12-30, same stock wheel, fake model and scratch `VIBE_HOME`
as the rest of these fixtures. Decision: `docs/spec/decisions/0104-vibe-support.md`
D2/D5; block: issue #505.

**What this verifies**: the plugin backsight's own Go generator writes
(`harness.Vibe.Install`, block 3) loads in a real Mistral Vibe 3.2.9 with
**no config issues**, its hooks register, its MCP server starts through the
generated wrapper, and the ruled approval keys gate its tools — with the
**real backsight binary** as the server, not the probe.

## Method

`Vibe{}.Install` ran for a scratch home (data directory holding the built
backsight binary, the shim symlinked at `bin/current`), writing the plugin
to `<home>/plugins/backsight/` — shipped verbatim in `tree/` (paths inside
are the spike machine's `/tmp/vibe-spike`). Each run copied that tree into a
fresh `VIBE_HOME` whose `config.toml` has the fake provider, **no**
`[[mcp_servers]]` and the four `[tools.backsight_*]` keys (or none, for the
negative control), then ran the stock wheel against the fake model
(`harness/run_gen.sh`, the command record; the fake model is
`harness/fake_model.py` with the `callfull:<group>.<tool>:<jsonargs>`
scenario). backsight's own `config/config.toml` in the data directory is the
minimum the server needs (`schema_version = 1`, a `[server]` section).

## Runs and evidence

| run | scenario | policy | keys | result | evidence |
|---|---|---|---|---|---|
| `gen-search` | `search` | auto-approve | yes | plugin loads, **stderr empty** (no config issues); the real four tools listed as `mcp_backsight.*` | `runs/gen-search/search-tool-listing.txt` |
| `gen-nokeys3` | `callfull:mcp_backsight.memory_search:{"queries":["spike"]}` | accept-edits | **no** | **denied**: stderr `Tool call denied: mcp_backsight.memory_search (needs approval, which a headless run cannot give)` | `runs/gen-nokeys3/` |
| `gen-keys3` | same | accept-edits | yes | **allowed**: the call reached the real server, which answered `memory unavailable: … hindsight server unreachable: POST /v1/default/banks/claude-memory/memories/recall: … connection refused` (no Hindsight server runs in the scratch env — the point is the call got that far); the session registered the generated hooks | `runs/gen-keys3/` (call result, empty stderr, `hook-bindings.json`) |

`hook-bindings.json` is the session's `hook_bindings` excerpt (from its
`listing-summary.json`): the eight turn-scoped generated hooks registered as
`plugin:user:backsight:backsight-<n>-<event>` on their points
(pre_agent_turn, pre_tool_call, post_tool_call, post_agent_turn); the
session-start and session-end rows are host-fired hooks, not turn bindings.

## Notes

- The first call attempts used the probe's argument shape (`query`), which
  the real `memory_search` schema refuses (`queries` is required) — schema
  validation happens **before** the approval callback, so those runs say
  nothing about approvals; the recorded runs use valid arguments.
- The generated hooks' commands run the shim (`backsight hook --harness
  vibe <event>`); the decoding behind them is block 4's, so this record
  claims registration, not handler behavior.
- `tree/` is the generator's output as installed; the Go tests
  (`harness/vibe_plugin_test.go`) pin the same bytes per input, and the
  skills' wording inside them is block 7's.

## Verbatim vs derived

`tree/` and everything under `runs/` are verbatim captures (the installed
files, tool results, stderr, the session's own listing excerpt).
`harness/run_gen.sh` is the command record. Attribution per file: the parent
`fixture-index.json`; the runs are the `gen-*` entries of `runs.json`.
