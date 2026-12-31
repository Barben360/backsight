// Package session keeps what the hooks know about one Claude Code session
// (A.3 sessions/<id>.json): prompts, what was injected and why, the seen
// set, stores and the gate. Hooks update it with a try-lock and give up
// rather than wait (SPEC §6.1).
package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/state"
)

// State of one session.
type State struct {
	Project string `json:"project"`
	// Remote: the normalised git remote of the session's repository, ""
	// outside git (decision 0045: doctor warns on one name, two remotes).
	Remote string `json:"remote,omitempty"`
	// ProjectExplicit: Project came from a .backsight.toml project key, so
	// a second remote under it is a rename or a share on purpose (0045).
	ProjectExplicit  bool        `json:"project_explicit,omitempty"`
	Prompts          int         `json:"prompts"`     // human prompts seen
	LastInject       int         `json:"last_inject"` // prompt number of the last recall injection
	LastWords        []string    `json:"last_words"`  // vocabulary of the last injected prompt (topic shift)
	Seen             []string    `json:"seen"`        // memory ids already shown this session
	Injected         []Injection `json:"injected"`
	Stored           []string    `json:"stored"` // documents stored this session
	GatedPrompt      int         `json:"gated_prompt"`
	SearchedPromptID int         `json:"searched_prompt_id"` // last prompt during which a memory tool ran
	// TurnSearched: the main agent ran a memory tool since the last Stop.
	// A message the user queues while Claude works raises Prompts, not the
	// turn: the question gate lets an ask after that search through.
	TurnSearched  bool `json:"turn_searched,omitempty"`
	CharsInjected int  `json:"chars_injected"` // hook-injected text after the briefing
	Paused        bool `json:"paused"`
	// PausedSpans are the stretches the user paused, kept after a resume:
	// a flush that runs later must still skip the records typed in them.
	PausedSpans []Span `json:"paused_spans,omitempty"`
	// LastPromptAt: when the prompt hook saw the last typed prompt. A pause
	// asked for in a prompt starts there, so that prompt stays out too.
	LastPromptAt time.Time `json:"last_prompt_at,omitzero"`
	// BriefingPage: the mental-model briefing this session was given, for
	// a compaction and for subagents (decision 0060).
	BriefingPage string `json:"briefing_page,omitempty"`
	LastNudge    int    `json:"last_nudge"` // prompt number of the last quiet-prompt nudge
	// NamedProjects: the other projects a prompt line already named this
	// session (since the last compaction), each named once.
	NamedProjects []string `json:"named_projects,omitempty"`
	Unavailable   bool     `json:"unavailable_notified"` // the visible failure was shown
	LastAssistant string   `json:"last_assistant"`       // the last reply, recorded at Stop
	SubagentDone  bool     `json:"subagent_done"`        // a subagent finished since the last prompt
	// MachineAfter: the human prompt a machine message (a sub-agent's
	// hand-back, another session's message) last followed; the next
	// prompt then answers that work, not the injection (issue 317).
	MachineAfter int `json:"machine_after,omitempty"`
	// BriefingRefreshedAt: the page's last_refreshed_at when BriefingPage
	// was given; a compaction gives the page again only once it changed
	// (decision 0083 C5).
	BriefingRefreshedAt string `json:"briefing_refreshed_at,omitempty"`
	// FailureSigs: error signatures the failure hook already looked up
	// this session (a repeated failure is not injected twice).
	FailureSigs []string `json:"failure_sigs,omitempty"`
	LastCredit  string   `json:"last_credit"` // how the last reply cited memory: exact | empty | free | ""
	// ShownTexts: the texts of memories shown lately, by id, for the end
	// of turn's check (at most maxShownTexts); ShownOrder, their ids from
	// the one shown longest ago.
	ShownTexts map[string]string `json:"shown_texts,omitempty"`
	ShownOrder []string          `json:"shown_order,omitempty"`
	// Collapsed: the ids printed on a "+N from the same fact" line this
	// session, each with the hit it was last printed under. Not shown, so
	// never in Seen: memory_credit's refusal names the hit (issue 479).
	Collapsed map[string]string `json:"collapsed,omitempty"`
	// StartedIn: the Claude Code session this one's tool was started from
	// (a Codex started from Claude Code's shell, whose hooks found its
	// session in their environment). A shell of this session inherits
	// that session's variables: the shell's own is this one.
	StartedIn string `json:"started_in,omitempty"`
	// Subagents: the subagents of this session running now, by agent id,
	// each with when SubagentStart saw it (SubagentStop removes it). The
	// memory server cannot tell a subagent's call from the main agent's:
	// while one runs, memory_search shows every hit whole.
	Subagents map[string]time.Time `json:"subagents,omitempty"`
	// SubagentFrom: where the feedback journal stood when each subagent
	// of this session started, by agent id: its SubagentStop check reads
	// its shows from there, whatever turn its parent has moved to (issue
	// 398). Kept past a stop that blocks, since the subagent goes on and
	// stops again; dropped at its last stop, or 12 hours after it began.
	SubagentFrom map[string]JournalMark `json:"subagent_from,omitempty"`
	// SubagentGuided: this session already got the subagent short guide.
	// Vibe only (0104 D3): a child's every pre_agent fires the
	// subagent-start row, and only the first is the start signal; the
	// mark lives in the child's own state, which the child's payloads
	// name. Claude Code and Codex fire SubagentStart once per subagent,
	// so the mark is never set for them.
	SubagentGuided bool `json:"subagent_guided,omitempty"`
}

