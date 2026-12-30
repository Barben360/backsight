#!/usr/bin/env bash
# The Mistral Vibe fresh-install chain (issue 511), CI's vibe-chain job, in
# the prepared container:
#   HARNESS_CMD=/opt/harness/chain.sh scripts/vibe/run.sh
# A new PC that runs Mistral Vibe alone (no claude or codex on its PATH), a
# client of the scratch server (config.toml and the API key as connect
# writes them), a real Vibe and the fake model; then, each step checked and
# the chain stopped at the first failure:
#   setup     setup --answer tools=vibe: the plugin installed in
#             <vibe home>/plugins/backsight, the four [tools.backsight_*]
#             permission keys written into config.toml (Vibe honors no MCP
#             annotations and headless denies any ask: the keys are what
#             lets the memory tools run), setup's verify step ran
#   verify    verify --vibe again: every hook as Vibe sends it, the memory
#             server as mcp --harness vibe, each call's session read from
#             its hook-injected _backsight_session argument
#   session   a vibe -p turn under the default accept-edits policy: the
#             model stores a memory (Vibe exposes MCP tools inside
#             run_typescript, as tools.mcp_backsight.<tool>), no approval
#             prompt; backsight's hooks recorded the session
#   recall    the stored memory reaches the server's search; a new turn's
#             prompt is recalled for (the injection in the model's
#             request) and memory_search shows a memory built from that
#             note (Hindsight's mock LLM "extracts" its prompt's lines, so
#             the proof is the shown memory's source document, never its
#             text)
#   credit    the model credits the memory it was shown; the control: a
#             turn that leaves a shown memory uncredited is held once by
#             the stop hook (a post_agent deny: the reason comes back as a
#             user message and the turn continues), then ends undeclared.
#             Vibe persists no headless entrypoint, so unlike codex exec a
#             -p session is checked like an interactive one
#   flush     the store turn's session, ended (session_end, reason exit),
#             is on the server as its conversation document
#   cross     the note stored in Vibe is recalled through the other two
#             tools' own servers — the same `backsight mcp --harness
#             <tool>` command their plugins run, with each tool's session
#             identity (Codex: the call's _meta.sessionId; Claude Code:
#             CLAUDE_CODE_SESSION_ID) — and a note stored through Codex's
#             server is recalled in a real Vibe turn
#   update    an update (backsight-next: client install --vibe) bumps the
#             plugin's version; a new session runs the new plugin and the
#             hooks still run
#   undo      setup --undo: the plugin gone, the tools keys removed
#   uninstall Vibe wired again, then the full uninstall: it unwires Vibe
#             itself (the plugin, the tools keys, the state entry), and
#             nothing of backsight is left in config.toml
# One line per step in /out/chain/results.txt; the files each step read are
# kept beside it.
set -euo pipefail
fx=/out/chain
mkdir -p "$fx"
results=$fx/results.txt
: > "$results"
step=start
log() { echo "vibe chain: $*" >&2; }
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

# The PC: its own homes, backsight and vibe alone on its PATH.
pc=$HOME/pc
prepared=$BACKSIGHT_HOME/config # prepare.sh's client of the scratch server
export BACKSIGHT_HOME=$pc/backsight VIBE_HOME=$pc/vibe
mkdir -p "$BACKSIGHT_HOME/config" "$VIBE_HOME" "$pc/bin"
cp /opt/bs-build/backsight "$pc/bin/backsight"
export PATH=$pc/bin:/usr/local/bin:/usr/bin:/bin
command -v claude > /dev/null && fail "claude is on the PC's PATH"
command -v codex > /dev/null && fail "codex is on the PC's PATH"
# The client config and key connect writes (the scratch server is reached
# by its service name on the offline network).
cp "$prepared/config.toml" "$BACKSIGHT_HOME/config/config.toml"
cp "$prepared/secrets.toml" "$BACKSIGHT_HOME/config/secrets.toml"
chmod 600 "$BACKSIGHT_HOME/config/secrets.toml"
# Vibe pointed at the fake model, as prepare.sh wrote it; no plugin yet.
cp /out/config-start.toml "$VIBE_HOME/config.toml"
cp "$VIBE_HOME/config.toml" "$fx/config-start.toml"
cd "$HOME/work"
plugin=$VIBE_HOME/plugins/backsight

