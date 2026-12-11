package cli

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/metrics"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/stats"
	"github.com/Barben360/backsight/internal/termstyle"
	"github.com/Barben360/backsight/internal/views"
)

// extraction is the server's LLM use over the period (Hindsight's traces).
type extraction struct {
	Input    int64   `json:"input_tokens"`
	Cached   int64   `json:"cached_tokens"`
	Output   int64   `json:"output_tokens"`
	Cost     float64 `json:"cost,omitempty"`
	Currency string  `json:"currency,omitempty"`
	Days     int     `json:"days"`            // the server keeps 30 days of daily buckets
	Error    string  `json:"error,omitempty"` // the server could not be read
}

// serverReach is what this PC recorded of its server's answers
// (state.Reach), the breaker and the notes queue: read from local files,
// never from the network, so stats reports a server that is down.
type serverReach struct {
	Host             string    `json:"host,omitempty"` // a client's server.url host
	LastOK           time.Time `json:"last_ok,omitzero"`
	FailingSince     time.Time `json:"failing_since,omitzero"`
	BreakerOpenUntil time.Time `json:"breaker_open_until,omitzero"` // set while recall is paused
	NotesQueued      int       `json:"notes_queued"`
	SessionsWaiting  int       `json:"sessions_waiting"`
	// OtherServer: the id of another server that answers at a client's
	// joined address (state.RemoteServer.Mismatch), since HeldSince:
	// every write is held, whatever it answers.
	OtherServer string    `json:"other_server,omitempty"`
	JoinedID    string    `json:"-"`
	HeldSince   time.Time `json:"held_since,omitzero"`
}

type statsResult struct {
	Days int `json:"days"`
	// Window: set by --since, the report is [from, to) instead of the
	// last Days days.
	Window bool `json:"window,omitempty"`
	stats.Report
	Server serverReach `json:"server"`
	// Runtime is a local server's runtime (decision 0078), "" on a client;
	// RuntimeSwitch its last switch.
	Runtime       string             `json:"runtime,omitempty"`
	RuntimeSwitch *statsSwitch       `json:"runtime_switch,omitempty"`
	Extraction    extraction         `json:"extraction"`
	Parity        []stats.ParityLine `json:"parity,omitempty"`
	// Client is the coding tool the report counts (--client), "" every
	// one; ByClient splits an unfiltered report by tool when more than one
	// was active.
	Client   string        `json:"client,omitempty"`
	ByClient []clientShare `json:"by_client,omitempty"`
	now      time.Time
}

// clientShare is one coding tool's share of the legacy report: its typed
// prompts' sessions, its recalls and those that injected something, and
// the memory_credit calls accepted, by verdict.
type clientShare struct {
	Client   string         `json:"client"`
	Sessions int            `json:"sessions"`
	Prompts  int            `json:"prompts"`
	Recalls  int            `json:"recalls"`
	WithHits int            `json:"with_hits"`
	Verdicts map[string]int `json:"verdicts"`
}

