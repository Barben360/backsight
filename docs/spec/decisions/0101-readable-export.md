# 0101 — Readable export of the memory: one Markdown file per observation, OKF-shaped

- **Date**: 2026-12-11
- **Status**: accepted (agent, under the author's delegation; open to veto)
- **Decided by**: agent, on issue https://github.com/Barben360/backsight/issues/369 (split from https://github.com/Barben360/backsight/issues/325, suggestions 3 and 9)
- **Amends**: SPEC §13 and §17 (a new command, a new place where memory text sits in clear)

## Context
The memory has no form a person can read, review or compare: `hindsight fs mount` shows the pages, not the observations nor what they were drawn from. Two existing ways out do not help here: a backup is an encrypted database dump, and Hindsight's own `pages/export` holds the pages alone.

The target is the Open Knowledge Format (OKF): a folder of Markdown files with YAML frontmatter. Checked on 2026-12-11:
- The published specification is **v0.2** (https://github.com/GoogleCloudPlatform/knowledge-catalog/blob/main/okf/SPEC.md, last changed 2026-08-21). One rule is hard: every concept file has a frontmatter with a non-empty `type`.
- `okf validate --strict` (https://github.com/okf-memory/okf-agent-memory, v0.9.2, commit 2713efb9) adds a gate: no broken link, no orphan (a concept with no link in or out), a `resource` on every source, a `by` on `generated`, no v0.1 leftover. It reads v0.2 bundles and a v0.3 of its own.

What the server gives (Hindsight 1.3.1, read in its source): `GET …/memories/list` returns 1,000 memories per page at most, in a total order, each with its text, tags, dates and, for an observation, the ids of its source facts; it does not return the facts. `GET …/mental-models` returns the pages, 100 by default.

Size of a real bank (2026-12-10, from the daily record a PC keeps): 24,183 observations, 17,682 facts, 1,679 documents.

## Decision

### 1. Command
`backsight export <folder> [--project <name>]… [--plan]`.
- `<folder>` must not exist, or be an empty folder. Anything else is refused before the server is asked: no flag overwrites, merges or empties a folder. To refresh a copy kept in git, export beside it and replace it yourself (the docs give the two commands).
- `--project` (repeatable) keeps to these projects; a name that no memory is tagged with is refused, before the long search for secrets. `transverse` or any alias of the shared pool means all its aliases, as one pool.
- `--plan` reads the memory and prints the counts, writing nothing.

### 2. Read-only on the server
The command uses the read-only client (`hindsight.ReadOnly`), whose transport refuses any method but GET before it dials. It calls nothing but the two listings above: observations first, then facts (so a fact an observation names was already there), then pages. It starts no model call and journals nothing.

### 3. Whole or not at all
- Everything is written in a sibling folder, `<folder>.partial-<random>`, and renamed to `<folder>` at the end. A failure or Ctrl-C deletes the sibling; a kill leaves it, under that name. So a folder with the name asked for is always complete.
- What appears under that name meanwhile is the user's: the rename takes the place of nothing or of an empty folder, and of nothing else (`fsutil.MoveDir`: one `rename` on Unix; on Windows, which replaces no folder, a removal that takes empty folders only, then the rename).
- An answer without `items` or `total`, or an item without an id, is an error: a proxy's page or another server must not read as an empty memory. A memory that is empty is exported, and said to be.
- Listing by offset skips or repeats rows when the bank changes between two pages, and a count alone does not see it: a memory deleted after it was read hides the one skipped. So memories are listed by creation, an order no later write changes, each page starts with the last row of the one before, and the total must stay the same. Otherwise the listing is read again, at most 3 times in all; still moving, the command fails and writes nothing.
- What is left out on purpose is counted, in the command's answer and in the export itself (§5, §6).

### 4. Private
Folders 0700, files 0600 (on Windows an access list: the user, SYSTEM and Administrators). The command ends by saying that the folder holds the memory in clear, and who else can read it when the disk keeps no permissions. Every text, page name and id, project name, tag and document id goes through the redaction again, after the invisible characters are taken out (one inside a secret would hide it): stored memories were redacted when they were sent, but rules are added over time, and an export is made to be copied around. Memory ids, the server's own UUIDs, are not. Projects are told apart by their real names, so two that are masked alike keep a folder each. The answer counts the memories and pages masked and points to `backsight memory scan`, which lists the memories and the briefing pages whose text holds a secret.

### 5. Layout
```
<folder>/
  index.md                    okf_version "0.2"; one line per project with its counts
  log.md                      the export's date, the version that made it
  projects/<project>/
    index.md
    about.md                  type Project: counts, what is left out
    pages/index.md, <page>.md                 type Page
    observations/index.md, <memory id>.md     type Observation
  several-projects/           same content (about.md is of type Collection), for memories whose tags name two projects or more
  no-project/                 same content, for memories with no project tag
```
- **One file per observation**, named by its id: a change to one observation is a change to one file, whatever happens to the others. An observation's date or text is never in a file name, both move.
- **Observation frontmatter**: `type`, `title` (the text's start), `tags` as on the server, `kinds`, `date` (the date recall shows), `mentioned_at`, `occurred_start`, `occurred_end`, `generated {by: process:hindsight, at: <last write>}`, and `sources`: one line per source fact with its `id`, a `resource` naming the document it came from, its text's start, `last_modified` (the day) and its exact dates. The body holds the observation's whole text, then each source fact's whole text with its date, kind and document.
- **No `status`, `stale_after` nor `verified`**: the server holds no expiry and no human confirmation, and an absent key means exactly that in the format.
- **`last_modified` is a day** (`2026-11-30`): the validator warns on the full time the specification shows, once per source; the exact time is beside it in `mentioned_at`.
- **Deterministic**: the same bank gives the same bytes; the export's date and version are in `log.md` alone.
- `observations/index.md` lists by month, newest first.

### 6. Which memories
| Memory | Where |
|---|---|
| Observation or page with one `project:` tag | that project's folder |
| With two or more | `several-projects/`, in neither project's folder: a copy in each would put one project's memory in the other's |
| With none | `no-project/` |
| The transverse pool | a project like another (its tag is its alias, `.claude` by default); `about.md` says it is shared by every project |
| Retired (`forget`, a fact Claude reported wrong) | left out: the user took it out of the memory. A live observation that still names one keeps the source's id, "no longer on the server" |
| Hidden on this PC only | exported as any other: the mark is this PC's, the server still holds the observation, and the export says what the server holds |
| Facts no observation of the export shows: not summed up yet, shown only in a folder `--project` leaves out, or summed up in another project's observation, which withholds them | left out, counted in their own project |
| Pages the server has not written yet | left out, counted |
| A source fact of another project (an observation not consolidated again since a document moved) | its id and dates, not its text nor its document: they are the other project's |
| A project this PC keeps out of memory (`pause --project`, `privacy.exclude_paths`) | exported: that setting stops recording, it does not hide what the server holds, and the files go to the user's own disk. The user docs say so |

With `--project`, `several-projects/` and `no-project/` are left out, and `index.md` says so.

A memory's context, metadata, entities and links are not exported.

### 7. Untrusted text
A memory can quote anything a session read.
- **Frontmatter**: every value that comes from the server is a JSON string, which is also a YAML double-quoted one. Control characters and invisible format characters are dropped first, in the body too: zero-width ones, byte order marks, and the marks that set, embed or isolate a text direction (the letters of right-to-left scripts keep their own direction). The two joiners stay, emoji and some scripts need them. The colon of `timestamp:` is written `:`: the validator looks for that word anywhere in the frontmatter and takes it for a v0.1 leftover.
- **Body**: each Markdown character that could start a link, an image, a footnote, a code span or block, HTML, a heading, a list, a quote, a rule or a table is escaped with a backslash, so the text reads as it was stored, and only the export's own headings and links are structure. A plain `https://` address stays readable as such. A page keeps its headings and bullets, with the same escapes inside each line.
- **Names**: a file or folder name is `[a-z0-9._-]`, at most 48 characters. A name that is already that, and is not reserved, is kept; any other gets a 12-digit hash of the real name at its end: upper case (macOS and Windows ignore it), `..`, slashes, a leading dot (hidden, and skipped by the validator), Windows device names, long names, and names that end like such a hash. Every folder and file is created, never opened: two names that still met would stop the export rather than mix two projects.

### 8. Guarding the format
A Go test checks the rules the validator enforces on exported test banks, so CI guards them without the tool. The tool itself is not a dependency of backsight, nor of its CI. It was run by hand on 2026-12-11 (v0.9.2 built from its source, which the validate command uses to read files only): `validate --strict --drift` on a small bank, one of hostile texts and one of hostile project names, `validate --strict` on one of the real bank's size (24,192 concepts): each time 0 errors, 0 gate findings, 0 warnings, 0 broken links, 0 orphans. On an export broken by hand it failed as expected.

## Does an OKF folder go through `backsight import`?
Yes as text, no as a memory. Tried on 2026-12-11: an export of the test bank, then `backsight import` of it and the sends of `jobs tick`, on a fake server.
- Every `.md` file is read, frontmatter included, and sent as one document for the server's model to extract facts from again. That costs tokens, and gives new facts and later new observations, with new ids and new wording. `sources`, `tags`, `kinds` reach the model as words; none is mapped.
- One project per import: the folder of a project is imported with `--project`, else everything goes to the transverse project.
- `index.md`, `log.md` and `about.md` are sent too, unless excluded (`--exclude '**/index.md'`…).
- Dates: the reader takes `date` or `created` in the first 64 lines of frontmatter. backsight's own export writes `date`, so its observations keep theirs (beyond about 50 sources the frontmatter is longer than that, and the file's modification time is used). Another tool's OKF folder has `generated.at` only: its memories would be dated by the files' modification time.

So the export is a way to read and leave, not a backup: `backup create` and `restore` bring a memory back as it was. A closer import would need a mapping: the reserved files skipped, `generated.at` as the date, the project from the tags, and a bank strategy that keeps a concept's text word for word as one fact. It still would not restore an observation with its sources: the server writes observations itself, when it consolidates facts. The mapping is left to its own issue, for when someone brings an OKF folder to import.

## Cost
Measured on an in-memory fake of the real bank's size (24,183 observations of 350 characters with 3 sources each, 17,682 facts): 45 listing calls, one after the other; 33 s to read, nearly all of it the redaction, and 6 s to write, on a PC busy with other work; 24,212 files, 58 MB (99 MB on disk). The whole bank is held in memory: measured at review, 129 MB for 25,000 observations and 384 MB for 100,000. The server's own time to answer 45 calls comes on top and was not measured.

## Rejected
- **Updating a folder in place** (`--force`, `--replace`): it has to delete the files of memories gone since, in a folder the user may have added to.
- **One file per month or per project**: lighter than 24,000 files, but `sources` belongs to a concept, so the provenance would leave the frontmatter, and one changed observation would rewrite a large file.
- **Asking the server for each observation** (`GET …/memories/{id}`, which returns its facts): one call per observation instead of one per thousand, and no date on the facts.
- **Marking the memories hidden on this PC as `deprecated`**: the same bank would give different bytes on two PCs.
- **Text in fenced code blocks** instead of escapes: no wrapping when rendered, and the validator closes any fence at the first three backticks inside it.
- **Declaring v0.3**: the specification published today is v0.2; the validator takes both.
- **The validator in CI**: a third-party binary on every run, for rules a short test holds.