# prompt <text> <steps json>: a prompt carrying a fake-model script.
prompt() { printf '%s <<fake %s>>' "$1" "$2"; }
# vibe_turn <name> <prompt text>: one headless vibe -p turn against the
# fake model; the export (session id, outcome) in $fx/<name>/export.json,
# stdout and stderr beside it, and the model requests it made in
# $fx/<name>.requests.jsonl. The environment is scrubbed (env -i): a
# hosted machine may export VIBE_APP_SERVER_BIN & friends, which would
# make the nested vibe connect to the host's app server instead of running
# its own runtime.
vibe_turn() {
  local name=$1 text=$2 before=0
  mkdir -p "$fx/$name"
  # The log does not exist before the first turn's first request.
  if [ -f /out/model/requests.jsonl ]; then before=$(wc -l < /out/model/requests.jsonl); fi
  env -i HOME="$HOME" PATH="$PATH" LANG=C.UTF-8 TERM=dumb NO_COLOR=1 \
    VIBE_HOME="$VIBE_HOME" BACKSIGHT_HOME="$BACKSIGHT_HOME" \
    FAKE_API_KEY=dummy MISTRAL_API_KEY=dummy \
    VIBE_TEST_DISABLE_KEYRING=1 VIBE_AUTH_MECHANISM=api_key \
    timeout 150 vibe -p "$text" --max-turns 8 --output-dir "$fx/$name" \
    < /dev/null > "$fx/$name/stdout.txt" 2> "$fx/$name/stderr.txt" || true
  tail -n +$((before + 1)) /out/model/requests.jsonl > "$fx/$name.requests.jsonl" 2>/dev/null || true
}
sid_of() { jq -r '.session_id // empty' "$fx/$1/export.json" 2>/dev/null || true; }
# tool_results <requests file>: the text of every tool result in the
# requests (Vibe answers a run_typescript call with a role=tool message).
tool_results() {
  jq -r '.request.messages[]? | select(.role=="tool") | .content |
    if type == "string" then . else (map(.text // empty) | join("\n")) end' "$1" 2>/dev/null || true
}
# said <name>: the model's last answer of the turn, on its stdout (the
# answer to the last request never appears in a later request's messages).
said() { tail -n 1 "$fx/$1/stdout.txt" 2>/dev/null || true; }
# events <sid> <name>: what backsight recorded for that session (its
# telemetry), to <name>.events.jsonl; prints the event names, counted.
events() {
  local state
  state=$(backsight paths --json 2>/dev/null | jq -r .data.state 2>/dev/null) || state=
  [ -n "$state" ] || return 0
  cat "$state"/telemetry/events-*.jsonl 2>/dev/null | jq -c --arg s "$1" 'select(.session == $s)' > "$fx/$2.events.jsonl" || true
  jq -r '.client + ":" + .event' "$fx/$2.events.jsonl" 2>/dev/null | sort | uniq -c | tr -s ' \n' ' ' || true
}
# docs_of <memory id>: the documents a memory comes from, one a line: its
# own, or its source facts' (an observation has none of its own).
docs_of() {
  local out
  out=$(backsight read --json "$1" 2>/dev/null) || return 0
  jq -r '.data.document_id // empty' <<< "$out"
  jq -r '.data.source_memories[]?.id' <<< "$out" | while read -r f; do
    backsight read --json "$f" 2>/dev/null | jq -r '.data.document_id // empty'
  done
}

# --- setup -----------------------------------------------------------------
step=setup
backsight setup --answer tools=vibe --answer scheduler=off --answer consent=yes --non-interactive --json \
  > "$fx/setup.json" 2> "$fx/setup.err" || fail "setup exited $?"
jq -e '.ok' "$fx/setup.json" > /dev/null || fail "setup: $(jq -c '.error' "$fx/setup.json")"
st=$(jq -r '[.data.steps[] | select(.name=="client" or .name=="vibe" or .name=="verify") | .name + "=" + .status] | join(" ")' "$fx/setup.json") \
  || fail "setup.json holds no steps: $(head -c 200 "$fx/setup.json")"
[ "$st" = "client=skipped vibe=done verify=done" ] || fail "steps $st, want client skipped, vibe and verify done"
[ -f "$plugin/plugin.json" ] || fail "no plugin at $plugin"
jq -e '.name=="backsight" and (.extensions["ai.mistral.vibe"] != null)' "$plugin/plugin.json" > /dev/null \
  || fail "plugin.json is not backsight's: $(head -c 200 "$plugin/plugin.json")"
[ -f "$plugin/ai.mistral.vibe/hooks.toml" ] && [ -f "$plugin/mcp.json" ] || fail "the plugin tree is incomplete: $(ls "$plugin")"
for t in memory_search memory_read memory_store memory_credit; do
  grep -q "^\[tools\.backsight_$t\]" "$VIBE_HOME/config.toml" || fail "no [tools.backsight_$t] key in config.toml"
  block=$(grep -A1 "^\[tools\.backsight_$t\]" "$VIBE_HOME/config.toml" || true)
  grep -q 'permission = "always"' <<< "$block" \
    || fail "[tools.backsight_$t] is not permission always"
done
vibe --version > "$fx/setup.version.txt" 2>&1 || fail "vibe --version failed"
want=$(sed -n 's/^ARG VIBE_VERSION=//p' /opt/harness/Dockerfile)
[ -n "$want" ] || fail "no ARG VIBE_VERSION in the Dockerfile"
grep -qF "$want" "$fx/setup.version.txt" || fail "not the pinned Vibe $want: $(cat "$fx/setup.version.txt")"
pass "client step skipped, plugin backsight in $plugin, the four tools keys written, $(cat "$fx/setup.version.txt")"

# --- verify ----------------------------------------------------------------
step=verify
[ "$(jq -r '.data.steps[] | select(.name=="verify") | .status' "$fx/setup.json")" = done ] \
  || fail "setup's verify step: $(jq -c '.data.steps[] | select(.name=="verify")' "$fx/setup.json")"
backsight verify --vibe --no-round-trip --json > "$fx/verify.json" 2> "$fx/verify.err" \
  || fail "verify --vibe exited $?: $(jq -c '[.data.checks[]? | select(.status=="fail")]' "$fx/verify.json")"
mcp=$(jq -r '.data.checks[] | select(.id=="mcp") | .summary' "$fx/verify.json") \
  || fail "verify.json holds no mcp check: $(head -c 200 "$fx/verify.json")"
[[ $mcp == *"_backsight_session"* ]] || fail "mcp: $mcp"
pass "setup ran verify --vibe; again: $(jq -r '[.data.checks[] | select(.status=="ok")] | length' "$fx/verify.json") checks ok, $mcp"

# --- session: a memory stored, no approval prompt --------------------------
step=session
nonce=chain-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
fact="Decision (2026-11-11): the vibe chain $nonce keeps billing on PostgreSQL 17 with partial indexes."
vibe_turn session "$(prompt "Remember the billing database decision for $nonce." \
  "$(jq -cn --arg f "$fact" '[{call:"memory_store",args:{kind:"decision",text:$f}},{say:"S1-DONE"}]')")"
s1=$(sid_of session)
[ -n "$s1" ] || fail "no session id in the export: $(head -c 300 "$fx/session/export.json" 2>/dev/null)"
[ "$(jq -r '.outcome // empty' "$fx/session/export.json")" = finished ] \
  || fail "the turn did not finish: $(jq -c '{outcome,error,stop_reason}' "$fx/session/export.json")"
note=$(tool_results "$fx/session.requests.jsonl" | grep -oE 'note:[0-9a-f-]+' | head -n 1 || true)
[ -n "$note" ] || fail "memory_store answered no note: $(tool_results "$fx/session.requests.jsonl" | head -n 3)"
# No approval prompt: the call ran under the default accept-edits policy
# thanks to the setup-written keys. The denial texts are the sandbox's and
# the CLI's own; the word "denied" alone appears in the system prompt's
# error-code documentation, so the phrases are matched, not the word.
! grep -qE "Tool execution denied|Tool call denied" "$fx/session.requests.jsonl" "$fx/session/stderr.txt" \
  || fail "a call was denied: $(grep -oE 'Tool (execution|call) denied[^"]*' "$fx/session.requests.jsonl" "$fx/session/stderr.txt" | head -n 2)"
[ "$(said session)" = S1-DONE ] || fail "the turn ended with '$(said session)'"
ev=$(events "$s1" session)
for e in prompt tool_use; do
  jq -e --arg e "$e" --arg s "$s1" 'select(.client=="vibe" and .event==$e and .session==$s)' "$fx/session.events.jsonl" > /dev/null \
    || fail "backsight recorded no vibe $e event for $s1: $ev"
done
pass "session $s1: memory_store ran with no approval prompt ($note); backsight recorded $ev"

# --- recall ----------------------------------------------------------------
step=recall
# Hindsight's mock LLM "extracts" the lines of its own prompt, so a hit's
# relevance means nothing here: the PC's recall floors are lowered (the
# search's min_score too), and what proves the recall is the source of
# what is shown, the note stored above.
printf '\n[recall]\nmin_score = 0.01\nglobal_min_score = 0.01\n' >> "$BACKSIGHT_HOME/config/config.toml"
query="Which database does the vibe chain $nonce keep billing on?"
found=
for _ in $(seq 1 60); do
  backsight search --all --min-score 0 --json "$query" > "$fx/recall.search.json" 2>&1 || true
  if jq -e '.ok and (.data.hits | length > 0)' "$fx/recall.search.json" > /dev/null 2>&1; then
    found=1
    break
  fi
  sleep 3
done
[ -n "$found" ] || fail "the server's search never answered with the stored memory"
idre='([0-9a-f-]{36}), [0-9.-]+[)]'
vibe_turn recall "$(prompt "$query" "$(jq -cn --arg q "$query" --arg re "{{match:$idre}}" \
  '[{call:"memory_search",args:{queries:[$q],min_score:0,limit:20}},{call:"memory_credit",args:{ids:[$re],verdict:"used"}},{say:"S2-DONE"}]')")"
s2=$(sid_of recall)
[ -n "$s2" ] || fail "no session id for the recall turn"
shown=$(tool_results "$fx/recall.requests.jsonl")
ids=$(grep -oE '[0-9a-f-]{36}' <<< "$shown" | sort -u || true)
[ -n "$ids" ] || fail "memory_search showed no memory: $(head -n 5 <<< "$shown")"
from=
for id in $ids; do
  if grep -qxF "$note" <<< "$(docs_of "$id")"; then
    from=$id
    break
  fi
done
[ -n "$from" ] || fail "none of the memories shown comes from $note"
grep -qF 'Possibly relevant memories' "$fx/recall.requests.jsonl" \
  || fail "no model request carrying the prompt holds the recalled memories"
[ "$(said recall)" = S2-DONE ] || fail "the turn ended with '$(said recall)'"
pass "session $s2: the prompt hook injected the recalled memories into the model's request; memory_search showed $(wc -w <<< "$ids") memor(ies), $from built from $note"

# --- credit ----------------------------------------------------------------
step=credit
credit=$(tool_results "$fx/recall.requests.jsonl" | grep -F '> 🧠 **From memory (' | head -n 3 || true)
grep -qF '> 🧠 **From memory (' <<< "$credit" || fail "memory_credit answered: $(head -n 3 <<< "$credit")"
# The control: a turn that shows a memory and never credits it. The stop
# hook holds it once (a post_agent deny: the reason comes back as a user
# message and the turn continues), then lets it end undeclared.
vibe_turn hold "$(prompt "$query" "$(jq -cn --arg q "$query" \
  '[{call:"memory_search",args:{queries:[$q],min_score:0}},{say:"NO-CREDIT"}]')")"
s3=$(sid_of hold)
[ -n "$s3" ] || fail "no session id for the hold turn"
state=$(backsight paths --json | jq -r .data.state) || fail "backsight paths failed"
out=$(cat "$state"/telemetry/events-*.jsonl 2>/dev/null |
  jq -r --arg s "$s3" 'select(.client=="vibe" and .event=="credit_check" and .session==$s and .outcome!="check_skipped") | .outcome' | tr '\n' ' ' || true)
[ "$out" = "blocked undeclared " ] || fail "the hold turn's credit checks: '$out', want blocked then undeclared"
grep -qF 'Memories were shown to you this turn' "$fx/hold.requests.jsonl" \
  || fail "the hold's reason never reached the model as a user message"
pass "credited $from: $(head -n 1 <<< "$credit" | cut -c1-80); an uncredited shown memory is held once by the stop hook, then the turn ends undeclared"

# --- flush -----------------------------------------------------------------
step=flush
key=$(sed -n "s/^api_key *= *[\"']\(.*\)[\"']$/\1/p" "$BACKSIGHT_HOME/config/secrets.toml")
url=$(sed -n 's/^url *= *"\(.*\)"$/\1/p' "$BACKSIGHT_HOME/config/config.toml" | head -n 1)
bank=$(sed -n 's/^bank *= *"\(.*\)"$/\1/p' "$BACKSIGHT_HOME/config/config.toml" | head -n 1)
[ -n "$key" ] || fail "no api_key in $BACKSIGHT_HOME/config/secrets.toml"
[ -n "$url" ] || fail "no url in $BACKSIGHT_HOME/config/config.toml"
[ -n "$bank" ] || fail "no bank in $BACKSIGHT_HOME/config/config.toml"
# doc <session>: HTTP status of its conversation document, the body to
# flush.doc.json.
doc() { curl -sS -o "$fx/flush.doc.json" -w '%{http_code}' -K <(printf 'header = "Authorization: Bearer %s"\n' "$key") "$url/v1/default/banks/$bank/documents/conversation:$1"; }
code=
for _ in $(seq 1 40); do
  code=$(doc "$s1") || code=000
  [ "$code" != 200 ] || break
  sleep 3
done
[ "$code" = 200 ] || fail "conversation:$s1 (the store turn, ended) is not on the server (HTTP $code)"
grep -qF "$nonce" "$fx/flush.doc.json" || fail "conversation:$s1 does not hold the session's prompt"
pass "conversation:$s1 on the server with the session's prompt (session_end's flush; Vibe persists no headless entrypoint, so a -p session is recorded like an interactive one)"

# --- cross: the other two tools' own servers -------------------------------
step=cross
csid="cross-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
cat > "$fx/cross.search.json" <<JSON
[{"tool":"memory_search","args":{"queries":["$query"],"min_score":0,"limit":20}}]
JSON
for h in codex claude-code; do
  python3 /opt/harness/mcp_call.py --harness "$h" --session "$csid" --backsight "$pc/bin/backsight" \
    "$fx/cross.search.json" > "$fx/cross.$h.jsonl" 2> "$fx/cross.$h.err" \
    || fail "the $h-harness server failed: $(tail -n 3 "$fx/cross.$h.err")"
  ids=$(jq -r 'select(.tool=="memory_search") | .text' "$fx/cross.$h.jsonl" | grep -oE '[0-9a-f-]{36}' | sort -u || true)
  [ -n "$ids" ] || fail "the $h-harness server showed no memory: $(head -c 300 "$fx/cross.$h.jsonl")"
  from=
  for id in $ids; do
    if grep -qxF "$note" <<< "$(docs_of "$id")"; then
      from=$id
      break
    fi
  done
  [ -n "$from" ] || fail "none of the memories the $h-harness server showed comes from $note"
  eval "from_$(tr '-' '_' <<< "$h")=$from"
done
# The reverse: a note stored through Codex's server, recalled in a real
# Vibe turn.
cat > "$fx/cross.store.json" <<JSON
[{"tool":"memory_store","args":{"kind":"decision","text":"Decision (2026-11-11): the vibe chain $nonce keeps its cache on Valkey 8, stored through Codex's server."}}]
JSON
python3 /opt/harness/mcp_call.py --harness codex --session "$csid" --backsight "$pc/bin/backsight" \
  "$fx/cross.store.json" > "$fx/cross.store.jsonl" 2> "$fx/cross.store.err" \
  || fail "the codex-harness store failed: $(tail -n 3 "$fx/cross.store.err")"
note2=$(jq -r 'select(.tool=="memory_store") | .text' "$fx/cross.store.jsonl" | grep -oE 'note:[0-9a-f-]+' | head -n 1 || true)
[ -n "$note2" ] || fail "the codex-harness memory_store answered: $(head -c 300 "$fx/cross.store.jsonl")"
vibe_turn cross.recall "$(prompt "Where does the vibe chain $nonce keep its cache?" \
  "$(jq -cn --arg q "$nonce cache" '[{call:"memory_search",args:{queries:[$q],min_score:0,limit:20}},{say:"S3-DONE"}]')")"
ids=$(tool_results "$fx/cross.recall.requests.jsonl" | grep -oE '[0-9a-f-]{36}' | sort -u || true)
[ -n "$ids" ] || fail "the Vibe turn was shown no memory"
from=
for id in $ids; do
  if grep -qxF "$note2" <<< "$(docs_of "$id")"; then
    from=$id
    break
  fi
done
[ -n "$from" ] || fail "none of the memories the Vibe turn was shown comes from $note2"
pass "Vibe's $note recalled through Codex's server ($from_codex) and Claude Code's ($from_claude_code); Codex's $note2 recalled in a Vibe turn ($from)"

# --- update ----------------------------------------------------------------
step=update
before=$(jq -r '.version // empty' "$plugin/plugin.json") || fail "plugin.json is not JSON: $(head -c 200 "$plugin/plugin.json")"
mkdir -p "$pc/next"
cp /opt/bs-build/backsight-next "$pc/next/backsight"
"$pc/next/backsight" client install --vibe --json > "$fx/update.json" 2> "$fx/update.err" \
  || fail "client install --vibe of the new build exited $?"
jq -e '.ok' "$fx/update.json" > /dev/null || fail "update: $(jq -c .error "$fx/update.json")"
after=$(jq -r '.version // empty' "$plugin/plugin.json") || fail "plugin.json is not JSON after the update: $(head -c 200 "$plugin/plugin.json")"
case $after in 0.0.1-next*) ;; *) fail "plugin.json is $after, want the new build's 0.0.1-next" ;; esac
[ "$after" != "$before" ] || fail "the plugin version did not change ($before)"
vibe_turn update.session "$(prompt "After the update, say hello." '[{say:"U-DONE"}]')"
s4=$(sid_of update.session)
[ -n "$s4" ] || fail "no session id for the post-update turn"
ev=$(events "$s4" update.session)
jq -e --arg s "$s4" 'select(.client=="vibe" and .event=="prompt" and .session==$s)' "$fx/update.session.events.jsonl" > /dev/null \
  || fail "after the update, no prompt event for $s4: $ev"
