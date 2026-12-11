// Package stats reads the local telemetry (Appendix A.4) back into the
// numbers `stats` shows and `doctor` checks (SPEC §15). Nothing here calls
// the server.
package stats

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/transcript"
)

// LongPrompt is the length from which a prompt counts in the search rate
// (C12's REMINDER_MIN_CHARS).
const LongPrompt = 40

// Event is one telemetry line, with the fields any reader here needs.
type Event struct {
	TS      time.Time
	Event   string
	Session string
	// Client is the coding tool the event came from ("" before the field
	// existed: Claude Code's; ClientOf reads it).
	Client string

	N        int
	Decision string
	Reason   string
	Plen     int
	Lang     string
	Scopes   map[string]struct {
		OK bool `json:"ok"`
	}
	Injected     int
	CutCount     int `json:"cut_count"` // prompt (issue 328)
	CutSize      int `json:"cut_size"`
	Shortened    int
	MS           int
	Detector     *string
	Chars        int
	IDs          []string // prompt, outcome, briefing
	Searched     bool
	Credited     *string
	Credit       string
	Contradicted bool
	Source       string
	Name         string
	OK           bool
	Live         string
	MemoryIDs    []string
	Subagent     bool
	Status       string
	Kind         string
	Types        map[string]int
	Details      map[string]any
	Hook         string // hook_failure
	Document     string // replace_unconfirmed
	Error        string // the *_error and *_failed events
	// feedback: credit_check, credit, retire, feedback_settle
	Outcome    string
	Flags      []string
	AfterBlock bool `json:"after_block"`
	Verdict    string
	Action     string // retire
	IDsN       int    `json:"ids_n"`
	Shows      int
	Credits    int
	Misses     int
	Unknown    int
	Late       int
	// attribution
	Base     string
	Applied  string
	PathRule string `json:"path_rule"`
}

// ClientOf is the coding tool e came from: its client field, Claude
// Code's when it names none (harnessid.Or).
func ClientOf(e Event) string { return harnessid.Or(e.Client) }

// ForClient are the events of events that came from client (a harnessid
// id); "" keeps them all.
func ForClient(events []Event, client string) []Event {
	if client == "" {
		return events
	}
	out := make([]Event, 0, len(events))
	for _, e := range events {
		if ClientOf(e) == client {
			out = append(out, e)
		}
	}
	return out
}

// line decodes "ids", an array in most events and a count in tool_use.
type line struct {
	TS  string          `json:"ts"`
	IDs json.RawMessage `json:"ids"`
	Event
	MemoryIDs []string `json:"memory_ids"`
}

// Load reads the events in [from, to) from <state>/telemetry, skipping
// lines that do not parse (a write cut short by a full disk).
func Load(dir string, from, to time.Time) ([]Event, error) {
	return load(dir, from, to, "")
}

// LoadEvent reads the events named name before to from every month file
// <state>/telemetry keeps (jobs maintain rotates them): a line that does
// not hold the name is skipped before it is decoded, so a rare event is
// read from months of telemetry at little cost.
func LoadEvent(dir, name string, to time.Time) ([]Event, error) {
	files, err := filepath.Glob(filepath.Join(dir, "events-*.jsonl"))
	if err != nil {
		return nil, err
	}
	var from time.Time
	for _, f := range files {
		m, err := time.Parse("2006-01", strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "events-"), ".jsonl"))
		if err == nil && (from.IsZero() || m.Before(from)) {
			from = m
		}
	}
	if from.IsZero() {
		return nil, nil
	}
	return load(dir, from, to, name)
}

