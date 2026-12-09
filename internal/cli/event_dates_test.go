package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/session"
)

// datedAt is the clock of the tests below: 2026-12-08, noon UTC.
var datedAt = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// datedHits answers two memories of billing: factID(1) happened on
// 2026-11-19 and its facts were mentioned again on 2026-12-08, which
// moved its mention date; factID(2) has no event date, only a mention
// date, 2026-11-30.
func datedHits() {
	recallAnswer = `[{"id":"` + factID(1) + `","text":"Block 9 is the last open block.","type":"observation","tags":["project:billing"],` +
		`"occurred_start":"2026-11-19T10:00:00+00:00","mentioned_at":"2026-12-08T09:00:00+00:00","source_fact_ids":["f1","f2"],"scores":{"reranker":0.78}},` +
		`{"id":"` + factID(2) + `","text":"Deploys use the blue pool.","type":"observation","tags":["project:billing"],` +
		`"mentioned_at":"2026-11-30T09:00:00+00:00","source_fact_ids":["f3"],"scores":{"reranker":0.7}}]`
	recallSourceFacts = `{"f1":{"tags":["source:chat"],"occurred_start":"2026-11-19T10:00:00+00:00","mentioned_at":"2026-11-19T10:00:00+00:00"},` +
		`"f2":{"tags":["source:chat"],"mentioned_at":"2026-12-08T09:00:00+00:00"},` +
		`"f3":{"tags":["source:chat"],"mentioned_at":"2026-11-30T09:00:00+00:00"}}`
}

const (
	eventLabel   = "2026-11-19, 2w ago"
	mentionLabel = "mentioned 2026-11-30, 8d ago"
)

// Under a prompt, with a refused question and in both searches, a memory
// shows when it happened, not when its facts were last mentioned; one
// without an event date shows its mention date, marked.
func TestEveryRecallShowsWhenTheMemoryHappened(t *testing.T) {
	home := hookHome(t)
	withClock(t, datedAt)
	datedHits()
	tag := func(i int) string { return "- [billing · session · " + factID(i)[:8] + "] " }
	got := map[string]string{"prompt": prompt(t, home, "s1", longPrompt).Specific.Context, "gate": gate(t, home).Specific.Reason}
	for _, name := range []string{"prompt", "gate"} {
		if !strings.Contains(got[name], tag(1)+"Block 9 is the last open block. ("+eventLabel+")") ||
			!strings.Contains(got[name], tag(2)+"Deploys use the blue pool. ("+mentionLabel+")") || strings.Contains(got[name], "2026-12-08") {
			t.Errorf("%s:\n%s", name, got[name])
		}
		if !strings.Contains(got[name], "a state is as of its date") {
			t.Errorf("%s: the header does not say a state is as of its date:\n%s", name, got[name])
		}
	}
	t.Setenv("BACKSIGHT_PROJECT", "billing")
	_, search, _ := run(t, "search", "blocks")
	cs, _ := creditSession(t)
	datedHits() // a new memory server
	for name, text := range map[string]string{"search": search, "memory_search": searchQ(t, cs)} {
		if !strings.Contains(text, "- #1 Block 9 is the last open block. ("+eventLabel+", from session, "+factID(1)+", 0.") ||
			!strings.Contains(text, "- #2 Deploys use the blue pool. ("+mentionLabel+", from session, "+factID(2)+", 0.") {
			t.Errorf("%s:\n%s", name, text)
		}
		if items := searchShows(text); itemsText(items) != factID(1)+":1:0,"+factID(2)+":2:0" {
			t.Errorf("%s: the hook reads %s", name, itemsText(items))
		}
	}
	// the session keeps each memory's date for the compaction's replay
	st, _ := sessions(home).Load("s1")
	if len(st.Injected) != 2 || !st.Injected[0].Date.Equal(time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)) || st.Injected[0].Mentioned ||
		!st.Injected[1].Mentioned || !st.Injected[1].Date.Equal(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("injected %+v", st.Injected)
	}
}

