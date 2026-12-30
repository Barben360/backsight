#!/bin/sh
# tap.sh <label> [response-json]
# Records the hook's stdin JSON and environment, then answers.
# Without response-json: outputs nothing (pass through).
label="$1"
response="$2"
dir=/tmp/vibe-spike/captures
mkdir -p "$dir"
n=$(date +%s%N)
cat > "$dir/$label.$n.stdin.json"
env | sort > "$dir/$label.$n.env"
if [ -n "$response" ]; then
  printf '%s' "$response"
fi
exit 0
