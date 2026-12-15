#!/usr/bin/env bash
# The macOS chain: backsight on a real Mac (GitHub's macos-latest, Apple
# silicon), as a client of a memory server, on every pull request. The
# legs, in order, each a named check that fails the run:
#
#   server     the pinned Hindsight with its mock LLM, outside backsight: the native
#              lock's packages (the runner has no Docker, and backsight's own
#              native runtime is for Linux and Windows x86_64)
#   install    install.sh run by macOS's /bin/sh from a release signed by a throwaway
#              key: the shim in ~/Library/Application Support/backsight (a path with
#              a space), the command in ~/.local/bin; a tampered release is refused
#   connect    backsight connect with the server's token: Claude Code's plugin wired,
#              the launchd agents loaded
#   verify     every hook and the memory tools as Claude Code runs them, a round trip
#   memory     a note stored, then found by a search
#   launchd    the tick agent, started by launchd itself, exits 0 and sends a
#              settled session to the server
#   doctor     no error, and no Docker asked of a client
#   dashboard  the local page opens from its one-time link
#   uninstall  no agent loaded, no plist, no plugin, no shim, no command left
#
# It runs in the user's real HOME, because launchd starts the agents there
# whatever HOME this shell has: only on a throwaway machine. It refuses to
# run off CI unless MACOS_CHAIN_REAL_HOME=1, and where backsight is
# already installed.
#
# Usage: scripts/macos-chain.sh [api port] (default 28850 +
# BACKSIGHT_CI_SLOT x 10, scripts/ports.sh). WORK is the parent of the
# run's own directory (default TMPDIR). BACKSIGHT_NATIVE_HF names a
# directory holding the server's models: read when it holds them, filled
# when it does not.
#
# Needs macOS 14 or newer on Apple silicon, Go, minisign, jq, curl, Claude
# Code, and the network (GitHub, PyPI, Hugging Face). Written for macOS's
# bash 3.2 and BSD tools.

fail() { echo "macos-chain: $*" >&2; exit 1; }

# mc_guard: refuses any machine but a throwaway Mac without backsight.
mc_guard() {
  if [ "$(uname -s)" != Darwin ] || [ "$(uname -m)" != arm64 ]; then
    echo "macos-chain: this is $(uname -s) $(uname -m): it runs on macOS on Apple silicon only" >&2
    return 2
  fi
  if [ -z "${CI:-}" ] && [ "${MACOS_CHAIN_REAL_HOME:-}" != 1 ]; then
    echo "macos-chain: it installs into your real home and removes it after: on a throwaway Mac, set MACOS_CHAIN_REAL_HOME=1" >&2
    return 2
  fi
  if [ -e "$HOME/Library/Application Support/backsight" ] || [ -e "$HOME/.local/bin/backsight" ]; then
    echo "macos-chain: backsight is already installed here: never over a live install" >&2
    return 2
  fi
}

# mc_show <file…>: each file's tail, the API key masked, on stderr.
mc_show() {
  local f
  for f in "$@"; do
    [ -f "$f" ] || continue
    echo "--- $(basename "$f")" >&2
    tail -n 80 "$f" | sed "s/$(cat "$work/api-key")/***/g" >&2
  done
}

# mc_auth: a curl config with the API key, for `curl -K <(mc_auth)`.
mc_auth() { printf 'header = "Authorization: Bearer %s"\n' "$(cat "$work/api-key")"; }

# mc_until <seconds> <what> <cmd…>: runs cmd every 2 s until it succeeds.
mc_until() {
  local left=$1 what=$2
  shift 2
  while ! "$@"; do
    left=$((left - 2))
    [ "$left" -gt 0 ] || return 1
    sleep 2
  done
  echo "  $what" >&2
}

# ---- the legs ---------------------------------------------------------

# The uv release the native runtime pins (nativelock/uv.go), for this Mac.
MC_UV_SHA256=60fbd5c8a1ed681845eea28d9d622fcde03c51e91a43465b64a1e17db1ed3472

mc_healthy() { curl -fsS --max-time 5 "http://127.0.0.1:$port/health" > /dev/null 2>&1; }

