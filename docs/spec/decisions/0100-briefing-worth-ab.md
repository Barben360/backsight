# 0100 — Briefing: measure what the page is worth, with an opt-in A/B against the list by date

- **Date**: 2026-12-10
- **Status**: accepted for the measurement (§1 to §5); the ruling on the default (§6) is taken on the data, after the run
- **Decided by**: issue https://github.com/Barben360/backsight/issues/402 (found on 2026-12-08 in a read-only study of two installs, "A" the author's and "B" a heavier one; counts and rates only)
- **Amends**: 0083 §C8 and SPEC §9 (a briefing page's show settled with its session's first turn); SPEC A.4 (`briefing`, `briefing_outcome`) and A.3 (the journal's kinds); 0060 and SPEC A.1 (`recall.briefing` gains an opt-in A/B). 0095 §3 (no refresh on demand) stands.

## Context
- **Cost.** Since the 6 h refresh floor, page rewrites are 17 % of the server's LLM cost on A (about 3 USD a month) and 13 % of input tokens on B (791 requests in 30 days for 209 pages read).
- **Use is not measured.** The page was credited once in 202 shows on A, never in 209 on B, but the credit could not see it: the page's show settled with its session's first turn (a credit of `page` in turn 5 found it settled and counted nowhere), it is never a confident miss, the end-of-turn check never asks about a page alone, and `briefing_outcome` was defined but never emitted (0 rows on both installs).
- **By hand, on A**: in 15 sampled sessions no first reply relied on the page; in 14 sessions whose first turn reused a reference the page held, 12 had read it from a tool result first. The first turn searched the memory in 85 of 116 sessions anyway.
- **Its rules are cut**: "In force" comes last and falls to the 1,600-character cut: its heading gone in 31 of 116 pages, present without a rule in 25: 48 % of pages deliver no rule.
- The list by date (`recall.briefing = "recent"`, no LLM) had too few sessions to compare (A: 18 items shown, 3 used).

## Decision

### 1. A page's show settles at the end of its session
- A show of a briefing page (an id starting `backsight-brief-`, on the `briefing` path at SessionStart or after a compaction) settles once its **session is over**: the session's latest journal line is at least 2 hours old (the same bound as a turn that never ended, `feedback.OpenTurnLimit`), and the show at least 30 minutes old as before. A used or confirmed credit of the page in any turn of the session attaches to it.
- Unchanged: the page is **never a confident miss** (the `briefing` path never is); the **end-of-turn check never asks about a page alone** (it holds no turn; when the first turn showed other memories, the page is still listed with them, as before). An uncredited page settles `shown` when the main agent declared anything in the session after it (a `memory_credit` call, any verdict), else `unknown`.
- The memories the briefing lists keep settling with their turn: they are memories whose counts recall weighs, and moving them would move the boost. Their use over the whole session is counted by §3 instead.
- Cost: a page's ledger count lands up to 2 hours after its session's last line instead of after its first turn. A credit after that (a session resumed hours later) counts nowhere, as any late credit.

### 2. The briefing is journaled, and the settle remembers it
- SessionStart `startup`, when it gave a briefing (the server answered) and the journal is on, journals one `briefing` line: `source` (`model|observations|raw|empty`), `arm` (§4, absent when the A/B is off and for an excluded project), `in_force` and `rules` (§3, only for a page). Ids and enums only, like every journal line.
- `jobs tick`'s settle reports each session whose `briefing` line it holds (its last 62 days) once the session is over (§1's bound), and journals those sessions in its `settle` line (`briefed[]`), so that each is reported once. The line is written before the telemetry: a crash between the two loses that session's outcome, it never counts it twice (a failed fold or export loses nothing). A session started before this change has no `briefing` line and is never reported.

### 3. `briefing_outcome` is emitted when a session settles
An outcome is **closed at the session's first 2 hours without a journal line**: a session resumed later goes on uncounted (its later credits and turns are not added, and it is not reported again).

One telemetry event per session reported (§2), under that session and its project: `source`, `arm`; `page` (a page was shown), `page_credited` (a used or confirmed credit attached to a show of it, in any turn), `page_turn` (the turn number of the first such credit); `items` (the memories the briefing listed, the page's Recent ones included, each once) and `used_ids[]` (those of them **whose briefing show a used or confirmed credit attached to**, any turn); `turns` (typed turns), `used` (memories the session credited used or confirmed, every path, each once, pages left out); `first_searched` (the main agent's first typed turn has a `memory_search` with results in the journal); `in_force`, `rules`. The `briefing` event at SessionStart carries `arm`, `in_force` and `rules` too.

**Which show a credit belongs to**: the settle's own rule (`feedback.Decide`, the same code): the latest earlier show of that memory in the session not yet credited. A listed memory shown again by a search or under a prompt, then credited, is a credit of the search or the prompt, not of the briefing. One difference: a show the tick settled in the meantime still takes its credit here. Otherwise a listed memory credited in a later turn would count or not by when the 15-minute tick ran, while the page, which waits for the session's end, always would.

**In force** (§3 of the issue): `in_force` is `kept` (every rule the page wrote fit), `cut` (some were cut, or its only one was clipped), `dropped` (the page wrote rules and none fit), `none` (the page wrote none); `rules` is how many it kept. Recorded for a page only (`source` `model`).