// clientShares splits events by coding tool, nil when one tool or none was
// active (a prompt or a memory tool call).
func clientShares(events []stats.Event) []clientShare {
	by := map[string]*clientShare{}
	sessions := map[string]map[string]bool{}
	for _, e := range events {
		c := stats.ClientOf(e)
		if e.Event != "prompt" && e.Event != "tool" && e.Event != "credit" {
			continue
		}
		s := by[c]
		if s == nil {
			s = &clientShare{Client: c, Verdicts: map[string]int{}}
			by[c], sessions[c] = s, map[string]bool{}
		}
		switch {
		case e.Event == "prompt" && e.Reason != "machine":
			s.Prompts++
			if e.Session != "" {
				sessions[c][e.Session] = true
			}
			if e.Decision == "recall" {
				s.Recalls++
				if e.Injected > 0 {
					s.WithHits++
				}
			}
		case e.Event == "credit" && e.OK:
			s.Verdicts[e.Verdict]++
		}
	}
	if len(by) < 2 {
		return nil
	}
	var out []clientShare
	for _, id := range views.ClientValues() {
		if s, ok := by[id]; ok {
			s.Sessions = len(sessions[id])
			out = append(out, *s)
			delete(by, id)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(by)) { // a tool this binary does not know
		s := by[id]
		s.Sessions = len(sessions[id])
		out = append(out, *s)
	}
	return out
}

// statsSwitch is the last server runtime switch, from state.json.
type statsSwitch struct {
	From    string    `json:"from"`
	To      string    `json:"to"`
	At      time.Time `json:"at"`
	Overlap float64   `json:"overlap"` // raw
	Step    string    `json:"step"`    // running | done | rolled-back
	// OverlapBeyondTies: the one shown (issue #123); absent from a switch
	// recorded before it.
	OverlapBeyondTies float64 `json:"overlap_beyond_near_ties,omitempty"`
}

// runtimeOf is the local server's runtime and its last switch; "" and
// nil on a client.
func runtimeOf(d paths.Dirs, home string) (string, *statsSwitch) {
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil || cfg.Server.Mode != "local" {
		return "", nil
	}
	st, err := state.Load(d.StateFile())
	if err != nil || st.RuntimeSwitch == nil {
		return cfg.RuntimeKind(), nil
	}
	rs := st.RuntimeSwitch
	return cfg.RuntimeKind(), &statsSwitch{From: rs.From, To: rs.To, At: rs.At.UTC(), Overlap: rs.Overlap, Step: rs.Step, OverlapBeyondTies: rs.OverlapBeyondTies}
}

// runtimeText is the Runtime line's text after its label.
func runtimeText(kind string, s *statsSwitch) string {
	if s == nil {
		return kind
	}
	day := s.At.Format("2006-01-02")
	switch s.Step {
	case "done":
		if s.OverlapBeyondTies > 0 {
			return fmt.Sprintf("%s (switched from %s on %s, recall overlap@10 %.2f beyond near-ties)", kind, s.From, day, s.OverlapBeyondTies)
		}
		return fmt.Sprintf("%s (switched from %s on %s, recall overlap@10 %.2f)", kind, s.From, day, s.Overlap)
	case "rolled-back":
		return fmt.Sprintf("%s (the switch to %s on %s was rolled back)", kind, s.To, day)
	}
	return fmt.Sprintf("%s (a switch to %s runs or was cut off on %s: see backsight doctor)", kind, s.To, day)
}

// newStatsCmd is `stats [days]` (SPEC §15): the C12 report from local
// telemetry, and the server's extraction tokens and cost. --since/--until
// fix the window, --parity compares it with C12 (§1.2, decision 0065).
func newStatsCmd(e *env) *cobra.Command {
	var f viewFlags
	var parity bool
	cmd := &cobra.Command{
		Use:   "stats [days]",
		Short: "Show how memory was used over the last days (default 7): recalls, searches, credits, detector, cost; or a view of it",
		Args:  usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			since, until := f.since, f.until
			if len(args) == 1 {
				if _, err := strconv.Atoi(args[0]); err != nil {
					return unknownView(args[0])
				}
			}
			if err := refuseViewFlags(cmd, viewFlagNames...); err != nil {
				return err
			}
			flagSet := cmd.Flags().Changed("days")
			days := 7
			if len(args) == 1 || flagSet {
				if since != "" || until != "" {
					return &output.Error{Code: output.Usage, Message: "give either [days] or --since/--until"}
				}
				var arg string
				if len(args) == 1 {
					arg = args[0]
				}
				n, err := legacyDays(arg, len(args) == 1, f, flagSet)
				if err != nil {
					return err
				}
				days = n
			}
			to := now()
			from := to.Add(-time.Duration(days) * 24 * time.Hour)
			if until != "" {
				if since == "" {
					return &output.Error{Code: output.Usage, Message: "--until needs --since"}
				}
				t, err := parseWhen(until)
				if err != nil {
					return &output.Error{Code: output.Usage, Message: "--until: " + err.Error()}
				}
				to = t
			}
			if since != "" {
				t, err := parseWhen(since)
				if err != nil {
					return &output.Error{Code: output.Usage, Message: "--since: " + err.Error()}
				}
				if !t.Before(to) || to.Sub(t) > 366*24*time.Hour {
					return &output.Error{Code: output.Usage, Message: "--since must be before --until (or now), at most 366 days before"}
				}
				from = t
				days = int((to.Sub(from) + 24*time.Hour - 1) / (24 * time.Hour))
			}
			d, home, err := machine()
			if err != nil {
				return err
			}
			if f.client != "" && !slices.Contains(views.ClientValues(), f.client) {
				return &output.Error{Code: output.Usage, Message: "--client: one of " + strings.Join(views.ClientValues(), ", ")}
			}
			ev, err := stats.Load(d.TelemetryDir(), from, to)
			if err != nil {
				return blocked(err)
			}
			mine := stats.ForClient(ev, f.client)
			res := statsResult{Days: days, Window: since != "", Report: stats.Compute(mine, from, to), now: now(), Client: f.client}
			if f.client == "" {
				res.ByClient = clientShares(ev)
			}
			res.Server = reachOf(d, home, res.now)
			res.Runtime, res.RuntimeSwitch = runtimeOf(d, home)
			res.Feedback.SharedMachines = sharedMachines(d)
			journalCounts(d, &res.Report, f.client)
			res.Extraction = extractionOver(cmd, from, to)
			if parity {
				res.Parity = stats.Parity(res.Report)
			}
			return e.emit("stats", res, func() string { return statsText(termstyle.StyleOf(e.stdout), res) })
		},
	}
	addViewFlags(cmd, &f)
	cmd.Flags().BoolVar(&parity, "parity", false, "compare with the baseline measured on the Hindsight integration backsight replaced")
	_ = cmd.Flags().MarkHidden("parity")
	cmd.AddCommand(newStatsIndexCmd(e), newStatsBriefingCmd(e, &f))
	for _, v := range metrics.Views {
		cmd.AddCommand(newStatsViewCmd(e, v, &f))
	}
	return cmd
}