mc_leg_server() {
  local lock=$root/internal/server/nativelock/requirements-linux-amd64.txt uvv uv reranker
  uvv=$(sed -n 's/^[[:space:]]*UVVersion *= "\(.*\)"$/\1/p' "$root/internal/server/nativelock/uv.go")
  reranker=$(sed -n 's/^const RerankerModel = "\(.*\)"$/\1/p' "$root/internal/server/render.go")
  [ -n "$uvv" ] && [ -n "$reranker" ] || fail "no UVVersion or RerankerModel in internal/server"
  curl -fsSL --connect-timeout 20 --max-time 300 --retry 3 -o "$work/uv.tar.gz" \
    "https://github.com/astral-sh/uv/releases/download/$uvv/uv-aarch64-apple-darwin.tar.gz"
  echo "$MC_UV_SHA256  $work/uv.tar.gz" | shasum -a 256 -c - > /dev/null || fail "uv $uvv for macOS is not the pinned archive"
  mkdir "$work/uv"
  tar -xzf "$work/uv.tar.gz" -C "$work/uv" --strip-components 1
  uv=$work/uv/uv
  # Only wheels, each one a hash of the lock: nothing is built here.
  UV_PYTHON_INSTALL_DIR=$work/python "$uv" venv -q --python-preference only-managed --python 3.11 "$work/venv"
  MACOSX_DEPLOYMENT_TARGET=14.0 "$uv" pip install -q --python "$work/venv/bin/python" --require-hashes --no-deps --only-binary :all: -r "$lock" ||
    fail "the native lock does not install on macOS arm64"
  mkdir -p "$hf" "$work/server-home"
  # The settings backsight renders for its native runtime (render.go
  # hindsightEnv), with the mock LLM and Hindsight's own embedded Postgres.
  (cd "$work/server-home" && exec env -i PATH=/usr/bin:/bin:/usr/sbin:/sbin HOME="$work/server-home" TMPDIR="${TMPDIR:-/tmp}" LANG=en_US.UTF-8 \
    HF_HOME="$hf" PYTHON_DOTENV_DISABLED=1 \
    HINDSIGHT_API_DATABASE_URL=pg0 \
    HINDSIGHT_API_HOST=127.0.0.1 HINDSIGHT_API_PORT="$port" \
    HINDSIGHT_API_TENANT_EXTENSION=hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension \
    HINDSIGHT_API_TENANT_API_KEY="$(cat "$work/api-key")" \
    HINDSIGHT_API_LLM_PROVIDER=mock HINDSIGHT_API_LLM_MODEL=mock-model \
    HINDSIGHT_API_EMBEDDINGS_PROVIDER=onnx HINDSIGHT_API_RERANKER_PROVIDER=onnx \
    HINDSIGHT_API_RERANKER_ONNX_MODEL_ID="$reranker" \
    HINDSIGHT_API_RERANKER_MAX_CANDIDATES=30 HINDSIGHT_API_RERANKER_MAX_TOKENS_PER_CANDIDATE=128 \
    "$work/venv/bin/hindsight-api") > "$work/server.log" 2>&1 &
  server_pid=$!
  mc_until 600 "the server answers" mc_healthy || { mc_show "$work/server.log"; fail "Hindsight never answered on port $port"; }
  : > "$hf/.backsight-models"
  (cd "$root" && go run ./scripts/macoschain -url "http://127.0.0.1:$port" -bank "$bank" -key-file "$work/api-key" -out "$work/token") ||
    { mc_show "$work/server.log"; fail "the server's bank and token could not be made"; }
  echo "Hindsight $("$work/venv/bin/python" -c 'import importlib.metadata as m; print(m.version("hindsight-api-slim"))') on macOS $(sw_vers -productVersion)"
}

