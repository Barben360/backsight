#!/usr/bin/env bash
# Runs a real Mistral Vibe against a development build of backsight, inside
# a container, with a deterministic fake model and a scratch memory server
# (Mistral Vibe epic, issue 511; CI reuses it). Nothing touches the host's
# ~/.vibe or backsight: VIBE_HOME and BACKSIGHT_HOME live in the container
# and die with it.
#
#   scripts/vibe/run.sh [api port]
#
# HARNESS_CMD runs a command in the prepared container instead of the
# default shell, e.g. HARNESS_CMD=/opt/harness/chain.sh (CI's vibe-chain
# job) or HARNESS_CMD=bash for a shell. The memory stack is Hindsight with
# its mock LLM, as scripts/sandbox.sh starts it, on port 28900 +
# BACKSIGHT_CI_SLOT x 10 (scripts/ports.sh); VIBE_PROJECT names its Compose
# project (default bs-vibe, bs-vibe-s<n> for a CI slot; never backsight).
# The Vibe container sits on an internal network with the server alone, so
# nothing it runs reaches the internet (without a server: no network at
# all). KEEP=1 leaves the stack and the work directory. NO_SERVER=1 skips
# the stack: the hooks then run with the server unreachable.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
# shellcheck source=scripts/ports.sh
. "$root/scripts/ports.sh"
# shellcheck source=scripts/hf-cache.sh
. "$root/scripts/hf-cache.sh"
port=$(slot_port 28900 "${1:-}")
# One project (and container) per CI slot, so two slots run side by side.
project=${VIBE_PROJECT:-bs-vibe${BACKSIGHT_CI_SLOT:+-s$BACKSIGHT_CI_SLOT}}
[ "$project" != backsight ] || { echo "VIBE_PROJECT=backsight would be the machine's own install" >&2; exit 2; }
net=${project}-offline
# The image is named after its Dockerfile: a changed one is rebuilt.
image=${VIBE_IMAGE:-bs-vibe-test:$(sha256sum "$here/Dockerfile" | cut -c1-12)}
work=$(mktemp -d)
out=${OUT:-$work/out}
mkdir -p "$out" "$work/in" "$work/bin"
export BACKSIGHT_HOME=$work/in/backsight
# compose …: the scratch stack's project, never the machine's own.
compose() { docker compose -p "$project" -f "$BACKSIGHT_HOME/data/server/compose.yaml" --env-file "$BACKSIGHT_HOME/data/server/.env" "$@"; }
# hindsight: the server's container, as Compose names it.
hindsight() { compose ps -q hindsight; }
cleanup() {
  if [ "${KEEP:-}" != 1 ]; then
    if [ -f "$BACKSIGHT_HOME/data/server/compose.yaml" ]; then
      docker network disconnect -f "$net" "$(hindsight)" >/dev/null 2>&1 || true
      docker network rm "$net" >/dev/null 2>&1 || true
      compose down -v >/dev/null 2>&1 || true
    fi
    [ -n "${OUT:-}" ] || cp -r "$out" "${work}.out" 2>/dev/null || true
    rm -rf "$work"
  fi
}
trap cleanup EXIT

# The builds the container runs, static so the image needs no Go.
# backsight-next: the same code under another version, an update for the
# chain's update step.
(cd "$root" && CGO_ENABLED=0 go build -o "$work/bin/backsight" ./cmd/backsight &&
  CGO_ENABLED=0 go build -ldflags "-X github.com/Barben360/backsight/internal/buildinfo.Version=0.0.1-next" -o "$work/bin/backsight-next" ./cmd/backsight)
docker image inspect "$image" >/dev/null 2>&1 || docker build -q -t "$image" "$here" >/dev/null

network=(--network none)
if [ "${NO_SERVER:-}" != 1 ]; then
  bin=$work/bin/backsight
  mkdir -p "$BACKSIGHT_HOME/config"
  cat > "$BACKSIGHT_HOME/config/config.toml" <<TOML
schema_version = 1
[server]
url = "http://127.0.0.1:$port"
bank = "vibe"
project = "$project"
ui_port = $((port + 1111))
compose_dir = "$BACKSIGHT_HOME/data/server"
[llm]
provider = "mock"
model = "mock-model"
TOML
  printf 'sandbox-not-a-key\n' | "$bin" secret set llm_api_key >/dev/null
  for name in api_key ui_key db_password; do
    openssl rand -hex 24 | "$bin" secret set "$name" >/dev/null
  done
  "$bin" server render >/dev/null
  hfc_seed "$project"
  compose up -d --quiet-pull
  for _ in $(seq 1 120); do
    curl -fsS "http://127.0.0.1:$port/health" >/dev/null 2>&1 && break
    sleep 5
  done
  curl -fsS "http://127.0.0.1:$port/health" >/dev/null
  hfc_save "$project"
  "$bin" bank apply >/dev/null
  # An internal network (no route out) holds the Vibe container and the
  # server, reached by its service name: the chain runs offline, and the
  # host's own ports stay out of its reach. Hindsight keeps its Compose
  # network too, which it needs to fetch its models at the first start.
  docker network create --internal "$net" >/dev/null
  docker network connect --alias hindsight "$net" "$(hindsight)"
  network=(--network "$net" -e "BS_SERVER_URL=http://hindsight:8888")
fi

# DEFAULT_HOME=1: no BACKSIGHT_HOME in the container — backsight resolves
# its default home from the HOME Vibe forwards, and the plugin's mcp.json
# carries no env literal (block 10, scripts/vibe/default_home.sh).
bs_home=(-e BACKSIGHT_HOME=/home/tester/backsight)
if [ "${DEFAULT_HOME:-}" = 1 ]; then
  bs_home=(-e DEFAULT_HOME=1)
fi

tty=()
cmd=(bash)
if [ -n "${HARNESS_CMD:-}" ]; then
  read -r -a cmd <<< "$HARNESS_CMD"
  [ ! -t 0 ] || tty=(-it)
fi
echo "vibe harness: work $work, output $out" >&2
docker run --rm --name "${project}-vibe" "${tty[@]}" "${network[@]}" \
  -v "$work/bin:/opt/bs-build:ro" \
  -v "$here:/opt/harness:ro" \
  -v "$work/in:/opt/in:ro" \
  -v "$out:/out" \
  --user "$(id -u):$(id -g)" \
  -e HOME=/home/tester -e VIBE_HOME=/home/tester/.vibe "${bs_home[@]}" \
  -e FAKE_API_KEY=dummy -e MISTRAL_API_KEY=dummy \
  -e VIBE_TEST_DISABLE_KEYRING=1 -e VIBE_AUTH_MECHANISM=api_key \
  "$image" /opt/harness/prepare.sh "${cmd[@]}"
