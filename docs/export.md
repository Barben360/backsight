# Exporting the memory to files

`backsight export <folder>` writes the memory as Markdown files you can open, search, review or compare: each [observation](glossary.md#observation) with the facts it was drawn from and their dates, and the pages the server writes from them, in one folder per project.

It only reads the server, and it calls no model: it costs nothing.

## Before you export

- **The files are in clear.** They hold your memory as text, readable by you only where they are written (on Windows through an access list: you, SYSTEM and Administrators). On a disk that keeps no permissions, such as many USB sticks, others can read them: the command says so. Mind where you copy them: a synced folder, a git remote or a backup makes them readable to whoever reads that place.
- The export holds what the server has, including what was recorded before you excluded a project.
- Texts, page names, project names, tags and document ids go through the [redaction](privacy.md#redaction) again, so a secret a newer rule recognizes is masked in the files. The ids of memories are written as they are. The command counts the memories and pages concerned. `backsight memory scan` lists the memories and the briefing pages whose text holds a secret, to purge them from the memory itself; it does not look at other pages, nor at names and tags.
- An export is for reading. To save a memory and bring it back, use `backsight backup create` and `backsight restore` ([backups](backups-and-restore.md)).

## Export

```
backsight export ~/memory-export --plan
backsight export ~/memory-export
```

`--plan` reads the memory and prints how many observations and pages each project has, writing nothing.

The folder must be new, or empty, and not the folder a disk is mounted on. backsight never writes into a folder that holds anything, and has no option to replace one.

`--project <name>` (repeatable) exports these projects only; `--project transverse` is the memory every project shares. `backsight projects` lists the names. Memories tagged with several projects, or with none, are then left out. Names are taken as written: a project folded into another ([daily-use.md](daily-use.md#folding-a-retired-project-into-another)) holds no memory after the fold, so export the project it was folded into.

The files appear under the folder's name once they are all written. Until then they are in a folder beside it, whose name ends in `.partial-` and a number: after an error or Ctrl-C it is deleted, and if the computer stops it stays. A folder with `.partial-` in its name is incomplete: delete it.

If memories are added or deleted while it is read, the command reads it again 10 seconds later, and after three tries it stops without writing anything. Run it again once the server is done with your last sessions: `backsight stats pipeline` shows what it still has queued. A memory that comes without its text (an empty one is exported as empty), or of another type than asked for, also stops it: an export never looks complete when the server answered something else.

## What the folder holds

| Path | Holds |
|---|---|
| `index.md` | The projects, with their counts. Start here. |
| `log.md` | The date of the export and the backsight version. |
| `projects/<project>/about.md` | The project's counts, and what is left out. |
| `projects/<project>/observations/` | One file per observation, named by its id, and an `index.md` that lists them by month. |
| `projects/<project>/pages/` | The pages, such as the project's briefing. |
| `several-projects/` | The memories tagged with more than one project. They are in no project's folder. |
| `no-project/` | The memories with no project. |

A project whose name is not a plain lower-case one gets a folder name with a few more characters at its end, so that two projects never share a folder. Its real name is in its `about.md`.

An observation's file starts with a header: its date, its kinds (decision, pitfall…), its tags, when it was last written, and one line per source with the source's id, dates and document. Its text follows, then each source's text.

The files follow the [Open Knowledge Format](https://github.com/GoogleCloudPlatform/knowledge-catalog/tree/main/okf), version 0.2, so tools that read this format can open the folder.

## What is left out

- Facts that no observation of the export is drawn from, for example because the server has not summed them up yet. They are counted in the command's answer, in `index.md` and in their project's `about.md`.
- Pages the server has not written yet, counted in the same places.
- Memories retired with `backsight forget`. An observation drawn from one still names it, as "no longer on the server".
- The text of a source that belongs to another project than its observation: only its id and dates are given.
- What the server keeps beside a memory's text: the context it was extracted with, its metadata, its entities and links.

A memory hidden on this PC after it was reported wrong or never used is exported: the server still holds it.

## Search the files

In the text of a memory, characters that Markdown would read as formatting have a backslash before them, so that a memory cannot add a link or a heading: `snake_case` stays as it is, `[1.3.1]` is written `\[1.3.1\]`. A Markdown viewer shows the text without the backslashes. When you search the files as they are, with `grep` or an editor, search for words rather than for text with brackets, stars or backquotes.

## Compare two exports

The same memory gives the same files, except `log.md`. To see what changed since an older export, export to a new folder, compare, then keep the new one in place of the old, so that the same commands work the next time:

```
backsight export ~/memory-new
diff -r ~/memory-export ~/memory-new
rm -r ~/memory-export
mv ~/memory-new ~/memory-export
```

To keep the history in git, replace the files of your repository with the new export, then delete it:

```
backsight export ~/memory-new
rsync -a --delete --exclude .git ~/memory-new/ ~/memory-repo/
rm -r ~/memory-new
```

`--delete` removes everything else in that repository: keep it for the export alone.

## Importing an export

`backsight import` can read these files, as text: the server extracts new memories from each file, which costs tokens, and the ids and links to the sources are not restored. It is a way to give a project's knowledge to another memory, not to restore one.

```
backsight import ~/memory-export/projects/my-project --project my-project --exclude '**/index.md' --exclude 'about.md' --plan
```

The observations keep their dates, except one drawn from more than about 50 facts: its header is longer than what `backsight import` reads, and it takes the date of its file. Pages take the date of their file too. A folder in this format written by another tool may not: see [what is read](import.md#what-is-read) for the date `backsight import` takes.
