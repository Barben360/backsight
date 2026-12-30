---
name: "pause"
description: "Stop backsight from recording this session, or with \"project\" this whole project. Use when the user says pause memory, off the record, don't record this, ne retiens pas, or asks to resume recording."
argument-hint: "[project] [resume]"
allowed-tools: "Bash(/tmp/vibe-spike/b3/gendata/bin/current pause*)"
---

Arguments: $ARGUMENTS

- To pause this session: run `/tmp/vibe-spike/b3/gendata/bin/current pause`.
- To pause this project (its directory goes to privacy.exclude_paths): run `/tmp/vibe-spike/b3/gendata/bin/current pause --project`.
- To resume: the same with `resume` instead of `pause`.

Report the command's one-line output. Pausing stops recording; recall keeps working.
