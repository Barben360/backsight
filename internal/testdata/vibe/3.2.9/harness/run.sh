#!/bin/sh
# run.sh <run-name> <scenario> [approval-policy]
# Runs one headless Vibe session against the fake model with a scratch VIBE_HOME.
# The environment is fully scrubbed (env -i): a hosted machine may export
# VIBE_APP_SERVER_BIN & friends, which would make the nested vibe connect to
# the host's app server instead of running its own bundled runtime.
name="$1"
scenario="$2"
policy="${3:-auto-approve}"
base=/tmp/vibe-spike

printf '%s' "$scenario" > "$base/scenario"
rm -f "$base/model-count"
: > "$base/model-requests.jsonl"
: > "$base/mcp-messages.jsonl"
rm -rf "$base/captures"
mkdir -p "$base/captures"

# per-run approval policy
sed -i "s/^default_approval_policy = .*/default_approval_policy = \"$policy\"/" "$base/home/config.toml"

# hooks variant (4th arg): default | context | deny-pretool | deny-postagent
variant="${4:-default}"
cp "$base/hooks-$variant.toml" "$base/home/hooks.toml"
rm -f "$base/deny-pretool.marker" "$base/deny-postagent.marker"

mkdir -p "$base/project" "$base/out-$name" "$base/home-dir"
cd "$base/project"

env -i \
  HOME="$base/home-dir" \
  PATH=/usr/local/bin:/usr/bin:/bin \
  LANG=C.UTF-8 \
  TERM=dumb \
  NO_COLOR=1 \
  VIBE_HOME="$base/home" \
  FAKE_API_KEY=dummy \
  MISTRAL_API_KEY=dummy \
  VIBE_TEST_DISABLE_KEYRING=1 \
  VIBE_AUTH_MECHANISM=api_key \
  timeout 90 "${VIBE_BIN:-vibe}" -p "Spike run $name: say hello and stop." \
  --approval-policy "$policy" \
  --max-turns 6 \
  --output-dir "$base/out-$name" \
  > "$base/out-$name/stdout.txt" 2> "$base/out-$name/stderr.txt"
echo "rc=$?" > "$base/out-$name/rc.txt"

echo "=== run $name done (scenario=$scenario policy=$policy) ==="
echo "--- stdout ---"; cat "$base/out-$name/stdout.txt"
echo "--- stderr (head) ---"; head -20 "$base/out-$name/stderr.txt"
echo "--- captures ---"; ls "$base/captures" | sed "s/\.[0-9]*\..*//" | sort | uniq -c
echo "--- model requests ---"; wc -l < "$base/model-requests.jsonl"
echo "--- mcp messages ---"; wc -l < "$base/mcp-messages.jsonl"
