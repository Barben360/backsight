package feedback

import (
	"errors"
	"path/filepath"
	"time"

	"github.com/Barben360/backsight/internal/state"
)

// Outcomes a settle gives a show.
const (
	OutcomeCredit  = "credit"         // a used credit of its session attached to it
	OutcomeMiss    = "confident_miss" // shown near the top, its agent declared it, and its session did not use it then or later
	OutcomeShown   = "shown"
	OutcomeUnknown = "unknown" // its agent never declared it: undeclared, interrupted or compacted
	// OutcomeForgotten: its memory was forgotten at or after the show,
	// before it settled. Settled so that it is never decided again, and
	// counted nowhere.
	OutcomeForgotten = "forgotten"
)

const (
	// TurnTimeout: a show settles no earlier than this after it was shown,
	// so a credit a few turns later still attaches.
	TurnTimeout = 30 * time.Minute
	// OpenTurnLimit: a show whose turn never ended (no later turn, no
	// stop) settles once this old.
	OpenTurnLimit = 2 * time.Hour
	// SettleWindow is how far back Settle reads the journal.
	SettleWindow = 62 * 24 * time.Hour
	// SessionIdle: a session whose latest journal line is this old is
	// over (decision 0100 §1): its briefing page's show settles, and its
	// briefing outcome is reported. The bound of a turn that never ended.
	SessionIdle = OpenTurnLimit
)

// Params are the values settling, folding and the boost use; a half-life
// of 0 means no decay. Weight (k) and the priors PriorCredits (α) and
// PriorMisses (β) shape Ledger.Boost.
type Params struct {
	ConfidentRank                     int
	MissHalfLife, CreditHalfLife      time.Duration
	TurnTimeout                       time.Duration
	Weight, PriorCredits, PriorMisses float64
}

// Keys of the half-lives in a settle event's params.
const (
	missHalfLifeKey   = "miss_half_life_days"
	creditHalfLifeKey = "credit_half_life_days"
)

// Record is p as a settle event carries it.
func (p Params) Record() map[string]float64 {
	return map[string]float64{
		"confident_rank":       float64(p.ConfidentRank),
		missHalfLifeKey:        p.MissHalfLife.Hours() / 24,
		creditHalfLifeKey:      p.CreditHalfLife.Hours() / 24,
		"turn_timeout_minutes": p.TurnTimeout.Minutes(),
	}
}

// SettleResult counts what one settle decided: shows by outcome, and the
// used credits that found no unsettled show to attach to (late). Rebuilt
// names the file a ledger.json that did not parse was kept as, before the
// ledger was rebuilt from the journal; "" when it parsed.
type SettleResult struct {
	Shows   int    `json:"shows"`
	Credits int    `json:"credits"`
	Misses  int    `json:"misses"`
	Unknown int    `json:"unknown"`
	Late    int    `json:"late"`
	Rebuilt string `json:"rebuilt,omitempty"`
}

// PathSources: the facts a memory_credit Sources: answer listed, journaled
// as shows so the next verdict can name them; they are never settled, so
// they count neither as shown nor as a miss.
const PathSources = "sources"

// PathStore: the similar memory a memory_store answer showed (0083 C4),
// journaled so memory_credit accepts it. It settles like any show but is
// never a miss, the end-of-turn check does not ask about it, and the
// ledger counts it only credited: a store showing a memory is no recall,
// so it never makes it "shown often, never used".
const PathStore = "store"

// missPath: a show on this path can be a confident miss. The briefing,
// reads and failure recalls never are.
func missPath(path string) bool {
	return path == "prompt" || path == "search" || path == "gate"
}

type pendingShow struct {
	Show
	session           string
	credited, settled bool
}

