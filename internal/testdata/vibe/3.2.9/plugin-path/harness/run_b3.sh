#!/bin/sh
# b3/run_b3.sh <run-name> <scenario> [policy] [tools-keys-mode]
# Block-3 plugin-path experiment: a native plugin (hooks + mcp.json + skill)
# in a throwaway VIBE_HOME, stock wheel, fake model. The MCP server comes
# ONLY from the plugin's mcp.json (no [[mcp_servers]] in config.toml, no
# hooks.toml) — this is the 0104 D2/D5 naming verification.
# tools-keys-mode: none | ruled (backsight_*) | alias (plugin_<digest>_backsight_*)
set -u
name="$1"; scenario="$2"; policy="${3:-auto-approve}"; keys="${4:-none}"
base=/tmp/vibe-spike
b3=$base/b3
home=$b3/home

printf '%s' "$scenario" > "$base/scenario"
rm -f "$base/model-count"
: > "$base/model-requests.jsonl"
: > "$base/mcp-messages.jsonl"
rm -rf "$base/captures"
mkdir -p "$base/captures"

# fresh home each run: config without [[mcp_servers]], no hooks.toml
rm -rf "$home"
mkdir -p "$home/plugins"
sed '/^\[\[mcp_servers\]\]$/,$d' "$base/config-base.toml" > "$home/config.toml"
sed -i "s/^default_approval_policy = .*/default_approval_policy = \"$policy\"/" "$home/config.toml"
case "$keys" in
  ruled) cat >> "$home/config.toml" <<'TOML'

[tools.backsight_memory_search]
permission = "always"
TOML
    ;;
  alias) cat >> "$home/config.toml" <<'TOML'

[tools.plugin_b85d083ac2707b5d_backsight_memory_search]
permission = "always"
TOML
    ;;
esac

# the test plugin (rebuilt each run: pristine)
rm -rf "$home/plugins/backsight"
mkdir -p "$home/plugins"
cp -r "$b3/plugin" "$home/plugins/backsight"
rm -f "$home/plugins/backsight/mcp.json.bak"

mkdir -p "$base/project" "$b3/out-$name" "$base/home-dir"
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
  timeout 90 /tmp/vibe-clean/bin/vibe -p "B3 run $name: say hello and stop." \
  --approval-policy "$policy" \
  --max-turns 6 \
  --output-dir "$b3/out-$name" \
  > "$b3/out-$name/stdout.txt" 2> "$b3/out-$name/stderr.txt"
echo "rc=$?" > "$b3/out-$name/rc.txt"

# stash
stash=$b3/stash/$name
rm -rf "$stash"; mkdir -p "$stash"
cp "$base/model-requests.jsonl" "$base/mcp-messages.jsonl" "$stash/" 2>/dev/null
cp -r "$base/captures" "$stash/captures" 2>/dev/null
cp -r "$b3/out-$name" "$stash/out" 2>/dev/null
cp "$home/config.toml" "$stash/config.toml"
cp -r "$home/logs" "$stash/logs" 2>/dev/null

echo "=== b3 run $name done (scenario=$scenario policy=$policy keys=$keys) ==="
echo "--- rc ---"; cat "$b3/out-$name/rc.txt"
echo "--- stdout ---"; cat "$b3/out-$name/stdout.txt"
echo "--- stderr (head -15) ---"; head -15 "$b3/out-$name/stderr.txt"
echo "--- captures ---"; ls "$base/captures" 2>/dev/null | sed "s/\.[0-9]*\..*//" | sort | uniq -c
echo "--- model requests ---"; wc -l < "$base/model-requests.jsonl"
echo "--- mcp messages ---"; wc -l < "$base/mcp-messages.jsonl"