mc_leg_install() {
  local pub rel=$work/release arch=darwin_arm64 code=0
  mkdir -p "$work/keys" "$work/stage" "$rel"
  minisign -G -W -p "$work/keys/test.pub" -s "$work/keys/test.key" > /dev/null
  pub=$(sed -n 2p "$work/keys/test.pub")
  make -s -C "$root" build OUT="$work/stage/backsight" VERSION="$version" TEST_KEY="$pub"
  cp "$root/LICENSE" "$root/README.md" "$work/stage/"
  tar -czf "$rel/backsight_${version}_$arch.tar.gz" -C "$work/stage" backsight LICENSE README.md
  cp "$work/stage/backsight" "$rel/backsight_${version}_$arch"
  (cd "$rel" && shasum -a 256 "backsight_${version}_$arch.tar.gz" "backsight_${version}_$arch" > checksums.txt)
  minisign -S -s "$work/keys/test.key" -m "$rel/checksums.txt" > /dev/null

  cp -R "$rel" "$work/tampered"
  echo tampered >> "$work/tampered/backsight_${version}_$arch.tar.gz"
  BACKSIGHT_RELEASE_DIR=$work/tampered BACKSIGHT_INSTALL_PUBKEY=$pub /bin/sh "$root/scripts/install.sh" > "$work/tampered.log" 2>&1 || code=$?
  [ "$code" != 0 ] && grep -q 'checksum mismatch' "$work/tampered.log" || { mc_show "$work/tampered.log"; fail "install.sh took a tampered archive (exit $code)"; }
  [ ! -e "$data" ] && [ ! -e "$command" ] || fail "a refused install left files"

  BACKSIGHT_RELEASE_DIR=$rel BACKSIGHT_INSTALL_PUBKEY=$pub /bin/sh "$root/scripts/install.sh" > "$work/install.log" 2>&1 ||
    { mc_show "$work/install.log"; fail "install.sh failed"; }
  [ "$(readlink "$command")" = "$shim" ] || fail "$command is not a link to the shim $shim"
  [ "$(readlink "$shim")" = "$data/bin/$version/backsight" ] || fail "the shim points at $(readlink "$shim")"
  # The binary checks itself against the signed checksums on its first run.
  "$command" version --json > "$work/version.json" || { mc_show "$work/version.json"; fail "the installed binary does not run"; }
  [ "$(jq -r .data.version "$work/version.json")" = "$version" ] || { mc_show "$work/version.json"; fail "the installed binary is not $version"; }
  echo "backsight $version in $data"
}

mc_agent() { launchctl print "gui/$(id -u)/tech.backsight.$1" 2> /dev/null; }
mc_plugin() { claude plugin list --json | jq -e 'map(.id) | index("backsight@backsight") != null' > /dev/null; }

mc_leg_connect() {
  local j
  mkdir -p "$HOME/.claude"
  "$command" connect --token-file "$work/token" --answer consent=yes --answer backfill=no --answer retention=keep --non-interactive --json \
    < /dev/null > "$work/connect.json" 2> "$work/connect.err" || { mc_show "$work/connect.json" "$work/connect.err"; fail "connect failed"; }
  mc_plugin || fail "connect did not wire Claude Code's plugin"
  for j in tick maintain; do
    plutil -lint -s "$agents/tech.backsight.$j.plist" || fail "the $j agent's plist is missing or malformed"
    mc_agent "$j" > /dev/null || fail "launchd has not loaded the $j agent"
  done
  echo "Claude Code $(claude --version | head -n 1) wired, tick and maintain loaded by launchd"
}

mc_leg_verify() {
  "$command" verify --json > "$work/verify.json" 2> "$work/verify.err" || { mc_show "$work/verify.json" "$work/verify.err"; fail "verify failed"; }
  jq -e '.ok and .data.failed == 0 and (.data.checks | map(select(.status == "ok")) | length > 0)' "$work/verify.json" > /dev/null ||
    { mc_show "$work/verify.json"; fail "verify passed no check"; }
  echo "$(jq -r '[.data.checks[].status] | group_by(.) | map("\(.[0]) \(length)") | join(", ")' "$work/verify.json")"
}

mc_found() {
  "$command" search --all --min-score 0 --json "Which editor does the docs team use?" > "$work/search.json" 2>&1 || true
  jq -e '.ok and (.data.hits | length > 0)' "$work/search.json" > /dev/null 2>&1
}

