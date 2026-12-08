# 0096 — Memory over time: supersession over decay, contradicted states retired, a briefing that stays true

- **Date**: 2026-12-08
- **Status**: accepted
- **Decided by**: author, epic https://github.com/Barben360/backsight/issues/386 (its recommendations accepted on 2026-12-08), specified in https://github.com/Barben360/backsight/issues/387. A value marked *starting value* is confirmed or changed by the gate its implementing issue runs, and that issue's INDEX row records the value shipped.
- **Amends**: SPEC §19 ("memory decay/pruning and staleness detection" out of v1); 0016 and 0074 on retirement (a stored fact that replaces a shown memory retires it; the states check retires on its own); 0087 "Not done" (a `jobs` step retiring on its own, "merged but in no release" claims, expiry dates); 0059/0060 and 0083 C7 on the briefing (Recent written by the page, one 1,600-character cut); 0083 C6 (the `state` rule); SPEC §4 "Strategies" ("nothing for plans or hypotheses": §8 keeps decided plans as kind `plan`; issue 394 updates that text); 0071 C4 (the date of an observation); CONTRIBUTING.md's deletion rule (a second exception). Fixes drift in SPEC §4 (the Hindsight version, the `state` label).

## Context
A read-only study of the author's install on 2026-12-08 (45 days, 40,012 memories, Hindsight 1.2.0), with rates checked on a second, heavier install (epic 386): backsight handles time by wording alone. Nothing in ranking, storage or the briefing knows what is current.

| What | Measured |
|---|---|
| Ranking | No age term in the client (`internal/recall/recall.go`, `Engine.hit`, `adjust`): reranker score + project boost + feedback boost, rounded to 4 decimals, ties by id. The server's `scores.final` (its recency and proof terms) is discarded. Scores saturate: the top 14 hits of "latest release backsight" score 0.945–0.99996, the top two 0.000001 apart. In 4 of 8 old/new pairs the older memory ranks first. |
| Stale-as-current | 27 of 137 audited memories on time-sensitive topics (20 %, an upper bound). Wording predicts it ("next", "not yet", "is vN", "not pushed"), not age. By kind: state 18/97, convention 12/55, decision 11/67. |
| Durable kinds | 0 of 11 lessons stale; 2 of 20 durable-only memories older than a month. |
| Use by kind and age | Credit per show: convention 19.5 %, lesson 19.4 %, decision 8.9 %, pitfall 5.8 %, state 5.6 %. By age (two installs): < 1 d 12 %/16 %, 1–7 d 15 %/13 %, 1–4 w 11 %/7 %, 4–8 w 4 %/7 %. Reranker score ≥ 0.999: 14 %/5 %; 0.6–0.9: 12 %/14 % (prompts). |
| Prompt top 10 | 39 % useful, 21 % `state` trivia, 10 % near-duplicates, 8 % stale. `state`-only hits are 17 % of the top 10: 52 % trivia, 12 % stale, 25 % useful; mixed `state` + another kind 36 % useful. |
| Open items | `memory states`: 69 "still open" states, 9 contradicted by GitHub (live up to 24 days after the item closed), 2 open, 58 skipped. The closing fact lands as a separate memory with no link back. |
| Briefing | 3 of 3 "Open items" closed weeks before; "In force" cut by the 1,600-character cap; "Recent" stopped 11 days early. Credited 1 in 202 shows (1 in 327 on the second install), against 10–13 % for prompt and search shows. |
| Supersession | `memory_store`'s "Updated" retires nothing (61 of 73 corrections on one install); `replaces` metadata is never read back. |
| Dates | The date shown is `mentioned_at`, moved forward by a repetition (17 of 126 observations 3 days or more after the event); 30 % of observations have no event date (`occurred_start`). |
| Consolidation | 1.37 observations per fact (1.65 on the second install), median 1 source; about 17 % repeat another's claim; `state` is 29 % of observations. |
| Server | At 1.2.0 an observation keeps its old text when a newer fact changes it and the model returns none (fixed in 1.3.1). |

## Decision

