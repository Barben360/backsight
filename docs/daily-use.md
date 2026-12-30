# Daily use

What backsight does during your Claude Code sessions, and the commands you use day to day. Codex and Mistral Vibe sessions work the same way; what differs is in [Codex](codex.md) and [Mistral Vibe](vibe.md). The details of each step, with what it costs in time and context, are in [how-it-works.md](how-it-works.md); words you may not know are in the [glossary](glossary.md).

## What happens in a session

You use Claude Code as usual. backsight works through hooks and memory tools:

- **At session start**, Claude gets a short guide on using the memory, and a briefing for the current project: a page the server keeps from the project's memories (open items, recent work, rules in force, each rule labelled with the source its facts' tags show: a session, an agent's note, a subagent, an import; the server's reading, unverified). It is framed as notes to verify: what you say in the session and the project's `CLAUDE.md` or `AGENTS.md` take precedence.
- **On each prompt**, backsight searches the memory with your prompt and adds the few most relevant memories to Claude's context, framed as notes to verify, each tagged with where it came from: `session` (a past conversation, which may quote what Claude read), `note` (stored by an agent with `memory_store`), `subagent`, `import`, `other`, or `mixed` (several of them), as in `[my-project · note · 0b4c2a52]`, and dated with when it happened, `(2026-11-19, 2w ago)`, or when it was last mentioned when the memory holds no event date, `(mentioned 2026-11-30, 8d ago)`. Claude is told to treat a note, an import, other and mixed as claims to verify: an agent that read a hostile page can store its content.
- **Claude searches and stores** with four memory tools: `memory_search`, `memory_read`, `memory_store` and `memory_credit`. It is told to search before factual questions, recommendations and new tasks, to search again when the first results leave a gap (memories it already has take no place in the new results), and to store durable decisions, corrections, conventions, pitfalls and lessons (not merges, releases or CI status, which the session itself records); `memory_credit` names the memories shown to it that informed an answer (or that the session independently confirmed, `verdict: confirmed`), and returns the citation line it prints; with the same tool, Claude reports a memory that proved wrong or outdated, which retires it ([below](#memories-claude-reports-wrong)). A turn that showed memories and ends without that report is held once: Claude is asked to make it, then finishes.
- **Before Claude asks you a question** with its question tool, it must have searched the memory during this prompt: the first attempt is sent back once, with the memories that match the question ([details](how-it-works.md#before-claude-asks-you-a-question)).
- **When you state a rule or approve something** ("from now on…", "we decided…", "ok"), a line asks Claude to store it if it is durable ([the save detector](how-it-works.md#the-save-detector)).
- **When the session ends**, or once its last turn is 30 minutes old, its text is redacted and sent to your server, which extracts memories from it in the background.

Hooks never block Claude Code: if the server is down, recall is skipped and writes wait in a local queue. When memory is unavailable, you see one message in the session.

## The line at session start

Each session starts with one line from backsight (Claude Code shows it after `SessionStart:startup says:`; Codex shows it with your first prompt, Vibe when the session opens). Its first emoji tells the memory's state, and 🗂️ names the project. The word backsight is shown in rosewood; set `NO_COLOR=1` in the environment Claude Code starts from to turn the color off:

| Line | Means |
|---|---|
| 🧠 backsight · 🗂️ my-project | Recall and recording are on. |
| ⏸️ backsight · 🗂️ my-project · recall on, this project is not recorded | The project is excluded: `backsight pause --project`, `privacy.exclude_paths`, or a `.backsight.toml` with `retain = false`. Memories are still recalled. |
| 🔕 backsight · 🗂️ my-project · recall on, recording off | `components.write = false` in `config.toml`: no session is recorded. |
| ⚠️ backsight · 🗂️ my-project · memory unavailable (server unreachable) · run `backsight doctor` | No recall in this session for now; sessions are sent later. See [the server is down](troubleshooting.md#the-server-is-down). |
| 🛠️ backsight · 🗂️ my-project · memory unavailable (maintenance in progress), back when it ends | A backup, restore or update is running. |

More lines may follow: ⬆️ a newer release ([update](update.md)), ⚠️ Claude Code's wiring drifted (run `backsight client install`; in Codex, Codex's wiring, `backsight client install --codex`; in Vibe, `backsight client install --vibe`), ⚠️ sessions quarantined (run `backsight doctor`). The first session after setup also starts with 👋 and says where sessions are stored. If memory fails later in a session, one ⚠️ or 🛠️ line says so, once.

## Recognizing a memory

Each memory shown to Claude carries its project and a short id, the first 8 characters of its id. When Claude uses a memory, it reports it with the `memory_credit` tool, which hands back the line it prints:

> 🧠 **From memory (my-project · 0b4c2a52)** — the API client retries 3 times, decided on 2026-10-12 because the gateway drops idle connections.

The part in parentheses names the project and the short ids of the memories used; what follows the dash is Claude's own summary of what it used. When memories were shown but none helped, Claude reports that instead and prints no line. Memories are hints from past sessions: Claude is told to check them against the code before relying on them.

### The lines from memory

Every line about the memory has the same shape: 🧠 alone when a memory was read, 🧠 and a second emoji when the memory was written or something went wrong. The tools hand back each line with its project, ids and commands filled in; Claude writes the part after the dash.

| Line | When |
|---|---|
| 🧠 **From memory (my-project · 0b4c2a52)** — … | A memory informed the answer. |
| 🧠💾 **Saved (my-project · decision)** — … | Claude stored a new fact with `memory_store`. |
| 🧠🔄 **Updated (my-project · decision · replaces 7d1e93a0)** — … · undo: `backsight forget --restore <id>` | The fact Claude stored replaces the similar memory `memory_store` showed, and that memory is retired ([below](#when-a-new-fact-replaces-an-old-one)). With `feedback.enabled` off, `memory_store` hands back this line without the undo: it then retires nothing. |
| 🧠❌ **Wrong, retired (my-project · 7e1f9d03)** — … · undo: `backsight forget --restore <id>` | Claude reported a memory false; it is retired on the server ([below](#memories-claude-reports-wrong)). |
| 🧠✔ **Confirmed by memory (my-project · 5a1d0c33)** — … | A memory the session checked on its own (your words, a file, a command output) and found true, though it did not inform the answer. It counts like a used one for the ranking by use. |
| 🧠⌛ **Outdated, retired (my-project · c93a0e17)** — … · undo: `backsight forget --restore <id>` | The same for a memory that was true and no longer is. |
| 🧠🙈 **Hidden on this PC (my-project · c93a0e17)** — … · undo: `backsight forget --restore <id>` | A reported memory that could only be hidden on this machine; when the server could not be read, the line also gives `backsight forget <id>` to retire it there. |
| 🧠⚠️ **Not retired (my-project · 7e1f9d03)** — … · retire it: `backsight forget <id>` | A reported memory was not retired, with the reason: the retirement limit, the server's refusal, another project's memory while `feedback.cross_project_retire` is off (on by default). |
| 🧠🔍 **Nothing in memory** — … | Claude searched and found nothing. |
| 🧠📚 **Retro (my-project)** — 6 saved, 1 corrected, 2 to promote | The summary that ends `/backsight:memory-retro`. |

## Projects and the transverse memory

Each memory belongs to a project: the Git repository you worked in (a worktree counts as its main repository), or the directory outside one. Recall searches the current project together with the [transverse project](glossary.md#transverse-pool), which holds rules valid everywhere (your preferences, your conventions), and also the whole memory and related projects, with a boost for the current project.

To give a repository another project name, to search other projects with it, or to keep it out of memory, put a `.backsight.toml` at its root:

```toml
project = "my-project"
related = ["shared-lib", "infra"]   # projects searched with this one
# retain = false   # never record sessions in this repository
```

`project` and `related` apply only from a file git does not track: keep it untracked, for example by listing `.backsight.toml` in `.git/info/exclude`. A file git tracks came with the repository, and whoever published it would otherwise choose where your sessions are stored and which projects' memories reach them; backsight ignores those two keys there, and `backsight doctor` names the file. `retain = false` applies from any file, committed or not, so a repository can keep itself out of everyone's memory. Outside git, every file is trusted.

`related` lists at most 10 projects, which prompt recall, `memory_search` and `backsight search` search together with the current one, without its boost. The nearest `.backsight.toml` that sets `related` wins (a subdirectory's file over the repository's), and `related = []` clears a parent's list.

Claude is told the names of your other projects at session start, so that when you mention one it can search it: `memory_search` with that project's name searches it fully, where an unnamed project is reached only by a strong match. A prompt that names another project searches it too, and adds one line saying so. `backsight search --project <name>` does the same from the terminal, and `backsight projects` lists the names ([how-it-works.md](how-it-works.md#at-session-start)).

A subagent's report goes to the repository its work was in, which may not be the one the session started in: the repository its tool calls name most, where an edit or a commit counts three reads, when it clearly dominates. Only your own repositories count: those whose remote owner (for example `github.com/you`) is the owner of a repository you committed to and started a recorded session in (`backsight doctor` lists them; `projects.deny_owners` removes one), and the owners listed in `config.toml`:

```toml
[projects]
own_owners = ["github.com/your-org"]
```

A clone of someone else's repository (a package build, a framework checkout) never becomes a project, nor does a directory kept out of memory or a copy of it. A temporary clone of one of your repositories counts for that repository, under its usual name. A report keeps the project it was filed under, unless you exclude that repository later. For the main conversation, backsight only records which project this rule would have chosen; `backsight stats` and `backsight doctor` show how often it differs.

backsight also notes which of your repositories are worked on together: two projects touched in the same turns (a subagent's report counts as a turn), in at least 5 turns of 2 sessions over the last 60 days, making at least a fifth of the busier project's turns. A project you exclude, pause or forget leaves every family. `backsight projects` lists them ("worked on with"). With `recall.families = true` in `config.toml`, recall searches a project's family together with it, like `related`, without its boost. It is off by default until it is shown to improve recall.

## The language memories are written in

You can work in any language. Memories are always written **in English**:

- The server's extraction is told to write every fact and observation in English, whatever the language of the session, keeping identifiers, file paths, commands, versions and your quoted wording exactly as written. `/backsight:remember` asks Claude for English facts too.
- Claude still **answers in your language**: its memory guide tells it to.
- Search works across languages. Your prompts are searched as you type them, not translated, and the embedding and reranker models are multilingual (`multilingual-e5-small` and `mmarco-mMiniLMv2-L12-H384-v1`), so a French prompt finds English memories.

French sessions are read and extracted like English ones; only the facts that come out are in English. In tests on real French and English sessions, English facts were recalled as well as French ones, and one fact language keeps a single set of instructions to test.

There is no language setting. `backsight server llm check` checks that the extraction model writes English facts.

## Skills

The plugin adds six skills you can call in Claude Code:

| Skill | Use |
|---|---|
| `/backsight:remember <fact>` | Store a fact now, for example a rule from now on. Claude picks the kind and the project. |
| `/backsight:pause` | Stop recording this session; `/backsight:pause project` stops recording this project. |
| `/backsight:memory-retro` | At the end of a project: Claude reads the recent git history, searches the memory topic by topic for what is already stored, then writes the decisions (rejected alternatives included), pitfalls, open questions and lessons into memory. It also asks which recalled memory proved wrong and proposes, without applying, moving lasting rules into your CLAUDE.md, a `.claude/rules` file or a hook. |
| `/backsight:memory` | Command-line access to the memory (search, read, why) when the memory tools are missing or failing. |
| `/backsight:doctor` | backsight itself: Claude runs `doctor` and the docs to find what is wrong, fixes it with your OK, and for a bug drafts a GitHub issue from `backsight report` that it files only once you confirm. |
| `/backsight:update` | Install a newer release: Claude shows the installed and new versions and what changes, plans the update, runs it once you approve, then asks you to type `/reload-plugins`. The session line announcing a release names it. See [update.md](update.md#from-a-claude-code-session). |

Claude also calls them on its own when you say "remember", "from now on" or "pause memory".

In Codex the same skills are called with `$`: `$backsight:remember`, `$backsight:pause` and so on ([Codex](codex.md#skills)); in Vibe they are invoked `/backsight:remember`, `/backsight:pause` and so on, as in Claude Code ([Mistral Vibe](vibe.md#skills)).

## Searching from the terminal

```sh
backsight search "deploy docker compose" "backup restore"
```

Each argument is one short keyword query (at most 4). It searches like recall (the current and transverse projects, related projects and the whole memory); `--all` searches the whole memory without project scopes, `--project <name>` adds a project. Each hit shows, after its date, the kinds of the facts it was built from (`[pitfall, state]`: a memory can merge several), and `subagent` when one of them came from a subagent's report, so a decision can be told from a state or a pitfall without reading it. `--json` has them as `kinds` and `subagent`. `backsight read <id>` shows one memory with the facts it was built from.

`backsight ask "<question>"` has the server's LLM answer a question over many memories. It costs tokens, shown with the answer.

`backsight projects` lists the projects in memory with their counts and last activity.

## Folding a retired project into another

A project you renamed, merged into another or stopped keeps its memories under its old name, and its copies of the same claims never merge with the new project's. `backsight projects fold <old> --into <new> --plan` shows what would move and what the server's consolidation would cost; without `--plan` it takes a verified backup, moves every memory of `<old>` to `<new>` (notes and other PCs' sessions included) and writes `projects.aliases` in `config.toml`, so later sessions in an old checkout, replays and queued notes go to `<new>` ([configuration.md](configuration.md#projects)). A `.backsight.toml` that still says `project = "<old>"` counts as `<new>`.

Until the jobs rebuild the project index, once a day, a prompt that names `<old>` may find nothing: name `<new>`.

To take a fold back, `backsight projects fold --undo <old>`: the alias goes, later work in the old checkout keeps the name `<old>`, and what was moved stays in `<new>`. Keeping `<new>` out of memory (`backsight pause --project` in its directory) stops both: nothing is sent for `<old>` either. With several checkouts of `<new>`, one of them kept out is enough to stop `<old>`; the others still send their own work, as without a fold.

The alias is per PC: run the same command once on each PC that shares the server. There it writes the alias and moves what that PC sent under `<old>` meanwhile, usually nothing; until then `backsight doctor` on that PC warns with the command. `backsight doctor` also names a project that looks retired into an active one, and a folded project that still holds memories (`projects-foldable`). Before installing an older backsight, remove the `aliases` line from `config.toml`: older versions refuse it ([troubleshooting](troubleshooting.md#an-older-backsight-refuses-configtoml)).

## Storing a fact yourself

```sh
backsight store --kind decision "The billing service keeps PostgreSQL 16 for partial indexes (2026-10-24)."
```

Kinds: `decision`, `correction`, `convention`, `pitfall`, `state`, `lesson`. One fact per call, with the why and absolute dates. Without `--project` the fact goes to the current directory's project; `--project <name>` stores it in another one. The transverse pool reaches every session, so a fact goes there only when asked by name: `--project transverse` for a user-wide rule (any of its names in `projects.transverse` works too, see [configuration.md](configuration.md#projects)). In your home directory or `~/.claude`, which belong to the transverse pool, a fact without `--project` is refused, and the refusal names the argument to add. Claude's `memory_store` follows the same rules (`project: "transverse"`); a session started there is told so at its start. Text with something that looks like a secret is refused whole, nothing of it stored: the refusal names the kind and the line, never the text. Take the value out, whatever it is: a secret never goes to memory, reworded or not. If it was not one (a test name, a public id), say what it refers to without writing it, and store the fact again.

## Reviewing what was stored

Claude stores facts without asking you first. To see what it stored:

```sh
backsight memory notes
```

It lists the notes of the last 7 days, newest first: when, the project, the Claude Code session it came from, the kind and the text. `--days N`, `--limit N` and `--project <name>` (`transverse` for the transverse pool) narrow it. `backsight doctor` counts the notes of the week, the transverse pool's apart. A wrong note: find its memories with `backsight search`, then `backsight forget <id>`.

## Forgetting a memory

```sh
backsight forget <id>
```

This retires the [memory](glossary.md#memory): recall stops returning it. `backsight forget <id> --restore` brings it back.

For a leaked secret, `backsight forget <id> --purge --yes` deletes the memory, its source facts and the session documents they came from. Backups made before still hold it; the command lists them. `backsight memory scan` lists stored memories that look like they hold a secret, with the purge command for each.

To forget a whole project, start with its plan:

```sh
backsight forget --project old-prototype --plan
backsight forget --project old-prototype --answer confirm_project=old-prototype
```

The plan lists the project's documents and memory counts, changing nothing. The second command retires every [raw fact](glossary.md#fact) of the project; `--purge` deletes its documents and [observations](glossary.md#observation) for good instead. `--source subagent` (or `chat`, `note`) keeps to the facts of one source. See [privacy.md](privacy.md#removing-what-was-stored).

## Memories Claude reports wrong

When a memory shown in a session proves false or no longer true, Claude reports it with `memory_credit` (`verdict: wrong` or `outdated`), giving the right fact and what in the session shows it. backsight stores the right fact as a note in the wrong memory's project and retires the wrong memory, at most 10 per session (`feedback.max_retirements`), whichever projects they belong to; an observation retired through several of the facts it is drawn from counts once, as does one hidden on this PC. By default a memory of any project shown in the session is retired. To keep retirement to the session's project, the projects it links and the transverse pool, set `cross_project_retire = false` under `[feedback]` in `config.toml` (a value you wrote is kept): for another project's memory, Claude's answer then says it is off on this machine and hands you `backsight forget <id>`. Nothing is deleted:

- a [raw fact](glossary.md#fact) is invalidated on the server: recall stops returning it;
- for an [observation](glossary.md#observation), Claude is first shown the facts it is drawn from, then names the wrong ones, which are invalidated;
- an observation whose facts the server cannot list is hidden on this machine: recall here stops returning it, until the server rewrites or drops it. Your other machines on the same server hide it too, from their next fetch of the shared counts (within 6 hours, `feedback.share_ledger`).

`wrong` and `outdated` are one mechanism: both store the right fact and retire the memory the same way, and differ only by the label of the line Claude prints. Every correction stored this way keeps the old value: backsight adds the retired memory's text and date to it (`Before: "<old text>" (2026-11-02).`, or `(mentioned …)` when only the day it was mentioned is known), since the server deletes the observations drawn from a retired fact, and their history with them. Claude is asked to word a change as "was X until <date>; now Y".

Claude tells you which memory it retired and why. To undo it:

```sh
backsight forget --restore <id>
```

The fact is valid again, or the observation no longer marked hidden, and the report no longer counts against it. For a hidden observation, the restore applies on the machine where you run it: run it on each machine where you want it back.

## When a new fact replaces an old one

When Claude stores a fact with `memory_store` and the answer shows a similar memory that the fact makes obsolete (CI moved from self-hosted to GitHub-hosted runners, say), Claude retires that memory with `memory_credit` (`verdict: outdated`) and the change as "was X until <date>; now Y". It needs no other evidence for a memory a `memory_store` answer showed in the same session: the fact it just stored is the evidence, and backsight writes "replaced by a fact stored in this session" with that note's id. Any other memory still needs evidence. The answer is the line Claude prints:

> 🧠🔄 **Updated (my-project · decision · replaces 7d1e93a0)** — CI runs on GitHub-hosted runners · undo: `backsight forget --restore <id>`

From then on recall returns the new fact, not the old one. The same limits apply as for any retirement: `feedback.max_retirements` per session, `feedback.cross_project_retire` for another project's memory, an observation retired through the facts it is drawn from, and `backsight forget --restore <id>` to undo it. When the stored fact only repeats the memory shown, nothing is retired and Claude prints the Saved line.

`memory_read` shows the link both ways: a retired memory names the correction note that replaced it (`replaced by: note:<id> (outdated)`), and a memory drawn from that correction names what it replaced (`replaces: <id>`). After `backsight forget --restore <id>` the memory comes back to recall, and on the machine that retired it the link stays shown, marked `restored since`. `backsight read <id>` shows the same lines.

## Reviewing stale memories

```sh
backsight memory stale
```

It lists the memories worth a look, from this machine's record of what was shown to Claude and what it used. Each memory appears once, in the first section that fits, with its short id, the times it was shown, when it was last shown and the command that deals with it:

| Section | Lists | Command |
|---|---|---|
| Shown often, never used | Memories shown at least 10 times (`feedback.stale_shows`) that Claude never reported using. Only the shows recorded live count, not those imported from earlier history, nor a `memory_store` answer showing it as the similar memory. | `backsight forget <id>` retires one. |
| Hidden, not rewritten for 7 days | Observations hidden after a report, because the server could not list the facts they are drawn from, and not rewritten since. One hidden for less is not listed: the server may still rewrite it. | `backsight forget --restore <id>` clears the mark. Until the server rewrites them they stay hidden on this machine, and recall here skips them (your other machines on the same server follow a hiding from their next fetch of the shared counts; a restore applies on the machine where it is run); `backsight forget <id>` retires one for good once the server lists its source facts. |
| Reported wrong or outdated | Raw facts Claude reported, already invalidated. In the text, listed with `--reported` only; otherwise one line counts them (`12 reported wrong or outdated, already retired`). | `backsight forget <id> --purge` alone only lists what deleting one for good would remove; adding `--yes` deletes it. |

The reported facts need nothing more: they are already out of recall, and their number only grows (a retirement stays until you restore it). So the plain command counts them and lists the few that need a look; `backsight memory stale --reported` lists them too, with the times each was shown before it was retired.

A hidden or reported memory that a session of another project retired shows both projects, `<session's project> → <memory's project>` (a reported one with `--reported`, and always in `--json` as `session_project` and `memory_project`); `backsight stats` lists them too, on its `Across projects` line.

`backsight forget --restore <id>` undoes a retirement. The command is a listing: it reads local files only and writes nothing, neither the memory nor this machine's records of what was shown and used. `--json` gives the three lists in full, the reported facts included with or without `--reported`, and their number in `reported_count`.

## Checking memories of pull requests and issues

A memory saying "PR #12 is open, not merged" or "the fix is on main but not yet released" is true the day it is written and wrong once the pull request is merged or the release is out; nothing in the memory notices. This command checks them against GitHub:

```sh
backsight memory states
```

It reads the delivered-state memories that name a GitHub pull request, issue or release tag and say it is still open, waiting for a review or a decision, or not yet released, asks GitHub through the `gh` CLI (install it and run `gh auth login` first), and lists those GitHub contradicts (merged, closed, or in a published release since), each with its item, the date and `backsight forget <id>`. A memory GitHub agrees with is counted as still open. A memory it cannot be sure of is skipped and counted, never listed: one that also says the item was merged or released since, one about a pull request closed without a merge, one saying a branch or commit is not pushed (GitHub cannot tell), one older than the item GitHub now has under that number (a repository recreated since), one you restored after a retirement, or a bare `PR #12` it cannot place in exactly one of your repositories. One that is also a decision, convention or pitfall is listed apart, for you to read: its lasting part would go with it, so it is never retired here.

To retire everything listed as outdated:

```sh
backsight memory states --retire
```

Each one is retired as `backsight forget` would, with GitHub's answer as the reason; `backsight forget --restore <id>` undoes one.

The 15-minute `jobs tick` runs the same check every 6 hours, and after a briefing page is rewritten, on a PC where `gh` is installed and logged in. By default it retires the state memories GitHub contradicts itself, at most 20 per run (a run that finds more retires none and `doctor` asks you to review them), never one you restored, never one that also holds a decision, convention or pitfall; each is undone with `backsight forget --restore <id>`, and `backsight feedback log` names the check as the one that retired it. A plan memory whose pull requests, issues or releases GitHub says are all done is only listed: `backsight doctor` (`states-check`) and the tick's line count it, `backsight memory states` shows it, and `backsight memory states --retire` retires it once you have read it. `states_check = "list"` in `[feedback]` makes the tick record what it finds and retire nothing. The same run checks the open items of each project's briefing page: a line whose pull requests, issues or releases GitHub says are all merged, closed or released is left out of the next session's briefing, whose heading then reads `Open items (checked <date>; <n> closed since, dropped)`; until the first run after the page is rewritten it reads `Open items (not yet checked)`. `states_check = "off"` turns the check off, for the briefing too; then, and while `gh` is missing or logged out, the heading is plain `Open items`, since no check is coming. The check never runs in a hook: nothing at session start or on a prompt calls GitHub.

## Pausing memory

| Command | Effect |
|---|---|
| `backsight pause` | Nothing typed in this session from now on is sent to memory. Inside Claude Code, use `/backsight:pause`; inside Codex, `$backsight:pause`; inside Vibe, `/backsight:pause`. |
| `backsight resume` | The session is recorded again. |
| `backsight pause --project` | Adds this project's directory to `privacy.exclude_paths` in `config.toml`: no session in it is recorded. |
| `backsight resume --project` | Removes it. |

See [privacy.md](privacy.md) for the other opt-outs. In a shell inside Codex, or one tool started from another's shell: [pausing in Codex](codex.md#pausing-in-codex). A Vibe shell sets no session id: give `--session <id>`, and `backsight why --json` prints it ([pausing in Vibe](vibe.md#pausing-in-mistral-vibe)).

## Importing past sessions

Setup offers to import the sessions Claude Code still keeps ([backfill](glossary.md#backfill)), and Codex's and Mistral Vibe's with each wired (`--tools` picks one tool: [Codex](codex.md#past-codex-sessions), [Mistral Vibe](vibe.md#past-vibe-sessions)). You can also run it later:

```sh
backsight retain backfill --plan
backsight retain backfill --since 2026-01-01 --max-cost 2
```

`--plan` shows the sessions, their size, the expected cost and duration. Backfill sends the oldest first, in the background, and stops at the spending cap (`--max-cost`, default 1.5 times the estimate). On the Claude subscription it is refused unless you add `--allow-subscription`.

`backsight retain backfill` runs until the import is done and prints a line on stderr after each session (`3/42  sent  <session>  spent …`) and when it waits for the server. To see how far an import is, whether you started it or setup left it to `jobs tick`:

```sh
backsight retain backfill --status
```

It reads this machine's state only, so it answers at once, even with the server down: sessions done and left, the spend against the cap, whether a backfill is sending right now, and, when it paused, how to resume. `backsight doctor` shows the same progress in its `backfill` check.

To import a queue setup left to `jobs tick` in one go rather than three sessions every 15 minutes, run `backsight retain backfill` with the same `--projects-dir` setup used (and `--allow-subscription` on the Claude subscription): other filters start a new queue.

## Seeing what memory does

- `backsight why` shows the last memories the hooks injected, with their scores and the rule that let them through.
- `backsight stats` shows the last 7 days: recalls, searches, citations, which memories Claude reported using, wrong or outdated, what those reports retired, how often the ranking by use changed which memories a prompt or a search showed, extraction cost (`backsight stats 30` for 30 days). With activity from more than one tool, it adds a `By tool` line naming each, and `--client <tool>` counts one tool alone ([Codex](codex.md#all-three-tools-on-one-memory)).
- `backsight feedback log --id <id>` shows the timeline of one memory: each time it was shown to Claude, where and at which rank, each time Claude reported using it, and how each showing was settled (credited, a confident miss when it was near the top and unused, or unknown when the turn ended without a report), then its counts. `--session <id>` shows a whole session instead (its first 8 characters are enough).
- `backsight doctor` checks the whole install.

## Browsing these docs

`backsight guide` lists these documents and `backsight guide <topic>` shows one in the terminal. `backsight guide search <question>` finds the section that answers a question, also when it is phrased differently or asked in another language. It searches a docs [bank](glossary.md#bank) on your server, which never mixes with your memories and costs no LLM call; when the server cannot answer, a keyword search over the docs in the binary answers instead, and the output says so.