// load reads the events in [from, to), those named only when it is set.
func load(dir string, from, to time.Time, only string) ([]Event, error) {
	quoted := []byte(`"` + only + `"`)
	var out []Event
	for m := time.Date(from.UTC().Year(), from.UTC().Month(), 1, 0, 0, 0, 0, time.UTC); m.Before(to); m = m.AddDate(0, 1, 0) {
		f, err := os.Open(filepath.Join(dir, "events-"+m.Format("2006-01")+".jsonl"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		rd := bufio.NewReader(f)
		for {
			raw, rerr := readLine(rd)
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				_ = f.Close()
				return nil, rerr
			}
			var l line
			if raw == nil || only != "" && !bytes.Contains(raw, quoted) || json.Unmarshal(raw, &l) != nil || only != "" && l.Event.Event != only {
				if errors.Is(rerr, io.EOF) {
					break
				}
				continue
			}
			ts, err := time.Parse(time.RFC3339Nano, l.TS)
			if err != nil || ts.Before(from) || !ts.Before(to) {
				continue
			}
			e := l.Event
			e.TS, e.MemoryIDs = ts, l.MemoryIDs
			_ = json.Unmarshal(l.IDs, &e.IDs) // a count (tool_use) leaves it empty
			out = append(out, e)
			if errors.Is(rerr, io.EOF) {
				break
			}
		}
		_ = f.Close()
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS.Before(out[j].TS) })
	return out, nil
}

// maxLine: a longer line is no event this package writes; it is skipped.
const maxLine = 1 << 20

