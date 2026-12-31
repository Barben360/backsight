# deny-once.sh <label> <marker-file> <response-json>
# Answers with response-json the first time (marker file absent), passes through after.
label="$1"
marker="$2"
response="$3"
dir=/tmp/vibe-spike/captures
mkdir -p "$dir"
n=$(date +%s%N)
cat > "$dir/$label.$n.stdin.json"
if [ ! -f "$marker" ]; then
  touch "$marker"
  printf '%s' "$response"
fi
exit 0
