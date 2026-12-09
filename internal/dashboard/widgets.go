package dashboard

import (
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Barben360/backsight/internal/dashboard/format"
	"github.com/Barben360/backsight/internal/metrics"
	"github.com/Barben360/backsight/internal/shellword"
	"github.com/Barben360/backsight/internal/views"
)

// Head is the frame every widget shares: its question, scope chip, ⓘ, CLI
// disclosure and the link to the events behind its number.
type Head struct {
	ID          string // "w-" + metric id with "." → "-" (+ "-" + slot); the popover is ID + "-info"
	Level       int    // 2 for cards, 3 for tiles
	Title       string
	Scope       string // machine | server | both (this PC's record of the server's)
	NotFiltered bool
	Info        Info
	CLI         string
	Drill       string
	DrillText   string
	DrillOut    bool     // the drill link leaves the dashboard: it opens a new tab
	Aside       string   // a short muted note after the spacer, before the ⓘ; "" none
	Chip        string   // a chip after the scope ("developer"); "" none
	Pill        Word     // the status of the card, a pill after the spacer; zero none
	Pager       Pager    // the paging of a list card, under its table; zero none
	PCs         *PCsChip // the figure adds up the PCs: the chip "all PCs (N)" replaces "this PC"; nil none
	OthersNF    bool     // a project filter spares the other PCs: the chip "other PCs not filtered"
	Note        string   // a muted line under the card's content (what stays this PC's); "" none
	FootNote    string   // a muted word beside the drill link, in the card's foot; "" none
	Anchor      string   // the id of the card's section, a link target; "" none
	PopLeft     bool     // the ⓘ and CLI popovers open rightwards from their button: a tile in the left half of the row
}

// PCsChip is the chip "all PCs (N)" a widget carries when its figure adds up
// the PCs that share their activity on this server.
type PCsChip struct{ Text, Title string }

// allPCsChip is the chip for the scope pcs; nil when the result does not add
// the PCs up (this PC's figures, or sharing off).
func allPCsChip(sc metrics.Scope) *PCsChip {
	if sc.Machines != "all" || sc.PCs == nil {
		return nil
	}
	n := sc.PCs.Count
	who := "the " + plural(n, "PC that shares", "PCs that share")
	return &PCsChip{Text: "all PCs (" + strconv.Itoa(n) + ")", Title: "Added up from " + who + " their activity on this server"}
}

// othersNotFiltered says the merged metric adds the other PCs' whole figures
// under a project filter.
func othersNotFiltered(m metrics.Metric) bool { return slices.Contains(m.Tags, "others_not_filtered") }

// Info is the ⓘ popover of a widget.
type Info struct {
	Label, Name string // Label: the summary's aria-label; Name: the popover's bold title
	What        string
	Limits      string
	BasedOn     string
	Smallest    string    // a metric's rows; "" omits one
	Privacy     string    // what is kept and what never is; "" omits the row
	Rows        []InfoRow // more rows, after Smallest and before Privacy
	Paras       []string
	Term        string // shown in <code class="term">; "" none
	Href        string
	HrefText    string
}

// InfoRow is a row of an ⓘ popover whose text holds code or a link.
type InfoRow struct {
	Term string
	Runs []Run
}

// Run is a piece of a sentence: plain text, code, a link (Text is its words)
// or a moment. Only one of Code, Href and Time is set; every value is
// escaped where it is drawn.
type Run struct {
	Text, Code, Href string
	Time             format.Time
}

// hooksFailuresWhat is what the ⓘ says for hooks.failures: the catalog's
// own text uses a term the pages do not.
const hooksFailuresWhat = "Steps that crashed, by how they failed (crashed, stopped on an error, ran too long, was stopped, exited with an error, gave an unreadable answer, input too large, could not start). In the last 24 hours, a crash, a stop on an error, an error exit or a failed start, or any kind three times, is watched; ten or more is bad."

// widgetID is the id of a widget's heading.
func widgetID(id, slot string) string {
	s := "w-" + strings.ReplaceAll(id, ".", "-")
	if slot != "" {
		s += "-" + slot
	}
	return s
}

