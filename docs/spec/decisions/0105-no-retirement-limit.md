# 0105 — No limit on a session's retirements

- **Date**: 2027-01-01
- **Status**: accepted
- **Decided by**: author (2027-01-01: the limit is a problem in very long sessions, the protection is useless, there are backups anyway)
- **Amends**: 0074 block 2 (the guard of at most 3 retirements per session), 0092 (the limit it lists among the guards), SPEC §0, §7, A.1.

## Decision
- `memory_credit` `wrong`/`outdated` retires as many memories as the session reports. `feedback.max_retirements` is removed.
- **Migration**: none. `config.toml` refuses unknown keys, so the removed key is still read, whatever its value, and ignored; `0`, which refused every verdict, no longer does. To turn the verdicts off, `feedback.enabled = false` remains.
- The other guards are unchanged: only memories shown in the session, a correction and evidence, `cross_project_retire`, one project per call, the target project's privacy, and `backsight forget --restore <id>`.

## Why
- A very long session legitimately finds more than 10 wrong or outdated memories, and each refusal past the limit left a wrong memory in recall until the user ran `backsight forget` by hand.
- Verdicts have proved reliable in use, each retirement is reversible, and the bank is backed up daily.
- Accepted: a session acting on hostile text is no longer bounded in how many of the memories shown to it it can retire (the risk 0089 names). Each stays listed by `backsight memory stale` and `backsight stats`, and reversible.
