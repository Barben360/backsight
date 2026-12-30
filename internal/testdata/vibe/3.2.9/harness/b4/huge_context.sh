#!/bin/sh
# b4 experiment A: answer a hook with a huge additional_context.
# 2000 numbered lines of exactly 100 chars = 200,000 bytes + newlines.
# Usage: huge_context.sh <event-tag>
tag="$1"
python3 - "$tag" <<'PY'
import json, sys
tag = sys.argv[1]
lines = []
for i in range(2000):
    head = "LINE %s %06d " % (tag, i)
    lines.append(head + "x" * (100 - len(head)))
text = "\n".join(lines)
ans = {"hook_specific_output": {"additional_context": text}}
sys.stdout.write(json.dumps(ans))
PY
