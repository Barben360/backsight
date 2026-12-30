# plugin-path/ — the block-3 plugin-path naming verification

Recorded 2026-12-30 on the same stock-wheel Mistral Vibe CLI 3.2.9, fake model
and probe MCP server as the block-1 fixtures (see the parent `README.md`),
with a scratch `VIBE_HOME`. Decision: `docs/spec/decisions/0104-vibe-support.md`
D2/D5; block: issue #505.

**The question 0104 D2 deferred to block 3**: a plugin-provided `mcp.json`
server — does it take the tool group name `mcp_backsight` from its
`mcpServers` key, and do the `[tools.backsight_*]` approval keys (D5) gate it
the same way as on the config-file path? D5 carried an explicit conditionality
(M4): *if the plugin path names keys differently, D5 follows the verified
naming.*

**The answer: yes on both counts — every ruled name holds on the plugin path,
and D5's conditionality is not triggered.** No amendment to D3/D4/D5 is needed.

## Method

A native plugin `backsight` installed as a user plugin at
`$VIBE_HOME/plugins/backsight/` (a copy, as D2 rules), carrying `plugin.json`,
`mcp.json` (the probe server, stdio), `ai.mistral.vibe/hooks.toml` (tap hooks
on six events) and `skills/probe/SKILL.md` — see `harness/plugin/`. The
scratch `config.toml` has **no** `[[mcp_servers]]` and there is **no** user
`hooks.toml`: the server and the hooks come only from the plugin. Each run
(`harness/run_b3.sh`, the command record) rebuilds a fresh `VIBE_HOME`, runs
the stock wheel against the fake model, and stashes the model requests, the
probe's message log, the hook captures and the mutated config. The fake model
is block-1's `harness/fake_model.py` plus one scenario, `callfull:<group>.<tool>`
(calls `tools.<group>.<tool>` through `run_typescript`) — shipped here as
`harness/fake_model.py`.

## Runs and evidence

