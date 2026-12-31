# harness/ — the spike harness (command record)

These are the scripts that produced every run in `runs.json`. They are shipped
as the command record for the fixtures (review finding M-C: the per-run command
lines and config mutations must be inspectable). Paths inside are the spike
machine's (`/tmp/vibe-spike`, stock venv at `/tmp/vibe-clean`); they are the
actual scripts as run, not cleaned-up copies.

- `fake_model.py` — deterministic fake OpenAI-compatible server (SSE, port
  8899). Scenarios: `basic`, `search`, `tscall`, `call:<tool>` (calls
  `tools.mcp_backsight.<tool>` via `run_typescript` with default arguments
  `query`/`id`/`fact`/`ids` — note these include fields the probe's
  `memory_search` schema does not declare), `nousage`, `mcp:<substr>`. Logs
  every request body to `model-requests.jsonl`.
- `probe_mcp.py` — probe MCP stdio server mirroring backsight's real four tools
  (`memory_search`/`memory_read`/`memory_store`/`memory_credit`, each declaring
  an optional `_backsight_session` string) plus `strict_tool` (schema without
  the field) and `failing_tool` (returns a JSON-RPC error). Logs every incoming
  message plus its own process env/getcwd/pid to `mcp-messages.jsonl`.
- `run.sh <name> <scenario> <policy> [hooks-variant]` — one run: scrubs the
  environment (`env -i`), sets `default_approval_policy` in the scratch
  `config.toml` (sed) and passes `--approval-policy <policy>`, installs the
  hooks variant, resets the fake-model counter, runs
  `vibe -p … --output-dir out-<name>`.
- `collect.sh <name> <scenario> [policy] [hooks-variant]` — runs one scenario
  via `run.sh` and stashes every artifact (model requests, probe log, hook
  captures, export, mutated config.toml/hooks.toml, effective config from
  export.json, the run's own session folder).
- `matrix.sh` — the 20-run re-record matrix (the exact invocation list).
- `tap.sh <event>` — capture hook: copies the payload stdin and env to
  `captures/<event>.<ts>.stdin.json` / `.env`.
- `deny-once.sh <event> <marker-file> <answer>` — answers a deny once per run
  (marker file), then allows; used by the deny-postagent variant.

Config templates live in `../config/` (`config-base.toml`, `config-keys.toml`,
`hooks-default.toml`, `hooks-variants/`); the real injector hook is
`../hooks/answers/inject_session.py`.

Note: the scripts are verbatim as run — `matrix.sh` names the last two runs
`share1`/`share2` (and its line-47 comment still reads "process sharing
evidence"); they are `proc1`/`proc2` in `runs.json` (renamed after review:
the names implied a pool-sharing test, which these two separate CLI runs are
not).
- `b4/` — block 4's scripts (issue #506): `run_b4.sh <name> <scenario>
  <hooks-variant> [policy]` (fresh scratch VIBE_HOME per run, the config
  template's `[[mcp_servers]]` tail stripped, stashes every artifact),
  `tap.sh` (the capture hook), `hooks-*.toml` (the hook variants: tap,
  deny, huge, hugexl, and one `hugen-<n>.toml` per cap-ladder rung),
  `huge_context*.sh` (the huge additional_context answers;
  `huge_context_n.sh <tag> <lines>` is parameterized so every rung
  reproduces — re-verified as the `b4-*-r2` runs) and `fake_model.py` — the
  fake model **as extended for blocks 3 and 4** (adds the
  `callfull:<group>.<tool>[:<jsonargs>]` and `spawn` scenarios; the
  top-level `fake_model.py` is the block-1 snapshot).
- `b6/run_b6_resume.sh` — the block-6 resume pair: run 1 starts a session under a fixed
  `--session-id`, run 2 continues it with `--resume <id>` and a second prompt; the same
  folder gains the second turn (fixture `session-resume/`).