// headOf is the frame of the widget showing metric v. cli is the page's
// command and p its parameters, which the drill link carries along.
func headOf(v MetricView, cli string, l format.Locale, slot string, p views.Params) Head {
	d := v.Def
	what := d.Definition
	if d.ID == "hooks.failures" {
		what = hooksFailuresWhat
	}
	h := Head{
		ID: widgetID(d.ID, slot), Level: 2, Title: d.Question, Scope: d.Scope, CLI: cli,
		Info: Info{
			Label: "About " + views.Label(d), Name: views.Label(d) + ": " + d.Question,
			What: what, Limits: limitsText(d, l), BasedOn: basedOn(d, v.M, l), Smallest: smallest(d, v.M, l),
			Term: d.ID, Href: "/defs#" + d.ID, HrefText: "Definition",
		},
	}
	// A metric the views add up over the PCs shows the command with the flag
	// in all PCs; every other widget (this PC's, the server's) shows the
	// page's command, which carries none.
	if p.Machines == "all" && metrics.MergedMetric(d.ID) {
		h.CLI = withMachines(cli)
		// The same predicate draws the chip: a card whose figures are added
		// up says so, and the CLI above is the command that prints them.
		if v.Scope != nil {
			if h.PCs = allPCsChip(*v.Scope); h.PCs != nil {
				h.OthersNF = othersNotFiltered(v.M)
			}
		}
	}
	h.NotFiltered = slices.Contains(v.M.Tags, "not_filtered")
	if h.Drill = drillHref(v.M.Drill, p); h.Drill != "" {
		h.DrillText = "See the events →"
	}
	return h
}

// fixedHead is the frame of a widget that shows no catalog metric.
func fixedHead(id, title, scope, cli string) Head {
	return Head{ID: widgetID(id, ""), Level: 2, Title: title, Scope: scope, CLI: cli}
}

// withInfo gives h an ⓘ of free paragraphs.
func withInfo(h Head, label, name, term string, paras ...string) Head {
	h.Info = Info{Label: label, Name: name, Term: term, Paras: paras}
	return h
}

// level is h at heading level n.
func level(h Head, n int) Head { h.Level = n; return h }

// limitsText says when the metric is watched.
func limitsText(d metrics.Def, l format.Locale) string {
	var parts []string
	if d.Relative {
		dir := "under"
		if d.Direction == "down" {
			dir = "over"
		}
		parts = append(parts, "Watch when it stays "+dir+" its usual level two weeks running")
	}
	if a := d.Absolute; a.On != "" {
		in := func(v float64) string {
			switch d.Unit {
			case "ratio":
				return l.Percent(v)
			case "ms":
				return l.Duration(v)
			case "chars", "tokens":
				return l.Size(v, d.Unit)
			}
			return l.Int(int64(math.Round(v)))
		}
		attention := func(prefix string) string {
			if a.Bad != nil {
				return prefix + ", attention over " + in(*a.Bad)
			}
			return prefix
		}
		switch {
		case a.On == "hi" && a.Watch != nil:
			s := "when even the upper bound is under " + in(*a.Watch)
			if len(parts) > 0 {
				parts[len(parts)-1] += ", or " + s
			} else {
				parts = append(parts, "Watch "+s)
			}
		case a.On == "lo" && a.Watch != nil:
			parts = append(parts, attention("Watch when the lower bound is over "+in(*a.Watch)))
		case (a.On == "p95" || a.On == "value") && a.Watch != nil:
			parts = append(parts, attention("Watch over "+in(*a.Watch)))
		case d.ID == "context.per_session":
			parts = append(parts, "Watch when the high value is over 1.5 × the session budget")
		}
	}
	if d.ErrorClass {
		parts = append(parts, "Judged at once, not over two weeks")
	}
	if len(parts) == 0 {
		return "No limit: shown for information."
	}
	s := strings.Join(parts, "; ") + "."
	if d.ID == "used.turn_rate" {
		if c, ok := metrics.DefOf("declare.coverage"); ok && c.Absolute.Watch != nil {
			s += " Unreliable while Claude says what it used on under " + l.Percent(*c.Absolute.Watch) + " of turns."
		}
	}
	return s
}