mc_leg_memory() {
  "$command" store --json --kind decision "macOS chain note: the docs team keeps its editor on version 14." > "$work/store.json" ||
    { mc_show "$work/store.json"; fail "store failed"; }
  jq -e '.ok and .data.status == "stored"' "$work/store.json" > /dev/null || { mc_show "$work/store.json"; fail "the note was not stored"; }
  mc_until 180 "the note is found" mc_found || { mc_show "$work/search.json"; fail "search never found the stored note"; }
  echo "a note stored and found"
}

# mc_session <sid>: a settled session (two hours old: the tick waits 30
# minutes after a session's last turn) in Claude Code's transcripts.
mc_session() {
  local dir=$HOME/.claude/projects/-macos-chain cwd=$HOME/work/macos-chain i ts
  mkdir -p "$dir" "$cwd"
  for i in 1 2 3; do
    ts=$(date -u -v "-$((130 - i))M" +%Y-%m-%dT%H:%M:%S.000Z)
    printf '{"type":"user","uuid":"%s-r%d","sessionId":"%s","cwd":"%s","timestamp":"%s","message":{"role":"user","content":"%s turn %d: the export job of the macOS chain failed at page %d."}}\n' \
      "$1" "$i" "$1" "$cwd" "$ts" "$1" "$i" "$i" >> "$dir/$1.jsonl"
  done
}

mc_sent() {
  [ "$(curl -sS -o /dev/null -w '%{http_code}' -K <(mc_auth) "http://127.0.0.1:$port/v1/default/banks/$bank/documents/conversation%3A$1")" = 200 ]
}

# mc_tick_done: the tick agent is not running and its last run exited 0.
mc_tick_done() {
  local p
  p=$(mc_agent tick) || return 1
  case $p in *"state = running"*) return 1 ;; esac
  case $p in *"last exit code = 0"*) return 0 ;; esac
  return 1
}

mc_leg_launchd() {
  local sid=macos-chain-session state=$HOME/Library/Application\ Support/backsight
  state=$("$command" paths --json | jq -r .data.state)
  # A first tick records when live sessions start; moved back a day, so
  # that the session below, two hours old, is live.
  launchctl kickstart "gui/$(id -u)/tech.backsight.tick" || fail "launchd does not start the tick agent"
  mc_until 120 "the first tick ended" mc_tick_done || { mc_agent tick >&2; mc_show "$state"/logs/jobs-tick.log; fail "the tick agent did not exit 0"; }
  jq -e '.retain_since' "$state/state.json" > /dev/null || fail "the tick launchd ran recorded no retain_since in $state/state.json"
  jq --arg t "$(date -u -v -1d +%Y-%m-%dT%H:%M:%SZ)" '.retain_since = $t' "$state/state.json" > "$work/state.json"
  cat "$work/state.json" > "$state/state.json"
  mc_session "$sid"
  if mc_sent "$sid"; then fail "session $sid is on the server before the tick: the check would prove nothing"; fi
  launchctl kickstart "gui/$(id -u)/tech.backsight.tick" || fail "launchd does not start the tick agent again"
  mc_until 180 "the session is on the server" mc_sent "$sid" || { mc_agent tick >&2; mc_show "$state"/logs/jobs-tick.log; fail "the tick launchd ran did not send session $sid"; }
  mc_until 120 "the second tick ended" mc_tick_done || { mc_agent tick >&2; fail "the second tick did not exit 0"; }
  echo "the tick agent, run by launchd, sent a settled session"
}

mc_leg_doctor() {
  "$command" doctor --json > "$work/doctor.json" 2> /dev/null || true
  jq -e '.data.checks | length > 0' "$work/doctor.json" > /dev/null || { mc_show "$work/doctor.json"; fail "doctor listed no check"; }
  jq -c '.data.checks[] | select(.status == "warn" or .status == "error") | {id, status, summary}' "$work/doctor.json" | sed 's/^/  /' >&2
  jq -e '.data.checks | map(select(.status == "error")) | length == 0' "$work/doctor.json" > /dev/null || fail "doctor reports errors (above)"
  # A client without Docker lacks nothing.
  jq -e '.data.checks | any(.id == "docker" and .status == "info")' "$work/doctor.json" > /dev/null || fail "doctor asks this client for Docker"
  echo "$(jq -r '[.data.checks[].status] | group_by(.) | map("\(.[0]) \(length)") | join(", ")' "$work/doctor.json")"
}

