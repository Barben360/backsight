package metrics

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// catalogRow is a Def as the product's table states it, typed out once more
// here so a typo in either copy goes red. watch and bad are NaN when absent.
type catalogRow struct {
	id, label, unit, dir string
	minN                 int
	watch, bad           float64
	on                   string
	rel, err             bool
	ci, scope            string
	dev                  bool
	family, series       string
	drill                string
	extra                string // comma-separated
}

const none = -1.0 // no threshold value

var catalogRows = []catalogRow{
	{"recall.hit_rate", "Prompts that got memory", "ratio", "up", 20, 0.10, none, "hi", true, false, "wilson", "machine", false, "reach", "daily", "backsight stats sessions --has memory", ""},
	{"recall.empty_reasons", "Why prompts got nothing", "count", "none", 0, none, none, "", false, false, "none", "machine", false, "reach", "daily", "backsight stats quality", "empty,skips"},
	{"recall.by_lang", "Prompts that got memory, by language", "ratio", "up", 20, none, none, "test", false, false, "wilson", "machine", true, "reach", "none", "backsight stats quality --dev", "by_lang,test"},
	{"search.rate", "Prompts where Claude searched memory", "ratio", "up", 20, none, none, "", true, false, "wilson", "machine", false, "reach", "daily", "backsight stats quality", ""},
	{"search.empty_rate", "Searches that found nothing", "ratio", "down", 20, none, none, "", true, false, "wilson", "machine", false, "reach", "daily", "backsight stats quality", "failed,queries,queries_none_returned,chars_per_search"},
	{"used.turn_rate", "Turns where Claude used memory", "ratio", "up", 20, none, none, "", true, false, "wilson", "machine", false, "quality", "daily", "backsight stats sessions --has used", "worst_case,pending,check_skipped,subagent_turns"},
	{"declare.coverage", "Turns where Claude said what it used", "ratio", "up", 20, 0.80, none, "hi", false, false, "wilson", "machine", false, "quality", "daily", "backsight stats sessions --has undeclared", "pending,check_skipped"},
	{"used.rubber_stamp", "Turns where every memory was marked used", "ratio", "down", 30, 0.80, none, "lo", false, false, "wilson", "machine", true, "quality", "none", "backsight stats quality --dev", ""},
	{"used.share_confident", "Confidently ranked memories that were used", "ratio", "up", 20, none, none, "", false, false, "none", "machine", true, "quality", "daily", "backsight stats quality --dev", "unknown,shown,forgotten,pending,path"},
	{"used.rank", "Position of the memories used", "count", "none", 20, none, none, "", false, false, "none", "machine", true, "quality", "none", "backsight stats quality --dev", "histogram,hit_at_1,hit_at_3"},
	{"used.by_path", "Used, by where memory was shown", "ratio", "up", 20, none, none, "", false, false, "none", "machine", true, "quality", "none", "backsight stats quality --dev", "by_path"},
	{"used.by_source", "Used, by where memory came from", "ratio", "up", 20, none, none, "", false, false, "none", "machine", true, "quality", "none", "backsight stats quality --dev", "by_source,by_project,all_ranks,top_rank"},
	{"used.by_kind", "Used, by kind of memory", "ratio", "up", 20, none, none, "", false, false, "none", "machine", true, "quality", "none", "backsight stats quality --dev", "by_kind,all_ranks,top_rank"},
	{"search.rescue_rate", "Memories Claude found itself", "ratio", "none", 20, none, none, "", false, false, "none", "machine", true, "quality", "none", "backsight stats quality --dev", ""},
	{"verdict.wrong_rate", "Memories reported wrong or out of date", "ratio", "down", 20, 0.05, 0.15, "lo", false, false, "wilson_approx", "machine", false, "quality", "daily", "backsight stats sessions --has wrong", "wrong,outdated,used,confirmed"},
	{"stale.never_used", "Often shown, never used", "count", "none", 0, none, none, "", false, false, "none", "machine", false, "quality", "none", "backsight memory stale", "min_shows"},
	{"stale.hidden", "Hidden", "count", "none", 0, none, none, "", false, false, "none", "machine", false, "quality", "none", "backsight memory stale", ""},
	{"stale.reported", "Reported wrong", "count", "none", 0, none, none, "", false, false, "none", "machine", false, "quality", "none", "backsight memory stale --reported", ""},
	{"context.per_session", "Context added per session", "chars", "down", 100, none, none, "p95", false, false, "none", "machine", false, "cost", "daily", "backsight stats sessions", "p50,p95,tokens_p50,tokens_p95,histogram,average"},
	{"context.per_prompt", "Context added per prompt that got memory", "chars", "down", 20, none, none, "", false, false, "none", "machine", false, "cost", "none", "backsight stats cost", "p50,p95"},
	{"recall.latency", "Time memory adds to a prompt", "ms", "down", 100, 2000, 2500, "p95", false, false, "none", "machine", false, "cost", "daily", "backsight stats days", "p50,p95,range_ms,p50_range_ms,buckets"},
	{"search.latency", "Time of a memory search", "ms", "down", 100, 3000, none, "p95", false, false, "none", "machine", false, "cost", "daily", "backsight doctor", "p50,p95"},
	{"extraction.tokens", "What the server's model spent", "tokens", "none", 0, none, none, "", false, false, "none", "server", false, "cost", "daily", "backsight stats cost", "input,cached,output,by_operation,days_covered,failed_operations,record_from"},
	{"extraction.cost", "What the server's model spent", "money", "none", 0, none, none, "", false, false, "none", "server", false, "cost", "daily", "backsight stats cost", "price_set,currency,by_operation,failed_operations"},
	{"extraction.per_session", "Extraction per session sent", "tokens", "none", 0, none, none, "", false, false, "none", "server", true, "cost", "none", "backsight stats cost --dev", "sessions_sent,window_days"},
	{"bank.size", "Memories", "count", "none", 0, none, none, "", false, false, "none", "server", false, "bank", "none", "backsight stats bank", "world,experience,observation,documents,links"},
	{"bank.growth", "New memories per day", "count", "none", 0, none, none, "", false, false, "none", "server", false, "bank", "daily", "backsight stats bank", "world,experience,observation,days_covered,record_from"},
	{"bank.by_project", "Memories per project", "count", "none", 0, none, none, "", false, false, "none", "server", false, "bank", "none", "backsight stats projects", ""},
	{"bank.consolidation", "Summaries waiting", "count", "none", 0, none, none, "", false, true, "none", "server", false, "bank", "none", "backsight doctor", "pending,failed,last_consolidated_at"},
	{"bank.churn", "Retired, hidden, restored", "count", "none", 0, none, none, "", false, false, "none", "machine", false, "bank", "weekly", "backsight memory stale", "forget,retire,hide,unhide,by_kind"},
	{"notes.stored", "Facts stored", "count", "none", 0, none, none, "", false, false, "none", "machine", false, "bank", "none", "backsight stats bank", "by_result,by_kind,by_reason,by_secret_kind"},
	{"imports.sent", "Files imported", "count", "none", 0, none, none, "", false, false, "none", "machine", false, "bank", "none", "backsight import list", "by_action"},
	{"pipeline.flow", "Items sent", "ratio", "up", 0, none, none, "", false, true, "wilson", "machine", false, "pipeline", "daily", "backsight stats pipeline", "ok,failed,set_aside,waiting,backlog_oldest_ms,sessions,notes,subagent_reports"},
	{"retain.outcomes", "Sends by result", "count", "none", 0, none, none, "", false, false, "none", "machine", false, "pipeline", "daily", "backsight stats pipeline", "by_status,p95_ms"},
	{"local.backlog", "Waiting on this PC", "count", "none", 0, none, none, "", false, true, "none", "machine", false, "pipeline", "none", "backsight retain waiting", "notes_queued,sessions_waiting,quarantined,oldest_ms"},
	{"server.queue", "Waiting on the server", "count", "none", 0, none, none, "", false, true, "none", "server", false, "pipeline", "none", "backsight doctor", "pending,processing,failed,failed_total,failed_capped"},
	{"server.extraction_delay", "Time to turn a session into memories", "ms", "down", 100, 1800000, none, "p95", false, false, "none", "server", false, "pipeline", "none", "backsight doctor", "p50,p95"},
	{"hooks.failures", "Steps that crashed", "count", "none", 0, none, none, "", false, true, "none", "machine", false, "pipeline", "daily", "backsight doctor", "by_kind,last_24h"},
	{"server.reach", "Memory server answering", "count", "none", 0, none, none, "", false, true, "none", "machine", false, "pipeline", "none", "backsight doctor", "last_ok,failing_since,breaker_open_until,skipped_prompts"},
	{"doctor.check", "Health checks", "count", "none", 0, none, none, "", false, true, "none", "machine", false, "pipeline", "none", "backsight doctor", "ok,info,warn,error"},
	{"jobs.last_run", "Background jobs", "ms", "none", 0, none, none, "", false, true, "none", "machine", false, "pipeline", "none", "backsight jobs tick", "tick,maintain"},
	{"pipeline.time_to_recall", "From session to recalled memory", "ms", "down", 20, 3600000, none, "p95", false, false, "none", "machine", false, "pipeline", "none", "backsight stats pipeline", "funnel,hops"},
	{"memory.yield", "Memories that proved useful", "ratio", "up", 20, none, none, "", false, false, "wilson", "machine", false, "cost", "weekly", "backsight stats cost", "tokens,tokens_per_used,unresolved,gone,pending,resolved_used,withheld"},
	{"secrets.suspects", "Possible secrets in memory", "count", "none", 0, none, none, "", false, true, "none", "server", false, "pipeline", "none", "backsight memory scan", "scanned_at,age_days,live,forgotten,pages,ms"},
	{"doctor.history", "Health checks over time", "count", "none", 0, none, none, "", false, false, "none", "machine", false, "pipeline", "none", "backsight stats system", "days_without"},
	{"bank.active_share", "Share of the memory that came up", "ratio", "none", 20, none, none, "", false, false, "wilson", "machine", true, "reach", "none", "backsight stats bank --dev", "unresolved,gone"},
	{"shows.concentration", "How concentrated shows are", "ratio", "none", 20, none, none, "", false, false, "none", "machine", true, "reach", "none", "backsight stats bank --dev", "gini,top10_share,shows"},
	{"injection.contradicted", "Corrections after memory was shown", "ratio", "none", 20, none, none, "", false, false, "wilson", "machine", true, "quality", "none", "backsight stats quality --dev", ""},
	{"boost.set_changed", "Recalls the learned ranking changed", "ratio", "none", 20, none, none, "", false, false, "none", "machine", true, "quality", "none", "backsight stats quality --dev", "prompts,prompts_set_changed,searches,searches_set_changed"},
	{"stopcheck.block_yield", "Held turns that then credited a memory", "ratio", "up", 20, none, none, "", false, false, "none", "machine", true, "quality", "none", "backsight stats quality --dev", "by_outcome,by_path"},
}