// nouns are what a metric counts, singular and plural; event(s) otherwise.
var nouns = map[string][2]string{
	"recall.hit_rate": {"prompt", "prompts"}, "recall.latency": {"prompt", "prompts"}, "search.rate": {"prompt", "prompts"},
	"used.turn_rate": {"declared turn", "declared turns"}, "declare.coverage": {"turn", "turns"},
	"verdict.wrong_rate":  {"verdict", "verdicts"},
	"context.per_session": {"session", "sessions"}, "pipeline.flow": {"item", "items"},
	"search.empty_rate": {"search", "searches"},
}

func nounOf(id string) (string, string) {
	if n, ok := nouns[id]; ok {
		return n[0], n[1]
	}
	return "event", "events"
}

// basedOn says how many events the number rests on.
func basedOn(d metrics.Def, m metrics.Metric, l format.Locale) string {
	if m.Den == nil {
		return dash
	}
	one, many := nounOf(d.ID)
	s := format.Count(l, *m.Den, one, many)
	if m.Status == metrics.StatusTooFew {
		s += " (" + l.Int(int64(d.MinN)) + " needed)"
	}
	if slices.Contains(m.Tags, "judged_28d") {
		s += ", last 28 days"
	}
	return s
}

// smallest is the smallest change the metric can see.
func smallest(d metrics.Def, m metrics.Metric, l format.Locale) string {
	if m.MDC == nil {
		return "not yet measurable"
	}
	v := *m.MDC
	switch d.Unit {
	case "ratio":
		return "about " + l.Int(int64(math.Round(v*100))) + " pts"
	case "ms":
		return "about " + l.Duration(v)
	case "chars", "tokens":
		return "about " + l.Size(v, d.Unit)
	}
	return "about " + l.Int(int64(math.Round(v)))
}

// words splits a command like a shell would, quotes removed; ok is false
// for an unclosed quote.
func shellWords(s string) ([]string, bool) {
	var out []string
	var cur strings.Builder
	in, quote := false, rune(0)
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ' || r == '\t':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if in {
		out = append(out, cur.String())
	}
	return out, true
}

// drillHref is the page that lists the events a drill command lists, with
// the page's own window and filters carried along for every key the drill
// does not set itself. "" for a command that is not a stats view of the
// dashboard.
func drillHref(drill string, p views.Params) string {
	w, ok := shellWords(drill)
	if !ok || len(w) < 3 || w[0] != "backsight" || w[1] != "stats" || !slices.Contains(metrics.Views, w[2]) {
		return ""
	}
	view, rest := w[2], w[3:]
	q := url.Values{}
	path := "/" + view
	if view == "overview" {
		path = "/"
	}
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "--") {
		if rest[0] == "." || rest[0] == ".." {
			return ""
		}
		path += "/" + url.PathEscape(rest[0])
		rest = rest[1:]
	}
	for i := 0; i < len(rest); i++ {
		if !strings.HasPrefix(rest[i], "--") {
			return ""
		}
		k := strings.TrimPrefix(rest[i], "--")
		if !slices.Contains(views.CommonParams, k) && !slices.Contains(views.ViewParams[view], k) {
			return ""
		}
		if k == "dev" {
			q.Set(k, "1")
			continue
		}
		if i+1 >= len(rest) {
			return ""
		}
		i++
		if strings.HasPrefix(rest[i], "--") {
			return ""
		}
		q.Set(k, rest[i])
	}
	// The window is one group: a drill that sets any of days, since or
	// until keeps the page's window out (the two forms are refused together).
	ownWindow := q.Has("days") || q.Has("since") || q.Has("until")
	set := func(k, v string) {
		if v != "" && !q.Has(k) {
			q.Set(k, v)
		}
	}
	if !ownWindow {
		if p.DaysSet {
			set("days", strconv.Itoa(p.Days))
		}
		set("since", p.Since)
		set("until", p.Until)
	}
	set("tz", p.TZ)
	if view != "projects" { // the list is a chooser and a project's page names its own (keepScope too)
		set("project", p.Project)
	}
	switch {
	case p.DevSet && !p.Dev:
		set("dev", "0")
	case p.Dev:
		set("dev", "1")
	}
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

