#!/bin/sh
# b4/run_b4.sh <name> <scenario> <hooks-variant> [policy]
# Fresh VIBE_HOME, no MCP server, user hooks.toml = b4/hooks-<variant>.toml.
set -u
name="$1"; scenario="$2"; variant="$3"; policy="${4:-auto-approve}"
base=/tmp/vibe-spike
b4=$base/b4
home=$b4/home

printf '%s' "$scenario" > "$base/scenario"
rm -f "$base/model-count"
: > "$base/model-requests.jsonl"
rm -rf "$base/captures"; mkdir -p "$base/captures"

chmod -R u+w "$home" 2>/dev/null
rm -rf "$home"
mkdir -p "$home"
sed '/^\[\[mcp_servers\]\]$/,$d' "$base/config-base.toml" > "$home/config.toml"
sed -i "s/^default_approval_policy = .*/default_approval_policy = \"$policy\"/" "$home/config.toml"
cp "$b4/hooks-$variant.toml" "$home/hooks.toml"

mkdir -p "$base/project" "$b4/out-$name" "$base/home-dir"
cd "$base/project"

env -i \
  HOME="$base/home-dir" \
  PATH=/usr/local/bin:/usr/bin:/bin \
  LANG=C.UTF-8 \
  TERM=dumb \
  NO_COLOR=1 \
  VIBE_HOME="$home" \
  FAKE_API_KEY=dummy \
  MISTRAL_API_KEY=dummy \
  VIBE_TEST_DISABLE_KEYRING=1 \
  VIBE_AUTH_MECHANISM=api_key \
  timeout 120 /tmp/vibe-clean/bin/vibe -p "B4 run $name: say hello and stop." \
  --approval-policy "$policy" \
  --max-turns 8 \
  --output-dir "$b4/out-$name" \
  > "$b4/out-$name/stdout.txt" 2> "$b4/out-$name/stderr.txt"
echo "rc=$?" > "$b4/out-$name/rc.txt"

stash=$b4/stash/$name
chmod -R u+w "$stash" 2>/dev/null
rm -rf "$stash"; mkdir -p "$stash"
cp "$base/model-requests.jsonl" "$stash/" 2>/dev/null
cp -r "$base/captures" "$stash/captures" 2>/dev/null
cp -r "$b4/out-$name" "$stash/out" 2>/dev/null
cp "$home/config.toml" "$home/hooks.toml" "$stash/" 2>/dev/null
cp -r "$home/logs" "$stash/logs" 2>/dev/null

echo "=== b4 run $name done (scenario=$scenario variant=$variant policy=$policy) ==="
echo "--- rc ---"; cat "$b4/out-$name/rc.txt"
echo "--- stdout ---"; head -5 "$b4/out-$name/stdout.txt"
echo "--- stderr (head -8) ---"; head -8 "$b4/out-$name/stderr.txt"
echo "--- model requests ---"; wc -l < "$base/model-requests.jsonl"
echo "--- captures ---"; ls "$base/captures" 2>/dev/null | sed 's/\.[0-9]*\..*//' | sort | uniq -c
