#!/bin/sh
# Re-record matrix for the block-1 review fixes. Uses stock venv, env -i (via run.sh).
base=/tmp/vibe-spike
use_base() { cp "$base/config-base.toml" "$base/home/config.toml"; }
use_keys() { cp "$base/config-keys.toml" "$base/home/config.toml"; }

# 1. basic — clean session folder + prompt structure
use_base; sh "$base/collect.sh" basic basic auto-approve default
# 2. resume pair from the SAME session
SID=$(cat "$base/stash2/basic/session-id.txt")
mkdir -p "$base/stash2/resume/captures"
cp "$base/stash2/basic/captures/session_start."*".stdin.json" "$base/stash2/resume/captures/" 2>/dev/null
cd "$base/project" && env -i HOME="$base/home-dir" PATH=/usr/local/bin:/usr/bin:/bin LANG=C.UTF-8 TERM=dumb NO_COLOR=1 \
  VIBE_HOME="$base/home" FAKE_API_KEY=dummy MISTRAL_API_KEY=dummy VIBE_TEST_DISABLE_KEYRING=1 VIBE_AUTH_MECHANISM=api_key \
  timeout 60 /tmp/vibe-clean/bin/vibe --resume "$SID" -p "second message after resume" --approval-policy auto-approve --max-turns 4 \
  --output-dir "$base/stash2/resume/out" > /dev/null 2>&1
cp "$base/captures/session_start."*".stdin.json" "$base/stash2/resume/captures/"
echo "$SID" > "$base/stash2/resume/session-id.txt"
cd "$base"
# 3-5. payloads per real tool + failing
use_base
sh "$base/collect.sh" call-search 'call:memory_search' auto-approve default
sh "$base/collect.sh" call-read 'call:memory_read' auto-approve default
sh "$base/collect.sh" call-store 'call:memory_store' auto-approve default
sh "$base/collect.sh" call-credit 'call:memory_credit' auto-approve default
sh "$base/collect.sh" call-failing 'call:failing_tool' auto-approve default
# 6. real session-id injection
use_base; sh "$base/collect.sh" inject-real 'call:memory_search' auto-approve inject-session
# 7. strict-validation denial (field not in strict_tool schema)
use_base; sh "$base/collect.sh" strict-denied 'call:strict_tool' auto-approve strict-inject
# 8. matcher grammar
use_base; sh "$base/collect.sh" matcher 'call:memory_search' auto-approve matcher
# 9. approvals 2x2
use_base; sh "$base/collect.sh" approve-edits-nokeys 'call:memory_search' accept-edits default
use_keys; sh "$base/collect.sh" approve-edits-keys 'call:memory_search' accept-edits default
use_base; sh "$base/collect.sh" approve-auto-nokeys 'call:memory_search' auto-approve default
use_keys; sh "$base/collect.sh" approve-auto-keys 'call:memory_search' auto-approve default
# 10. nousage refusal
use_base; sh "$base/collect.sh" nousage nousage auto-approve default
# 11. context markers
use_base; sh "$base/collect.sh" context basic auto-approve context
# 12-13. denies
use_base; sh "$base/collect.sh" deny-pretool 'call:memory_search' auto-approve deny-pretool
use_base; sh "$base/collect.sh" deny-postagent basic auto-approve deny-postagent
# 14. search discovery
use_base; sh "$base/collect.sh" search search auto-approve default
# 15. process sharing evidence (two consecutive runs)
use_base; sh "$base/collect.sh" share1 'call:memory_search' auto-approve default
use_base; sh "$base/collect.sh" share2 'call:memory_search' auto-approve default
echo "MATRIX DONE"; ls "$base/stash2"