| run | scenario | policy | `[tools.*]` keys | result | evidence |
|---|---|---|---|---|---|
| `b3-search` | `search` | auto-approve | none | plugin loads; `search_tool_functions` lists the probe's four tools as `mcp_backsight.*` | `runs/b3-search/search-tool-listing.txt` (verbatim tool result) |
| `b3-callruled` | `callfull:mcp_backsight.memory_search` | auto-approve | none | **call succeeds**; pre_tool sees `tool_name` `mcp_backsight.memory_search` | `runs/b3-callruled/` (pre-tool payload + env, the MCP `tools/call`, the call's result) |
| `b3-callalias` | `callfull:mcp_plugin_b85d083ac2707b5d_backsight.memory_search` | auto-approve | none | **fails**: `tools.mcp_plugin_…` is undefined (`TypeError`) — the source-derived alias group does not exist on the session path | `runs/b3-callalias/call-error.txt` |
| `b3-keys-none` | `callfull:mcp_backsight.memory_search` | accept-edits | none | pre_tool fires, then the call is **denied** by the approval callback | `runs/b3-keys-none/` (post-tool denial payload, error, config) |
| `b3-keys-ruled` | same | accept-edits | `backsight_memory_search` | **call allowed** — the ruled key gates the plugin-path tool | `runs/b3-keys-ruled/` (config with the key, the MCP `tools/call`, result) |
| `b3-keys-alias` | same | accept-edits | `plugin_b85d083ac2707b5d_backsight_memory_search` | still **denied** (negative control: the alias key matches nothing) | `runs/b3-keys-alias/` (config, error) |
| `b3-wrap` | `callfull:mcp_backsight.memory_search` | auto-approve | none | the `./`-wrapper variant of `mcp.json`'s command **works** (see below) | `runs/b3-wrap/`, `wrapper/` |

Session ids per run are in the parent `runs.json` (`b3-*` entries).

## Findings

1. **Tool group and hook `tool_name`**: `mcp_backsight.<tool>`, from the
   `mcpServers` key — not the source-derived `plugin_<blake2s-digest>_<source>`
   alias (`_private_server_alias`, which renames the server at config level
   only) and not the plugin catalog's `plugin_<namespace>_<source>` group name.
   The alias group is undefined for `run_typescript` calls (b3-callalias).
2. **Approval keys**: the key stays `backsight_<tool>` (server name, not group
   name) on the plugin path — `[tools.backsight_memory_search]
   permission = "always"` allows the call under `accept-edits`; without any
   key the call is denied *after* pre_tool fired (hooks are not gated by the
   approval policy; only tool execution is). The denial's post_tool payload
   carries `tool_status: "failure"`, `tool_output: null`, `tool_error`
   `"Tool execution denied by approval callback"` (verbatim in
   `runs/b3-keys-none/post-tool.denied.payload.json`).
3. **Plugin hooks run from the session's pinned copy**: the hook environment's
   `PLUGIN_ROOT` is `$VIBE_HOME/logs/session/plugins/packages/<2>/<sha256>`
   (content digest, stable across runs for identical bytes) and `PLUGIN_DATA`
   is `$VIBE_HOME/plugin-data/<12-hex>/<name>` (install key =
   `sha256(install path)[:12]`) — verbatim in `runs/b3-callruled/pre-tool.env.txt`.
   The pinned copies are read-only. Hook commands run as `sh -c`; absolute
   paths in them work.
4. **The plugin's MCP server starts several times per run**: once at Vibe
   startup with cwd = the plugin root (catalog discovery — the server binary
   executes at every Vibe startup while the plugin is installed), then from
   the pinned copy for the search index, the session and the call connection
   (`runs/server-starts.json`, derived from the probe's process-env logs).
5. **`mcp.json`'s `command` cannot be an absolute path** (Vibe rejects it:
   "stdio command must be a bare executable or start with './'"; a `./` path
   must resolve inside the plugin root, symlinks escaping it included). Two
   workable forms, both verified here: a **bare executable** resolved via
   PATH (the b3 runs' `python3`), and a **`./` wrapper inside the plugin
   root** (b3-wrap: `command: "./probe-wrap.sh"`, an exec-bit `sh` script that
   `exec`s the absolute target — the exec bit survives the session's pinning
   copy, and the tool name is unchanged). backsight's generated plugin uses
   the wrapper form so the server does not depend on the launching
   environment's PATH; the wrapper execs the shim `<data>/bin/backsight`
   with `mcp --harness vibe`. Windows wrapper story: to confirm (same status
   as the hook command's).
6. **`tool_call_id` for a `run_typescript`-mediated MCP call** has the compound
   form `typescript:3:call_fake_ts:0:tool:0` (verbatim in the pre-tool
   payloads) — new versus the block-1 fixtures.
7. Plugin file layout (verified by loading): `plugin.json` and `mcp.json` at
   the plugin root, hooks at `<root>/ai.mistral.vibe/hooks.toml`, skills at
   `<root>/skills/<name>/SKILL.md`. `mcp.json` env cannot define the reserved
   `PLUGIN_ROOT`/`PLUGIN_DATA` (Vibe adds them); `${PLUGIN_ROOT}` and
   `${PLUGIN_DATA}` placeholders expand in args/env/cwd.

## Verbatim vs derived

Everything under `runs/` is a verbatim capture (payloads, env dumps, config
files, tool results, MCP messages) except `runs/server-starts.json`, which is
a mechanical derivation from the probe logs' process-env lines (pids, cwds,
`PLUGIN_ROOT`/`PLUGIN_DATA`/`BACKSIGHT_HOME` per server start). `wrapper/`
reproduces the b3-wrap run's `mcp.json` and wrapper script as run.
`harness/` is the command record (paths inside are the spike machine's
`/tmp/vibe-spike`). Attribution per file: the parent `fixture-index.json`.
