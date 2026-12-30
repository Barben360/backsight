#!/bin/sh
# b4 experiment A2: answer with N numbered 100-char lines of additional_context
# (the cap ladder; run_b4.sh variant hugen-<n>). stdout is 102*N + 50 bytes
# (newlines escape to \n in the JSON), so N=9800 gives 999,650 bytes — just
# under Vibe's 1,000,000-byte hook stdout cap — and N=9900 gives 1,009,850,
# over it. Usage: huge_context_n.sh <event-tag> <lines>
tag="$1"
n="$2"
python3 - "$tag" "$n" <<'PY'
import json, sys
tag = sys.argv[1]
n = int(sys.argv[2])
lines = []
for i in range(n):
    head = "LINE %s %06d " % (tag, i)
    lines.append(head + "x" * (100 - len(head)))
text = "\n".join(lines)
ans = {"hook_specific_output": {"additional_context": text}}
sys.stdout.write(json.dumps(ans))
PY