// A typo in any value of any row goes red: each Def is read back against the
// row stated above, in order.
func TestCatalogRows(t *testing.T) {
	if len(catalogRows) != 50 || len(Catalog) != 50 {
		t.Fatalf("rows: table %d, catalog %d, want 50 each", len(catalogRows), len(Catalog))
	}
	num := func(p *float64) float64 {
		if p == nil {
			return none
		}
		return *p
	}
	for i, w := range catalogRows {
		d := Catalog[i]
		var extra string
		if len(d.Extra) > 0 {
			extra = strings.Join(d.Extra, ",")
		}
		got := catalogRow{d.ID, d.Label, d.Unit, d.Direction, d.MinN, num(d.Absolute.Watch), num(d.Absolute.Bad), d.Absolute.On,
			d.Relative, d.ErrorClass, d.CI, d.Scope, d.Dev, d.Family, d.Series, d.Drill, extra}
		if got != w {
			t.Errorf("row %d (%s):\n got  %+v\n want %+v", i+1, w.id, got, w)
		}
		if d.Aggregation != "raw" && !strings.HasPrefix(d.ID, "stale.") {
			t.Errorf("%s: aggregation %q, want raw", d.ID, d.Aggregation)
		}
		if strings.HasPrefix(d.ID, "stale.") && d.Aggregation != "recent_weighted" {
			t.Errorf("%s: aggregation %q, want recent_weighted", d.ID, d.Aggregation)
		}
	}
	if _, ok := DefOf("nope"); ok {
		t.Error("DefOf(nope) found a row")
	}
	for _, w := range catalogRows {
		if d, ok := DefOf(w.id); !ok || d.ID != w.id {
			t.Errorf("DefOf(%s) = %v, %v", w.id, d.ID, ok)
		}
	}
}

