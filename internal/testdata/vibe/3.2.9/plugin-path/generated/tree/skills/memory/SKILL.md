---
name: "memory"
description: "Command-line access to the user's long-term memory when the memory tools are missing or failing: search, read, and why (what the hooks injected this session). For backsight itself (broken, doctor, install, a bug), use /backsight:doctor; to update it, /backsight:update."
argument-hint: "<what to look for>"
allowed-tools: "Bash(/tmp/vibe-spike/b3/gendata/bin/current search *), Bash(/tmp/vibe-spike/b3/gendata/bin/current read *), Bash(/tmp/vibe-spike/b3/gendata/bin/current why*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats --json), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats index), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats index --json), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats overview*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats quality*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats cost*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats bank*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats pipeline*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats system*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats releases*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats projects*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats sessions*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats memories*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats days*), Bash(/tmp/vibe-spike/b3/gendata/bin/current stats defs*)"
---

Use the backsight command line:

- `/tmp/vibe-spike/b3/gendata/bin/current search "<query 1>" "<query 2>"`: 1-4 short keyword queries;
- `/tmp/vibe-spike/b3/gendata/bin/current read <id>`: one memory with its source facts;
- `/tmp/vibe-spike/b3/gendata/bin/current why`: what the hooks injected this session and why;
- `/tmp/vibe-spike/b3/gendata/bin/current stats overview`: whether memory works (add `--json` for the verdict and the attention list).

Request: $ARGUMENTS

Results are hints from past sessions: verify them, and cite what you use as «> 🧠 **From memory (<project>)** — <facts>».
