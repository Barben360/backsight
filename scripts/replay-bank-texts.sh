#!/usr/bin/env bash
# replay-bank-texts.sh: the replay that gates a change to the bank's texts
# (retain strategies, kind labels, observations mission; decisions 0083 C6
# and 0096 §8). Past sessions, rendered as backsight sends them, go oldest
# first into one scratch bank per arm on a scratch Hindsight that runs a
# real model; each arm's template is applied by its own backsight binary
# (`bank apply`), and each session waits for its extraction and its
# consolidation before the next one is sent, as on a live install.
#
# Usage: scripts/replay-bank-texts.sh <work dir> <bodies dir> <arm>=<backsight binary>...
#
# <bodies dir> holds retain bodies, one per session, as
# TestRenderStrategyReplay writes them (internal/retain, BACKSIGHT_REPLAY_OUT).
# The model is REPLAY_LLM_PROVIDER and REPLAY_LLM_MODEL; its API key is read
# from stdin, never from an argument, and is never printed: it lives only
# in the work dir's 0600 files, removed at the end with the stack
# (KEEP=1 keeps both). REPLAY_SERVER_ENV names a file of extra server
# environment lines (the consolidation knobs), added to the stack's .env.
# The arms run side by side on the one stack. Compose project
# bs-replay-texts (REPLAY_PROJECT; never backsight), API port 28650 + slot
# (scripts/ports.sh), UI port + 1111. The work dir must not exist yet.
#
# Writes <work dir>/out/<arm>/facts.json, observations.json (each memory's
# id, type, text, dates, tags, source ids) and tokens.json (the bank's LLM
# tokens by operation), and prints per arm: facts, observations,
# observations per fact, the share of state-only observations (every
# source fact of kind state alone), plan facts, and the input and output
# tokens of extraction and consolidation. The out dir holds the sessions'
# content: keep it local. Duplicates and kept durable facts are classified
# by hand on these files.
set -euo pipefail
[ $# -ge 3 ] || { sed -n '10p' "$0" >&2; exit 2; }
root=$(cd "$(dirname "$0")/.." && pwd)
# shellcheck source=scripts/ports.sh
. "$root/scripts/ports.sh"
work=$1 bodies=$2
shift 2
[ ! -e "$work" ] || { echo "$work exists: give a new work dir" >&2; exit 2; }
[ -d "$bodies" ] || { echo "no bodies dir $bodies" >&2; exit 2; }
[ -n "${REPLAY_LLM_PROVIDER:-}" ] && [ -n "${REPLAY_LLM_MODEL:-}" ] || { echo "set REPLAY_LLM_PROVIDER and REPLAY_LLM_MODEL" >&2; exit 2; }
command -v jq >/dev/null || { echo "jq is needed" >&2; exit 2; }
project=${REPLAY_PROJECT:-bs-replay-texts}
[ "$project" != backsight ] || { echo "REPLAY_PROJECT=backsight would be the machine's own install" >&2; exit 2; }
port=$(slot_port 28650 "${REPLAY_PORT:-}")
arms=()
for a in "$@"; do
  case "$a" in
    *=*) [ -x "${a#*=}" ] || { echo "arm ${a%%=*}: ${a#*=} is not an executable" >&2; exit 2; } ;;
    *) echo "arm '$a': want <name>=<binary>" >&2; exit 2 ;;
  esac
  arms+=("$a")
done

umask 077
mkdir -p "$work/out"
base=$work/home
cleanup() {
  if [ "${KEEP:-}" != 1 ]; then
    if [ -f "$base/data/server/compose.yaml" ]; then
      docker compose -p "$project" -f "$base/data/server/compose.yaml" --env-file "$base/data/server/.env" down -v >/dev/null 2>&1 || true
    fi
    rm -rf "$work/home" "$work/arms"
  fi
}
trap cleanup EXIT

