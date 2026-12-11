package retain

import (
	"regexp"
	"strings"
)

// The answers memory_store refuses a note with, as formats. A transcript
// keeps them, and a backfill reads them back (Refused): one whose wording
// changes goes to olderRefusals as it was.
const (
	RefusedKind         = "kind %q: one of %s"
	RefusedEmpty        = "empty text"
	RefusedName         = "project: one line, at most 64 characters, no control characters"
	RefusedSecret       = "nothing stored: %s has something that looks like a secret (%s). %s"
	RefusedPaused       = "memory is paused for this session (%s): nothing stored"
	RefusedPauseUnknown = "not stored: a session is paused and this server cannot tell which session it belongs to (%s); resume it, or store from the shell with backsight store"
	RefusedNoSession    = "not stored: this call names no session, so its session's pause and directory cannot be checked; store from the shell with backsight store"
	RefusedDirectory    = "this directory is excluded from memory (%s): nothing stored"
	RefusedTurnDir      = "a directory of this turn is excluded from memory (%s): nothing stored"
	RefusedProject      = "project %s is excluded from memory (%s): nothing stored"
	RefusedFold         = "project %s is folded into %s, kept out of memory on this PC (%s): nothing stored"
	RefusedNoProject    = "nothing stored: this directory belongs to the transverse pool, whose notes reach every project, so the note must name its project. " +
		"Store it again with %s for a user-wide rule, else with %s, the exact name of the project the fact belongs to"
)

// olderRefusals are the wordings of earlier versions.
var olderRefusals = []string{
	"this directory belongs to the transverse pool, whose notes reach every project: add %s for a user-wide rule, or name the project the fact belongs to; nothing stored", // until 2026-12-10
	"the text holds a secret (%s): remove it, secrets never go to memory",                                                                                                  // until 2026-12-11
}

// declined is how Claude Code answers a call the user said no to.
const declined = "The user doesn't want to proceed with this tool use"

var refusals = func() *regexp.Regexp {
	var alts []string
	for _, format := range append([]string{RefusedKind, RefusedEmpty, RefusedName, RefusedSecret, RefusedPaused, RefusedPauseUnknown,
		RefusedNoSession, RefusedDirectory, RefusedTurnDir, RefusedProject, RefusedFold, RefusedNoProject, declined}, olderRefusals...) {
		alts = append(alts, strings.NewReplacer("%q", ".*?", "%s", ".*?").Replace(regexp.QuoteMeta(format)))
	}
	return regexp.MustCompile(`(?s)^(?:` + strings.Join(alts, "|") + `)`)
}()

// Refused reports whether answer, what a memory_store call was answered,
// is one of backsight's refusals of the note itself (what it says, or where
// it was said, must not reach the memory) or the user's own. Any other failure (the connection
// closed, a time limit, an outbox that could not be written, writing turned
// off for another integration) refused nothing: the note is still the
// user's to import.
func Refused(answer string) bool { return refusals.MatchString(strings.TrimSpace(answer)) }
