#!/usr/bin/env bash
# The default-home proof (block 10, issue #512; the block-9 reviewer's
# candidate (b)): the fresh-install path with NO BACKSIGHT_HOME anywhere.
# backsight's home is the XDG default under HOME (~/.config/backsight,
# ~/.local/share/backsight, ~/.local/state/backsight), the generated
# plugin's mcp.json carries NO env literal (Vibe forwards HOME to a stdio
# server, so the server resolves the same default dirs from it), and a
# real `vibe -p` turn stores a memory through that server. Run in the
# prepared container:
#   DEFAULT_HOME=1 HARNESS_CMD=/opt/harness/default_home.sh scripts/vibe/run.sh
# One line per step in /out/default-home/results.txt; the files each
# step read are kept beside it.
set -euo pipefail
fx=/out/default-home
mkdir -p "$fx"
results=$fx/results.txt
: > "$results"
step=start
log() { echo "default home: $*" >&2; }
pass() { echo "PASS $step: $*" | tee -a "$results" >&2; }
fail() {
  echo "FAIL $step: $*" | tee -a "$results" >&2
  for f in "$fx/$step".*; do
    [ -f "$f" ] || continue
    echo "--- $f" >&2
    tail -c 4000 "$f" >&2
  done
  exit 1
}

# The proof's premise: no BACKSIGHT_HOME, no XDG override — only HOME.
[ -z "${BACKSIGHT_HOME:-}" ] || fail "BACKSIGHT_HOME is set: $BACKSIGHT_HOME"
[ -z "${XDG_CONFIG_HOME:-}" ] && [ -z "${XDG_DATA_HOME:-}" ] && [ -z "${XDG_STATE_HOME:-}" ] \
  || fail "an XDG home variable is set"
command -v backsight > /dev/null || fail "backsight is not on the PATH"
plugin=$VIBE_HOME/plugins/backsight
cd "$HOME/work"

# --- setup: the default home, the plugin, no env literal ------------------
step=setup
backsight setup --answer tools=vibe --answer scheduler=off --answer consent=yes --non-interactive --json \
  > "$fx/setup.json" 2> "$fx/setup.err" || fail "setup exited $?: $(tail -n 3 "$fx/setup.err")"
jq -e '.ok' "$fx/setup.json" > /dev/null || fail "setup: $(jq -c '.error' "$fx/setup.json")"
st=$(jq -r '[.data.steps[] | select(.name=="client" or .name=="vibe" or .name=="verify") | .name + "=" + .status] | join(" ")' "$fx/setup.json") \
  || fail "setup.json holds no steps: $(head -c 200 "$fx/setup.json")"
[ "$st" = "client=skipped vibe=done verify=done" ] || fail "steps $st, want client skipped, vibe and verify done"
[ -f "$plugin/plugin.json" ] || fail "no plugin at $plugin"
[ -f "$plugin/mcp.json" ] && [ -f "$plugin/ai.mistral.vibe/hooks.toml" ] || fail "the plugin tree is incomplete: $(ls "$plugin")"
# The core assertion: with the default home, mcp.json carries NO env
# literal — the server must resolve its home from the HOME Vibe forwards.
jq -e '.mcpServers.backsight | has("env") | not' "$plugin/mcp.json" > /dev/null \
  || fail "mcp.json carries an env literal with the default home: $(jq -c '.mcpServers.backsight.env' "$plugin/mcp.json")"
# The home is the XDG default under HOME, not a BACKSIGHT_HOME directory.
[ -f "$HOME/.config/backsight/config.toml" ] || fail "no config at the default ~/.config/backsight"
[ -d "$HOME/.local/state/backsight" ] || fail "no state at the default ~/.local/state/backsight"
for t in memory_search memory_read memory_store memory_credit; do
  grep -q "^\[tools\.backsight_$t\]" "$VIBE_HOME/config.toml" || fail "no [tools.backsight_$t] key in config.toml"
done
pass "setup on the default home (~/.config/backsight): plugin in $plugin, mcp.json with NO env literal, the four tools keys written"

# --- verify: the server as Vibe starts it, from the forwarded HOME --------
step=verify
backsight verify --vibe --no-round-trip --json > "$fx/verify.json" 2> "$fx/verify.err" \
  || fail "verify --vibe exited $?: $(jq -c '[.data.checks[]? | select(.status=="fail")]' "$fx/verify.json") $(tail -n 2 "$fx/verify.err")"
mcp=$(jq -r '.data.checks[] | select(.id=="mcp") | .summary' "$fx/verify.json") \
  || fail "verify.json holds no mcp check: $(head -c 200 "$fx/verify.json")"
[[ $mcp == *"_backsight_session"* ]] || fail "mcp: $mcp"
pass "verify --vibe: $(jq -r '[.data.checks[] | select(.status=="ok")] | length' "$fx/verify.json") checks ok — the server starts with no env literal, resolving the default home from HOME ($mcp)"

