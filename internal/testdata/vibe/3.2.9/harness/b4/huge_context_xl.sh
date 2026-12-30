#!/bin/sh
# b4 experiment A2: answer with ~1.2 MB of additional_context (over the 1 MB
# hook stdout cap documented in C15 §3) — 12000 numbered 100-char lines.
tag="$1"
python3 - "$tag" <<'PY'
import json, sys
tag = sys.argv[1]
lines = []
for i in range(12000):
    head = "LINE %s %06d " % (tag, i)
    lines.append(head + "x" * (100 - len(head)))
text = "\n".join(lines)
ans = {"hook_specific_output": {"additional_context": text}}
sys.stdout.write(json.dumps(ans))
PY