pass "plugin $before → $after; a new session runs the new plugin, hooks still run: $ev"

# --- undo ------------------------------------------------------------------
step=undo
backsight setup --undo --json > "$fx/undo.json" 2> "$fx/undo.err" || fail "setup --undo exited $?"
jq -e '.ok' "$fx/undo.json" > /dev/null || fail "undo: $(jq -c .error "$fx/undo.json")"
[ ! -e "$plugin" ] || fail "the plugin directory is left: $plugin"
! grep -q 'backsight' "$VIBE_HOME/config.toml" \
  || fail "config.toml still names backsight: $(grep -n backsight "$VIBE_HOME/config.toml" | head -n 3)"
pass "plugin removed, the tools keys gone from config.toml"

# --- uninstall -------------------------------------------------------------
# The full uninstall meets Vibe WIRED, as a user's machine is: setup's
# undo above removed the plugin, so wire it again first (review round 1,
# BLOCKER 1 — until now the chain ran the full uninstall only after
# setup --undo had unwired Vibe, and the uninstall's own Vibe section
# was never exercised end to end).
step=uninstall
backsight client install --vibe --json > "$fx/rewire.json" 2> "$fx/rewire.err" \
  || fail "the re-wire before the uninstall exited $?: $(tail -n 3 "$fx/rewire.err")"