# --- session: a real vibe -p turn, env scrubbed of BACKSIGHT_HOME ---------
step=session
nonce=default-home-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
fact="Decision (2026-11-11): the default-home proof $nonce keeps billing on PostgreSQL 17 with partial indexes."
script=$(jq -cn --arg f "$fact" '[{call:"memory_store",args:{kind:"decision",text:$f}},{say:"DH-DONE"}]')
mkdir -p "$fx/turn"
before=0
if [ -f /out/model/requests.jsonl ]; then before=$(wc -l < /out/model/requests.jsonl); fi
# env -i without BACKSIGHT_HOME: the server Vibe starts gets HOME (which
# Vibe forwards) and nothing else of backsight's.
env -i HOME="$HOME" PATH="$PATH" LANG=C.UTF-8 TERM=dumb NO_COLOR=1 \
  VIBE_HOME="$VIBE_HOME" FAKE_API_KEY=dummy MISTRAL_API_KEY=dummy \
  VIBE_TEST_DISABLE_KEYRING=1 VIBE_AUTH_MECHANISM=api_key \
  timeout 150 vibe -p "Remember the billing database decision for $nonce. <<fake $script>>" \
  --max-turns 8 --output-dir "$fx/turn" \
  < /dev/null > "$fx/turn/stdout.txt" 2> "$fx/turn/stderr.txt" || true
tail -n +$((before + 1)) /out/model/requests.jsonl > "$fx/turn.requests.jsonl" 2>/dev/null || true
sid=$(jq -r '.session_id // empty' "$fx/turn/export.json" 2>/dev/null || true)
[ -n "$sid" ] || fail "no session id in the export: $(head -c 300 "$fx/turn/export.json" 2>/dev/null)"
[ "$(jq -r '.outcome // empty' "$fx/turn/export.json")" = finished ] \
  || fail "the turn did not finish: $(jq -c '{outcome,error,stop_reason}' "$fx/turn/export.json")"
[ "$(tail -n 1 "$fx/turn/stdout.txt" 2>/dev/null)" = DH-DONE ] \
  || fail "the turn ended with '$(tail -n 1 "$fx/turn/stdout.txt" 2>/dev/null)': $(tail -n 3 "$fx/turn/stderr.txt")"
note=$(jq -r '.request.messages[]? | select(.role=="tool") | .content |
  if type == "string" then . else (map(.text // empty) | join("\n")) end' "$fx/turn.requests.jsonl" 2>/dev/null \
  | grep -oE 'note:[0-9a-f-]+' | head -n 1 || true)
[ -n "$note" ] || fail "memory_store answered no note: $(head -c 300 "$fx/turn.requests.jsonl")"
# No approval prompt: the setup-written keys let the call run headless.
! grep -qE "Tool execution denied|Tool call denied" "$fx/turn.requests.jsonl" "$fx/turn/stderr.txt" \
  || fail "a call was denied: $(grep -oE 'Tool (execution|call) denied[^"]*' "$fx/turn.requests.jsonl" "$fx/turn/stderr.txt" | head -n 2)"
pass "session $sid: memory_store ran with no approval prompt and no BACKSIGHT_HOME in the turn's environment ($note); the server started from the forwarded HOME alone"

# --- search: CLI and server agree on the default home ---------------------
step=search
query="Which database does the default-home proof $nonce keep billing on?"
# The mock LLM "extracts" its prompt's lines, so a hit's text proves
# nothing: the proof is the hit's source document, as in the chain —
# the memory shown must be built from the note the turn stored. A hit's
# own document_id is often empty (the observation sits on a source
# memory), so walk one level down exactly like chain.sh's docs_of.
docs_of() {
  local out
  out=$(backsight read --json "$1" 2>/dev/null) || return 0
  jq -r '.data.document_id // empty' <<< "$out"
  jq -r '.data.source_memories[]?.id' <<< "$out" | while read -r f; do
    backsight read --json "$f" 2>/dev/null | jq -r '.data.document_id // empty'
  done
}
found=
for _ in $(seq 1 40); do
  backsight search --all --min-score 0 --json "$query" > "$fx/search.json" 2>&1 || true
  if jq -e '.ok and (.data.hits | length > 0)' "$fx/search.json" > /dev/null 2>&1; then
    for id in $(jq -r '.data.hits[].id' "$fx/search.json"); do
      if grep -qxF "$note" <<< "$(docs_of "$id")"; then
        found=1
        break
      fi
    done
    [ -n "$found" ] && break
  fi
  sleep 3
done
[ -n "$found" ] || fail "no hit comes from the stored $note: $(head -c 300 "$fx/search.json")"
pass "search shows a memory built from the stored $note through the default home — CLI and server resolve the same directories from HOME"

log "every step passed ($results)"
