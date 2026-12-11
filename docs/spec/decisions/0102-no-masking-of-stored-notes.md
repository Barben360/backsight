# 0102 — A stored note is never masked: a refusal says what looked like a secret and where

- **Date**: 2026-12-11
- **Status**: accepted (agent, under the author's delegation; open to veto)
- **Decided by**: agent, on issue https://github.com/Barben360/backsight/issues/451
- **Amends**: SPEC §13 (it listed `memory_store` among the texts that are masked), §7 `memory_credit`, A.1 `index/metrics.db`, A.4 `store`. Closes what issue https://github.com/Barben360/backsight/issues/404 left open (a note masked instead of refused).

## Context
`memory_store`, `backsight store` and a `memory_credit` correction refuse a text whole when a secret rule finds anything in it, false positives included (0088 D5). Issue 451 asked to mask what only looks like a secret. Masking was built three times for https://github.com/Barben360/backsight/pull/444, and each adversarial review found another way for secret bytes to go out: a value repeated elsewhere in the note, a token cut at `/ + . =`, a literal after a reference (`process.env.X ?? "…"`), a key wrapped over lines. A rule finds a span; whether the rest of the note holds more of the same secret is a property of the note.

The need, measured on 2026-12-11 (read-only, counts only):

| Source | Calls | Refused for a secret |
|---|---|---|
| The author's PC, transcripts of 2026-10-24 to 2026-12-11, `memory_store` | 867 | 1 |
| The same, corrections through `memory_credit` | 157 | 0 |
| The heavier second PC, `memory_store` (issue 404, inferred from reply lengths) | 860 | 2 |

- About 0.17 % of stores. Today's rules run again on the 867 notes, 157 corrections and 157 evidence texts find that one note and no other.
- It was a false positive: a 43-character public identifier (`high_entropy`). The agent stored the note again two calls later, without it.
- On that first PC, no note, correction or evidence held an environment variable's reference (`os.Getenv("X")`, `process.env.X`), the only form that could be masked with no risk.
- **Limits**: one user, two PCs; a note an agent worded otherwise to avoid a refusal cannot be seen.

## Decision
1. **No masking.** Any hit of a secret rule refuses the whole note, before it is searched for similar memories, queued or sent. Masking the safe form would have helped no note; masking `high_entropy`, the riskiest kind, one, by removing what the agent removed itself. (Stores read back from past transcripts keep being masked, as the session text they come from: nobody is there to word them again.)
2. **The refusal is one function** (`secretRefusal`) for the four texts checked: the note or correction, the evidence, the text of the memory a correction replaces, and the correction completed with it. It says the text has something that *looks like* a secret, the rule's kind, the line, and what to do: take the value out whatever it is, never split, encode or reword it to pass the check (a password in a sentence is found by no rule), and if it was no secret say what it refers to without writing it, then store again. The replaced memory's text is not the agent's: that refusal says rewriting the correction changes nothing and what the user can run.
3. **Never in the refusal**: the span, what is around it, its length, or anything computed from its bytes. It goes to a model and into transcripts.
4. **The line is that of the text as given**, or is left out. The rules run in sequence and one that replaces a private key removes lines, so `redact.Find` (the same pass as `redact.Text`) keeps each byte's first line. Evidence given over several lines is stored as one: no line is named.
5. **The kinds are recorded**: `secret_kinds` on the `store` event of a secret refusal, a refused correction included (it left no `store` event before), and `by_secret_kind` in `notes.stored`. The kinds are the names compiled into the binary (`redact.Kinds`); no configuration adds a rule, and the metrics index keeps `other` for any name outside the set. The index holds them in the `reason` column it already had (`secret:<kind>,<kind>`): no migration. An older binary reading such an index (a rollback) shows that string as a reason of its own; `backsight stats index rebuild` puts it right.

## Reopen if
Stores refused for a secret pass about 1 % of stores over a month on one PC (`backsight stats bank`), or one kind of false positive keeps coming back: then look first at that rule, not at masking.
