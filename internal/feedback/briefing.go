package feedback

import (
	"slices"
	"time"
)

// KindBriefing: the briefing SessionStart gave a session at its start
// (decision 0100 §2), once per session: its Source (model, observations,
// raw, empty), Arm, InForce and Rules. Neither settled nor folded: the
// settle reports it once the session is over (BriefingOutcomes).
const KindBriefing = "briefing"

// What a page's In force kept after the size cut (Event.InForce).
const (
	InForceKept    = "kept"    // every rule the page wrote fit
	InForceCut     = "cut"     // some of them fit
	InForceDropped = "dropped" // the page wrote rules and none fit
	InForceNone    = "none"    // the page wrote none
)

// BriefingOutcome is what a session did with its briefing over the whole
// session (decision 0100 §3), reported once the session is over. Page:
// a briefing page was shown; PageCredited: a used or confirmed credit
// belongs to a show of it, in any turn, PageTurn the number of that
// first credit's turn (0 when the turn is unknown). A credit belongs to
// the latest show of its memory before it. Items: the memories the
// briefing listed, each once; UsedIDs: those whose briefing show a used
// or confirmed credit of the session belongs to, so not one credited only
// after a search or a prompt showed it again. Turns:
// the session's typed turns; Used: the memories it credited used or
// confirmed, any path, each once, pages left out; FirstSearched: the main
// agent's first typed turn showed memory_search results.
type BriefingOutcome struct {
	Session, Project, Client string
	Source, Arm              string
	InForce                  string
	Rules                    int
	Page, PageCredited       bool
	PageTurn                 int
	Items                    int
	UsedIDs                  []string
	Turns, Used              int
	FirstSearched            bool
}

// briefingSession gathers one session's lines for its outcome.
type briefingSession struct {
	marker   *Event
	last     time.Time
	turnN    map[string]int  // turn id → its number
	typed    []Event         // typed turns, in time order
	listed   map[string]bool // the ids the briefing showed, its page's included
	used     map[string]bool // memories credited used or confirmed, any path
	searches []Event         // the main agent's search shows
	// What credits belong to a briefing show: the page, with the turn of
	// its first one, and the listed memories, in order.
	pageCredited bool
	pageTurn     string
	usedIDs      []string
}

// credited files a used or confirmed credit of id in turn; show is the
// show it belongs to, nil for none.
func (s *briefingSession) credited(id, turn string, show *pendingShow) {
	page := IsBriefingPage(id)
	if !page {
		s.used[id] = true
	}
	switch {
	case show == nil || show.Path != "briefing":
	case page:
		if !s.pageCredited {
			s.pageCredited, s.pageTurn = true, turn
		}
	case !slices.Contains(s.usedIDs, id):
		s.usedIDs = append(s.usedIDs, id)
	}
}

// BriefingOutcomes are the outcomes of the sessions events hold a
// briefing line for, over (their latest line SessionIdle before now) and
// not yet reported by a settle line (Briefed), in the order their
// briefing lines come. Events after now are not seen. A credit belongs
// to the latest show of its memory before it (opening it aside), whatever
// that show took or the tick settled already. Not so in Decide, where a second credit goes
// back to an earlier show not yet credited or settled: here it would
// credit the briefing for what a search gave, or not, by when the tick
// ran.
func BriefingOutcomes(events []Event, now time.Time) []BriefingOutcome {
	by := map[string]*briefingSession{}
	var order []string
	done := map[string]bool{}
	idx := newShowIndex()
	get := func(sess string) *briefingSession {
		s := by[sess]
		if s == nil {
			s = &briefingSession{turnN: map[string]int{}, listed: map[string]bool{}, used: map[string]bool{}}
			by[sess] = s
		}
		return s
	}
	for _, e := range SortByTime(events) {
		if e.TS.After(now) {
			continue
		}
		if e.Kind == "settle" {
			for _, sess := range e.Briefed {
				done[sess] = true
			}
			continue
		}
		if e.Session == "" {
			continue
		}
		s := get(e.Session)
		s.last = laterOf(s.last, e.TS)
		switch {
		case e.Kind == KindBriefing:
			if s.marker == nil {
				m := e
				s.marker = &m
				order = append(order, e.Session)
			}
		case e.Kind == "turn":
			s.turnN[e.Turn] = e.N
			if !e.Machine {
				s.typed = append(s.typed, e)
			}
		case e.Kind == "shows":
			idx.add(e)
			switch {
			case e.Path == "briefing":
				for _, it := range e.Items {
					s.listed[it.ID] = true
				}
			case e.Path == "search" && e.Agent == "":
				s.searches = append(s.searches, e)
			}
		case e.Kind == "credit" && (e.Verdict == "used" || e.Verdict == "confirmed"):
			for _, id := range e.IDs {
				s.credited(id, e.Turn, idx.latest(e.Session, id))
			}
		}
	}
	var out []BriefingOutcome
	for _, sess := range order {
		s := by[sess]
		if done[sess] || now.Sub(s.last) < SessionIdle {
			continue
		}
		out = append(out, s.outcome(sess))
	}
	return out
}

// outcome is s's BriefingOutcome.
func (s *briefingSession) outcome(sess string) BriefingOutcome {
	m := s.marker
	o := BriefingOutcome{Session: sess, Project: m.Project, Client: m.Client, Source: m.Source, Arm: m.Arm, InForce: m.InForce, Rules: m.Rules,
		PageCredited: s.pageCredited, UsedIDs: s.usedIDs, Turns: len(s.typed), Used: len(s.used)}
	if s.pageCredited {
		o.PageTurn = s.turnN[s.pageTurn]
	}
	for id := range s.listed {
		if IsBriefingPage(id) {
			o.Page = true
		} else {
			o.Items++
		}
	}
	if len(s.typed) > 0 {
		first := s.typed[0].Turn
		o.FirstSearched = slices.ContainsFunc(s.searches, func(e Event) bool { return e.Turn == first })
	}
	return o
}