// Decide is the outcome of every show of events (PathSources ones aside)
// not yet in a settle event that can settle at now: at least TurnTimeout
// old, and its turn over (overFor) or the show OpenTurnLimit old. Events
// after now are not seen. Each used credit, in time order, attaches to its
// id's latest earlier show of its session neither credited nor settled;
// late counts the used credits since the last settle event that found
// none. A show is declared when its agent said what it used (declaredFor);
// one never declared settles as unknown. A show whose memory a used credit
// of its session names at or after it, though that credit attached to a
// later show, is never a confident miss: it settles as shown (issue 399).
// A show whose memory was forgotten at or after it settles as forgotten.
// A briefing page's show waits for its session to be over (SessionIdle,
// decision 0100 §1), so a credit of the page in any turn attaches; it is
// declared by any credit of the main agent at or after it.
func Decide(events []Event, p Params, now time.Time) (settled []Settled, late int) {
	var seen []Event
	var lastSettle time.Time
	for _, e := range events {
		if e.TS.After(now) {
			continue
		}
		seen = append(seen, e)
		if e.Kind == "settle" {
			lastSettle = laterOf(lastSettle, e.TS)
		}
	}
	var shows []*pendingShow
	idx := newShowIndex()
	done := map[string]bool{} // keys of settle events
	marks := agentMarks{declared: map[string]bool{}, stopped: map[string]bool{}, declaredAt: map[string]time.Time{}, stoppedAt: map[string]time.Time{}}
	turns := map[string][]Event{}       // session's turn events, in time order
	forgotten := map[string]time.Time{} // id: its latest forget
	usedAt := map[string]time.Time{}    // session|id: its latest used credit
	lastAt := map[string]time.Time{}    // session: its latest line
	mainCreditAt := map[string]time.Time{}
	for _, e := range SortByTime(seen) {
		if e.Session != "" {
			lastAt[e.Session] = laterOf(lastAt[e.Session], e.TS)
		}
		switch e.Kind {
		case "turn":
			turns[e.Session] = append(turns[e.Session], e)
		case "shows":
			shows = append(shows, idx.add(e)...)
		case "settle":
			for _, s := range e.Settled {
				done[s.Key] = true
				if ps := idx.byKey[s.Key]; ps != nil {
					ps.settled = true
				}
			}
		case "credit":
			mark(marks.declared, marks.declaredAt, e)
			if e.Agent == "" {
				mainCreditAt[e.Session] = laterOf(mainCreditAt[e.Session], e.TS)
			}
			if e.Verdict != "used" && e.Verdict != "confirmed" {
				continue // confirmed credits like used: the session checked the memory
			}
			for _, id := range e.IDs {
				usedAt[e.Session+"|"+id] = laterOf(usedAt[e.Session+"|"+id], e.TS)
				if idx.credit(e.Session, id) == nil && e.TS.After(lastSettle) {
					late++
				}
			}
		case "stop":
			if e.Agent != "" && e.Outcome == "blocked" {
				continue // a subagent goes on from a block: its credit may come seconds later
			}
			mark(marks.stopped, marks.stoppedAt, e)
		case "forget":
			for _, id := range e.IDs {
				forgotten[id] = laterOf(forgotten[id], e.TS)
			}
		}
	}
	for _, s := range shows {
		age := now.Sub(s.At)
		if done[s.Key] || age < p.TurnTimeout {
			continue
		}
		turn := ownTurn(s.Show, turns[s.session])
		page := IsBriefingPage(s.ID)
		switch {
		case page && now.Sub(lastAt[s.session]) < SessionIdle:
			continue // its session goes on: a later turn may credit it
		case !page && age < OpenTurnLimit && !marks.overFor(s, turn, turns[s.session]):
			continue
		}
		declared := marks.declaredFor(s, turn)
		if page {
			at, ok := mainCreditAt[s.session]
			declared = ok && !at.Before(s.At)
		}
		forgot, wasForgotten := forgotten[s.ID]
		used, wasUsed := usedAt[s.session+"|"+s.ID]
		outcome := OutcomeShown
		switch {
		case wasForgotten && !forgot.Before(s.At):
			outcome = OutcomeForgotten
		case s.credited:
			outcome = OutcomeCredit
		case !declared:
			outcome = OutcomeUnknown
		case wasUsed && !used.Before(s.At):
			// used later in its session: shown, never a miss
		case s.Rank >= 1 && s.Rank <= p.ConfidentRank && missPath(s.Path):
			outcome = OutcomeMiss
		}
		st := Settled{Key: s.Key, ID: s.ID, At: s.At, Outcome: outcome}
		if s.Path == PathStore {
			st.Path = PathStore
		}
		settled = append(settled, st)
	}
	return settled, late
}

// Replay is the ledger events would give had every show been decided
// under p: the settle events they hold left out, every show decided
// again at now by Decide (a sources show never), and the outcomes
// folded at now with the import, forget, retire, hide and unhide events,
// as Fold does. Events after now are not seen. Pure: it writes nothing.
func Replay(events []Event, p Params, now time.Time) Ledger {
	var kept []Event
	for _, e := range events {
		if e.Kind != "settle" && !e.TS.After(now) {
			kept = append(kept, e)
		}
	}
	settled, _ := Decide(kept, p, now)
	return Fold(append(kept, Event{Kind: "settle", TS: now.UTC(), Settled: settled}), p)
}

// showIndex files the shows read so far, in time order, for the credits
// after them: the settle's (credit, for Decide) and the briefing
// outcomes' (latest, for BriefingOutcomes).
type showIndex struct {
	byKey map[string]*pendingShow
	byID  map[string][]*pendingShow // session|id, in time order
}

func newShowIndex() showIndex {
	return showIndex{byKey: map[string]*pendingShow{}, byID: map[string][]*pendingShow{}}
}

