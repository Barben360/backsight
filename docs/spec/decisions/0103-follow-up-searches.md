# 0103 — Follow-up searches: the first search of a turn suggests a second, and repeats take no place

- **Date**: 2026-12-24
- **Status**: accepted (the author, 2026-12-24)
- **Decided by**: the author chose A and B now, C only if a replay shows a gain; the details marked "agent's call" are open to veto
- **Amends**: SPEC §7 `memory_search`; instruction set v31 → v32

## Intent
The agent usually searches the memory once and stops, even when the hits point at something worth a second question. It should dig further when the first answer leaves a gap, without searching for the sake of it.

## Context
Measured on the author's PC, 2026-11-24 to 2026-12-24, from the feedback journal (read-only; a subagent's searches count in its session's turn):

| Measure | Result |
|---|---|
| Turns with a search that made only one | 275 of 321 (86 %) |
| Turns with two or more that credited a memory only a later search returned | 19 of 46 (41 %) |
| Follow-up searches that filled the 20 places, repeats of the same turn included | 32 of 85, about 6 places each (200 repeats) |

Nothing in the tool's texts suggests a second search. An answer's last line asks for `memory_credit` "before your final message", which reads as the end of the memory work.

## Goals, non-goals
- **Goal**: more turns with a useful second search.
- **Non-goals**: a new tool or parameter, a forced second search, a change to the prompt recall, more server calls per search.
- **Failure**: more searches, but no more credited memories.

## Approaches
| | Approach | Trade-off | Outcome |
|---|---|---|---|
| A + B | Suggest the follow-up in the texts; repeats take no place | Cheap; relies on the agent following the line | **Chosen** |
| C | `from: [ids]` with a new question: bonus to linked memories, malus to rejected ones | Closest to the first idea. A replay using only the text of credited memories found 2 of the 39 memories a later search had found (17 turns, text similarity only, no new question) | Later, behind the gate below |
| D | An automatic second hop in each search | Slower, longer answers, and the same replay suggests mostly noise | Rejected for now |

## Design
### A. The follow-up line
1. On the first `memory_search` of a turn that returns hits, this line comes just before the credit ask, which stays last:
   > If these leave a gap, search again now on a name, decision or cause they mention; memory_read gives a memory's source facts.
2. "First" means the session's journal holds no `recall` event of path `search` for the current turn, read before this search is journaled.
3. No line on a later search of the turn, an empty answer, when the turn is unknown, when feedback is off (no journal), or on the read-only server.
4. `SearchDescription` gets one sentence, which also covers those cases: "One search is often not enough: when the hits leave a gap, search again on a name, decision or cause they mention." It is at 1,085 of 1,100 characters, so its cap goes to 1,250 (agent's call). The static context, read on every API call, is at 5,498 of 5,500: its cap goes to 5,650 (approved with the plan).
5. Instruction set v32, for every client.

### B. Repeats take no place
1. A hit the call's context already holds whole (`shownWhole`, unchanged) no longer counts toward `limit`: the answer goes on down the ranking until it has `limit` new hits, or no candidate above the floor is left.
2. Repeats keep their `- #N (already shown, <id>, <score>)` line and their rank, so the hook's parser, the journal and `memory_credit` read the same format.
3. At most `limit` repeats are added, so an answer never passes twice `limit` lines (agent's call). The added hits come after rank 8, so each is one short line.
4. It applies to every search of a session, not only a turn's second. `backsight search` in the terminal is unchanged.
5. The journal's `set_changed` flag compares ranks with the number of hits: it must use the same cut as the answer.

**Limit accepted**: ranks 1 to 8 are the hits shown whole, repeats included, so a follow-up can show fewer than 8 new memories whole. Changing that touches how `shownWhole` reads past answers; `memory_read` gives the rest meanwhile.

## Tests
Each must fail without the behaviour it guards.
- The line is there on a turn's first search, and absent on its second, on an empty answer, with an unknown turn, with feedback off and on the read-only server; it is back on the next turn. The credit ask stays last.
- With `limit` 3 and two of the best hits already shown, the answer holds three new hits and both repeats, ranked 1 to 5, and the hook journals all five.
- Repeats past the cap are dropped; with nothing shown before, or with a subagent running, the answer is what it is today.
- The usual text checks: length caps, version and wording hash.

## Measure
Same counts over the 30 days after the release is installed, against the table above. The thresholds are the agent's call.

| Result | Then |
|---|---|
| Turns with 2+ searches at 25 % or more (14 % today), and at least 30 % of them credit a memory only a later search returned (41 % today) | Keep |
| More searches, but that second share under 30 % | Reword or remove the line |
| Turns with 2+ searches still under 25 % | The line is ignored: rethink before building C |

## Gate for C
Replay the agents' real follow-up questions, read from the transcripts, with and without the ids of the memories credited from the first search. Build `from` only if the ids bring back clearly more of the memories later credited.

## Also settled
The author confirmed 0021 on 2026-12-24: `ask` (Hindsight reflect) stays out of the agents' tools.