// JournalMark is a position in the feedback journal (a month file and a
// byte offset in it) and when it was taken.
type JournalMark struct {
	File   string    `json:"file"`
	Offset int64     `json:"offset"`
	At     time.Time `json:"at"`
}

// maxShownTexts bounds ShownTexts: a turn shows a dozen memories at most.
const maxShownTexts = 50

// KeepShownTexts records the texts of memories just shown; past the cap,
// the texts shown longest ago make room (first those an older binary kept
// without an order), then, for a batch over the cap, its first ids in
// sorted order.
func (s *State) KeepShownTexts(texts map[string]string) {
	if len(texts) == 0 {
		return
	}
	if s.ShownTexts == nil {
		s.ShownTexts = map[string]string{}
	}
	var order []string
	for _, id := range slices.Sorted(maps.Keys(s.ShownTexts)) {
		if !slices.Contains(s.ShownOrder, id) {
			order = append(order, id)
		}
	}
	for _, id := range s.ShownOrder {
		if _, kept := s.ShownTexts[id]; kept && !slices.Contains(order, id) {
			order = append(order, id)
		}
	}
	order = slices.DeleteFunc(order, func(id string) bool { _, now := texts[id]; return now })
	order = append(order, slices.Sorted(maps.Keys(texts))...)
	maps.Copy(s.ShownTexts, texts)
	for len(order) > maxShownTexts {
		delete(s.ShownTexts, order[0])
		order = order[1:]
	}
	s.ShownOrder = order
}

// KeepCollapsed records the collapsed ids just printed, each with its hit.
func (s *State) KeepCollapsed(under map[string]string) {
	if len(under) == 0 {
		return
	}
	if s.Collapsed == nil {
		s.Collapsed = map[string]string{}
	}
	maps.Copy(s.Collapsed, under)
}

// Span is one paused stretch; a zero To is still open.
type Span struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to,omitzero"`
}

// SetPaused pauses or resumes the session at t, opening or closing a span;
// it reports whether anything changed.
func (s *State) SetPaused(on bool, t time.Time) bool {
	if s.Paused == on {
		return false
	}
	s.Paused = on
	if on {
		s.PausedSpans = append(s.PausedSpans, Span{From: t})
	} else if n := len(s.PausedSpans); n > 0 && s.PausedSpans[n-1].To.IsZero() {
		s.PausedSpans[n-1].To = t
	}
	return true
}

// InSpans reports whether t falls in a paused stretch.
func InSpans(spans []Span, t time.Time) bool {
	for _, sp := range spans {
		if !t.Before(sp.From) && (sp.To.IsZero() || t.Before(sp.To)) {
			return true
		}
	}
	return false
}

// Injection is one memory a hook put in the context, and the rule that let
// it through (what `why` shows).
type Injection struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	Project string `json:"project"`
	// Source: the memory's source word (decision 0089 P2), "" unknown or
	// recorded by an older binary.
	Source string    `json:"source,omitempty"`
	Score  float64   `json:"score"`
	Scope  string    `json:"scope"`
	Prompt int       `json:"prompt"` // 0: the startup briefing
	Rule   string    `json:"rule"`   // briefing | first | gap | topic_shift | gate
	At     time.Time `json:"at"`
	// Date: when the memory happened as it was shown (recall.EventDate),
	// Mentioned when that is only its mention date, Updated when only
	// when the server last wrote it (a listing's last resort); zero when it
	// showed none or an older binary recorded it.
	Date      time.Time `json:"date,omitzero"`
	Mentioned bool      `json:"mentioned,omitempty"`
	Updated   bool      `json:"updated,omitempty"`
}

// Store is the sessions directory and its locks.
type Store struct {
	Dir   string
	Locks string
	// Retry is how long Update keeps trying a busy lock (hooks of one
	// session can run in parallel); 0 gives up at once.
	Retry time.Duration
}

// lockNow and lockSleep are Update's clock and pause while the lock is
// busy; tests fake them.
var lockNow, lockSleep = time.Now, time.Sleep

