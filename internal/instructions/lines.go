package instructions

import "strings"

// The feedback lines (v9): every line a tool hands the agent to print, or
// a text asks it to write, reads "> 🧠<emoji> **<label> (<project> ·
// <what>)** — <text>". 🧠 alone: a memory was read; 🧠 and one emoji: a
// write or a problem, at most two emoji per line as on the status line.
const (
	emojiSaved      = "💾"
	emojiUpdated    = "🔄"
	emojiWrong      = "❌"
	emojiOutdated   = "⌛"
	emojiHidden     = "🙈"
	emojiNotRetired = "⚠️"
	emojiNothing    = "🔍"
	emojiRetro      = "📚"
	emojiConfirmed  = "✔"
)

// NothingLine answers an empty search; RetroLine opens a retro's summary.
// Constants: the guide and the gate reason are.
const (
	NothingLine = "> 🧠" + emojiNothing + " **Nothing in memory** — <topic>"
	RetroLine   = "> 🧠" + emojiRetro + " **Retro (<project>)** — <n> saved, <n> corrected, <n> to promote"
)

func line(emoji, label, scope, text string) string {
	return "> 🧠" + emoji + " **" + label + " (" + scope + ")** — " + text
}

// short is an id as the memories shown carry it: its first 8 characters.
func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// CreditLinePrefix and ConfirmedLinePrefix start every CreditLine and
// ConfirmedLine: memory_credit's used and confirmed answers are these
// lines alone, and the hook knows an accepted credit by them.
const (
	creditLabel         = "From memory"
	confirmedLabel      = "Confirmed by memory"
	CreditLinePrefix    = "> 🧠 **" + creditLabel + " ("
	ConfirmedLinePrefix = "> 🧠" + emojiConfirmed + " **" + confirmedLabel + " ("
)

// CreditLine is the line memory_credit hands back for the agent to print:
// the memories of one project it used, by short id.
func CreditLine(project string, ids8 []string) string {
	return line("", creditLabel, project+" · "+strings.Join(ids8, ", "), "<the facts you used, in your words>")
}

// ConfirmedLine is the line memory_credit hands back for a confirmed
// verdict: the memories of one project that this session established
// independently, by short id.
func ConfirmedLine(project string, ids8 []string) string {
	return line(emojiConfirmed, confirmedLabel, project+" · "+strings.Join(ids8, ", "), "<what this session confirmed, in your words>")
}

// SavedLine and UpdatedLine are memory_store's: a new fact, or one that
// updates id, the memory the tool showed as similar. A note has no memory
// id yet, so the line names its kind. memory_store hands back UpdatedLine
// only where memory_credit is not offered (feedback off): there it is a
// label and retires nothing; elsewhere the Updated line is
// UpdatedRetiredLine, memory_credit's answer.
func SavedLine(project, kind string) string {
	return line(emojiSaved, "Saved", project+" · "+kind, "<the fact, in a few words>")
}

func UpdatedLine(project, kind, id string) string {
	return line(emojiUpdated, "Updated", project+" · "+kind+" · replaces "+short(id), "<the fact, in a few words>")
}

// UpdatedRetiredLine is memory_credit's answer for a memory a
// memory_store answer showed and the agent reported outdated: the stored
// fact of kind replaced it, which is now retired (decision 0096 §5). An
// unknown kind (a store journaled by an older binary) is left out.
func UpdatedRetiredLine(project, kind, id string) string {
	scope := project + " · " + kind + " · replaces " + short(id)
	if kind == "" {
		scope = project + " · replaces " + short(id)
	}
	return line(emojiUpdated, "Updated", scope, "<the fact, in a few words>"+undo(id))
}

// StoreReplacesIt and StoreReplacesOne follow the memories memory_store
// shows, where memory_credit is offered (v25, decision 0096 §5): the store
// alone retires nothing and cannot tell an update from a repeat, so the
// agent that judges the fact replaces a memory retires it with
// memory_credit outdated, whose answer is the Updated line.
const (
	StoreReplacesIt = "If this fact replaces it, call memory_credit with verdict outdated, its id and the change as correction " +
		"(\"was <old value> until <date>; now <new value>\"); evidence can be left out. That retires it, and its answer is the Updated line to print instead of the Saved line."
	StoreReplacesOne = "If this fact replaces one of them, call memory_credit with verdict outdated, that one's id and the change as correction " +
		"(\"was <old value> until <date>; now <new value>\"); evidence can be left out. That retires it, and its answer is the Updated line to print instead of the Saved line."
)

// why is what a wrong or outdated verdict's line says.
func why(verdict string) string {
	if verdict == "outdated" {
		return "<what changed, and what shows it>"
	}
	return "<what was wrong, and what shows it>"
}

func undo(id string) string { return " · undo: `backsight forget --restore " + id + "`" }

// RetiredLine is a memory a wrong or outdated verdict invalidated on the
// server.
func RetiredLine(verdict, project, id string) string {
	emoji, label := emojiWrong, "Wrong, retired"
	if verdict == "outdated" {
		emoji, label = emojiOutdated, "Outdated, retired"
	}
	return line(emoji, label, project+" · "+short(id), why(verdict)+undo(id))
}

// HiddenLine is a memory a verdict hid on this machine only; unread: the
// server could not be read, so the user can retire it there.
func HiddenLine(verdict, project, id string, unread bool) string {
	text := why(verdict)
	if unread {
		text += " · retire it on the server: `backsight forget " + id + "`"
	}
	return line(emojiHidden, "Hidden on this PC", project+" · "+short(id), text+undo(id))
}

// NotRetiredLine is a memory a verdict could not retire, with the reason
// and, when the user can, the command that retires it.
func NotRetiredLine(project, id, reason string, retire bool) string {
	if retire {
		reason += " · retire it: `backsight forget " + id + "`"
	}
	return line(emojiNotRetired, "Not retired", project+" · "+short(id), reason)
}
