---
name: "memory-retro"
description: "End-of-project retrospective into the user's long-term memory: the decisions, pitfalls, conventions and lessons of the work just finished. Use when the user says retro, rétrospective, post-mortem, wrap up, capitalise, or a project or milestone ends."
allowed-tools: "Bash(git log --oneline -15), Bash(git branch --show-current), Bash(/tmp/vibe-spike/b3/gendata/bin/current why*), Bash(true)"
---

Recent history of this project:

!`git log --oneline -15 || true`

Branch: !`git branch --show-current || true`

1. Find what the memory already holds. From the history above and this session, derive 2-4 topics (a feature, a component, a problem); for each, one `memory_search` written as topic + intent word ("billing retries decision"). Do not search bare kind words.
2. List the durable items a future session would need: decisions and their reasons, root causes, conventions, infrastructure facts, the project's state, lessons, plus the alternatives rejected with their reason (kind decision) and the questions left open (kind state, dated). Drop what the memory already holds, and anything not settled.
3. Feedback: which memory recalled during this work proved wrong or stale? `/tmp/vibe-spike/b3/gendata/bin/current why` lists what the hooks injected (or use the /backsight:memory skill). For each, store a correction that names the old claim in its own words.
4. Store each remaining item with `memory_store`, one fact per call, at most 10 in all, in English with absolute dates; a user-wide convention with project "transverse", the rest in the current project.
5. Promote (report only): list the stored conventions and corrections that are user-wide or must never break, and propose moving each into the project's CLAUDE.md, a `.claude/rules` file or a hook. The user approves each one; never edit those files without that approval.
Finish with «> 🧠📚 **Retro (<project>)** — <n> saved, <n> corrected, <n> to promote», then the lines the stores returned and what you propose to promote.