mc_link() { grep -Eo 'http://127\.0\.0\.1:[0-9]+/[^[:space:]"]+' "$work/dashboard.log" | head -n 1; }
mc_has_link() { [ -n "$(mc_link)" ]; }

mc_leg_dashboard() {
  local code
  "$command" dashboard --color never > "$work/dashboard.log" 2>&1 &
  dashboard_pid=$!
  mc_until 60 "the dashboard prints its link" mc_has_link || { mc_show "$work/dashboard.log"; fail "the dashboard printed no link"; }
  code=$(curl -sSL -c "$work/jar" -b "$work/jar" -o "$work/page.html" -w '%{http_code}' "$(mc_link)")
  [ "$code" = 200 ] && grep -qi '<html' "$work/page.html" || { mc_show "$work/dashboard.log"; fail "the dashboard's link answered $code"; }
  kill "$dashboard_pid"
  wait "$dashboard_pid" 2> /dev/null || true
  dashboard_pid=
  echo "its page opened from the one-time link"
}

mc_leg_uninstall() {
  local j p
  "$command" uninstall --purge-local --non-interactive --json --answer drop_queued=yes --answer pre_images_ack=yes --answer identity_saved=yes --answer retention=keep \
    < /dev/null > "$work/uninstall.json" 2> "$work/uninstall.err" || { mc_show "$work/uninstall.json" "$work/uninstall.err"; fail "uninstall failed"; }
  for j in tick maintain; do
    if mc_agent "$j" > /dev/null; then fail "launchd still holds the $j agent after uninstall"; fi
    [ ! -e "$agents/tech.backsight.$j.plist" ] || fail "uninstall left the $j agent's plist"
  done
  if mc_plugin; then fail "uninstall left Claude Code's plugin"; fi
  for p in "$command" "$shim" "$data/bin/$version"; do
    [ ! -e "$p" ] && [ ! -L "$p" ] || fail "uninstall left $p"
  done
  mc_sent macos-chain-session || fail "uninstall on a client touched the server's memories"
  echo "nothing left but the server's memories"
}

MC_LEGS="server install connect verify memory launchd doctor dashboard uninstall"

mc_cleanup() {
  local j
  [ -z "$dashboard_pid" ] || kill "$dashboard_pid" 2> /dev/null || true
  for j in tick maintain; do launchctl bootout "gui/$(id -u)/tech.backsight.$j" 2> /dev/null || true; done
  if [ -n "$server_pid" ]; then
    kill "$server_pid" 2> /dev/null || true
    wait "$server_pid" 2> /dev/null || true
  fi
  pkill -f "$work/server-home" 2> /dev/null || true # its Postgres
  rm -rf "$work"
}

mc_main() {
  local leg said
  mc_guard || exit $?
  root=$(cd "$(dirname "$0")/.." && pwd)
  # shellcheck source=scripts/ports.sh
  . "$root/scripts/ports.sh"
  port=$(slot_port 28850 "${1:-}") || exit 2
  umask 077
  work=$(cd "$(mktemp -d "${WORK:-${TMPDIR:-/tmp}}/bs-macos.XXXXXX")" && pwd -P)
  server_pid='' dashboard_pid=''
  trap mc_cleanup EXIT
  version=0.950.0 bank=macos-chain
  data=$HOME/Library/Application\ Support/backsight
  shim=$data/bin/current
  command=$HOME/.local/bin/backsight
  agents=$HOME/Library/LaunchAgents
  hf=${BACKSIGHT_NATIVE_HF:-$work/hf}
  openssl rand -hex 24 > "$work/api-key"
  for leg in $MC_LEGS; do
    echo "== $leg" >&2
    said=$work/said-$leg
    "mc_leg_$leg" > "$said" # not in a subshell: the legs set server_pid
    echo "PASS $leg: $(cat "$said")"
  done
  echo "macos-chain: ok ($MC_LEGS)"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  set -euo pipefail
  mc_main "$@"
fi