// Where each row's data comes from (the index tables it reads).
func TestCatalogSources(t *testing.T) {
	want := map[string]string{}
	for _, id := range []string{"recall.hit_rate", "recall.empty_reasons", "recall.by_lang", "search.rate", "search.empty_rate", "context.per_session", "context.per_prompt", "recall.latency", "search.latency", "hooks.failures", "notes.stored", "imports.sent", "pipeline.flow", "retain.outcomes", "jobs.last_run"} {
		want[id] = "telemetry"
	}
	for _, id := range []string{"used.turn_rate", "declare.coverage", "used.rubber_stamp", "used.share_confident", "used.rank", "used.by_path", "used.by_source", "used.by_kind", "search.rescue_rate", "verdict.wrong_rate", "bank.churn"} {
		want[id] = "journal"
	}
	for _, id := range []string{"stale.never_used", "stale.hidden", "stale.reported"} {
		want[id] = "ledger"
	}
	for _, id := range []string{"local.backlog", "server.reach"} {
		want[id] = "local"
	}
	for _, id := range []string{"extraction.tokens", "extraction.cost", "extraction.per_session", "bank.size", "bank.growth", "bank.by_project", "bank.consolidation", "server.queue", "server.extraction_delay"} {
		want[id] = "server"
	}
	want["doctor.check"] = "doctor"
	for _, id := range []string{"pipeline.time_to_recall", "memory.yield", "secrets.suspects", "doctor.history"} {
		want[id] = "collection"
	}
	want["bank.active_share"] = "journal"
	want["shows.concentration"] = "journal"
	want["injection.contradicted"] = "telemetry"
	want["stopcheck.block_yield"] = "telemetry"
	want["boost.set_changed"] = "journal"
	if len(want) != len(Catalog) {
		t.Fatalf("source table covers %d rows, catalog has %d", len(want), len(Catalog))
	}
	for _, d := range Catalog {
		if d.Source != want[d.ID] {
			t.Errorf("%s: source %q, want %q", d.ID, d.Source, want[d.ID])
		}
	}
}

