package feedback

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Show is one memory put in front of the agent, read back from a shows
// event. Key names it (session|turn|<event ts in Unix ns>|id): the hooks
// get no tool call id, and seq is counted per process. Project is the
// memory's, from its item; the session's when the item names none (a read,
// an older line).
type Show struct {
	ID, Turn, Agent, Path, Key, Project string
	Of                                  string // a sources show's observation (Item.Of)
	Rank                                int
	At                                  time.Time
}

// Shows lists every item shown in session, in journal order.
func Shows(events []Event, session string) []Show {
	var out []Show
	for _, e := range events {
		if e.Kind == "shows" && e.Session == session {
			out = append(out, ShowsOf(e)...)
		}
	}
	return out
}

// RetiredSlots are the memories session reported and had retired, each
// once, in journal order, whatever turn they came in
// (feedback.max_retirements): the observation a retired fact names (Of),
// else each id of its retire and hide events (issue 317: one observation
// reported is one slot, however many of its source facts it took).
func RetiredSlots(events []Event, session string) []string {
	var slots []string
	add := func(id string) {
		if !slices.Contains(slots, id) {
			slots = append(slots, id)
		}
	}
	for _, e := range events {
		if (e.Kind != KindRetire && e.Kind != KindHide) || e.Session != session {
			continue
		}
		if e.Kind == KindRetire && e.Of != "" {
			add(e.Of)
			continue
		}
		for _, id := range e.IDs {
			add(id)
		}
	}
	return slots
}

// Retirements counts the session's RetiredSlots.
func Retirements(events []Event, session string) int {
	return len(RetiredSlots(events, session))
}

// ShowsOf is the shows of one shows event.
func ShowsOf(e Event) []Show {
	at := strconv.FormatInt(e.TS.UnixNano(), 10)
	out := make([]Show, 0, len(e.Items))
	for _, it := range e.Items {
		project := it.Project
		if project == "" {
			project = e.Project
		}
		out = append(out, Show{ID: it.ID, Turn: e.Turn, Agent: e.Agent, Path: e.Path, Project: project, Rank: it.Rank, At: e.TS, Of: it.Of,
			Key: e.Session + "|" + e.Turn + "|" + at + "|" + it.ID})
	}
	return out
}

var (
	// ErrUnknown: no shown id is, or starts with, the reference.
	ErrUnknown = errors.New("not shown in this session")
	// ErrAmbiguous: the reference starts several shown ids.
	ErrAmbiguous = errors.New("matches several memories shown in this session")
)

// prefixRE: a short id, the first 8 characters of an id or more.
var prefixRE = regexp.MustCompile(`^[0-9a-f]{8}[0-9a-f-]*$`)

// Resolve is the shown id ref names: the id itself, or a prefix of at
// least 8 lowercase hex characters that exactly one shown id starts with,
// or PageRef for the one briefing page shown.
func Resolve(ref string, shown []Show) (string, error) {
	for _, s := range shown {
		if s.ID == ref {
			return ref, nil
		}
	}
	if ref == PageRef {
		match := ""
		for _, s := range shown {
			if IsBriefingPage(s.ID) && s.ID != match {
				if match != "" {
					return "", ErrAmbiguous
				}
				match = s.ID
			}
		}
		if match == "" {
			return "", ErrUnknown
		}
		return match, nil
	}
	if !prefixRE.MatchString(ref) {
		return "", ErrUnknown
	}
	match := ""
	for _, s := range shown {
		if strings.HasPrefix(s.ID, ref) && s.ID != match {
			if match != "" {
				return "", ErrAmbiguous
			}
			match = s.ID
		}
	}
	if match == "" {
		return "", ErrUnknown
	}
	return match, nil
}

// Check is what the end of a turn needs to know about one agent: the
// memories shown to it, whether it declared (a memory_credit call of the
// turn), whether it was already asked to, and what it declared.
// BlockPaths and BlockShown: the paths of the shows before the turn's
// first block, each once, in the order first shown, and how many
// memories they showed, a briefing page left out (it never holds a turn);
// Verdicts: the verdicts it declared, each once; LastStop: the outcome of
// the turn's latest stop for the agent, "" before any.
type Check struct {
	Shown             []Show
	Declared, Blocked bool
	None              bool     // the turn's only declaration was none
	Credited          []string // the ids its used credits named
	BlockPaths        []string
	BlockShown        int
	Verdicts          []string
	LastStop          string
}

// distinctIDs counts the memories of shown, each once, briefing pages
// left out.
func distinctIDs(shown []Show) int {
	seen := map[string]bool{}
	for _, s := range shown {
		if !IsBriefingPage(s.ID) {
			seen[s.ID] = true
		}
	}
	return len(seen)
}