// reachOf reads what this PC recorded of its server at now. On a client
// (server.mode remote) it names the server's host, never the whole URL.
func reachOf(d paths.Dirs, home string, now time.Time) serverReach {
	r := state.LoadReach(d)
	s := serverReach{LastOK: r.LastOK.UTC(), FailingSince: r.FailingSince.UTC(), SessionsWaiting: r.SessionsWaiting}
	if b := state.LoadBreaker(d); now.Before(b.OpenUntil) {
		s.BreakerOpenUntil = b.OpenUntil.UTC()
	}
	s.NotesQueued, _ = retain.Outbox{Path: filepath.Join(d.OutboxDir(), "notes.jsonl")}.Pending()
	if cfg, err := config.Load(d.ConfigFile(), d, home); err == nil && cfg.Server.Mode == "remote" {
		if u, err := url.Parse(cfg.Server.URL); err == nil {
			s.Host = u.Hostname()
		}
		if st, err := state.Load(d.StateFile()); err == nil && st.RemoteServer != nil && st.RemoteServer.Mismatch != "" {
			s.OtherServer, s.JoinedID, s.HeldSince = st.RemoteServer.Mismatch, st.RemoteServer.ID, st.RemoteServer.MismatchAt.UTC()
		}
	}
	return s
}

// reachText is the Server line's text after its label, its state colored
// by st: answering ok, silent warn, another server fail.
func reachText(st termstyle.Style, s serverReach, now time.Time) string {
	host := ""
	if s.Host != "" {
		host = s.Host + " "
	}
	switch {
	case s.OtherServer != "":
		at := cmp.Or(s.Host, "the joined address")
		since := ""
		if !s.HeldSince.IsZero() {
			since = fmt.Sprintf(" since %s (%s)", s.HeldSince.Format(time.RFC3339), recall.Age(now.Sub(s.HeldSince)))
		}
		return fmt.Sprintf("%s %s (server %s, joined %s)%s: writes held; %s queued, %s not sent yet", st.Paint(termstyle.Fail, "a different server answers at"), at, s.OtherServer, s.JoinedID, since,
			plural(s.NotesQueued, "note"), plural(s.SessionsWaiting, "session"))
	case !s.FailingSince.IsZero():
		recallState := "recall on"
		if !s.BreakerOpenUntil.IsZero() {
			recallState = "recall paused until " + s.BreakerOpenUntil.Format(time.RFC3339)
		}
		return fmt.Sprintf("%s%s %s (%s): %s; %s queued, %s not sent yet", host, st.Paint(termstyle.Warn, "silent since"), s.FailingSince.Format(time.RFC3339),
			recall.Age(now.Sub(s.FailingSince)), recallState, plural(s.NotesQueued, "note"), plural(s.SessionsWaiting, "session"))
	case !s.LastOK.IsZero():
		return fmt.Sprintf("%s%s (last answer %s ago)", host, st.Paint(termstyle.OK, "answering"), recall.Age(now.Sub(s.LastOK)))
	}
	return host + "not recorded yet"
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// sharedMachines is how many other machines' counts recall weighs with
// this one's: those of the shared cache in use now. 0 when feedback or
// share_ledger is off, or the cache cannot be read.
func sharedMachines(d paths.Dirs) int {
	cfg, _, err := loadServerConfig()
	if err != nil || !cfg.Feedback.Enabled || !cfg.Feedback.ShareLedger {
		return 0
	}
	c, err := feedback.LoadSharedCache(d.FeedbackDir())
	if err != nil {
		return 0
	}
	docs, _ := c.Parsed()
	// Read only: stats never creates the machine id. Without one, every
	// document counts (the tick leaves this machine's out anyway).
	return feedback.SharedMachines(docs, retain.ReadMachineID(d.State), now())
}

// journalCounts sets r's counts that the feedback journal holds, over r's
// window: the prompt recalls and searches whose shown set the boost
// changed (their set_changed flag), the shows imported from earlier
// history, and the memories a session of another project retired. A
// journal that cannot be read counts what it could.
func journalCounts(d paths.Dirs, r *stats.Report, client string) {
	events, _, _ := feedback.Read(d.FeedbackDir(), r.From)
	f := &r.Feedback
	var used usedAfterSearch
	for _, e := range events {
		if client != "" && harnessid.Or(e.Client) != client {
			continue
		}
		in := !e.TS.Before(r.From) && e.TS.Before(r.To)
		used.add(e, in)
		if !in {
			continue
		}
		changed := slices.Contains(e.Flags, feedback.FlagSetChanged)
		switch {
		case belowFloor(e):
			// what a prompt recall's floor cut: no search (counted by used)
		case e.Kind == "shows" && e.Path == "prompt":
			f.Boost.Prompts++
			if changed {
				f.Boost.PromptsSetChanged++
			}
		case e.Kind == feedback.KindRecall:
			f.Boost.Searches++
			if changed {
				f.Boost.SearchesSetChanged++
			}
		case e.CrossProject():
			for _, id := range e.IDs {
				f.CrossProject = append(f.CrossProject, stats.CrossRetirement{At: e.TS, ID: id, Kind: e.Kind, Verdict: e.Verdict,
					SessionProject: e.Project, MemoryProject: e.MemoryProject})
			}
		case e.Kind == feedback.KindImport:
			for _, s := range e.Settled {
				f.Imported.Shows++
				if s.Outcome == feedback.OutcomeCredit {
					f.Imported.Credits++
				}
			}
		}
	}
	f.BelowFloor.UsedAfterSearch, f.BelowFloor.AmongCut = used.n, used.cut
	if f.BelowFloor.Bands == nil {
		f.BelowFloor.Bands = map[string]int{}
	}
	maps.Copy(f.BelowFloor.Bands, used.bands)
}

// usedAfterSearch counts, from the journal in order, in the turns whose
// prompt recall's floor cut candidates (a below_floor record), the
// memories used after a search (a used or confirmed credit, in the
// window, of a memory a memory_search of the same turn had shown before
// it), each once per turn, and those among the turn's recorded cut
// candidates (the 3 best), by score band (issue 401). A turn is its
// session and turn ids.
type usedAfterSearch struct {
	cutTurn  map[string]bool    // turn key: its prompt recall recorded cut candidates
	cutScore map[string]float64 // turn key + id → the cut candidate's score
	searched map[string]bool    // turn key + id: a search of the turn showed it
	counted  map[string]bool
	n, cut   int
	bands    map[string]int
}

func (u *usedAfterSearch) add(e feedback.Event, inWindow bool) {
	if e.Turn == "" {
		return
	}
	if u.cutScore == nil {
		u.cutTurn, u.cutScore, u.searched, u.counted, u.bands = map[string]bool{}, map[string]float64{}, map[string]bool{}, map[string]bool{}, map[string]int{}
	}
	turn := e.Session + "|" + e.Turn + "|"
	switch {
	case belowFloor(e):
		u.cutTurn[turn] = true
		for _, it := range e.Items {
			u.cutScore[turn+it.ID] = it.Reranker
		}
	case e.Kind == "shows" && e.Path == "search":
		for _, it := range e.Items {
			u.searched[turn+it.ID] = true
		}
	case e.Kind == "credit" && (e.Verdict == "used" || e.Verdict == "confirmed") && inWindow && u.cutTurn[turn]:
		for _, id := range e.IDs {
			k := turn + id
			if !u.searched[k] || u.counted[k] {
				continue
			}
			u.counted[k] = true
			u.n++
			if score, ok := u.cutScore[k]; ok {
				u.cut++
				u.bands[scoreBand(score)]++
			}
		}
	}
}

// scoreBand is the tenth a score falls in: "0.4-0.5".
func scoreBand(score float64) string {
	lo := math.Floor(score*10+1e-9) / 10
	return fmt.Sprintf("%.1f-%.1f", lo, lo+0.1)
}

// parseWhen reads a window bound; a date alone is midnight UTC.
func parseWhen(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a time (RFC 3339, YYYY-MM-DDTHH:MMZ or YYYY-MM-DD)", s)
}

// extractionOver reads Hindsight's LLM token use over the window as the
// dashboard's views do: the same server period (metrics.LLMPeriodOf: it
// counts back from now, 1, 7 or 30 days) and the same UTC days
// (metrics.ExtractionOver), so the two give the same figures on every
// window. A server that cannot be read leaves the rest of the report
// intact.
func extractionOver(cmd *cobra.Command, from, to time.Time) extraction {
	cfg, sec, err := loadServerConfig()
	if err != nil {
		return extraction{Error: err.Error()}
	}
	ro, err := hindsight.NewReadOnly(cfg.Server.URL, sec.APIKey, cfg.Server.Bank, 10*time.Second)
	if err != nil {
		return extraction{Error: err.Error()}
	}
	readAt := now()
	period := metrics.LLMPeriodOf(readAt, from, to)
	bs, err := ro.LLMStats(cmd.Context(), period, "")
	if err != nil {
		return extraction{Error: err.Error()}
	}
	var x extraction
	x.Input, x.Cached, x.Output, x.Days = metrics.ExtractionOver(bs, period, readAt, from, to)
	if p := retain.PricesForLLM(cfg.LLM); p.Known() {
		x.Cost, x.Currency = p.Cost(x.Input, x.Cached, x.Output, 0), p.Currency
	}
	return x
}

// serverDays notes when the server's 30 days of buckets cut the window.
func serverDays(x extraction, days int) string {
	if x.Days == 0 {
		return " (none counted: the server keeps only the last 30 days)"
	}
	if x.Days < days {
		return fmt.Sprintf(" (last %d days: the server keeps no more)", x.Days)
	}
	return ""
}

func pct(n, of int) string {
	if of == 0 {
		return "-"
	}
	return fmt.Sprintf("%d%%", (100*n+of/2)/of)
}

func counts(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

// statsText is the legacy report; st bolds its label column (the opt-in
// rule) and colors the server's state.
func statsText(st termstyle.Style, r statsResult) string {
	return st.Labels(statsLines(st, r))
}

func statsLines(st termstyle.Style, r statsResult) string {
	var b strings.Builder
	p := r.Prompts
	span := r.From.UTC().Format("2006-01-02 15:04") + " → " + r.To.UTC().Format("2006-01-02 15:04")
	if r.Window {
		fmt.Fprintf(&b, "Memory from %s (UTC)\n\n", span)
	} else {
		fmt.Fprintf(&b, "Memory over the last %d day(s), %s (UTC)\n\n", r.Days, span)
	}
	if r.Client != "" {
		fmt.Fprintf(&b, "Coding tool  %s only (the server's extraction counts every tool)\n", views.ClientName(r.Client))
	}
	fmt.Fprintf(&b, "Server       %s\n", reachText(st, r.Server, r.now))
	if r.Runtime != "" {
		fmt.Fprintf(&b, "Runtime      %s\n", runtimeText(r.Runtime, r.RuntimeSwitch))
	}
	fmt.Fprintf(&b, "Prompts      %d typed, %d machine messages; recalls %d (%s injected something); skipped: %s\n",
		p.Human, p.Machine, p.Recalls, pct(p.WithHits, p.Recalls), counts(p.Skips))
	fmt.Fprintf(&b, "Recall       p50 %d ms, p95 %d ms; scope calls failed %d / %d\n", p.P50MS, p.P95MS, p.ScopeFailures, p.ScopeCalls)
	if fr, en := p.ByLang["fr"], p.ByLang["en"]; fr[0]+en[0] > 0 {
		fmt.Fprintf(&b, "By language  French %d recalls (%s injected), English %d (%s)\n", fr[0], pct(fr[1], fr[0]), en[0], pct(en[1], en[0]))
	}
	fmt.Fprintf(&b, "Searches     %d of %d prompts ≥ %d chars (%s); replies after a search: %s\n",
		r.Turns.Searched, r.Turns.Long, stats.LongPrompt, pct(r.Turns.Searched, r.Turns.Long), counts(r.Turns.Credit))
	fmt.Fprintf(&b, "Per recall   memories injected %s; left out above the floor: %d by the count, %d by the size; shortened %d\n",
		byInjectedText(p.ByInjected), p.CutCount, p.CutSize, p.Shortened)
	i := r.Injections
	fmt.Fprintf(&b, "Injections   %d: followed by a search %s, credited %s, contradicted next prompt %d\n",
		i.N, pct(i.Searched, i.N), pct(i.Credited, i.N), i.Contradicted)
	fmt.Fprintf(&b, "Briefings    %d (%d mental-model pages, %d empty): %d recent memories, %s returned again by a memory tool later\n",
		r.Briefings.N, r.Briefings.Model, r.Briefings.Empty, r.Briefings.IDs, pct(r.Briefings.Used, r.Briefings.IDs))
	fmt.Fprintf(&b, "Detector     fired %d, followed by a save %s\n", r.Detector.Fired, pct(r.Detector.Saved, r.Detector.Fired))
	fmt.Fprintf(&b, "Context      %d session(s), prompt-hook text per session p95 %d chars\n", r.Budget.Sessions, r.Budget.P95Chars)
	fmt.Fprintf(&b, "Gate         %s\n", counts(r.Gate))
	fmt.Fprintf(&b, "MCP tools    %s; session found: %s\n", counts(r.Tools), counts(r.Live))
	fmt.Fprintf(&b, "Retains      %s\n", counts(r.Retains))
	if a := r.Attribution; a.Main+a.Subagents > 0 {
		fmt.Fprintf(&b, "Attribution  main turns %d, the path rule would file %d elsewhere (%s, not applied); subagent reports %d, %d filed in another repository than their session's\n",
			a.Main, a.Disagree, pct(a.Disagree, a.Main), a.Subagents, a.Moved)
	}
	f := r.Feedback
	confirmed := "" // listed once a session confirmed a memory
	if n := f.Verdicts["confirmed"]; n > 0 {
		confirmed = fmt.Sprintf(", confirmed %d", n)
	}
	fmt.Fprintf(&b, "Credits      turns with memories shown: declared %d, after a block %d, undeclared %d, skipped %d; used %d%s, none %d, wrong %d, outdated %d, refused %d\n",
		f.Checks["declared"]-f.DeclaredAfterBlock, f.DeclaredAfterBlock, f.Checks["undeclared"], f.Checks["check_skipped"],
		f.Verdicts["used"], confirmed, f.Verdicts["none"], f.Verdicts["wrong"], f.Verdicts["outdated"], f.Refused)
	fmt.Fprintf(&b, "Retirements  %d raw fact(s) invalidated on the server (%d verdict(s) the server refused halfway), %d observation(s) hidden on this machine\n",
		f.Retired, f.Partly, f.Hidden)
	if n := len(f.CrossProject); n > 0 {
		what := "memories"
		if n == 1 {
			what = "memory"
		}
		parts := make([]string, 0, n)
		for _, c := range f.CrossProject {
			how := c.Verdict
			if c.Kind == feedback.KindHide {
				how += ", hidden"
			}
			parts = append(parts, safeProject(c.SessionProject)+" → "+safeProject(c.MemoryProject)+" "+shortID(c.ID)+" ("+how+")")
		}
		fmt.Fprintf(&b, "Across projects  %d %s retired by a session of another project: %s; backsight forget --restore <id> undoes one\n", n, what, strings.Join(parts, ", "))
	}
	settled := f.Settled
	fmt.Fprintf(&b, "Ledger       settled %d live shows: %d credits, %d confident misses (%s of uncredited), %d unknown, %d late; imported %d shows of earlier history (%d credits); honesty flags: %s",
		settled.Shows, settled.Credits, settled.Misses, pct(settled.Misses, settled.Shows-settled.Credits), settled.Unknown, f.Late, f.Imported.Shows, f.Imported.Credits, counts(f.Flags))
	switch {
	case f.SharedMachines == 1:
		b.WriteString("; shared with 1 other machine")
	case f.SharedMachines > 1:
		fmt.Fprintf(&b, "; shared with %d other machines", f.SharedMachines)
	}
	b.WriteString("\n")
	bo := f.Boost
	fmt.Fprintf(&b, "Boost        changed the shown set of %d of %d prompt recalls (%s) and %d of %d searches (%s)\n",
		bo.PromptsSetChanged, bo.Prompts, pct(bo.PromptsSetChanged, bo.Prompts), bo.SearchesSetChanged, bo.Searches, pct(bo.SearchesSetChanged, bo.Searches))
	bf := f.BelowFloor
	fmt.Fprintf(&b, "Floor cuts   in turns whose prompt recall cut candidates under its floor, %d of %d (%s) memories used after a search were among the %d best cut candidates; by score: %s\n",
		bf.AmongCut, bf.UsedAfterSearch, pct(bf.AmongCut, bf.UsedAfterSearch), belowFloorItems, counts(bf.Bands))
	fmt.Fprintf(&b, "Hook failures %s; unknown transcript records: %s\n", counts(r.HookFailures), counts(r.Unknown))
	if len(r.ByClient) > 0 {
		parts := make([]string, 0, len(r.ByClient))
		for _, c := range r.ByClient {
			parts = append(parts, fmt.Sprintf("%s %s, %d recalls (%s injected something), %d used", views.ClientName(c.Client), plural(c.Sessions, "session"), c.Recalls, pct(c.WithHits, c.Recalls), c.Verdicts["used"]))
		}
		fmt.Fprintf(&b, "By tool      %s (--client for one)\n", strings.Join(parts, "; "))
	}
	x := r.Extraction
	switch {
	case x.Error != "":
		fmt.Fprintf(&b, "Extraction   unavailable: %s\n", x.Error)
	case x.Currency != "":
		fmt.Fprintf(&b, "Extraction   %d input (%d cached), %d output tokens: %.2f %s%s\n", x.Input, x.Cached, x.Output, x.Cost, x.Currency, serverDays(x, r.Days))
	default:
		fmt.Fprintf(&b, "Extraction   %d input (%d cached), %d output tokens (no price known: set llm.price_* for a cost)%s\n", x.Input, x.Cached, x.Output, serverDays(x, r.Days))
	}
	if len(r.Parity) > 0 {
		fmt.Fprintf(&b, "\nParity against the baseline of the Hindsight integration backsight replaced (a verdict needs %d events)\n", stats.MinParity)
		for _, l := range r.Parity {
			got := pct(l.N, l.Of) + fmt.Sprintf(" (%d/%d)", l.N, l.Of)
			if l.Latency {
				got = fmt.Sprintf("%d ms (%d recalls)", l.N, l.Of)
			}
			fmt.Fprintf(&b, "  %-44s %s %-16s now %-22s %s\n", l.Metric, l.Rule, l.Baseline, got, l.Verdict)
		}
		fmt.Fprintf(&b, "Parity       %s\n", stats.ParityOverall(r.Parity))
	}
	return b.String()
}

// byInjectedText is the recalls by how many memories they injected, the
// fewest first: "1: 51, 2: 29, 3: 12"; "none" without an injection.
func byInjectedText(by map[int]int) string {
	if len(by) == 0 {
		return "none"
	}
	ns := slices.Sorted(maps.Keys(by))
	parts := make([]string, len(ns))
	for i, n := range ns {
		parts[i] = fmt.Sprintf("%d: %d", n, by[n])
	}
	return strings.Join(parts, ", ")
}