// quoteArg is s as one word of the shell this PC's commands are pasted in
// (shellword.Word).
func quoteArg(s string) string { return shellword.Word(s) }

// cliFor is the command that prints what the page shows.
func cliFor(view, id string, p views.Params) string {
	var b strings.Builder
	b.WriteString("backsight stats " + view)
	if id != "" {
		b.WriteString(" " + quoteArg(id))
	}
	flag := func(k, v string) {
		if v != "" {
			b.WriteString(" --" + k + " " + quoteArg(v))
		}
	}
	if p.DaysSet {
		flag("days", strconv.Itoa(p.Days))
	}
	flag("since", p.Since)
	flag("until", p.Until)
	flag("tz", p.TZ)
	flag("project", p.Project)
	flag("path", p.Path)
	flag("client", p.Client)
	if p.Dev {
		b.WriteString(" --dev")
	}
	if p.Limit != 0 && p.Limit != metrics.DefaultLimit {
		flag("limit", strconv.Itoa(p.Limit))
	}
	if p.Offset > 0 {
		flag("offset", strconv.Itoa(p.Offset))
	}
	flag("has", p.Has)
	flag("sort", p.Sort)
	flag("state", p.State)
	if p.Machines == "all" && metrics.MergingView(view) {
		b.WriteString(" --machines all")
	}
	return b.String()
}

// withMachines is the command cmd with --machines all, when it is a view
// that adds the PCs up and does not carry the flag yet.
func withMachines(cmd string) string {
	w := strings.Fields(cmd)
	if len(w) < 3 || w[0] != "backsight" || w[1] != "stats" || !metrics.MergingView(w[2]) || slices.Contains(w, "--machines") {
		return cmd
	}
	return cmd + " --machines all"
}

// Word is a status word and the class that colours it.
type Word struct{ Word, Class string }

// statusWord is the word a metric's status is shown as (axisLearning: the
// metric's axis has too little history to be judged yet).
func statusWord(_ metrics.Def, m metrics.Metric, axisLearning bool) (word, class string) {
	switch {
	case m.Borderline:
		return "borderline", "st-border"
	case slices.Contains(m.Tags, "unreliable"):
		return "unreliable", "st-unrel"
	case m.Status == metrics.StatusNoData && axisLearning:
		return "learning", "st-learn"
	}
	switch m.Status {
	case metrics.StatusOK:
		return "ok", "st-ok"
	case metrics.StatusWatch:
		return "watch", "st-watch"
	case metrics.StatusBad:
		return "attention", "st-bad"
	case metrics.StatusTooFew:
		return "too few", "st-few"
	case metrics.StatusInfo:
		return "info", "st-info"
	}
	return "no data", "st-few"
}

// Fig is a figure: a label, its value, its status and its change.
type Fig struct {
	Label, Value, Word, Class string
	Delta                     *format.Delta
	Dev                       string
	Sub                       string // a muted line under the value; "" none
	Icon                      string // the icon before the label (server, pc, doc); "" none
	Swatch                    string // the class of a swatch before the label (a kind of memory); "" none
	WordValue                 bool   // the value is a word: it is set smaller than a number
	SubApprox                 bool   // Sub starts with the word "approximate", set in italics
}

// figOf is the figure of metric v; the developer's detail is its id.
func figOf(v MetricView, l format.Locale) Fig {
	f := Fig{Label: views.Label(v.Def), Value: dash}
	if v.Found {
		f.Value = l.Value(v.Def, v.M)
		if d, ok := l.Delta(v.Def, v.M); ok {
			f.Delta = &d
		}
	}
	f.Word, f.Class = statusWord(v.Def, v.M, false)
	if v.ShowID {
		f.Dev = v.ID
	}
	return f
}