// The compaction's replay dates each memory as it was shown, its age at
// the replay; a memory recorded without a date (an older binary) shows
// none.
func TestCompactionReplayShowsWhenEachMemoryHappened(t *testing.T) {
	home := hookHome(t)
	compactSession(t, home)
	withClock(t, datedAt)
	_ = sessions(home).Update("s1", func(st *session.State) error {
		st.Injected[7].Date = time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
		st.Injected[6].Date, st.Injected[6].Mentioned = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC), true
		return nil
	})
	id := briefingModelID("billing")
	mentalModels[id] = pageAt(id, "## Open items\n- Ship the invoice export", "2026-12-08T10:00:00.000000+00:00")
	c := compact(t, home)
	for _, want := range []string{"] memory 8 (" + eventLabel + ")\n", "] memory 7 (" + mentionLabel + ")\n", "] memory 6\n"} {
		if !strings.Contains(c+"\n", want) {
			t.Errorf("replay without %q:\n%s", want, c)
		}
	}
}

// The prompt recall's memory lines stay within recall.prompt_chars with
// the longest label: the text is cut to make room, the budget never grows.
func TestPromptRecallDatesFitTheBudget(t *testing.T) {
	long := strings.Repeat("the billing service keeps PostgreSQL 16 ", 40) // 1,600 chars: shown as headlines
	var hits []recall.Hit
	for i := 1; i <= 3; i++ {
		h := scored(factID(i), 0.7, long)
		h.Date, h.Mentioned, h.Age = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC), true, "8d"
		hits = append(hits, h)
	}
	for _, budget := range []int{200, 300, 1500} {
		sel := selectHits(hits, selectRecall(budget), keepAll)
		lines := strings.TrimPrefix(sel.Block, sel.Block[:strings.Index(sel.Block, "\n")+1])
		if n := len([]rune(lines)) + 1; n > budget { // + the last line's newline, counted in the budget
			t.Errorf("budget %d: %d characters of memory lines:\n%s", budget, n, lines)
		}
		if len(sel.Chosen) == 0 || sel.Shortened == 0 {
			t.Errorf("budget %d: chosen %d, shortened %d", budget, len(sel.Chosen), sel.Shortened)
		}
		for _, l := range strings.Split(lines, "\n") {
			if !strings.HasSuffix(l, "… ("+mentionLabel+")") {
				t.Errorf("budget %d: a line lost its date or its cut: %q", budget, l)
			}
		}
	}
}

// A date that does not read prints nothing, never 0001-01-01, and the
// hit lines still parse back whole.
func TestAnUnreadableDatePrintsNothing(t *testing.T) {
	home := hookHome(t)
	withClock(t, datedAt)
	recallAnswer = `[{"id":"` + factID(1) + `","text":"Undated.","type":"observation","tags":["project:billing"],"occurred_start":"soon","mentioned_at":"","scores":{"reranker":0.78}}]`
	c := prompt(t, home, "s1", longPrompt).Specific.Context
	if !strings.Contains(c, "] Undated.\n") || strings.Contains(c, "0001-01-01") || strings.Contains(c, " ago") {
		t.Errorf("prompt:\n%s", c)
	}
	t.Setenv("BACKSIGHT_PROJECT", "billing")
	_, out, _ := run(t, "search", "undated")
	if !strings.Contains(out, "- #1 Undated. (from mixed, "+factID(1)+", 0.") || strings.Contains(out, "0001-01-01") || strings.Contains(out, "ago") {
		t.Errorf("search:\n%s", out)
	}
	if items := searchShows(out); itemsText(items) != factID(1)+":1:0" {
		t.Errorf("the hook reads %s from:\n%s", itemsText(items), out)
	}
	_, js, _ := run(t, "search", "undated", "--json")
	if strings.Contains(js, "0001-01-01") || strings.Contains(js, `"date"`) || strings.Contains(js, `"age"`) {
		t.Errorf("json:\n%s", js)
	}
}