jq -e '.ok' "$fx/rewire.json" > /dev/null || fail "rewire: $(jq -c .error "$fx/rewire.json")"
[ -f "$plugin/plugin.json" ] || fail "the re-wire left no plugin at $plugin"
grep -q "^\[tools\.backsight_memory_search\]" "$VIBE_HOME/config.toml" \
  || fail "the re-wire wrote no [tools.backsight_*] key in config.toml"
backsight uninstall --json > "$fx/uninstall.json" 2> "$fx/uninstall.err" || fail "uninstall exited $?"
jq -e '.ok' "$fx/uninstall.json" > /dev/null || fail "uninstall: $(jq -c .error "$fx/uninstall.json")"
[ ! -e "$plugin" ] || fail "the plugin directory is left: $plugin"
! grep -q 'backsight' "$VIBE_HOME/config.toml" || fail "config.toml names backsight"
# The uninstall unwired Vibe itself: its own vibe step ran, done, and
# the state entry is gone — nothing reads this home's conversations.
jq -e '[.data.steps[]? | select(.name | startswith("vibe ")) | .status == "done"] | any' "$fx/uninstall.json" > /dev/null \
  || fail "the uninstall ran no done vibe step: $(jq -c '[.data.steps[]? | select(.name | startswith("vibe"))]' "$fx/uninstall.json")"
state=$(backsight paths --json | jq -r .data.state) || fail "backsight paths failed after the uninstall"
jq -e '(.clients // {}) | has("vibe") | not' "$state/state.json" > /dev/null \
  || fail "the state still names Vibe: $(jq -c '.clients' "$state/state.json")"
diff "$fx/config-start.toml" "$VIBE_HOME/config.toml" > "$fx/uninstall.diff" || true
pass "re-wired, then the full uninstall unwired Vibe itself (plugin, tools keys, state entry); config.toml as it started but for what Vibe wrote itself ($(grep -c '^>' "$fx/uninstall.diff" || true) line(s): $(grep '^> \[' "$fx/uninstall.diff" | cut -c3- | tr '\n' ' '))"
log "every step passed ($results)"