### 1. No global recency prior
- Memories never lose rank for their age, in the client or through a server knob backsight sets (`HINDSIGHT_API_RECENCY_ALPHA`, from Hindsight 1.3.0, stays the server's default; backsight does not set it).
- Rules and lessons do not go stale with age: a `convention`, `decision`, `lesson` or `pitfall` is **superseded** (§5), never aged.
- Staleness follows wording and kind: what says "next", "not yet", "is vN", "still open", and the volatile kinds (`state`; `plan` if §8 adds it) are handled by the date shown (§7), the states check (§4), the prompt-recall skip (§3) and the bank texts (§8).
- The drop of use after the first week (above) is not a reason for decay: it flattens after, and the stale share is carried by the volatile kinds, not by the old durable ones.

### 2. The measurement first: a temporal set in the replay gate, kinds kept locally (issue 388)
- **Temporal set**: at least 12 supersession pairs (CI runners self-hosted → hosted, the pull-request merge rule, native-lock overrides, instruction-set version, latest release, Hindsight pin, `cross_project_retire`, bank name, …) and "what is the current X" queries. Fixture facts synthetic or from this public repository, never from a private memory. Run by CI on a seeded bank (the sandbox's pinned Hindsight).
- **Metrics**: `current-first@1` (the memory holding the current value ranks above every superseded one, share of pairs) and `stale-in-top-3` (share of queries with a superseded value in the top 3). Today's ranking on the same seeded bank is the recorded baseline.
- **The gate for a ranking or bank-text change** (§3, §8): current-first@1 above the baseline, stale-in-top-3 not above it, no pair current-first today turned stale-first; and nDCG@3 on the existing replay set (E23/E30 method, the author's install) within the usual margins: point estimate ≥ baseline − 0.02 (0071 C4) and paired 95 % CI lower bound > −0.05 (0054). Once a change ships, CI fails when current-first@1 drops below the value recorded at its merge.
- **Kinds kept locally**: each `shows` item of the feedback journal carries the memory's kinds (the `kind:` tags of the fact, or of an observation's source facts, already returned with `source_facts`); the metrics index stores them (a new index migration); `stats` answers credit rate by kind and the kind of retired memories without a search. A show whose kinds are unknown (facts not asked, or truncated) counts as `unknown`, never as a kind.
- **Retirement records** keep the kind and the show and credit counts the memory had (the ledger zeroes `shown` on retirement today).

### 3. Ranking: the date breaks ties, `state`-only memories stay out of prompt recall (issue 391)
**Date tie-break** (`recall.date_tiebreak`, *starting value* 0.01; `0` off, output byte-identical to today):
1. Merged hits (best per id, as today) are sorted by reranker score. The best unassigned hit opens a group; every following hit whose reranker score is within `date_tiebreak` of the group's first joins it and ranks with the first's reranker score.
2. The ranking score is that group score + the current-project boost + the feedback boost; hits are ordered by it, then by the newer date of §7 (no date counts oldest), then by id.
3. Floors see the real scores as today (`min_score`, `global_min_score` on the reranker; `memory_search`'s `min_score` on the boosted score). `RankWithoutBoost` uses the same grouping. Applies to every recall path (prompt, gate, failure recall, `memory_search`, `backsight search`).
- **Why a margin on the reranker score, and 0.01**: the boosts are added after grouping, so the date never outranks the project boost (0.05) or a learned feedback boost (−0.025 … +0.075), only reranker differences the reranker cannot resolve. Hits 0.0001 apart are already ordered by id today (the 4-decimal rounding): arbitrary. In the saturated band the score does not predict use under prompts (≥ 0.999: 14 %/5 % credited, 0.6–0.9: 12 %/14 %). 0.01 is a fifth of the project boost and groups the near-ties of a saturated top without merging hits 0.05 apart.
- **The gate** (§2) compares margins 0.001, 0.01 and 0.03, ranking on `scores.final`, and a blend (reranker + w × the server's recency term); it keeps the variant with the best current-first@1 among those that pass, the smaller margin when two tie. The variant and its value are recorded in INDEX.
- **Kind-aware prompt recall** (`recall.prompt_skip_kinds`, default `["state"]`; `[]` off, output byte-identical): a hit whose every known kind is in the list never reaches the prompt recall, the gate or the failure recall (the hooks that inject unasked); the freed places go to the next hits. A raw fact's kinds are its own tags; an observation's, its source facts' (asked already, 2,048 tokens: `include.source_facts`). Unknown kinds (facts not listed, or truncated) keep the hit; a hit mixing `state` with another kind is kept (36 % useful). They stay in `memory_search`, `backsight search` and the briefing. `config validate` refuses a kind that is not one of the bank's.
- **Telemetry**: the `prompt` event and the journal's `shows` line count the hits the tie-break moved and the hits the kind rule skipped.
- **Limit**: the tie-break orders what the server returns; a current memory missing from the candidates (v1.9.0 outside the top 20) needs §5 and §8.

### 4. Contradicted states retired automatically, in `jobs tick` (issue 368)
A second exception to "memory is deleted only by an explicit user command" (CONTRIBUTING.md), after 0083 C3's purge. It is an **invalidation** (Hindsight's `state: invalidated`, kept in the archive with its reason), **undone by `backsight forget --restore <id>`**, **never a purge**. 0087's condition ("after a few weeks of `--retire` runs with no false retirement") is replaced by the gate below.
- **What**: the check of `memory states` (0087), widened by issue 368's measurement:
  - claims also matched: "not yet released", "in no release", "not pushed", "awaits/awaiting the user's decision, review or merge";
  - "not yet released" / "in no release" with a named pull request: contradicted when its merge commit is in the latest release (`gh api repos/<o>/<r>/compare/<tag>...<sha>` answers `behind` or `identical`); a named release or tag said not published: contradicted when `gh release view` finds it;
  - "not pushed" (a branch): skipped (no remote is known to the binary deterministically);
  - an item created the same day as the memory is checked, compared with the fact's own write time, not the start of its day (the `newer_item` skip keeps its hour of slack).
- **Verdict**: as 0087 — contradicted only when every item the fact names is; any doubt skipped. **A fact with another kind than `state` is never retired automatically** (it holds a durable part); `memory states` lists it for the user.
- **When**: in `jobs tick`, at most every 6 h (a local marker; the briefing's refresh floor), and at the first tick after a briefing page refreshed (its open items, §6). Only on a machine where `gh` is installed and logged in; otherwise skipped silently (`doctor` says so, info). Each GitHub item once per run, 30 s per call, the step bounded at 120 s; never in a hook.
- **Guards**:
  - at most 20 retirements per run (*starting value*; 9 contradicted states in 45 days on the author's install): a run that finds more retires none, and `doctor` names `backsight memory states --retire` for the user to review and run;
  - a memory the user restored is never retired again by the check, on any PC: the check reads the restore from the server (the `restored by the user` reason or the memory's history) and from the local journal; the implementing issue says which one the pinned server keeps, and tests both;
  - `feedback.states_check`: `list` (check and record, retire nothing), `retire`, `off`. **Shipping order**: issue 368 ships with the default `list`; the default flips to `retire` in a later pull request, once the hand-checked run below is posted on issue 368 with no false retirement.
- **Recorded**: the invalidation reason as 0087's, `outdated (backsight jobs tick): GitHub says <owner/repo#n> merged <time>`; a journal line like `memory states --retire`'s, naming the check as the actor; the retirement record of §2; tick telemetry (read, contradicted, retired, skipped by reason). The observations drawn from a retired fact are deleted and rebuilt from their other sources by the server, as after any retirement.
- **Expiry dates** (issue 368 option 2, 0087 "`stale_after`"): not done, the check covers them.
- **Gate before the default flips to `retire`**: on the author's install, the widened check in `list` mode, every verdict checked by hand against GitHub: no false retirement. Tests that bite (issue 368): one fails when a memory whose pull request is merged stays live after the check (red today); one fails when a memory the check cannot verify (no network, unknown repository, `gh` logged out) is retired; one fails when a restored memory is retired again; one fails when a run over the cap retires any.

### 5. Supersession: "Updated" and corrections retire what they replace (issue 392)
Hindsight has no validity interval: the only way to take a stale observation out of recall is to invalidate a source fact, which **deletes the observation and its history on the server** and re-consolidates its other sources. So the history moves into the text of what replaces it.
- **"Updated" means retired, through one `memory_credit` call.** Issue 392 scope 1 asks that "Updated" retire the memory it names through `memory_credit outdated`'s path. This section reinterprets it: the retirement is that path itself, called by the agent, and the Updated line is its answer, never a label printed without a retirement. Why the binary cannot retire on the store alone (`memory_store` in `internal/cli/mcp.go`): the similar-memory search runs inside the same call, before the note is queued, and `storeReply` answers at once; whether the new fact replaces the memory or only repeats it (both shown the same way, by score ≥ `recall.store_similar_min_score`) is the agent's judgement, made after that answer. The agent's choice reaches the binary only as text in its final reply, seen by the Stop hook alone, which has no network (SPEC §6.2), and 0074 rules that verdicts are recorded from tool calls, never read from reply text. So:
  - when `memory_store`'s answer shows similar memories, it no longer prints a ready Updated line. It says: if the fact replaces one of them, call `memory_credit` with `verdict: outdated`, its id and the change as `correction` ("was <old value> until <date>; now <new value>");
  - for a raw fact, that call retires it; for an observation, it answers with the source facts and the agent names the replaced ones in a second call, as today (0074);
  - the answer is the Updated line (`Updated (<project> · <kind> · replaces <id8>)`, with the undo `backsight forget --restore <id>`);
  - **a deliberate relaxation of 0074's guard**: `evidence` may be left out for an id a `memory_store` answer showed in the same session; the binary writes "replaced by a fact stored in this session (<note document id>)", since the stored fact is the evidence. Any other id still needs evidence;
  - with feedback off (no `memory_credit`), the Updated line stays a label, as today.
  - **Issue 392's acceptance, restated**: after a store whose similar memory the agent then reported outdated (the call that returns the Updated line), a search for the subject returns the new memory and not the old one; no store answer offers an Updated line that retired nothing; a restored memory comes back with its link shown; a retirement of another project's memory follows `feedback.cross_project_retire`.
- **Same path, same guards**: the retirement is `memory_credit outdated`'s: `feedback.max_retirements` (3 per session, these included), `feedback.cross_project_retire`, an observation answered with its source facts so that the agent names the replaced ones (0074), reversible with `forget --restore`.
- **The correction keeps the history**: the binary completes every `wrong`/`outdated` correction with the replaced memory's text and date, ` Before: "<old text, ≤ 160 characters>" (<date label of §7>).`, so the history survives the deletion of the old observation. The tool description and `StoreDescription` ask for the "was X until <date>; now Y" wording. *Amended by issue 392's implementation (2026-12-08)*: the stored clause carries the day only, `(<YYYY-MM-DD>)` or `(mentioned <YYYY-MM-DD>)`, without §7's age: an age written into stored text is wrong the next day, while the label shown at read time recomputes it.
- **`replaces` read back**: `memory_read` of a correction names what it replaced (its document's `replaces` metadata); `memory_read` of a retired memory names what replaced it (the invalidation reason's `note:<uuid>`, and this PC's journal `retire` line, which survives a restore since the restore rewrites the server's reason). A restored memory comes back with the link still shown.
- `wrong` and `outdated` stay one mechanism, differing by label only; the user docs say so.

### 6. Briefing: Recent built by the client, open items checked, a budget per section (issue 390)
The page writer is a reflect agent whose tools recall by relevance ("NOT sorted by time"): it cannot be trusted with what is recent or still open.

| Section | Written by | Budget (characters) |
|---|---|---|
| Open items | the page (model), then checked by the client | ≤ 400 |
| Recent | the client, deterministic | ≤ 400 |
| In force | the page (model) | ≤ 800, plus what the two others leave |

- **The cap stays 1,600 characters** (`briefingModelChars`): each section is cut at its last whole line within its budget; the room Open items and Recent leave goes to In force. A section with no line is left out with its heading. The header (dated, framed as data) is outside the budget, as today.
- **Recent**: the project's 3 most recent observations from the date-ordered list (`Client.Recent`, as `recall.briefing = "recent"` uses), each line as a `recent` briefing item (`[<project> · <source> · <id8>]`, text ≤ 100 characters, the date of §7), journaled as `briefing` shows (never a miss). Read at SessionStart within the briefing's existing budget, in parallel with the page read; if it fails, the page is served without Recent.
- **Open items checked**: in `jobs tick`, each line of the page's Open items that names a pull request, an issue or a release goes through §4's check (never in the SessionStart hook: no network to GitHub there). The tick writes the result per page (`<state>/briefing-check/<page id>.json`: the page's `last_refreshed_at`, the check time, the contradicted refs). At SessionStart the hook drops a line all of whose items are contradicted, and the heading reads `Open items (checked <date>; <n> closed since, dropped)`; a page refreshed after its last check reads `Open items (not yet checked)`. A line naming nothing checkable is kept as written.
- **The request** (`instructions.BriefingQuery`): the page writes Open items and In force only, at most 400 and 800 characters; an open item is listed only if no later memory settles it (merged, closed, released, done, dropped), each with the date it was raised and the pull request, issue or release it names. Existing pages get the new request through 0083's reconcile.
- **A full rewrite on a schedule**: daily, if the pinned server's mental-model trigger takes a schedule (`full_refresh_cron` per issue 390, to be checked against the pin of §11); not built otherwise. The refresh after consolidation stays (0095 §3).
- **Measured**: briefing credit rate before and after (`stats`), share of open-item lines contradicted at check time.
- After a compaction (0083 C5) the page is served assembled the same way; "unchanged" still compares the page's refresh time only.
- `recall.briefing = "recent"` is unchanged.

### 7. Dates shown: when it happened, one labelled date per memory (issue 393)
- **Which date**, in order: the event date of the memory (`occurred_start`); for an observation, the newest `occurred_start` of its listed source facts, which a repetition does not move, when newer than its own (the client decodes only their tags today: issue 393 reads their dates if the pinned server returns them, else keeps the observation's own); else the **mention date** (`mentioned_at`), marked as such. This is what 0071 C4 called "the newest date of its source facts", never coded.
- **Format**: `<YYYY-MM-DD>, <age> ago`, the age in today's units (`recall.Age`: `m`, `h`, `d` below 14 days, `w`, `mo`, `y`), the date in the reading machine's local zone: `(2026-11-30, 8d ago)`; a mention date reads `(mentioned 2026-11-30, 8d ago)`. One date per memory; `memory_read` shows both, labelled.
- **Where**: prompt recall, the gate, the failure recall, the compaction replay (no date today), `memory_search` at every rank (rank 9 onwards keeps its one line, with this label), `backsight search`, the `recent` briefing and §6's Recent. About 12 characters more per memory, inside `recall.prompt_chars` (unchanged: the text is cut instead).
- **Volatile kinds**: the prompt-recall, gate and search headers say once that a delivered state holds only as of its date ("a state is as of its date").
- An unparseable or missing date prints nothing, never `0001-01-01` (`internal/cli/search.go`).
- The same date is the tie-break's (§3).

### 8. Bank texts: one observation per subject, fewer changelog states, plans as plans (issue 394)
The bank's `observations_mission` outranks the server's consolidation rules (`internal/server/bank.go`). Changes, each behind the gate below:
- **`observations_mission`**: "Write every observation in English. Keep one observation per subject in each project, holding its current value, the date it took it and the value it replaced (\"X is Y since <date>; was Z\"). A new detail on a subject goes into that subject's observation. A snapshot (a count, a list of open items, a version behind) is rewritten, never added beside the older one. Consolidate durable knowledge: decisions with their reasons, conventions, pitfalls and fixes, and delivered outcomes git and GitHub cannot show. A fact with no date of its own is not a change: never write \"since <date>\" from the date it was mentioned. A plan stays a plan, with its date and what settles it. A rule the developer stated outranks one inferred from an agent's report."
- **The `state` rule** (amends 0083 C6): a delivered outcome is kept only when git and GitHub cannot answer it: where something was deployed or installed, a setting changed outside the repository, an external account or service. A pull request merged or a release published is not kept on its own; an outcome that settles a kept plan or open item is kept, in one sentence naming it (it is what supersedes it). A statement of how something behaves is a `convention` or a `decision`, not a `state`. The label: `state`: "A delivered outcome git and GitHub cannot show (deployed where, a setting changed outside the repository, an external service), as of its date."
- **Plans: a seventh kind, `plan`**, not a wording rule: the wording rule exists already ("where one is kept, record it as planned, with its date, never as done") and plans still came out as `convention` or `decision` (7 of 19 young durable-only memories stale for that reason; 6 of 27 stale ones were plans stored as `state`). A kind gives the client a tag to act on: `plan` is a volatile kind (§1, §3: added to `recall.prompt_skip_kinds`' default once shipped), out of "In force", and a candidate for §4's check when it names an item. Label: "A plan, pending step or intended change, with its date and what settles it." Extraction keeps a plan the developer decided, never a hypothesis or a guess; `memory_store` does not offer `plan` (sessions hold plans; agents store durable facts). If the replay shows `plan` mislabels durable facts, the wording rule stays instead and INDEX says so.
- **Server knobs to try on the replay**, kept only if the gate passes: `HINDSIGHT_API_CONSOLIDATION_MAX_TOKENS` 512 → 2048, `HINDSIGHT_API_RECALL_BUDGET` `mid`, `HINDSIGHT_API_DEDUP_THRESHOLD` 0.97 → about 0.90. Not `max_observations_per_scope` (below).
- **Gate** (0083 C6's method): a scratch bank replaying at least 10 sessions, old and new texts: observations per fact, share of `state`-only observations, duplicate share and consolidation tokens before and after; durable facts kept ≥ 95 %; the temporal set's current-first@1 (§2) does not drop. Numbers posted on issue 394 before the template ships.
- **Existing memories**: a template change touches nothing until a memory is consolidated again; no re-consolidation is offered (one model pass per observation: 23,152 on the author's install). The states check (§4) and supersession (§5) clean what matters.

### 9. Hits drawn from the same fact are collapsed (issue 395)
- A hit that shares a source fact id with a higher hit is collapsed into the first such higher hit (no chains: a deterministic, order-only rule), shown as the best one plus `+N from the same fact (<id8>, …)`, in `memory_search`, `backsight search`, the prompt recall and the gate. The freed places go to the next distinct hits.
- Collapsed ids are readable with `memory_read` (journaled like a `sources` show: rank 0, never settled) and refused by `memory_credit` unless shown or read. They count for no feedback outcome (never a confident miss).
- Hits without a shared source: output byte-identical. Similarity-based collapse without a shared source is not done (no embedding client-side); §8 addresses the cause.

### 10. Dates in the developer's day: local offsets, no bank timezone (issue 396)
Several PCs in different zones share one bank (0073), so a bank `default_timezone` can be right for one of them only.
- **Per-item offsets**: each retain item's `timestamp` and each turn line's timestamp (`internal/retain/blocks.go` `turnLine`, notes in `outbox.go`) are written in RFC 3339 with the machine's own UTC offset for that instant (`time.Local`, so daylight saving follows the record). The extraction then resolves "today" to the developer's day.
- **The bank's `default_timezone` is not set by backsight.** If issue 396 finds, after §11's pin bump, that the server renders consolidation and observation dates in the bank's zone whatever the item's offset, a `server.timezone` key (an IANA name, default empty: not set) lets the user choose the bank's zone; backsight never guesses it.
- **Existing documents** are left as they are; a session's earlier lines keep their bytes (the append check, `checkReplaces`, searches them byte for byte), so the offset applies to segments built after the update, and the issue tests a session straddling it.
- Test: a session whose turns fall on both sides of UTC midnight within one local day is sent with one day.

### 11. Hindsight pin 1.2.0 → 1.3.1 or later (issue 389)
- The pin moves as for 1.1 → 1.2: image and digest, compatibility row, native lock and its overrides, release notes; E2-style check (migrations; identical recall on identical data, overlap@10, native and Docker).
- 1.3.1 fixes the stale observation text (consolidation re-asks instead of reusing it); 1.2.1 keeps only the three newest prior-state notes; 1.3.0 renders dates in the bank's zone (§10) and drops claims of deleted memories on delta refreshes.
- `proof_count` is read from recall into the client's hit struct and left unused until a decision uses it. `HINDSIGHT_API_RECENCY_ALPHA` is not set (§1).
- Issue 389 reports whether observations already stale are rewritten at their next consolidation or need a re-consolidation.

### 12. Upstream asks (issue 397)
Four limits are Hindsight's: no validity interval or `superseded_by` on an observation; an observation aged from its oldest event date; a page refresh that retrieves by relevance only; no compaction or merge of existing observations (and `max_observations_per_scope` without eviction). Each is checked against upstream's open issues and roadmap; opening an upstream issue, contributing, or staying with this decision's work-arounds is **the author's call, from the author's account**: the agent drafts, never posts. Each outcome is recorded in INDEX (a link, or "not asking" with its reason). This decision's work-arounds do not wait for upstream; an upstream validity interval would be adopted by a decision of its own.

### Every sub-issue updates SPEC.md as it ships
This decision is the specification; each implementing pull request updates the SPEC sections its behaviour touches (§4 ranking and corrections, §6.2 briefing and hooks, §7 tools, §10.2 prompt recall, A.1 keys, A.3 files, A.4 events) and adds its "as built" row to INDEX.

## Not done, and why
- **`max_observations_per_scope`**: no eviction, so at the cap new knowledge is silently dropped.
- **A global decay of memories by age**: rules still in force would sink (0 of 11 lessons stale; 2 of 20 old durable-only memories stale).
- **A novelty bonus for new memories**: no evidence of need; the feedback boost, the one bonus in place, changed rank in 9 of 477 shows on one install and 45 of 784 on the other.
- **Expiry dates on volatile facts**: the check of §4 retires them on evidence instead of a guess.
- **Re-consolidating existing memories** after the bank-text change: one model pass per observation, for a gain §4 and §5 mostly give.
- **Any GitHub call from a hook**: the check and the open-item check run in `jobs tick` only.

## Drift fixed with this decision
- SPEC §4 said Hindsight 1.1.x; the pin is 1.2.0 (`internal/server/render.go`, `docs/compatibility.md`). Corrected in SPEC; §11 moves it to 1.3.x.
- SPEC §4 quoted the `state` label without "the source says happened" (the label since issue 317, `internal/server/bank.go`). Corrected in SPEC; §8 changes the label.
- 0071 C4's "the newest date of its source facts" was never coded (`source_facts` has been asked since 0089, for provenance only), and `recall.subagent_penalty` never existed (E30: no gain). INDEX says so; §7 now uses the source facts' event dates.

## Sub-issues and their sections
| Issue | Section |
|---|---|
| https://github.com/Barben360/backsight/issues/388 temporal set, kinds kept locally | §2 |
| https://github.com/Barben360/backsight/issues/389 Hindsight pin | §11 (and §1 on the recency knob) |
| https://github.com/Barben360/backsight/issues/368 volatile states retired in `jobs tick` | §4 |
| https://github.com/Barben360/backsight/issues/390 briefing | §6 |
| https://github.com/Barben360/backsight/issues/391 ranking | §1, §3 |
| https://github.com/Barben360/backsight/issues/392 supersession | §5 |
| https://github.com/Barben360/backsight/issues/393 dates | §7 |
| https://github.com/Barben360/backsight/issues/394 bank texts | §8 |
| https://github.com/Barben360/backsight/issues/395 same-fact collapse | §9 |
| https://github.com/Barben360/backsight/issues/396 timezone | §10 |
| https://github.com/Barben360/backsight/issues/397 upstream asks | §12 |

## Known limits
- One developer, 45 days: nothing measured past 6 weeks. Staleness and crowding labels are one rater's, not blind; the stale share comes from queries aimed at time-sensitive topics. Credits are what the agent declares.
- The states check sees only what `gh` sees; a memory whose item lives elsewhere (GitLab, another host) stays live until shown and reported, or forgotten.
- Each supersession (§5) stores two notes, the new fact and the correction carrying the history: one extraction more per update, about 61 in 45 days on the heavier install. The same holds for every history-carrying correction.
- 30 % of observations have no event date: they show a mention date, marked, and the tie-break treats it as their date.
