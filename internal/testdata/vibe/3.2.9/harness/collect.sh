#!/bin/sh
# collect.sh <name> <scenario> [policy] [hooks-variant]
# Runs one scenario and stashes all artifacts under /tmp/vibe-spike/stash2/<name>/
set -u
name="$1"; scenario="$2"; policy="${3:-auto-approve}"; variant="${4:-default}"
base=/tmp/vibe-spike
stash="$base/stash2/$name"
rm -rf "$stash"; mkdir -p "$stash"

VIBE_BIN=/tmp/vibe-clean/bin/vibe sh "$base/run.sh" "$name" "$scenario" "$policy" "$variant" > "$stash/run.log" 2>&1

cp "$base/model-requests.jsonl" "$stash/model-requests.jsonl" 2>/dev/null
cp "$base/mcp-messages.jsonl" "$stash/mcp-messages.jsonl" 2>/dev/null
cp -r "$base/captures" "$stash/captures" 2>/dev/null
cp -r "$base/out-$name" "$stash/out" 2>/dev/null
cp "$base/home/config.toml" "$stash/config.toml" 2>/dev/null
cp "$base/home/hooks.toml" "$stash/hooks.toml" 2>/dev/null

# effective config from export.json (what the run actually used)
python3 - "$stash" <<'PYEOF'
import json, sys, os
stash = sys.argv[1]
p = os.path.join(stash, 'out', 'export.json')
if os.path.exists(p):
    cfg = json.load(open(p)).get('config', {})
    keep = {k: cfg.get(k) for k in ('default_approval_policy', 'tools', 'disabled_tools',
                                    'experimental_local_runtime_session_api', 'active_model',
                                    'mcp_servers', 'enable_mcp') if k in cfg}
    with open(os.path.join(stash, 'effective-config.json'), 'w') as f:
        json.dump(keep, f, indent=1, sort_keys=True)
        f.write('\n')
PYEOF

# session store of the run's own session (from the session_start capture, not "latest")
python3 - "$stash" "$base" <<'PYEOF'
import json, sys, os, glob, shutil
stash, base = sys.argv[1], sys.argv[2]
sid = None
for f in glob.glob(os.path.join(stash, 'captures', 'session_start.*.stdin.json')):
    sid = json.load(open(f)).get('session_id')
    break
if sid:
    src = os.path.join(base, 'home', 'logs', 'session', 'unified', sid)
    dst = os.path.join(stash, 'session')
    if os.path.isdir(src):
        shutil.copytree(src, dst, ignore=shutil.ignore_patterns('*.lock'))
        with open(os.path.join(stash, 'session-id.txt'), 'w') as f:
            f.write(sid + '\n')
PYEOF

cp "$base"/home/logs/mcp-descriptors/unified/v2/*.json "$stash/descriptors.json" 2>/dev/null
echo "stashed $name (session $(cat $stash/session-id.txt 2>/dev/null))"
