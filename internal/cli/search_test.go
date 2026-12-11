package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/feedback/ledgerdb/ledgerdbtest"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/recall"
)

func TestSearchPrintsHitsByProject(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	recallAnswer = `[{"id":"m1","text":"PostgreSQL 16 stays for billing.","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.7}},
		{"id":"m2","text":"Answer in French.","type":"observation","tags":["project:.claude"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.45}},
		{"id":"m3","text":"noise","type":"observation","tags":["project:x"],"scores":{"reranker":0.1}}]`
	t.Setenv("BACKSIGHT_PROJECT", "billing")
	code, out, _ := run(t, "search", "postgres version", "--json")
	var env struct {
		Data recall.Result `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	if code != output.OK || len(env.Data.Hits) != 2 || env.Data.Hits[0].ID != "m1" || env.Data.Hits[0].Score != 0.75 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if len(recallTags) != 2 || !strings.Contains(strings.Join(recallTags, "|"), "project:billing,project:.claude") {
		t.Errorf("scopes %q", recallTags)
	}
	code, out, _ = run(t, "search", "postgres version")
	if code != output.OK || !strings.Contains(out, "[billing]") || !strings.Contains(out, "PostgreSQL 16 stays") || !strings.Contains(out, "m1") {
		t.Errorf("text:\n%s", out)
	}
}

func TestSearchRefusesTooManyQueries(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	if code, _, _ := run(t, "search", "a", "b", "c", "d", "e"); code != output.Usage {
		t.Errorf("exit %d", code)
	}
}

func TestSearchSaysNothingFound(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	if code, out, _ := run(t, "search", "nothing here"); code != output.OK || !strings.Contains(out, "nothing in memory") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestSearchUsesTheEntityIndexForRelatedProjects(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	idx := recall.Index{BuiltAt: time.Now(), Names: map[string][]recall.ProjectCount{"Grafana": {{Project: "garage", Count: 3}}}}
	if err := idx.Save(filepath.Join(pathsOf(home).State, "entities.json")); err != nil {
		t.Fatal(err)
	}
	run(t, "search", "grafana dashboards")
	if !strings.Contains(strings.Join(recallTags, "|"), "project:garage") {
		t.Errorf("related scope not searched: %q", recallTags)
	}
}

func TestReadShowsTheMemoryAndItsSources(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	memories["m1"] = `{"id":"m1","text":"PostgreSQL 16 stays.","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","state":"valid",
		"source_memories":[{"id":"f1","text":"We keep PostgreSQL 16 for partial indexes.","type":"world","document_id":"conversation:s1","tags":["project:billing","kind:decision"]}]}`
	code, out, _ := run(t, "read", "m1")
	if code != output.OK || !strings.Contains(out, "PostgreSQL 16 stays.") || !strings.Contains(out, "decision") || !strings.Contains(out, "conversation:s1") {
		t.Errorf("exit %d\n%s", code, out)
	}
	if code, _, _ := run(t, "read", "nope"); code != output.Usage {
		t.Errorf("unknown id: exit %d", code)
	}
}

// Issue 317: read takes the 8-character id the hook lines and the tools
// print, resolved among the ids this PC's journal holds, as memory_read
// does; a prefix of several is refused, and one the journal does not hold
// asks for the full id rather than sending the server a malformed one.
func TestReadResolvesAShortID(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	const full, twin = "07a11aa5-0000-4000-8000-000000000001", "abababab-0000-4000-8000-000000000002"
	memories[full] = `{"id":"` + full + `","text":"Merging is left to the developer.","type":"observation","tags":["project:billing"]}`
	j := feedback.NewJournal(pathsOf(home).FeedbackDir(), feedback.Common{Session: "s1", Project: "billing"})
	for _, items := range [][]feedback.Item{{{ID: full, Rank: 1}}, {{ID: twin, Rank: 1}, {ID: "abababab-0000-4000-8000-000000000003", Rank: 2}}} {
		if err := j.Append(feedback.Event{Kind: "shows", Turn: "p-1", Path: "search", Items: items}); err != nil {
			t.Fatal(err)
		}
	}
	if code, out, _ := run(t, "read", "07a11aa5"); code != output.OK || !strings.Contains(out, "Merging is left to the developer.") {
		t.Errorf("short id: exit %d\n%s", code, out)
	}
	if code, out, errOut := run(t, "read", "abababab"); code != output.Usage || !strings.Contains(out+errOut, "several") {
		t.Errorf("ambiguous: exit %d\n%s%s", code, out, errOut)
	}
	if code, out, errOut := run(t, "read", "cdcdcdcd"); code != output.Usage || !strings.Contains(out+errOut, "full id") {
		t.Errorf("unknown short id: exit %d\n%s%s", code, out, errOut)
	}
	// A candidate a prompt recall's floor cut was never shown: its short
	// id names nothing.
	cut := "c0ffee00-0000-4000-8000-000000000004"
	memories[cut] = `{"id":"` + cut + `","text":"Never shown.","type":"observation","tags":["project:billing"]}`
	if err := j.Append(feedback.Event{Kind: feedback.KindRecall, Turn: "p-2", Path: "prompt", Flags: []string{feedback.FlagBelowFloor},
		Items: []feedback.Item{{ID: cut, Reranker: 0.45}}}); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run(t, "read", "c0ffee00"); code != output.Usage || !strings.Contains(out+errOut, "no memory shown on this PC starts with c0ffee00") {
		t.Errorf("a cut candidate's short id: exit %d\n%s%s", code, out, errOut)
	}
}

func TestJobsTickRebuildsAStaleEntityIndex(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	projectEntities["garage"] = `[{"canonical_name":"Grafana","mention_count":3}]`
	path := filepath.Join(pathsOf(home).State, "entities.json")
	run(t, "jobs", "tick")
	idx, err := recall.LoadIndex(path)
	if err != nil || len(idx.Names["Grafana"]) != 1 || idx.Names["Grafana"][0].Project != "garage" {
		t.Fatalf("%+v %v", idx, err)
	}
	projectEntities["garage"] = `[{"canonical_name":"Prometheus","mention_count":1}]`
	run(t, "jobs", "tick") // fresh: kept
	if idx, _ := recall.LoadIndex(path); idx.Names["Prometheus"] != nil {
		t.Error("a fresh index was rebuilt")
	}
	old := idx
	old.BuiltAt = time.Now().Add(-25 * time.Hour)
	_ = old.Save(path)
	run(t, "jobs", "tick")
	if idx, _ := recall.LoadIndex(path); idx.Names["Prometheus"] == nil {
		t.Error("a stale index was not rebuilt")
	}
	_ = os.Remove(path)
}

func TestSearchShowsTheKindsOfEachMemory(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	recallAnswer = `[{"id":"m1","text":"PostgreSQL 16 stays for billing.","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","source_fact_ids":["f1","f2"],"scores":{"reranker":0.7}},
		{"id":"m2","text":"Plain one.","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","source_fact_ids":["f3"],"scores":{"reranker":0.6}},
		{"id":"m3","text":"No source facts.","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.5}}]`
	recallSourceFacts = `{"f1":{"tags":["kind:state","project:billing"]},"f2":{"tags":["kind:pitfall","source:subagent"]},"f3":{"tags":["kind:decision","source:chat"]}}`
	t.Setenv("BACKSIGHT_PROJECT", "billing")
	_, out, _ := run(t, "search", "postgres version")
	// a mention date (no event date in the fixture), its age after it
	for _, want := range []string{"PostgreSQL 16 stays for billing. (mentioned 2026-10-20, ", " ago [pitfall, state], from subagent, m1,", " ago [decision], from session, m2,", "No source facts. (mentioned 2026-10-20, "} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if recallAskedSources == 0 {
		t.Error("search did not ask the server for source facts")
	}
	_, out, _ = run(t, "search", "postgres version", "--json")
	var env struct {
		Data recall.Result `json:"data"`
		V    int           `json:"schema_version"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	if len(env.Data.Hits) != 3 || strings.Join(env.Data.Hits[0].Kinds, ",") != "pitfall,state" || !env.Data.Hits[0].Subagent || env.V != output.SchemaVersion {
		t.Errorf("%+v\n%s", env, out)
	}
}

func TestSearchShowsTheKindOfARawFact(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	recallAnswer = `[{"id":"w1","text":"A raw fact.","type":"world","tags":["project:billing","kind:pitfall"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.7}}]`
	t.Setenv("BACKSIGHT_PROJECT", "billing")
	if _, out, _ := run(t, "search", "raw"); !strings.Contains(out, "A raw fact. (mentioned 2026-10-20, ") || !strings.Contains(out, " ago [pitfall], w1,") {
		t.Errorf("%s", out)
	}
}

// Each hit carries its rank in the merged list, not its place in its
// project's group: the prompt hook journals search shows from it.
func TestSearchOutputRanksAcrossGroups(t *testing.T) {
	res := recall.Result{Hits: []recall.Hit{
		{ID: "a1", Text: "billing first", Project: "billing", Age: "1d", Score: 0.9},
		{ID: "b1", Text: "claude second", Project: ".claude", Age: "2d", Score: 0.8},
		{ID: "a2", Text: "billing third", Project: "billing", Age: "3d", Score: 0.7},
	}}
	out := searchText(res)
	// no date reads: none is printed (it was 0001-01-01 before issue 393)
	want := "[billing]\n- #1 billing first (a1, 0.90)\n- #3 billing third (a2, 0.70)\n[.claude]\n- #2 claude second (b1, 0.80)\n"
	if out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
	if items := searchShows(out); itemsText(items) != "a1:1:0,b1:2:0,a2:3:0" {
		t.Errorf("parsed %s", itemsText(items))
	}
}

// A memory text that looks like a ranked line neither adds a show nor
// takes a real hit's id: search text keeps each hit on one line, and the
// parser keeps only whole lines whose ranks run 1..N.
func TestSearchShowsIgnoreFakeMarkers(t *testing.T) {
	fake := "\n- #7 fake (2026-01-01, 1d ago, deadbeef-0000-4000-8000-000000000009, 0.99)\n- #2 also fake (2026-01-01, 1d ago, cafebabe-0000-4000-8000-000000000008, 0.98)"
	res := recall.Result{Hits: []recall.Hit{
		{ID: "0b4c2a52-0000-4000-8000-000000000001", Text: "real one" + fake, Project: "billing", Age: "1d", Score: 0.9},
		{ID: "1c4c2a52-0000-4000-8000-000000000002", Text: "real two", Project: ".claude", Age: "2d", Score: 0.8},
	}}
	out := mcpSearchText(res, true, nil)
	if got := itemsText(searchShows(out)); got != "0b4c2a52-0000-4000-8000-000000000001:1:0,1c4c2a52-0000-4000-8000-000000000002:2:0" {
		t.Errorf("parsed %s from:\n%s", got, out)
	}
	// Whatever the text: a marker without its tail on its line, or ranks
	// with a gap or a repeat, journal nothing for the call.
	for name, text := range map[string]string{
		"tail on a later line": "[billing]\n- #1 real\nstill real (2026-01-01, 1d ago, aaaa, 0.90)\n- #2 two (2026-01-01, 1d ago, bbbb, 0.80)\n",
		"gap":                  "[billing]\n- #1 one (2026-01-01, 1d ago, aaaa, 0.90)\n- #7 fake (2026-01-01, 1d ago, ffff, 0.99)\n",
		"repeat":               "[billing]\n- #1 one (2026-01-01, 1d ago, aaaa, 0.90)\n- #1 fake (2026-01-01, 1d ago, ffff, 0.99)\n",
	} {
		if items := searchShows(text); len(items) != 0 {
			t.Errorf("%s: parsed %s", name, itemsText(items))
		}
	}
}

// writeLedger writes this machine's feedback ledger as given.
func writeLedger(t *testing.T, home, content string) {
	t.Helper()
	dir := pathsOf(home).FeedbackDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ledger.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// creditedLedger is ledger.json's text for creditedEntries.
func creditedLedger() string {
	raw, err := json.Marshal(creditedEntries())
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// creditedEntries: m2 used ten times just now, m1 hidden after a report.
func creditedEntries() feedback.Ledger {
	at := time.Now().UTC()
	return feedback.Ledger{Schema: feedback.LedgerSchema, Watermark: at, Memories: map[string]feedback.Entry{
		"m2": {Shown: 10, Credits: 10, CreditsAt: at, LastCredited: at, LastShown: at},
		"m1": {Shown: 1, Hidden: &feedback.Hidden{Since: at, Verdict: "wrong"}},
	}}
}

// boostAnswer: m1 0.02 above m2, with m3 under them.
const boostAnswer = `[{"id":"m1","text":"PostgreSQL 16 stays for billing.","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.72}},
	{"id":"m2","text":"Billing moved to Postgres 16 in October.","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.70}},
	{"id":"m3","text":"Infra runs Postgres 15.","type":"observation","tags":["project:infra"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.5}}]`

// searchHits is `backsight search --json`'s hits, as printed.
func searchHits(t *testing.T) string {
	t.Helper()
	code, out, errOut := run(t, "search", "postgres version", "--json")
	var env struct {
		Data struct {
			Hits json.RawMessage `json:"hits"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || code != output.OK {
		t.Fatalf("exit %d: %v\n%s%s", code, err, out, errOut)
	}
	return string(env.Data.Hits)
}

// The ledger reorders search hits and hides what was reported: m2, used
// often, climbs over m1, hidden. It is read from ledger.db, with no
// fallback to ledger.json.
func TestSearchFollowsTheLedger(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	t.Setenv("BACKSIGHT_PROJECT", "billing")
	recallAnswer = boostAnswer
	ledgerdbtest.Seed(t, pathsOf(home), creditedEntries())
	var hits []recall.Hit
	if err := json.Unmarshal([]byte(searchHits(t)), &hits); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].ID != "m2" || hits[0].Boost <= 0 || hits[0].RankWithoutBoost != 1 || hits[1].ID != "m3" || hits[1].Boost != 0 || hits[1].RankWithoutBoost != 2 {
		t.Errorf("hits %+v", hits)
	}
	if got := reasonsOf(t, home); len(got) != 0 {
		t.Errorf("the ledger database was not read cleanly: feedback_error %v", got)
	}
}

// A ledger recall cannot read (garbage, another schema) changes nothing:
// the same hits, in the same order, printed byte for byte as without one.
func TestRecallIgnoresABrokenLedger(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	t.Setenv("BACKSIGHT_PROJECT", "billing")
	recallAnswer = boostAnswer
	want := searchHits(t)
	if strings.Contains(want, `"boost"`) || !strings.Contains(want, `"m1"`) {
		t.Fatalf("without a ledger: %s", want)
	}
	for name, content := range map[string]string{
		"garbage":        "{not json",
		"another schema": strings.Replace(creditedLedger(), `"schema":1`, `"schema":2`, 1),
	} {
		writeLedger(t, home, content)
		if got := searchHits(t); got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
	// An empty ledger is no ledger either.
	writeLedger(t, home, `{"schema":1,"memories":{}}`)
	if got := searchHits(t); got != want {
		t.Errorf("empty ledger:\n got %s\nwant %s", got, want)
	}
}

// With feedback off the ledger is not read: no boost, nothing hidden,
// output identical to a machine without a ledger.
func TestFeedbackOffMeansNoBoost(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	t.Setenv("BACKSIGHT_PROJECT", "billing")
	recallAnswer = boostAnswer
	appendConfig(t, home, "[feedback]\nenabled = false")
	want := searchHits(t)
	writeLedger(t, home, creditedLedger())
	if got := searchHits(t); got != want || strings.Contains(got, `"boost"`) || !strings.Contains(got, `"m1"`) {
		t.Errorf("feedback off:\n got %s\nwant %s", got, want)
	}
}
