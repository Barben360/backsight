#!/bin/sh
# b6/run_b6_resume.sh — record a resume pair: run 1 starts a session under a
# fixed id, run 2 resumes it with a second prompt; the same folder must gain
# the second turn (block 6, issue #508: resume is one document).
# Paths are the spike machine's (/tmp/vibe-spike, stock venv /tmp/vibe-clean).
set -u
base=/tmp/vibe-spike
b6=$base/b6
home=$b6/home
sid=b6e50000-0000-4000-8000-000000000006

printf '%s' "basic" > "$base/scenario"
rm -f "$base/model-count"
: > "$base/model-requests.jsonl"

chmod -R u+w "$home" 2>/dev/null
rm -rf "$home"
mkdir -p "$home"
sed '/^\[\[mcp_servers\]\]$/,$d' "$base/config-base.toml" > "$home/config.toml"
sed -i 's/^default_approval_policy = .*/default_approval_policy = "auto-approve"/' "$home/config.toml"

mkdir -p "$base/project" "$b6/out-b6-resume-1" "$b6/out-b6-resume-2" "$base/home-dir"
cd "$base/project"

run() {
  out="$1"; shift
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
    timeout 120 /tmp/vibe-clean/bin/vibe "$@" \
    > "$out/stdout.txt" 2> "$out/stderr.txt"
  echo "rc=$?" > "$out/rc.txt"
}

echo "--- run 1 (new session under fixed id) ---"
run "$b6/out-b6-resume-1" -p "B6 run b6-resume: first prompt, say hello and stop." \
  --session-id "$sid" --approval-policy auto-approve --max-turns 8 \
  --output-dir "$b6/out-b6-resume-1"
cat "$b6/out-b6-resume-1/rc.txt"

echo "--- run 2 (resume the same id, second prompt) ---"
run "$b6/out-b6-resume-2" --resume "$sid" -p "B6 run b6-resume: second prompt, say hello and stop." \
  --approval-policy auto-approve --max-turns 8 \
  --output-dir "$b6/out-b6-resume-2"
cat "$b6/out-b6-resume-2/rc.txt"

stash=$b6/stash/b6-resume
chmod -R u+w "$stash" 2>/dev/null
rm -rf "$stash"; mkdir -p "$stash"
cp "$base/model-requests.jsonl" "$stash/" 2>/dev/null
cp -r "$b6/out-b6-resume-1" "$stash/out-1" 2>/dev/null
cp -r "$b6/out-b6-resume-2" "$stash/out-2" 2>/dev/null
cp "$home/config.toml" "$stash/" 2>/dev/null
cp -r "$home/logs" "$stash/logs" 2>/dev/null

echo "=== sessions in home (want exactly one) ==="
ls "$home/logs/session/unified/" 2>/dev/null
echo "=== run 1 stdout ==="; head -3 "$b6/out-b6-resume-1/stdout.txt"
echo "=== run 2 stdout ==="; head -3 "$b6/out-b6-resume-2/stdout.txt"