// readLine returns the next line, nil for one longer than maxLine (read
// through and dropped), and io.EOF with the last line.
func readLine(rd *bufio.Reader) ([]byte, error) {
	var buf []byte
	tooLong := false
	for {
		chunk, err := rd.ReadSlice('\n')
		if !tooLong {
			if len(buf)+len(chunk) > maxLine {
				tooLong, buf = true, nil
			} else {
				buf = append(buf, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, err
	}
}

// Report is what `stats [days]` shows.
type Report struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`

	Prompts struct {
		Human    int `json:"human"`
		Machine  int `json:"machine"`
		Recalls  int `json:"recalls"`
		WithHits int `json:"with_hits"` // recalls that injected something
		// ByInjected: recalls by how many memories they injected; CutCount,
		// CutSize, Shortened: what the per-prompt limits left out, summed
		// over the recalls (issue 328).
		ByInjected    map[int]int    `json:"by_injected"`
		CutCount      int            `json:"cut_count"`
		CutSize       int            `json:"cut_size"`
		Shortened     int            `json:"shortened"`
		Skips         map[string]int `json:"skips"`
		P50MS         int            `json:"p50_ms"` // prompt hook, recalls only
		P95MS         int            `json:"p95_ms"`
		ScopeCalls    int            `json:"scope_calls"`
		ScopeFailures int            `json:"scope_failures"`
		// ByLang: recalls and recalls that injected something, per prompt
		// language (French prompts meet English facts, 0039, 0058).
		ByLang map[string][2]int `json:"by_lang"`
	} `json:"prompts"`
	// Turns: human prompts of at least LongPrompt characters, and whether a
	// memory tool ran before the next one (C12's search rate).
	Turns struct {
		Long     int `json:"long"`
		Searched int `json:"searched"`
		// Credit of the replies that followed a search: exact, free,
		// empty or silent.
		Credit map[string]int `json:"credit"`
	} `json:"turns"`
	// Injections: recalls that injected memories, judged at the next
	// prompt; searched means a memory_search or memory_read in that turn
	// (a store is not a search), the same rule as Turns.
	Injections struct {
		N            int `json:"n"`
		Searched     int `json:"searched"`
		Credited     int `json:"credited"` // exact or free
		Contradicted int `json:"contradicted"`
		// C12's own definitions, for parity (0065): followed by a
		// memory_search (not a read), credited in the exact format.
		SearchedBySearch int `json:"searched_by_search"`
		Exact            int `json:"exact"`
	} `json:"injections"`
	Briefings struct {
		N     int `json:"n"`
		Empty int `json:"empty"`
		IDs   int `json:"ids"`
		Used  int `json:"used"`  // briefed memories a memory tool returned later in the session (recent-observation briefings)
		Model int `json:"model"` // mental-model pages (decision 0060)
	} `json:"briefings"`
	Detector struct {
		Fired int `json:"fired"`
		Saved int `json:"saved"` // a memory_store in the same turn or the next
	} `json:"detector"`
	Budget struct {
		Sessions int `json:"sessions"`
		P95Chars int `json:"p95_chars"` // text the prompt hook injected per session (recall, reminders, nudges)
	} `json:"budget"`
	Gate         map[string]int `json:"gate"`
	Tools        map[string]int `json:"tools"`
	Live         map[string]int `json:"live"` // how the MCP server found its session
	Retains      map[string]int `json:"retains"`
	HookFailures map[string]int `json:"hook_failures"`
	Unknown      map[string]int `json:"unknown_records"`
	// Attribution: the path rule (decision 0072). On main turns it runs in
	// shadow: Disagree counts the turns it would file elsewhere than the
	// applied project. On subagent reports it is applied: Moved counts the
	// reports it filed elsewhere than their session's directory.
	Attribution struct {
		Main      int `json:"main"`
		Disagree  int `json:"disagree"`
		Subagents int `json:"subagents"`
		Moved     int `json:"moved"`
	} `json:"attribution"`
	// Feedback: the end-of-turn checks by outcome (declared, blocked,
	// undeclared, check_skipped) and the declared ones after a block, the
	// memory_credit calls accepted by verdict and those refused, what the
	// settles decided, the used credits that came too late to attach, and
	// the honesty flags.
	Feedback struct {
		Checks             map[string]int `json:"checks"`
		DeclaredAfterBlock int            `json:"declared_after_block"`
		Verdicts           map[string]int `json:"verdicts"`
		Refused            int            `json:"refused"`
		Late               int            `json:"late"`
		Settled            struct {
			Shows   int `json:"shows"`
			Credits int `json:"credits"`
			Misses  int `json:"misses"`
			Unknown int `json:"unknown"`
		} `json:"settled"`
		Flags map[string]int `json:"flags"`
		// What the wrong and outdated verdicts retired: raw facts
		// invalidated, observations hidden on this machine, and the
		// verdicts the server refused halfway.
		Retired int `json:"retired"`
		Hidden  int `json:"hidden"`
		Partly  int `json:"partly"`
		// SharedMachines: how many other machines' counts recall weighs
		// with this one's, from the shared cache, not from telemetry
		// (the caller sets it). Every other count is this machine's.
		SharedMachines int `json:"shared_machines,omitempty"`
		// From the feedback journal, not from telemetry (the caller sets
		// them). Boost: the prompt recalls and searches of the window,
		// and those whose shown set the boost changed. Imported: the shows
		// of earlier history an import journaled in the window, and their
		// credits (the settled ones above are live).
		Boost struct {
			Prompts            int `json:"prompts"`
			PromptsSetChanged  int `json:"prompts_set_changed"`
			Searches           int `json:"searches"`
			SearchesSetChanged int `json:"searches_set_changed"`
		} `json:"boost"`
		Imported struct {
			Shows   int `json:"shows"`
			Credits int `json:"credits"`
		} `json:"imported"`
		// BelowFloor: from the feedback journal (the caller sets it),
		// issue 401, to tune the prompt recall's floor on evidence. In
		// the turns whose prompt recall's floor cut candidates (a
		// below_floor record): the memories used after a search (a used
		// or confirmed credit of a memory a memory_search of the same
		// turn had shown, each once per turn), and how many of them were
		// among the cut candidates the turn recorded (its 3 best), by
		// score band ("0.4-0.5").
		BelowFloor struct {
			UsedAfterSearch int            `json:"used_after_search"`
			AmongCut        int            `json:"among_cut"`
			Bands           map[string]int `json:"bands"`
		} `json:"below_floor"`
		// CrossProject: the memories a session of another project
		// retired or hid in the window, from the feedback journal (the
		// caller sets it), for the user to review and undo.
		CrossProject []CrossRetirement `json:"cross_project,omitempty"`
	} `json:"feedback"`
}

// CrossRetirement is one memory of a project that a session of another
// project retired (kind retire) or hid (kind hide).
type CrossRetirement struct {
	At             time.Time `json:"at"`
	ID             string    `json:"id"`
	Kind           string    `json:"kind"`
	Verdict        string    `json:"verdict"`
	SessionProject string    `json:"session_project"`
	MemoryProject  string    `json:"memory_project"`
}

type turn struct {
	session string
	n       int
}

// creditRank orders how a reply used memory, best last.
var creditRank = map[string]int{"silent": 0, "empty": 1, "free": 2, "exact": 3}

func isMemoryTool(name string) bool {
	return strings.HasSuffix(name, "memory_search") || strings.HasSuffix(name, "memory_read") || strings.HasSuffix(name, "memory_store")
}

// Compute builds the report of events (already limited to its window).
func Compute(events []Event, from, to time.Time) Report {
	var r Report
	r.From, r.To = from, to
	r.Prompts.Skips, r.Turns.Credit, r.Prompts.ByLang, r.Prompts.ByInjected = map[string]int{}, map[string]int{}, map[string][2]int{}, map[int]int{}
	r.Gate, r.Tools, r.Live, r.Retains, r.HookFailures, r.Unknown = map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	r.Feedback.Checks, r.Feedback.Verdicts, r.Feedback.Flags = map[string]int{}, map[string]int{}, map[string]int{}
	r.Feedback.BelowFloor.Bands = map[string]int{}
	searched, stored, bySearch := map[turn]bool{}, map[turn]bool{}, map[turn]bool{}
	returned := map[string]map[string]time.Time{} // session → memory id → first time a tool returned it
	for _, e := range events {
		if e.Event != "tool_use" || e.Subagent || !isMemoryTool(e.Name) {
			continue
		}
		t := turn{e.Session, e.N}
		if strings.HasSuffix(e.Name, "memory_store") {
			stored[t] = true
		} else {
			searched[t] = true
			bySearch[t] = bySearch[t] || strings.HasSuffix(e.Name, "memory_search")
		}
		if returned[e.Session] == nil {
			returned[e.Session] = map[string]time.Time{}
		}
		for _, id := range e.MemoryIDs {
			if _, ok := returned[e.Session][id]; !ok {
				returned[e.Session][id] = e.TS
			}
		}
	}
	var ms []int
	chars := map[string]int{}
	credits := map[turn]string{}
	for _, e := range events {
		switch e.Event {
		case "prompt":
			if e.Reason == "machine" {
				r.Prompts.Machine++
				continue
			}
			r.Prompts.Human++
			if e.Session != "" {
				chars[e.Session] += e.Chars
			}
			if e.Plen >= LongPrompt {
				r.Turns.Long++
				if searched[turn{e.Session, e.N}] {
					r.Turns.Searched++
				}
			}
			if e.Detector != nil {
				r.Detector.Fired++
				if stored[turn{e.Session, e.N}] || stored[turn{e.Session, e.N + 1}] {
					r.Detector.Saved++
				}
			}
			if e.Decision != "recall" {
				r.Prompts.Skips[e.Reason]++
				continue
			}
			r.Prompts.Recalls++
			ms = append(ms, e.MS)
			l := r.Prompts.ByLang[e.Lang]
			l[0]++
			if e.Injected > 0 {
				r.Prompts.WithHits++
				l[1]++
				r.Prompts.ByInjected[e.Injected]++
			}
			r.Prompts.CutCount += e.CutCount
			r.Prompts.CutSize += e.CutSize
			r.Prompts.Shortened += e.Shortened
			if e.Lang != "" {
				r.Prompts.ByLang[e.Lang] = l
			}
			for _, sc := range e.Scopes {
				r.Prompts.ScopeCalls++
				if !sc.OK {
					r.Prompts.ScopeFailures++
				}
			}
		case "reply":
			// One credit per searched turn: a machine message (agent result,
			// notification) adds a Stop under the same prompt number; the
			// best credit of the turn is kept.
			t := turn{e.Session, e.N}
			if searched[t] {
				c := e.Credit
				if c == "" {
					c = "silent"
				}
				if prev, ok := credits[t]; !ok || creditRank[c] > creditRank[prev] {
					credits[t] = c
				}
			}
		case "outcome":
			// A recall that injected nothing has no outcome to judge.
			if len(e.IDs) == 0 {
				continue
			}
			r.Injections.N++
			if searched[turn{e.Session, e.N}] {
				r.Injections.Searched++
			}
			if bySearch[turn{e.Session, e.N}] {
				r.Injections.SearchedBySearch++
			}
			if e.Credited != nil && (*e.Credited == "exact" || *e.Credited == "free") {
				r.Injections.Credited++
			}
			if e.Credited != nil && *e.Credited == "exact" {
				r.Injections.Exact++
			}
			if e.Contradicted {
				r.Injections.Contradicted++
			}
		case "briefing":
			r.Briefings.N++
			switch {
			case e.Source == "model":
				r.Briefings.Model++ // a page: no memory ids to follow
			case e.Source == "empty" || len(e.IDs) == 0:
				r.Briefings.Empty++
			}
			r.Briefings.IDs += len(e.IDs)
			for _, id := range e.IDs {
				if at, ok := returned[e.Session][id]; ok && !at.Before(e.TS) { // telemetry times are in ms: the same ms counts
					r.Briefings.Used++
				}
			}
		case "gate":
			r.Gate[e.Decision]++
		case "tool":
			r.Tools[e.Name]++
			if e.Live != "" {
				r.Live[e.Live]++
			}
		case "retain":
			r.Retains[e.Status]++
		case "hook_failure":
			r.HookFailures[e.Kind]++
		case "attribution":
			a := &r.Attribution
			if e.Subagent {
				a.Subagents++
				if e.Applied != e.Base {
					a.Moved++
				}
				continue
			}
			a.Main++
			if e.PathRule != e.Applied {
				a.Disagree++
			}
		case "credit_check":
			r.Feedback.Checks[e.Outcome]++
			if e.Outcome == "declared" && e.AfterBlock {
				r.Feedback.DeclaredAfterBlock++
			}
			for _, f := range e.Flags {
				r.Feedback.Flags[f]++
			}
		case "credit":
			if e.OK {
				r.Feedback.Verdicts[e.Verdict]++
			} else {
				r.Feedback.Refused++
			}
		case "retire":
			switch e.Action {
			case "retired":
				r.Feedback.Retired += e.IDsN
			case "partly":
				r.Feedback.Retired += e.IDsN
				r.Feedback.Partly++
			case "hidden":
				r.Feedback.Hidden += e.IDsN
			}
		case "feedback_settle":
			s := &r.Feedback.Settled
			s.Shows, s.Credits, s.Misses, s.Unknown = s.Shows+e.Shows, s.Credits+e.Credits, s.Misses+e.Misses, s.Unknown+e.Unknown
			r.Feedback.Late += e.Late
		case "transcript_unknown":
			// An older binary's count of a type this one knows is no
			// format change: it would warn until it aged out.
			for t, n := range e.Types {
				if !transcript.Known[t] {
					r.Unknown[t] += n
				}
			}
		}
	}
	for _, c := range credits {
		r.Turns.Credit[c]++
	}
	r.Prompts.P50MS, r.Prompts.P95MS = Percentile(ms, 50), Percentile(ms, 95)
	var per []int
	for _, c := range chars {
		per = append(per, c)
	}
	r.Budget.Sessions, r.Budget.P95Chars = len(per), Percentile(per, 95)
	return r
}

// Percentile is the nearest-rank percentile of xs; 0 for none.
func Percentile(xs []int, p int) int {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	i := (p*len(s)+99)/100 - 1
	return s[max(0, min(i, len(s)-1))]
}