// OnLockWait, when set (tests of other packages), runs each time Update
// finds the lock held and is about to try again.
var OnLockWait func()

// ErrBusy: another hook holds this session's lock.
var ErrBusy = errors.New("session state busy")

var idRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// ValidID says whether id can name a session (and its files).
func ValidID(id string) bool { return idRE.MatchString(id) }

// OfDocument is the session of a session's document: conversation:<sid>,
// with an optional @<project> and a purge's #<n>, and
// subagent:<sid>:<agent>. Notes (note:), imports (import:) and any other
// id are no session's: ok is false.
func OfDocument(id string) (sid string, ok bool) {
	if rest, found := strings.CutPrefix(id, "conversation:"); found {
		// a session id holds neither @ nor #: the first of them ends it
		if i := strings.IndexAny(rest, "@#"); i >= 0 {
			rest = rest[:i]
		}
		if ValidID(rest) {
			return rest, true
		}
		return "", false
	}
	if rest, found := strings.CutPrefix(id, "subagent:"); found {
		sid, agent, _ := strings.Cut(rest, ":")
		if ValidID(sid) && ValidID(agent) {
			return sid, true
		}
	}
	return "", false
}

// KindOfDocument classifies a document id without keeping it: session (a
// session's, OfDocument), note, import, other, or none for no document.
func KindOfDocument(id string) string {
	switch _, ok := OfDocument(id); {
	case id == "":
		return "none"
	case ok:
		return "session"
	case strings.HasPrefix(id, "note:"):
		return "note"
	case strings.HasPrefix(id, "import:"):
		return "import"
	default:
		return "other"
	}
}

func checkID(id string) error {
	if !idRE.MatchString(id) {
		return fmt.Errorf("invalid session id %q", id)
	}
	return nil
}

func (s Store) path(id string) string { return filepath.Join(s.Dir, id+".json") }

// Load reads a session; an unknown one is empty.
func (s Store) Load(id string) (State, error) {
	var st State
	if err := checkID(id); err != nil {
		return st, err
	}
	raw, err := fsutil.ReadFileShared(s.path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(raw, &st)
}

// Update applies fn under the session's lock, or returns ErrBusy at once.
func (s Store) Update(id string, fn func(*State) error) error {
	if err := checkID(id); err != nil {
		return err
	}
	// Not session-<id>.lock: that one is the flusher's, held during its
	// network calls.
	lockPath := filepath.Join(s.Locks, "state-"+id+".lock")
	deadline := lockNow().Add(s.Retry)
	var l *state.Lock
	var err error
	for {
		l, err = state.TryAcquire(lockPath, "hook")
		var held *state.HeldError
		if errors.As(err, &held) && held.Stale && state.BreakStale(held) == nil {
			l, err = state.TryAcquire(lockPath, "hook")
		}
		if !errors.As(err, &held) {
			break
		}
		if s.Retry <= 0 || lockNow().After(deadline) {
			return ErrBusy
		}
		if OnLockWait != nil {
			OnLockWait()
		}
		lockSleep(5 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	defer func() { _ = l.Release() }()
	st, err := s.Load(id)
	var syntax *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax) || errors.As(err, &typeErr):
		// A corrupt state starts over, paused: a pause must never be lost
		// (flushes treat an unreadable state as paused too).
		st = State{Paused: true}
	case err != nil:
		return err // unreadable for now (permissions, I/O): never overwrite it
	}
	if err := fn(&st); err != nil {
		return err
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(s.path(id), raw, 0o600)
}

// Paused says whether session id is paused; an unreadable state counts as
// paused (fail closed). An unknown session is not.
func Paused(dir, id string) (bool, string) {
	if checkID(id) != nil {
		return false, ""
	}
	st, err := Store{Dir: dir}.Load(id)
	if err != nil {
		return true, "session state unreadable: treated as paused"
	}
	return st.Paused, "session paused"
}

// AnyPaused reports whether a session written in the last maxAge is paused;
// an unreadable state counts as paused (fail closed). Older paused sessions
// cannot be the caller's.
func AnyPaused(dir string, maxAge time.Duration) bool {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !ok {
			continue
		}
		if fi, err := e.Info(); err != nil || time.Since(fi.ModTime()) > maxAge {
			continue
		}
		if p, _ := Paused(dir, id); p {
			return true
		}
	}
	return false
}

// Latest is the most recently written session id, "" when there is none.
func (s Store) Latest() (string, error) {
	ents, err := os.ReadDir(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var best string
	var bestAt time.Time
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || checkID(name) != nil {
			continue
		}
		fi, err := e.Info()
		if err == nil && fi.ModTime().After(bestAt) {
			best, bestAt = name, fi.ModTime()
		}
	}
	return best, nil
}