// Every id is unique and every row carries its text and source.
func TestCatalogRowsAreComplete(t *testing.T) {
	seen := map[string]bool{}
	sources := []string{"telemetry", "journal", "ledger", "local", "server", "doctor", "collection"}
	for _, d := range Catalog {
		if seen[d.ID] {
			t.Errorf("duplicate id %s", d.ID)
		}
		seen[d.ID] = true
		for name, v := range map[string]string{"question": d.Question, "definition": d.Definition, "action": d.Action, "command": d.Command, "drill": d.Drill} {
			if strings.TrimSpace(v) == "" {
				t.Errorf("%s: empty %s", d.ID, name)
			}
		}
		if !slices.Contains(sources, d.Source) {
			t.Errorf("%s: source %q", d.ID, d.Source)
		}
		// The scan reads the server's memories, but its record is local.
		if d.ID != "secrets.suspects" && (d.Scope == "server") != (d.Source == "server") {
			t.Errorf("%s: scope %q but source %q", d.ID, d.Scope, d.Source)
		}
	}
}

// The words the product's own text may not carry (a copy of the cli helper's
// regexes: the design records, plan blocks and spec sections are not public).
var privateRefs = []struct {
	what string
	re   *regexp.Regexp
}{
	{"a design-record number", regexp.MustCompile(`(?i)\b(?:decisions?|plan) \d{4}\b|\b00\d{2}\b`)},
	{"a plan's block", regexp.MustCompile(`(?i)\bblocks? \d+\b`)},
	{"a spec section", regexp.MustCompile(`\bSPEC\b|§`)},
	{"an experiment, review or milestone code", regexp.MustCompile(`\b[CEM]\d{1,2}\b`)},
	{"the roadmap or a review round", regexp.MustCompile(`(?i)\bROADMAP\b|\bblock review\b|\bsecurity review [A-Z]\d`)},
	{`"tranche"`, regexp.MustCompile(`(?i)\btranches?\b`)},
	{"an issue number without its URL", regexp.MustCompile(`(?i)\bissues? #?\d+\b`)},
}

func privateRefsIn(text string) string {
	var found []string
	for _, r := range privateRefs {
		for _, m := range r.re.FindAllString(text, -1) {
			found = append(found, fmt.Sprintf("%s %q", r.what, m))
		}
	}
	return strings.Join(found, "; ")
}

func TestPrivateRefsHelperBites(t *testing.T) {
	for _, s := range []string{"see decision 0079", "block 2", "SPEC", "§4", "E7", "issue #12"} {
		if privateRefsIn(s) == "" {
			t.Errorf("%q not caught", s)
		}
	}
	if got := privateRefsIn("Prompts that got memory, 2,000 ms"); got != "" {
		t.Errorf("plain text flagged: %s", got)
	}
}

