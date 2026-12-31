#!/bin/sh
# run_gen.sh <name> <scenario> [policy] — run the GENERATED plugin (real Go
# Install output) in a scratch VIBE_HOME against the fake model.
set -u
name="$1"; scenario="$2"; policy="${3:-auto-approve}"
base=/tmp/vibe-spike
b3=$base/b3
keys="${4:-keys}"
# fresh home each run: the generated plugin copied in, no carried state
home=$b3/genrun-home
chmod -R u+w "$home" 2>/dev/null
rm -rf "$home"
mkdir -p "$home/plugins"
cp -r "$b3/genhome/.vibe/plugins/backsight" "$home/plugins/backsight"

printf '%s' "$scenario" > "$base/scenario"
rm -f "$base/model-count"
: > "$base/model-requests.jsonl"
rm -rf "$base/captures"; mkdir -p "$base/captures"

# config.toml: fake provider, no [[mcp_servers]] (the plugin delivers the
# server), the four approval keys, policy set.
cat > "$home/config.toml" <<TOML
active_model = "fake"
enable_telemetry = false
enable_update_checks = false
enable_model_catalog = false
enable_otel = false
enable_connectors = false
default_approval_policy = "$policy"

[[providers]]
name = "fake"
api_base = "http://127.0.0.1:8899/v1"
api_key_env_var = "FAKE_API_KEY"

[models.fake]
name = "fake-model"
provider = "fake"
alias = "fake"

[tools.backsight_memory_search]
permission = "always"

[tools.backsight_memory_read]
permission = "always"

[tools.backsight_memory_store]
permission = "always"

[tools.backsight_memory_credit]
permission = "always"
TOML
[ "$keys" = "nokeys" ] && sed -i '/^\[tools\.backsight_/,\/^permission = "always"$/d' "$home/config.toml"

mkdir -p "$base/project" "$b3/genout-$name" "$base/home-dir"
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
  timeout 90 /tmp/vibe-clean/bin/vibe -p "GEN run $name: say hello and stop." \
  --approval-policy "$policy" \
  --max-turns 6 \
  --output-dir "$b3/genout-$name" \
  > "$b3/genout-$name/stdout.txt" 2> "$b3/genout-$name/stderr.txt"
echo "rc=$?" > "$b3/genout-$name/rc.txt"

stash=$b3/genstash/$name
rm -rf "$stash"; mkdir -p "$stash"
cp "$base/model-requests.jsonl" "$stash/" 2>/dev/null
cp -r "$b3/genout-$name" "$stash/out" 2>/dev/null
cp "$home/config.toml" "$stash/config.toml"
cp -r "$home/logs" "$stash/logs" 2>/dev/null

echo "=== gen run $name done (scenario=$scenario policy=$policy) ==="
echo "--- rc ---"; cat "$b3/genout-$name/rc.txt"
echo "--- stdout ---"; cat "$b3/genout-$name/stdout.txt"
echo "--- stderr (head -10) ---"; head -10 "$b3/genout-$name/stderr.txt"
echo "--- model requests ---"; wc -l < "$base/model-requests.jsonl"