// add files the shows of shows event e and returns the new ones. A
// PathSources one only lets the next verdict name a listed fact: it is
// never settled and takes no credit.
func (x showIndex) add(e Event) []*pendingShow {
	if e.Path == PathSources {
		return nil
	}
	var added []*pendingShow
	for _, s := range ShowsOf(e) {
		if x.byKey[s.Key] != nil {
			continue
		}
		ps := &pendingShow{Show: s, session: e.Session}
		x.byKey[s.Key], added = ps, append(added, ps)
		x.byID[e.Session+"|"+s.ID] = append(x.byID[e.Session+"|"+s.ID], ps)
	}
	return added
}

// latest is the latest show of id in session, credited or not, that
// brought it to the agent: opening a memory (path read) only follows up on
// the show that named it. nil when there is none.
func (x showIndex) latest(session, id string) *pendingShow {
	shows := x.byID[session+"|"+id]
	for i := len(shows) - 1; i >= 0; i-- {
		if shows[i].Path != "read" {
			return shows[i]
		}
	}
	return nil
}

// credit credits the latest show of id in session neither credited nor
// settled, and returns it; nil when there is none.
func (x showIndex) credit(session, id string) *pendingShow {
	shows := x.byID[session+"|"+id]
	for i := len(shows) - 1; i >= 0; i-- {
		if s := shows[i]; !s.credited && !s.settled {
			s.credited = true
			return s
		}
	}
	return nil
}

// ownTurn is the turn s belongs to: its own, or for a show before any
// prompt (the briefing) the first turn after it.
func ownTurn(s Show, turns []Event) string {
	if s.Turn != "" {
		return s.Turn
	}
	for _, t := range turns {
		if !t.TS.Before(s.At) {
			return t.Turn
		}
	}
	return ""
}

// agentMarks are the credits and stops of a session's agents. The main
// agent's count per turn (session|turn); a subagent's per subagent
// (session|agent), at their latest time: every event is filed under its
// parent's current turn, which moves on while a background subagent runs
// (issue 398).
type agentMarks struct {
	declared, stopped     map[string]bool      // session|turn, the main agent's
	declaredAt, stoppedAt map[string]time.Time // session|agent, a subagent's latest
}

// mark records e in byTurn (the main agent's) or at (a subagent's).
func mark(byTurn map[string]bool, at map[string]time.Time, e Event) {
	if e.Agent == "" {
		byTurn[e.Session+"|"+e.Turn] = true
		return
	}
	k := e.Session + "|" + e.Agent
	at[k] = laterOf(at[k], e.TS)
}

// declaredFor: s's agent declared it. The main agent declares its turn
// with a credit in that turn; a subagent declares the shows before a
// credit of its own, whatever turn either is filed under. A subagent's
// credit is not bounded below by its start: an agent id used again in its
// session would declare its earlier run's shows too (none was on a real
// journal of 198 subagents).
func (m *agentMarks) declaredFor(s *pendingShow, turn string) bool {
	if s.Agent == "" {
		return m.declared[s.session+"|"+turn]
	}
	at, ok := m.declaredAt[s.session+"|"+s.Agent]
	return ok && !at.Before(s.At)
}

// overFor: s's turn is over. A main agent's show: a later turn of the
// session began, or the main agent stopped in turn (a subagent's stop
// does not end the main turn). A subagent's show: the subagent stopped at
// or after it, other than blocked (Decide leaves its blocked stops out:
// it goes on from a block, as from a stop before the show); its parent's
// next turn or stop does not end a subagent that runs on.
func (m *agentMarks) overFor(s *pendingShow, turn string, turns []Event) bool {
	if s.Agent != "" {
		at, ok := m.stoppedAt[s.session+"|"+s.Agent]
		return ok && !at.Before(s.At)
	}
	if m.stopped[s.session+"|"+turn] {
		return true
	}
	for _, t := range turns {
		if t.TS.After(s.At) && t.Turn != turn {
			return true
		}
	}
	return false
}

// inLockWait, when set (tests), runs each time lockLedgerWait finds the
// lock held and is about to try again.
var inLockWait func()

// lockLedgerWait is lockLedger, trying again while a live owner holds
// the lock, for at most wait.
func lockLedgerWait(dir string, wait time.Duration) (release func(), err error) {
	deadline := time.Now().Add(wait)
	for {
		release, err = lockLedger(dir)
		var held *state.HeldError
		if !errors.As(err, &held) || !time.Now().Before(deadline) {
			return release, err
		}
		if inLockWait != nil {
			inLockWait()
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// lockLedger takes <state>/locks/feedback-ledger.lock (dir is
// <state>/feedback), breaking a lock whose owner is gone.
func lockLedger(dir string) (release func(), err error) {
	l, _, err := state.Acquire(filepath.Join(filepath.Dir(dir), "locks", "feedback-ledger.lock"), "feedback ledger")
	if err != nil {
		return nil, err
	}
	return func() { _ = l.Release() }, nil
}