func TestCatalogText(t *testing.T) {
	internal := []string{"credited", "confident miss", "consolidation", "quarantine", "backfill", "boost", "retain", "settle", "p50", "p95", "hook failure"}
	for _, d := range Catalog {
		for name, v := range map[string]string{"label": d.Label, "question": d.Question, "definition": d.Definition, "action": d.Action} {
			if r := privateRefsIn(v); r != "" {
				t.Errorf("%s %s cites %s", d.ID, name, r)
			}
		}
		for _, w := range []string{"bank", "floor"} {
			for name, v := range map[string]string{"label": d.Label, "question": d.Question, "definition": d.Definition, "action": d.Action} {
				if strings.Contains(strings.ToLower(v), w) {
					t.Errorf("%s: %s uses the internal word %q", d.ID, name, w)
				}
			}
		}
		if !strings.HasSuffix(d.Question, "?") {
			t.Errorf("%s: question %q does not end with ?", d.ID, d.Question)
		}
		for _, w := range internal {
			if strings.Contains(strings.ToLower(d.Question), w) {
				t.Errorf("%s: question names the internal term %q", d.ID, w)
			}
		}
		if !strings.HasPrefix(d.Command, "backsight ") || !strings.HasPrefix(d.Drill, "backsight ") {
			t.Errorf("%s: command %q or drill %q does not start with backsight", d.ID, d.Command, d.Drill)
		}
	}
	// A row the table gives no drill for drills to its command.
	for _, id := range []string{"search.rate", "bank.size", "jobs.last_run"} {
		d, _ := DefOf(id)
		if d.Drill != d.Command {
			t.Errorf("%s: drill %q, want its command %q", id, d.Drill, d.Command)
		}
	}
	// And the plain-words additions the table asks for.
	for id, want := range map[string]string{
		"pipeline.flow":      "a session's document for one project, a note, or a subagent's report",
		"server.queue":       "last 7 days",
		"bank.consolidation": "current total",
		"context.per_prompt": "typical (median)",
		// "unknown" is a bucket users meet in the counts: the definition says
		// what it covers (recalls logged before the reason was recorded).
		"recall.empty_reasons": "unknown",
	} {
		d, _ := DefOf(id)
		if !strings.Contains(d.Definition, want) {
			t.Errorf("%s: definition lacks %q", id, want)
		}
	}
	// A failed recall is its own reason, not an empty bank (#191).
	if d, _ := DefOf("recall.empty_reasons"); !strings.Contains(d.Definition, "the search failed") {
		t.Errorf("recall.empty_reasons: definition lacks the failed-search reason: %q", d.Definition)
	}
}

func TestOnlyTheListedMetricsAreRelative(t *testing.T) {
	var rel, errc []string
	for _, d := range Catalog {
		if d.Relative {
			rel = append(rel, d.ID)
		}
		if d.ErrorClass {
			errc = append(errc, d.ID)
		}
	}
	slices.Sort(rel)
	slices.Sort(errc)
	wantRel := []string{"recall.hit_rate", "search.empty_rate", "search.rate", "used.turn_rate"}
	wantErr := []string{"bank.consolidation", "doctor.check", "hooks.failures", "jobs.last_run", "local.backlog", "pipeline.flow", "secrets.suspects", "server.queue", "server.reach"}
	if !slices.Equal(rel, wantRel) {
		t.Errorf("relative = %v, want %v", rel, wantRel)
	}
	if !slices.Equal(errc, wantErr) {
		t.Errorf("error class = %v, want %v", errc, wantErr)
	}
}

// A definitions row reads as the catalog entry with n and mdc beside it.
func TestDefRowJSON(t *testing.T) {
	d, _ := DefOf("recall.hit_rate")
	m := 0.2
	b, err := json.Marshal(DefRow{Def: d, N: 33, MDC: &m})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]any{"id": "recall.hit_rate", "n": 33.0, "mdc": 0.2, "min_n": 20.0, "relative": true, "ci": "wilson"} {
		if got[k] != want {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
	if a, _ := got["absolute"].(map[string]any); a["on"] != "hi" || a["watch"] != 0.10 {
		t.Errorf("absolute = %v", got["absolute"])
	}
}