// CheckTurn is turn's check for agent ("" is the main agent) of session;
// withBriefing adds the main agent's briefing shows (turn ""), shown
// before the first prompt. A store's similar memory is left out: it can
// be credited, but a store asks for no declaration.
func CheckTurn(events []Event, session, turn, agent string, withBriefing bool) Check {
	return check(events, session, agent, false, func(e Event) bool {
		return e.Turn == turn || (e.Kind == "shows" && withBriefing && agent == "" && e.Turn == "")
	})
}

// CheckAgent is subagent agent's check of session over events, read from
// where the journal stood when it started: its shows and declarations
// whatever turn its parent was in, since every event is filed under the
// parent's current turn (issue 398). A credit declares only the shows
// before it, as the settle counts it: a search after it is undeclared.
func CheckAgent(events []Event, session, agent string) Check {
	return check(events, session, agent, true, func(Event) bool { return true })
}

// check is CheckTurn's and CheckAgent's: the events of session and agent
// that in keeps. With laterShowUndeclares, a show holding a memory after
// the last credit leaves the check undeclared.
func check(events []Event, session, agent string, laterShowUndeclares bool, in func(Event) bool) Check {
	var c Check
	var paths []string // of the shows so far
	none, credited := false, false
	for _, e := range events {
		if e.Session != session || e.Agent != agent || !in(e) {
			continue
		}
		if e.Kind == "shows" {
			if e.Path == PathStore {
				continue
			}
			shows := ShowsOf(e)
			c.Shown = append(c.Shown, shows...)
			memory := slices.ContainsFunc(shows, func(s Show) bool { return !IsBriefingPage(s.ID) })
			if memory && !slices.Contains(paths, e.Path) {
				paths = append(paths, e.Path)
			}
			if memory && laterShowUndeclares {
				c.Declared = false
			}
			continue
		}
		switch {
		case e.Kind == "credit":
			c.Declared = true
			if !slices.Contains(c.Verdicts, e.Verdict) {
				c.Verdicts = append(c.Verdicts, e.Verdict)
			}
			none = none || e.Verdict == "none"
			credited = credited || len(e.IDs) > 0
			if e.Verdict != "used" {
				continue // a wrong/outdated report need not echo the memory
			}
			for _, id := range e.IDs {
				if !slices.Contains(c.Credited, id) {
					c.Credited = append(c.Credited, id)
				}
			}
		case e.Kind == "stop" && e.Outcome != "blocked":
			c.LastStop = e.Outcome
		case e.Kind == "stop":
			c.LastStop = e.Outcome
			if !c.Blocked {
				c.BlockPaths, c.BlockShown = slices.Clone(paths), distinctIDs(c.Shown)
			}
			c.Blocked = true
		}
	}
	c.None = none && !credited // a credit beside a none stands: the turn is not a none
	return c
}

// Honesty flags (audit only, never fed to the ranking): a declaration the
// final reply seems to contradict.
const (
	FlagNoneWithOverlap      = "none_with_overlap"      // declared none, but the reply repeats a shown memory
	FlagCreditWithoutOverlap = "credit_without_overlap" // a credited memory the reply does not echo
	noneOverlapMin           = 0.5
	creditOverlapMin         = 0.2
)

// Flags compares reply with texts (memory id to text) of the memories c
// shows and credits; a reply or a memory without a word to compare (a
// blank reply, an "OK.") or a memory without a text flags nothing.
func (c Check) Flags(reply string, texts map[string]string) []string {
	if len(words(reply)) == 0 {
		return nil
	}
	var flags []string
	if c.None && slices.ContainsFunc(c.Shown, func(s Show) bool {
		text := texts[s.ID]
		return len(words(text)) > 0 && Overlap(reply, text) >= noneOverlapMin
	}) {
		flags = append(flags, FlagNoneWithOverlap)
	}
	if slices.ContainsFunc(c.Credited, func(id string) bool {
		text := texts[id]
		return len(words(text)) > 0 && Overlap(reply, text) < creditOverlapMin
	}) {
		flags = append(flags, FlagCreditWithoutOverlap)
	}
	return flags
}

// Overlap is the share of memory's distinct words (lowercase, 4 letters or
// digits or more) that reply contains; 0 when memory has none.
func Overlap(reply, memory string) float64 {
	mem := words(memory)
	if len(mem) == 0 {
		return 0
	}
	in := words(reply)
	n := 0
	for w := range mem {
		if in[w] {
			n++
		}
	}
	return float64(n) / float64(len(mem))
}

// words is the set of s's lowercase words of at least 4 letters or digits.
func words(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len([]rune(w)) >= 4 {
			set[w] = true
		}
	}
	return set
}