// The recent briefing dates each memory the same way: its event date when
// the listing has one, else its mention date, marked; else when the
// server last wrote it, marked as that, not as a mention.
func TestRecentBriefingShowsWhenEachMemoryHappened(t *testing.T) {
	home := hookHome(t)
	withClock(t, datedAt)
	recentHasEventTime.Store(true)
	recentAnswer["observation"] = `[{"id":"o1","text":"Block 9 is the last open block.","fact_type":"observation","tags":["project:billing"],` +
		`"occurred_start":"2026-11-19T10:00:00+00:00","mentioned_at":"2026-12-08T09:00:00+00:00","updated_at":"2026-12-08T09:00:00+00:00"},` +
		`{"id":"o2","text":"Deploys use the blue pool.","fact_type":"observation","tags":["project:billing"],"occurred_start":null,` +
		`"mentioned_at":"2026-11-30T09:00:00+00:00","updated_at":"2026-12-08T09:00:00+00:00"},` +
		`{"id":"o3","text":"Invoices are numbered per year.","fact_type":"observation","tags":["project:billing"],"updated_at":"2026-11-30T09:00:00+00:00"}]`
	c := fire(t, "session-start", map[string]any{"session_id": "s1", "source": "startup", "cwd": filepath.Join(home, "billing")}).Specific.Context
	if !strings.Contains(c, "] Block 9 is the last open block. ("+eventLabel+")\n") || !strings.Contains(c, "] Deploys use the blue pool. ("+mentionLabel+")") ||
		!strings.Contains(c, "] Invoices are numbered per year. (updated 2026-11-30, 8d ago)") {
		t.Errorf("briefing:\n%s", c)
	}
}

// A search answer says once, on its first line, that a state is as of its
// date, when one of its hits is a state; without one, it does not.
func TestSearchSaysAStateIsAsOfItsDate(t *testing.T) {
	hit := func(id string, kinds ...string) recall.Hit {
		return recall.Hit{ID: id, Text: "text " + id, Project: "billing", Kinds: kinds, Score: 0.8}
	}
	with := searchText(recall.Result{Hits: []recall.Hit{hit("a1", "decision"), hit("a2", "pitfall", "state")}})
	if !strings.HasPrefix(with, "(a state is as of its date)\n[billing]\n") || strings.Count(with, "as of its date") != 1 {
		t.Errorf("with a state:\n%s", with)
	}
	if items := searchShows(with); itemsText(items) != "a1:1:0,a2:2:0" {
		t.Errorf("the hook reads %s", itemsText(items))
	}
	if without := searchText(recall.Result{Hits: []recall.Hit{hit("a1", "decision")}}); strings.Contains(without, "as of its date") {
		t.Errorf("without a state:\n%s", without)
	}
}

// memory_store's similar memories carry their date too, and the hook
// still reads their ids, dated or not.
func TestStoreSimilarLinesAreDatedAndStillRead(t *testing.T) {
	res := storeResult{Status: "stored", Document: "note:0b4c2a52-0000-4000-8000-00000000abcd", Project: "billing", Kind: "correction"}
	hits := []recall.Hit{
		{ID: factID(1), Text: "Event dated.", Project: "billing", Date: time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC), Age: "2w", Score: 0.7},
		{ID: factID(2), Text: "Mention dated.", Project: "billing", Date: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC), Mentioned: true, Age: "8d", Score: 0.69},
		{ID: factID(3), Text: "Undated.", Project: "billing", Score: 0.68},
	}
	out := storeReply(res, nil, hits, 0.6, 3, true)
	for _, want := range []string{"- Event dated. (" + eventLabel + ", " + factID(1) + ")\n", "- Mention dated. (" + mentionLabel + ", " + factID(2) + ")\n", "- Undated. (" + factID(3) + ")\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if got := itemsText(storeShows(out)); got != factID(1)+":1:0,"+factID(2)+":2:0,"+factID(3)+":3:0" {
		t.Errorf("the hook reads %s from:\n%s", got, out)
	}
}