# The stack: rendered by the first arm's binary, the key from stdin.
first=${arms[0]#*=}
mkdir -p "$base/config"
cat > "$base/config/config.toml" <<TOML
schema_version = 1
[server]
url = "http://127.0.0.1:$port"
bank = "replay"
ui_port = $((port + 1111))
compose_dir = "$base/data/server"
project = "$project"
[llm]
provider = "$REPLAY_LLM_PROVIDER"
model = "$REPLAY_LLM_MODEL"
TOML
BACKSIGHT_HOME=$base "$first" secret set llm_api_key >/dev/null
for name in api_key ui_key db_password; do
  openssl rand -hex 24 | BACKSIGHT_HOME=$base "$first" secret set "$name" >/dev/null
done
BACKSIGHT_HOME=$base "$first" server render >/dev/null
if [ -n "${REPLAY_SERVER_ENV:-}" ]; then
  grep -E '^HINDSIGHT_API_[A-Z_]+=' "$REPLAY_SERVER_ENV" >> "$base/data/server/.env"
fi
docker compose -p "$project" -f "$base/data/server/compose.yaml" --env-file "$base/data/server/.env" up -d --quiet-pull
for _ in $(seq 1 120); do
  curl -fsS "http://127.0.0.1:$port/health" >/dev/null 2>&1 && break
  sleep 5
done
curl -fsS "http://127.0.0.1:$port/health" >/dev/null
key=$(sed -n "s/^api_key = ['\"]\(.*\)['\"]$/\1/p" "$base/config/secrets.toml")
[ -n "$key" ] || { echo "no api_key in the scratch secrets" >&2; exit 1; }
# api <method> <path> [curl args]: the scratch server's API; the scratch key
# goes in a header read from a 0600 file, not in an argument.
printf 'Authorization: Bearer %s\n' "$key" > "$work/home/auth-header"
api() {
  local m=$1 p=$2
  shift 2
  curl -fsS -X "$m" -H @"$work/home/auth-header" -H 'Content-Type: application/json' "http://127.0.0.1:$port$p" "$@"
}

# Sessions oldest first, by their earliest item.
mapfile -t sessions < <(for f in "$bodies"/*.json; do
  printf '%s\t%s\n' "$(jq -r '[.items[].timestamp] | min' "$f")" "$f"
done | sort | cut -f2)
[ "${#sessions[@]}" -gt 0 ] || { echo "no bodies in $bodies" >&2; exit 2; }

# idle <bank>: waits until the bank has no pending or running operation
# and nothing left to consolidate (at most 2 h a session). The operations
# list, not /stats' counters: those are cached and read 0 right after a
# send.
idle() {
  local busy
  for _ in $(seq 1 720); do
    sleep 10
    busy=0
    for st in pending processing; do
      busy=$((busy + $(api GET "/v1/default/banks/$1/operations?status=$st&limit=1" | jq '.total // 0')))
    done
    if [ "$busy" = 0 ]; then
      busy=$(api GET "/v1/default/banks/$1/stats?refresh=true" | jq '.pending_consolidation // 0')
      [ "$busy" != 0 ] || return 0
    fi
  done
  echo "$1: still busy after 2 h" >&2
  return 1
}

# dump <bank> <type> <file>: every memory of one type, paged.
dump() {
  local off=0 page n
  echo '[]' > "$3"
  while :; do
    page=$(api GET "/v1/default/banks/$1/memories/list?type=$2&limit=1000&offset=$off")
    jq -s '.[0] + [.[1].items[] | {id, fact_type, text, date, mentioned_at, occurred_start, tags, source_memory_ids, document_id, proof_count}]' "$3" - <<<"$page" > "$3.new"
    mv "$3.new" "$3"
    n=$(jq '.items | length' <<<"$page")
    [ "$n" -eq 1000 ] || break
    off=$((off + 1000))
  done
}

# arm <name> <binary>: the arm's bank, its template, the sessions, the dump.
arm() {
  local name=$1 bin=$2 bank=replay-$1 h=$work/arms/$1 out=$work/out/$1 i=0
  mkdir -p "$h/config" "$out"
  sed "s/^bank = .*/bank = \"$bank\"/" "$base/config/config.toml" > "$h/config/config.toml"
  cp "$base/config/secrets.toml" "$h/config/secrets.toml"
  BACKSIGHT_HOME=$h "$bin" bank apply >/dev/null
  for f in "${sessions[@]}"; do
    i=$((i + 1))
    api POST "/v1/default/banks/$bank/memories" --data-binary @"$f" >/dev/null
    idle "$bank"
    echo "$name: session $i/${#sessions[@]} done ($(basename "$f" .json))" >&2
  done
  dump "$bank" world "$out/world.json"
  dump "$bank" experience "$out/experience.json"
  jq -s 'add' "$out/world.json" "$out/experience.json" > "$out/facts.json"
  rm -f "$out/world.json" "$out/experience.json"
  dump "$bank" observation "$out/observations.json"
  api GET "/v1/default/banks/$bank/stats?refresh=true" > "$out/stats.json"
  for op in retain consolidation; do
    api GET "/v1/default/banks/$bank/llm-requests/stats?period=30d&operation=$op" |
      jq --arg op "$op" '{($op): ([.buckets[].tokens] | {input: (map(.input // 0) | add // 0), output: (map(.output // 0) | add // 0), cached: (map(.cached // 0) | add // 0)})}'
  done | jq -s 'add' > "$out/tokens.json"
}

pids=()
for a in "${arms[@]}"; do
  arm "${a%%=*}" "${a#*=}" &
  pids+=("$!")
done
failed=0
for p in "${pids[@]}"; do wait "$p" || failed=1; done
[ "$failed" = 0 ] || { echo "an arm failed" >&2; exit 1; }

printf '%-10s %5s %6s %6s %6s %8s %10s %6s %10s %10s %10s %10s\n' arm docs failed facts obs obs/fact state-only plans ret.in ret.out cons.in cons.out
for a in "${arms[@]}"; do
  out=$work/out/${a%%=*}
  jq -r --arg arm "${a%%=*}" --slurpfile f "$out/facts.json" --slurpfile t "$out/tokens.json" --slurpfile s "$out/stats.json" '
    ($f[0] | map({key: .id, value: [.tags[]? | select(startswith("kind:")) | ltrimstr("kind:")]}) | from_entries) as $kinds
    | ($f[0] | length) as $nf | length as $no
    | (map([.source_memory_ids[]? | $kinds[.] // empty] | add // [] | unique) | map(select(. == ["state"])) | length) as $so
    | ($f[0] | map(select(any(.tags[]?; . == "kind:plan"))) | length) as $np
    | [$arm, ($s[0].total_documents // 0), ($s[0].failed_operations // 0), $nf, $no, (if $nf > 0 then ($no / $nf * 100 | round) / 100 else 0 end),
       (if $no > 0 then ($so / $no * 1000 | round) / 10 else 0 end | tostring) + "%", $np,
       $t[0].retain.input, $t[0].retain.output, $t[0].consolidation.input, $t[0].consolidation.output]
    | @tsv' "$out/observations.json"
done | while IFS=$'\t' read -r n d x f o r s p ri ro ci co; do
  printf '%-10s %5s %6s %6s %6s %8s %10s %6s %10s %10s %10s %10s\n' "$n" "$d" "$x" "$f" "$o" "$r" "$s" "$p" "$ri" "$ro" "$ci" "$co"
done
