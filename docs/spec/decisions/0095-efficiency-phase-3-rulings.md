# 0095 — Efficiency phase 3: the credit loop stays, recall scopes stay separate, briefings refresh after consolidation

- **Date**: 2026-12-08
- **Status**: accepted
- **Decided by**: author, issue https://github.com/Barben360/backsight/issues/230 (the three questions 0083 left to data)
- **Amends**: 0083 §C8 (the credit loop "decided after one week of data") and "Not done, and why" (the two "later, as exploration" items)

## Context
0083 left three questions to be decided on data once phases 1 and 2 were live. Its acceptance check ("did the epic work") passed: checks 1 to 4a in https://github.com/Barben360/backsight/issues/230#issuecomment-7004145197 and the re-run of check 1, checks 4b and 5 through https://github.com/Barben360/backsight/issues/348 (0093) and https://github.com/Barben360/backsight/issues/349 (0094), both closed on 2026-12-02.

## Decision

### 1. The credit loop stays as it is
`feedback.stop_check` keeps its default (`always`): a turn that showed a memory other than the briefing and called no `memory_credit` is blocked once. Neither alternative is taken:
- **No block on turns where Claude searched itself**: those are 19 of the 24 blocks and all 16 that recovered a credit.
- **Implicit `none` (no block when nothing was credited)**: loses the same credits, and a confident miss needs a declared turn (`internal/feedback/settle.go`), so an undeclared turn read as `none` would count misses against memories that were used.

`stop_check = "cited"` (no block when only the prompt hook showed memories and the reply cites none) stays an option: re-check it as the default once 20 or more prompt-only blocks are on record (0 of 5 recovered a credit in the window, 1 of 2 in the baseline).

### 2. Recall scopes stay separate calls
A recall keeps its project, whole-bank and related-projects calls in parallel, merged by best score with the current-project boost. Hindsight 1.2.0's `RecallRequest` cannot express "project first, then the rest" (`tags`, `tags_match` and `tag_groups` only filter; no per-tag boost, cascade or quota; `any` adds untagged memories and none are untagged), so the only single call is the whole-bank one, which fails the 0.9 overlap@10 bar (0.52). Dropping only the related call passes (0.96) but saves 53 ms and 0.56 calls per recall on local hardware: not done.

### 3. Briefings keep refreshing after consolidation
Refresh on demand at SessionStart is not done; ruled and measured in https://github.com/Barben360/backsight/issues/325#issuecomment-6839078367 (an async refresh leaves the first session after a break the oldest page, for about 1 USD/month). The refresh floor became a setup choice (https://github.com/Barben360/backsight/pull/337).

## Measured (author's machine, read only)

### Credit loop: 2026-11-24 → 12-08 (14 days, UTC) vs 2026-11-01 → 08
| | Baseline (7 d) | 14 d |
|---|---|---|
| Stop-check blocks | 18 (18/week) | 24 (12/week; 18 main, 6 subagent) |
| Extra model calls per block | 2.06 | 2.50 (20 of 24 exactly 2) |
| Block to final reply | p50 7.7 s | p50 8.3 s, p90 13.8 s; ≈ 3.5 min/week |
| Blocks that recovered a credit (used, confirmed, wrong, outdated) | 89 % (16/18) | 67 % (16/24) |
| Credited ids from blocked turns, of all credited ids | 33 % (46/138) | 20 % (34/169) |
| Blocks on self-search turns, credited | 15/16 | 16/19 |
| Blocks on prompt-only turns, credited | 1/2 | 0/5 |
| `memory_credit` with `verdict: none` | 48 % (54/112) | 41 % (62/153), 53 of them unprompted |

Sources: the feedback journal (matches `backsight stats quality --dev`'s `stopcheck.block_yield`) and the Claude Code transcripts.

### Recall scopes: A/B on a copy of the server
Live recall calls write rows on the server (`llm_requests`: one rerank and one query embedding each), so the A/B ran on a scratch Hindsight 1.2.0 over a `pg_dump` of the live database, with the same reranker, workers off and no LLM key. 50 real prompts from 2026-11-24 → 12-08 (main sessions, ≥ 60 characters, 6 projects), overlap@10 against today's merged top 10 before the score floors (with them, 35 of 50 prompts return nothing in either variant).

| Variant | Overlap@10 | Prompts ≥ 0.9 | Calls per recall | Paired time vs today (p50) | Server CPU per recall |
|---|---|---|---|---|---|
| Today | 1.00 (re-run 0.996) | 100 % | 2.56 | 616 ms | 0.88 s |
| One whole-bank call, 1,500 tokens | 0.52 | 12 % | 1 | −235 ms | 0.31 s |
| One call, 4,500 tokens, budget `mid` | 0.49 | 10 % | 1 | −229 ms | 0.33 s |
| Without the whole-bank call | 0.93 | 86 % | 1.56 | −180 ms | 0.47 s |
| Without the related call | 0.96 | 94 % | 2.00 | −53 ms | 0.65 s |

206 of the 240 ids today's top 10 has and the single call lacks are current-project memories: the server reranks only 30 candidates, so a larger budget does not bring them back. Live, 14 days: 2.51 calls per prompt recall, p50 671 ms, the parallel calls within 4 ms of each other.

## Known limits
- Few blocks (24 and 18): the shares are rough.
- The A/B replayed the prompt path only (`memory_search` uses the same scopes), without the learned ledger boost, on the server as of 2026-12-08 08:57 UTC, under a loaded CPU (paired, interleaved times are the reliable ones).