### 4. An opt-in A/B: `recall.briefing_ab`
- `recall.briefing_ab` (default `false`). On, each session draws its briefing, `model` or `recent`, for that session only: the first byte of SHA-256(`backsight briefing ab` NUL session id), even → `model`, odd → `recent`. A pure function of the session id: no state file, no network call, the same draw at a compaction; about even over many sessions. It replaces `recall.briefing` for the session (startup and compaction); the `model` arm behaves exactly as `briefing = "model"` (page read, created when missing, its fallback), the `recent` arm exactly as `briefing = "recent"` (no page read or created).
- While it is on, the pages are kept and reconciled as with `model` (`jobs tick` deletes them only when the briefing is `recent` and the A/B off; doctor checks their trigger).
- An **excluded project's** session gets the list whatever the draw, so it has **no arm** and is counted outside the A/B.
- On with `recall.briefing = "recent"`, it creates the pages of the projects whose sessions draw `model`, and the server's LLM rewrites them after each consolidation (at most once per `recall.briefing_refresh_interval` and project) for the whole run. `stats briefing` and `docs/configuration.md` say so. With `feedback.enabled = false` nothing is recorded: `stats briefing` and doctor (`feedback-journal`, a warning) say so.
- Off, nothing changes: no draw, the same calls, the same injected text, byte for byte. The `arm` field is absent.
- Run it for 28 days, then rule (§6).
- Rollback: an older backsight refuses a `config.toml` with a key it does not know, so remove `briefing_ab` before installing one. `update apply`'s own rollback puts back the `config.toml` from before the update, and backsight never writes this key.

### 5. Read it: `backsight stats briefing`
`backsight stats briefing [--days N | --since … --until …]` (default 28 days; `--json` adds `data`, nothing removed elsewhere) reads the `briefing_outcome` events of the window and shows, per arm (and the sessions outside the A/B apart): sessions, sessions whose briefing was used (the page credited or a listed memory used), those with nothing to show, those really given a page, the page credited, listed memories shown and used, memories used per typed turn, the share of sessions whose first typed turn searched, In force kept, cut, dropped or none (pages), and the comparison of §6, or what it still needs (`--json`: `comparison` is null and `too_early` holds the sessions still needed, else the reverse; `briefing_ab` and `feedback_enabled` are the settings).

### 6. The rule, fixed before the data
- **Primary metric**: the share of an arm's sessions whose briefing was used: `page_credited` or a non-empty `used_ids`, so a credit that belongs to the briefing's own show (§3).
- **Every session with an arm is compared, in the arm it drew** (intention to treat). A page arm session served the list because its project had no page yet stays in the page arm: that is what the setting does on a new project, and moving it would leave the page arm with the older, busier projects only. An empty briefing, page or list, counts as not used in both arms. Leaving it out would not be neutral: a project with a page but nothing to list is empty in the list arm only, so dropping empty briefings drops sessions from one arm and not the other. Counting all of them needs no knowledge of what the other arm would have served. Its cost is power, not bias: sessions that could use nothing bring both shares down alike. `stats briefing` prints how many page arm sessions really got a page, to read the result with.
- **Enough data, else no ruling**: at least 100 sessions in each arm, and, both arms together, at least 10 that used their briefing and 10 that did not. Under that the formula below means nothing (it gave 198 points with one session in each arm, 0 when nobody used theirs): `stats briefing` says "too early to tell", the counts and the number still needed, and no difference.
- **Read once, at the end of the run**: 28 days after it was turned on, or, when it is too early then, the first day it no longer is (counts decide that day, never the difference). Reading the rule as the run goes and stopping on the first day the page is ahead would pass a chance difference far more often than the 5 % it is set for. The command can show the comparison before; it rules nothing before.
- **Smallest detectable difference** at the counts reached: δ = (1.96 + 0.84) × √(p̄ (1 − p̄) (1/n_model + 1/n_recent)), p̄ the pooled share (a two-sided test at 5 %, power 80 %).
- **Rule**: the default `recall.briefing` stays `model` only if p_model − p_recent > 0 and ≥ δ. Otherwise the default becomes `recent`: the page costs LLM calls for every project, the list none.
- **Read beside it, not ruling**: memories used per typed turn, the first-turn search share (a page that served would lower it), and In force's delivery on the `model` arm. A ruling against the page on the primary metric but with a clear secondary gain is written up with its numbers before the default moves.
- The ruling and its numbers are posted on the issue; a later decision records it.

## Known limits
- `first_searched` sees only searches that returned something: the journal holds no empty search. Both arms are equally blind to it.
- A search "about process rules" cannot be told from another (no query text is kept): every first-turn search counts.
- Counts are per PC: a session's outcome is emitted by the PC whose journal holds it.
- A session needs `feedback.enabled` (default on) to be reported: the journal is the source.
- A listed memory Claude used from the briefing and that a search or a prompt also showed before the credit counts for that later show: the metric misses some real use of the briefing, in both arms, and more in the arm that lists more. Conversely two credits of such a memory reach back to its briefing show, as in the settle.
- A session whose briefing failed (server down or too slow) has no outcome. The page arm asks for one thing more within the same 5 s, so a slow server could lose slightly more sessions in one arm than in the other.
- A session that goes quiet for 2 hours and resumes is judged on its first part only.
- The arms do not offer the same number of things to credit: the list shows up to 5 memories, the page up to 3 (its Recent) and itself, which the end-of-turn check never asks about alone. The primary metric therefore leans towards the list; the page credited and the listed memories used are shown apart so that the ruling can weigh it.
