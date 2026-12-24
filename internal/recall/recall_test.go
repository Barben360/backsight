package recall

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
)

type hit struct {
	id, text, project string
	score             float64
}

// fakeBank answers recall per scope: the tags of the request pick the
// hits; types pick observations or raw facts.
type fakeBank struct {
	mu     sync.Mutex
	scopes map[string][]hit // key: comma-joined tags ("" = whole bank)
	raw    map[string][]hit // world/experience answers
	fail   map[string]bool
	// byQuery, when set, answers by the query text, whatever the scope.
	byQuery  map[string][]hit
	requests []hindsight.RecallRequest
}

func (f *fakeBank) client(t *testing.T) *hindsight.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req hindsight.RecallRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.requests = append(f.requests, req)
		f.mu.Unlock()
		key := strings.Join(req.Tags, ",")
		if f.fail[key] {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		src := f.scopes
		if len(req.Types) > 0 && req.Types[0] != "observation" {
			src = f.raw
		}
		if f.byQuery != nil {
			src = map[string][]hit{key: f.byQuery[req.Query]}
		}
		var out []map[string]any
		for _, h := range src[key] {
			out = append(out, map[string]any{"id": h.id, "text": h.text, "type": "observation", "tags": []string{"project:" + h.project},
				"mentioned_at": "2026-10-20T09:00:00Z", "scores": map[string]float64{"reranker": h.score}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": out})
	}))
	t.Cleanup(srv.Close)
	c, _ := hindsight.New(srv.URL, "k", outOfReach)
	return c
}

// outOfReach bounds the calls and searches of the tests that mean "it
// answers", not "it is fast": go test's -timeout (20 min) ends a hang
// first, so a busy runner never cuts a call of an in-process fake.
const outOfReach = time.Hour

func engine(t *testing.T, f *fakeBank) *Engine {
	return &Engine{Client: f.client(t), Bank: "b", Transverse: []string{".claude", "annuser"}, Timeout: outOfReach,
		Now: func() time.Time { return time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC) }}
}

const own = "project:billing,project:.claude,project:annuser"

func TestSearchMergesScopesWithTheCurrentProjectBoost(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{
		own: {{"m1", "PostgreSQL 16 stays.", "billing", 0.60}, {"m2", "User-wide: answer in French.", ".claude", 0.62}},
		"":  {{"m1", "PostgreSQL 16 stays.", "billing", 0.60}, {"m3", "Infra uses Postgres 15.", "infra", 0.64}, {"m4", "noise", "x", 0.2}},
	}}
	res := engine(t, f).Search(context.Background(), Query{Queries: []string{"postgres version"}, Current: "billing", MinScore: 0.4, Limit: 10})
	var ids []string
	for _, h := range res.Hits {
		ids = append(ids, h.ID)
	}
	if strings.Join(ids, ",") != "m1,m3,m2" || res.Hits[0].Score != 0.65 || res.Hits[0].Reranker != 0.60 {
		t.Fatalf("order %v hits %+v", ids, res.Hits)
	}
	if res.Hits[0].Project != "billing" || res.Hits[0].Age != "4d" || res.Raw {
		t.Errorf("%+v", res.Hits[0])
	}
	if !res.Scopes["project"].OK || !res.Scopes["global"].OK || len(f.requests) != 2 {
		t.Errorf("scopes %+v, %d requests", res.Scopes, len(f.requests))
	}
	for _, r := range f.requests {
		if r.Types[0] != "observation" || (len(r.Tags) > 0 && r.TagsMatch != "any_strict") {
			t.Errorf("request %+v", r)
		}
	}
}

func TestSearchQueriesTimesScopesAndLimit(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {{"a", "a", "x", 0.9}, {"b", "b", "x", 0.8}, {"c", "c", "x", 0.7}}}}
	res := engine(t, f).Search(context.Background(), Query{Queries: []string{"q1", "q2"}, Current: "billing", MinScore: 0.4, Limit: 2})
	// 2 queries × 2 scopes, then the project scope (no observation) asked
	// again for raw facts
	if len(f.requests) != 6 || len(res.Hits) != 2 || res.Hits[1].ID != "b" {
		t.Errorf("%d requests, hits %+v", len(f.requests), res.Hits)
	}
}

// MaxTokens reaches every call, the raw-fact retry included; 0 keeps the
// default.
func TestSearchSendsItsTokenBudgetOnEveryCall(t *testing.T) {
	for _, c := range []struct{ asked, want int }{{0, DefaultMaxTokens}, {3000, 3000}} {
		f := &fakeBank{scopes: map[string][]hit{"": {{"a", "a", "x", 0.9}}}}
		engine(t, f).Search(context.Background(), Query{Queries: []string{"q1", "q2"}, Current: "billing", MaxTokens: c.asked})
		// 2 queries × 2 scopes, then the empty project scope again for raw facts
		if len(f.requests) != 6 {
			t.Fatalf("asked %d: %d requests", c.asked, len(f.requests))
		}
		for _, r := range f.requests {
			if r.MaxTokens != c.want {
				t.Errorf("asked %d: request %v sent max_tokens %d, want %d", c.asked, r.Types, r.MaxTokens, c.want)
			}
		}
	}
}

func TestSearchAllIsTheWholeBankOnly(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {{"a", "a", "billing", 0.5}}}}
	res := engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", All: true, MinScore: 0.4})
	if len(f.requests) != 1 || len(f.requests[0].Tags) != 0 || len(res.Hits) != 1 {
		t.Errorf("%+v", f.requests)
	}
}

func TestRelatedScopeKeepsAskedProjectsAndCapsIndexMatches(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{}}
	engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing",
		Projects: []string{"billing", "x", "y", ".claude", "x"},
		Related:  []string{"annuser", "y", "a", "b", "c", "d", "e", "f", "g"}})
	var related []string
	for _, r := range f.requests {
		if len(r.Tags) > 0 && r.Tags[0] == "project:x" {
			related = r.Tags
		}
	}
	// own projects (current, transverse) and duplicates dropped; asked
	// projects first, then at most six index matches
	if strings.Join(related, ",") != "project:x,project:y,project:a,project:b,project:c,project:d,project:e,project:f" {
		t.Errorf("related scope %v", related)
	}
}

// Decision 0071 C3: linked projects join the current project's call, their
// hits are near (no foreign floor, no boost), and the related scope does not
// repeat them.
func TestLinkedProjectsJoinTheProjectScopeAndAreNear(t *testing.T) {
	linked := own + ",project:atlas-spec"
	f := &fakeBank{scopes: map[string][]hit{
		linked: {{"l1", "Spec work happened in atlas-spec.", "atlas-spec", 0.55}},
		"":     {{"l1", "Spec work happened in atlas-spec.", "atlas-spec", 0.55}, {"f1", "foreign", "infra", 0.55}, {"f2", "strong foreign", "infra", 0.65}},
	}}
	res := engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing",
		Linked: []string{"atlas-spec", "billing", ".claude"}, GlobalMinReranker: 0.6, MinReranker: 0.5})
	var ids []string
	for _, h := range res.Hits {
		ids = append(ids, h.ID)
	}
	if strings.Join(ids, ",") != "f2,l1" || res.Hits[1].Score != 0.55 {
		t.Errorf("hits %+v (linked kept unboosted under the foreign floor, foreign 0.55 dropped)", res.Hits)
	}
	f.requests = nil
	engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing",
		Linked: []string{"atlas-spec"}, Related: []string{"atlas-spec", "ops"}})
	var tags []string
	for _, r := range f.requests {
		tags = append(tags, strings.Join(r.Tags, ","))
	}
	if j := "|" + strings.Join(tags, "|") + "|"; !strings.Contains(j, "|"+linked+"|") || !strings.Contains(j, "|project:ops|") {
		t.Errorf("scopes %q: linked project in the project call, related scope without it", tags)
	}
}

func TestAFailingScopeIsSkippedNotFatal(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {{"g", "global hit", "x", 0.7}}}, fail: map[string]bool{own: true}}
	res := engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4})
	if res.Scopes["project"].OK || res.Scopes["project"].Err == "" || len(res.Hits) != 1 {
		t.Errorf("%+v", res)
	}
	if res.TimedOut {
		t.Error("a refused scope is marked timed out: only a search out of its budget is")
	}
}

// A scope with no observation yet (a project still being backfilled) is
// asked for raw facts, while other scopes keep their observations (SPEC §4
// Reads).
func TestRawFactsStandInPerScope(t *testing.T) {
	f := &fakeBank{
		scopes: map[string][]hit{"": {{"o1", "an observation of another project", "infra", 0.7}}},
		raw:    map[string][]hit{own: {{"f1", "a raw fact of billing", "billing", 0.8}}},
	}
	res := engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4})
	if !res.Raw || len(res.Hits) != 2 || res.Hits[0].ID != "f1" {
		t.Fatalf("%+v", res)
	}
	var rawTypes []string
	for _, r := range f.requests {
		if r.Types[0] != "observation" {
			rawTypes = r.Types
			if strings.Join(r.Tags, ",") != own {
				t.Errorf("raw facts asked of a scope that has observations: %v", r.Tags)
			}
		}
	}
	if strings.Join(rawTypes, ",") != "world,experience" {
		t.Errorf("raw types %v", rawTypes)
	}
	f2 := &fakeBank{scopes: map[string][]hit{own: {{"o1", "weak", "billing", 0.1}}, "": {{"o2", "weak", "x", 0.1}}}, raw: map[string][]hit{own: {{"f1", "raw", "billing", 0.8}}}}
	if res := engine(t, f2).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4}); res.Raw || len(res.Hits) != 0 {
		t.Errorf("observations exist (below the floor): no raw fallback, got %+v", res)
	}
	f3 := &fakeBank{scopes: map[string][]hit{}, raw: map[string][]hit{own: {{"f1", "raw", "billing", 0.8}}}, fail: map[string]bool{own: true}}
	if res := engine(t, f3).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4}); res.Raw || res.Scopes["project"].OK {
		t.Errorf("a failed scope is not empty: no raw fallback for it, got %+v", res)
	}
}

// The whole search stays within one budget; a hanging scope does not hold
// back the others' hits. Each scope that hangs waits for its call's
// context, so a search its budget does not end hangs until go test's
// -timeout.
func TestSearchStaysWithinItsBudget(t *testing.T) {
	// hanging answers the global scope at once when global is set, and
	// leaves every other call waiting for its context.
	hanging := func(t *testing.T, global bool) *hindsight.Client {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req hindsight.RecallRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if global && len(req.Tags) == 0 {
				_, _ = w.Write([]byte(`{"results":[{"id":"g","text":"global","type":"observation","scores":{"reranker":0.9}}]}`))
				return
			}
			<-r.Context().Done()
		}))
		t.Cleanup(srv.Close)
		c, _ := hindsight.New(srv.URL, "k", outOfReach)
		return c
	}
	q := Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4}

	t.Run("the budget ends the search", func(t *testing.T) {
		e := &Engine{Client: hanging(t, false), Bank: "b", Transverse: []string{".claude"}, Timeout: time.Millisecond}
		res := e.Search(context.Background(), q)
		if res.Scopes["project"].OK || res.Scopes["global"].OK || len(res.Hits) != 0 {
			t.Errorf("%+v, want both scopes failed and no hit", res)
		}
		if !res.TimedOut {
			t.Error("a search its budget ended is not marked timed out")
		}
	})

	// The search's context ends once the global scope answered, never
	// before: its hit is kept, the project scope fails.
	t.Run("the others' hits are kept", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		t.Cleanup(func() { afterCall = nil })
		afterCall = func(scope string) {
			if scope == "global" {
				cancel()
			}
		}
		e := &Engine{Client: hanging(t, true), Bank: "b", Transverse: []string{".claude"}, Timeout: outOfReach}
		res := e.Search(ctx, q)
		if res.Scopes["project"].OK || !res.Scopes["global"].OK || len(res.Hits) != 1 || res.Hits[0].ID != "g" {
			t.Errorf("%+v, want the global hit and the project scope failed", res)
		}
		if res.TimedOut {
			t.Error("a search its caller cancelled is marked timed out")
		}
	})

	// The budget ends once the global scope answered: the project scope
	// failed on the search's own deadline, the global hit is kept, and the
	// search is marked timed out (a server half hung).
	t.Run("one scope out of the budget", func(t *testing.T) {
		end := make(chan struct{})
		t.Cleanup(func() { afterCall = nil })
		budget := func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			return deadlineAt{parent, end}, func() {}
		}
		afterCall = func(scope string) {
			if scope == "global" {
				close(end)
			}
		}
		e := &Engine{Client: hanging(t, true), Bank: "b", Transverse: []string{".claude"}, Timeout: outOfReach, Budget: budget}
		res := e.Search(context.Background(), q)
		if res.Scopes["project"].OK || !res.Scopes["global"].OK || len(res.Hits) != 1 || !res.TimedOut {
			t.Errorf("%+v, want the global hit, the project scope failed and the search timed out", res)
		}
	})

	// A deadline the caller's context brought is not the search's own.
	t.Run("the caller's deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		defer cancel()
		e := &Engine{Client: hanging(t, false), Bank: "b", Transverse: []string{".claude"}, Timeout: outOfReach}
		if res := e.Search(ctx, q); res.TimedOut || res.Scopes["project"].OK {
			t.Errorf("%+v, want failed scopes and no timeout of the search's own", res)
		}
	})
}

// deadlineAt is a context whose deadline passes when end closes.
type deadlineAt struct {
	context.Context
	end chan struct{}
}

func (d deadlineAt) Done() <-chan struct{} { return d.end }

func (d deadlineAt) Err() error {
	select {
	case <-d.end:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestRerankerFloorBlankTextAndTies(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {
		{"b", "tie b", "billing", 0.46}, {"a", "tie a", "billing", 0.46}, {"blank", "  ", "billing", 0.9}, {"c", "boosted but weak", "billing", 0.49},
	}}}
	res := engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4})
	var ids []string
	for _, h := range res.Hits {
		ids = append(ids, h.ID)
	}
	if strings.Join(ids, ",") != "c,a,b" {
		t.Errorf("order %v (blank text dropped, ties by id)", ids)
	}
	res = engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4, MinReranker: 0.48})
	if len(res.Hits) != 1 || res.Hits[0].ID != "c" {
		t.Errorf("reranker floor on the server's score: %+v", res.Hits)
	}
	res = engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4, MinReranker: 0.5})
	if len(res.Hits) != 0 {
		t.Errorf("0.49 + boost must not pass a 0.5 reranker floor: %+v", res.Hits)
	}
}

func TestAgeUnits(t *testing.T) {
	for d, want := range map[time.Duration]string{5 * time.Minute: "5m", 3 * time.Hour: "3h", 4 * 24 * time.Hour: "4d", 20 * 24 * time.Hour: "2w", 90 * 24 * time.Hour: "3mo", 400 * 24 * time.Hour: "1y"} {
		if got := Age(d); got != want {
			t.Errorf("%s: %s, want %s", d, got, want)
		}
	}
}

func eight(name string) []ProjectCount {
	var out []ProjectCount
	for i := 0; i < 8; i++ {
		out = append(out, ProjectCount{name + itoa(i), 1})
	}
	return out
}

func itoa(i int) string { return string(rune('0' + i)) }

func TestEntityIndexMatchesDistinctiveNames(t *testing.T) {
	idx := Index{Names: map[string][]ProjectCount{
		"PostgreSQL":  {{"infra", 9}, {"billing", 2}},
		"Grafana":     {{"garage", 4}},
		"kind:state":  {{"kindproj", 50}, {"billing", 50}},
		"api":         {{"apiproj", 1}, {"billing", 9}},
		"docker":      append(eight("d"), ProjectCount{"d9", 1}), // 9 projects: says nothing
		"terraform":   eight("t"),                                // 8 projects: still distinctive
		"observer-ui": {{"observer", 3}},
		"dotfiles":    {{".claude", 7}},
	}}
	got := idx.Projects("Why is grafana slow on docker since the postgresql upgrade? see observer-ui, kind:state, the api, dotfiles", "billing", []string{".claude"})
	if strings.Join(got, ",") != "infra,garage,observer" {
		t.Errorf("projects %v", got)
	}
	if got := idx.Projects("mygrafana and grafanas", "billing", nil); len(got) != 0 {
		t.Errorf("names match as whole words only: %v", got)
	}
	if got := idx.Projects("terraform", "billing", nil); len(got) != MaxRelated {
		t.Errorf("a name in 8 projects matches, capped at %d: %v", MaxRelated, got)
	}
	if terms := idx.Terms("billing", []string{".claude"}, 3); strings.Join(terms, ",") != "PostgreSQL" {
		t.Errorf("terms %v (kind labels and short names excluded)", terms)
	}
	idx.Names["Kafka"] = []ProjectCount{{"billing", 5}}
	idx.Names["Redis"] = []ProjectCount{{"billing", 1}}
	if terms := idx.Terms("billing", nil, 2); strings.Join(terms, ",") != "Kafka,PostgreSQL" {
		t.Errorf("terms capped at n, most mentioned first: %v", terms)
	}
}

func TestIndexFileFormat(t *testing.T) {
	idx := Index{BuiltAt: time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC), Names: map[string][]ProjectCount{"Grafana": {{"garage", 4}}}}
	raw, _ := json.Marshal(idx)
	if string(raw) != `{"built_at":"2026-10-24T09:00:00Z","names":{"Grafana":[["garage",4]]}}` {
		t.Errorf("A.3 format: %s", raw)
	}
	var back Index
	if err := json.Unmarshal(raw, &back); err != nil || back.Names["Grafana"][0] != (ProjectCount{"garage", 4}) {
		t.Errorf("%+v %v", back, err)
	}
	if err := json.Unmarshal([]byte(`{"names":{"x":[["only-one"]]}}`), &back); err == nil {
		t.Error("a malformed pair must not load")
	}
}

func TestZeroScoresAndEmptyIDs(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {{"z", "zero score", "x", 0}, {"", "no id", "x", 0.9}}}}
	res := engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing"})
	if len(res.Hits) != 1 || res.Hits[0].ID != "z" {
		t.Errorf("%+v", res.Hits)
	}
}

// largeIndex is 10,000 names over 50 projects, and a 100 KB prompt that
// names none of them.
func largeIndex() (Index, string) {
	idx := Index{Names: map[string][]ProjectCount{}}
	for i := 0; i < 10000; i++ {
		idx.Names[fmt.Sprintf("entity-%05d", i)] = []ProjectCount{{fmt.Sprintf("p%d", i%50), 1}}
	}
	return idx, strings.Repeat("a long prompt about nothing in particular ", 2500)
}

// Matching a prompt against a large index finds the one name it holds,
// and none in a long prompt without any. Its cost is
// BenchmarkEntityMatching's (M2 block 1 review: one regex per name took
// seconds).
func TestEntityMatchingOnALargeIndex(t *testing.T) {
	idx, text := largeIndex()
	if got := idx.Projects(text, "billing", nil); len(got) != 0 {
		t.Errorf("a prompt naming no entity: %v", got)
	}
	if got := idx.Projects("see entity-00042 please", "billing", nil); len(got) != 1 || got[0] != "p42" {
		t.Errorf("%v", got)
	}
}

func BenchmarkEntityMatching(b *testing.B) {
	idx, text := largeIndex()
	for b.Loop() {
		idx.Projects(text, "billing", nil)
	}
}

// kindsBank answers observations with source facts, and raw facts with their
// own tags; it records the raw request bodies.
func kindsEngine(t *testing.T, observations, raw string, bodies *[]string) *Engine {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		*bodies = append(*bodies, string(b))
		mu.Unlock()
		if strings.Contains(string(b), `"observation"`) {
			_, _ = w.Write([]byte(observations))
			return
		}
		_, _ = w.Write([]byte(raw))
	}))
	t.Cleanup(srv.Close)
	c, _ := hindsight.New(srv.URL, "k", outOfReach)
	return &Engine{Client: c, Bank: "b", Timeout: outOfReach, Now: func() time.Time { return time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC) }}
}

func TestSearchKindsFromSourceFactsInTheSameCall(t *testing.T) {
	obs := `{"results":[
		{"id":"o1","text":"PostgreSQL 16 stays.","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","source_fact_ids":["f1","f2","f3"],"scores":{"reranker":0.8}},
		{"id":"o2","text":"Other.","type":"observation","tags":["project:billing"],"source_fact_ids":["gone"],"scores":{"reranker":0.7}}],
		"source_facts":{"f1":{"tags":["kind:state","project:billing"]},"f2":{"tags":["kind:pitfall","kind:state","source:chat"]},"f3":{"tags":["kind:pitfall","source:subagent"]}}}`
	var bodies []string
	res := kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", Kinds: true})
	if len(res.Hits) != 2 || strings.Join(res.Hits[0].Kinds, ",") != "pitfall,state" || !res.Hits[0].Subagent {
		t.Fatalf("%+v", res.Hits)
	}
	if len(res.Hits[1].Kinds) != 0 || res.Hits[1].Subagent {
		t.Errorf("a hit whose source facts were cut shows kinds: %+v", res.Hits[1])
	}
	for _, b := range bodies {
		if !strings.Contains(b, "source_facts") {
			t.Errorf("a call did not ask for the source facts: %s", b)
		}
	}
	// One HTTP call per scope and query, not one per hit.
	if len(bodies) != 2 {
		t.Errorf("%d calls for 2 scopes x 1 query", len(bodies))
	}
}

func TestSearchWithoutKindsKeepsTheRequestAndHitsAsBefore(t *testing.T) {
	obs := `{"results":[{"id":"o1","text":"t","type":"observation","tags":["project:billing"],"source_fact_ids":["f1"],"scores":{"reranker":0.8}}],"source_facts":{"f1":{"tags":["kind:state"]}}}`
	var bodies []string
	res := kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing"})
	if len(res.Hits) != 1 || res.Hits[0].Kinds != nil || res.Hits[0].Subagent {
		t.Fatalf("%+v", res.Hits)
	}
	for _, b := range bodies {
		if strings.Contains(b, "source_facts") {
			t.Errorf("prompt-path recall asked for source facts: %s", b)
		}
	}
	js, _ := json.Marshal(res.Hits[0])
	if strings.Contains(string(js), "kinds") || strings.Contains(string(js), "subagent") {
		t.Errorf("JSON gained fields on a search that did not ask: %s", js)
	}
}

func TestSearchKindsOfRawFactsComeFromTheirOwnTags(t *testing.T) {
	raw := `{"results":[{"id":"w1","text":"A raw fact.","type":"world","tags":["project:billing","kind:decision","source:subagent"],"scores":{"reranker":0.9}}]}`
	var bodies []string
	res := kindsEngine(t, `{"results":[]}`, raw, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", Kinds: true})
	if !res.Raw || len(res.Hits) != 1 || strings.Join(res.Hits[0].Kinds, ",") != "decision" || !res.Hits[0].Subagent {
		t.Fatalf("%+v", res)
	}
}

// adjust is an Engine.Adjust from fixed boosts and hidden ids.
func adjust(boosts map[string]float64, hidden ...string) func([]string) map[string]Adjustment {
	return func(ids []string) map[string]Adjustment {
		out := map[string]Adjustment{}
		for _, id := range ids {
			if slices.Contains(hidden, id) {
				out[id] = Adjustment{Hidden: true}
			} else if b, ok := boosts[id]; ok {
				out[id] = Adjustment{Boost: b}
			}
		}
		return out
	}
}

// Adjust is asked once per search, with every merged hit's id: a hit two
// scopes return is asked once, a hidden one is dropped, and the others
// keep their rank without the boost.
func TestAdjustIsCalledOnceWithEveryHit(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{
		own: {{"a", "one", "billing", 0.9}, {"b", "two", "billing", 0.8}, {"c", "three", "billing", 0.7}},
		"":  {{"c", "three", "billing", 0.7}, {"d", "four", "infra", 0.65}, {"e", "five", "infra", 0.6}},
	}}
	e := engine(t, f)
	var asked [][]string
	e.Adjust = func(ids []string) map[string]Adjustment {
		asked = append(asked, slices.Clone(ids))
		return map[string]Adjustment{"b": {Hidden: true}, "e": {Boost: 0.1}}
	}
	res := e.Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4})
	if len(asked) != 1 || strings.Join(asked[0], ",") != "a,b,c,d,e" {
		t.Fatalf("Adjust asked %q, want once with a,b,c,d,e", asked)
	}
	if hitIDs(res.Hits) != "a,c,e,d" {
		t.Errorf("hits %s, want b dropped and e boosted over d", hitIDs(res.Hits))
	}
	for _, h := range res.Hits {
		if h.RankWithoutBoost == 0 {
			t.Errorf("%s has no rank without the boost: %+v", h.ID, h)
		}
	}
}

// An Adjust that answers nil learned nothing: the hits are as without
// one, no rank without the boost.
func TestAdjustAnsweringNilLeavesHitsAsBefore(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {{"a", "one", "billing", 0.6}, {"b", "two", "infra", 0.62}}}}
	e := engine(t, f)
	calls := 0
	e.Adjust = func([]string) map[string]Adjustment { calls++; return nil }
	res := e.Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4})
	raw, _ := json.Marshal(res.Hits)
	if calls != 1 || hitIDs(res.Hits) != "a,b" || strings.Contains(string(raw), "boost") {
		t.Errorf("%d call(s), hits %s", calls, raw)
	}
}

func hitIDs(hits []Hit) string {
	var ids []string
	for _, h := range hits {
		ids = append(ids, h.ID)
	}
	return strings.Join(ids, ",")
}

// A memory the ledger credits often climbs over one 0.02 above it; each
// hit says where it would have stood without the boost.
func TestBoostReordersHits(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {{"top", "first by the server", "infra", 0.72}, {"used", "credited often", "infra", 0.70}}}}
	e := engine(t, f)
	e.Adjust = adjust(map[string]float64{"used": 0.04})
	res := e.Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4})
	if hitIDs(res.Hits) != "used,top" {
		t.Fatalf("order %s", hitIDs(res.Hits))
	}
	used, top := res.Hits[0], res.Hits[1]
	if used.RankWithoutBoost != 2 || top.RankWithoutBoost != 1 {
		t.Errorf("rank without boost: used %d, top %d", used.RankWithoutBoost, top.RankWithoutBoost)
	}
	if used.Boost != 0.04 || used.Score != 0.74 || used.Reranker != 0.70 || top.Boost != 0 || top.Score != 0.72 {
		t.Errorf("scores: %+v %+v", used, top)
	}
	// A negative boost sinks a memory under one it led, and a floor on the
	// boosted score sees it.
	e.Adjust = adjust(map[string]float64{"top": -0.03})
	if res := e.Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4}); hitIDs(res.Hits) != "used,top" || res.Hits[1].Score != 0.69 {
		t.Errorf("negative boost: %+v", res.Hits)
	}
	if res := e.Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.7}); hitIDs(res.Hits) != "used" {
		t.Errorf("MinScore on the boosted score: %+v", res.Hits)
	}
	// The limit keeps the boosted order's head.
	e.Adjust = adjust(map[string]float64{"used": 0.04})
	if res := e.Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4, Limit: 1}); hitIDs(res.Hits) != "used" || res.Hits[0].RankWithoutBoost != 2 {
		t.Errorf("limit: %+v", res.Hits)
	}
}

// The server's score floors come first: no boost lets a hit under them in.
func TestBoostNeverAdmitsARefusedHit(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {{"weak", "under the floor", "billing", 0.45}, {"ok", "over it", "billing", 0.6}, {"far", "another project", "infra", 0.55}}}}
	e := engine(t, f)
	e.Adjust = adjust(map[string]float64{"weak": 5, "far": 5})
	res := e.Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinReranker: 0.5, GlobalMinReranker: 0.58})
	if hitIDs(res.Hits) != "ok" {
		t.Errorf("hits %+v", res.Hits)
	}
}

// A memory hidden on this machine is never returned, whatever its score.
func TestHiddenHitsDisappear(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {{"h", "hidden", "billing", 0.9}, {"a", "kept", "billing", 0.6}, {"b", "kept too", "billing", 0.5}}}}
	e := engine(t, f)
	e.Adjust = adjust(nil, "h")
	res := e.Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4})
	if hitIDs(res.Hits) != "a,b" || res.Hits[0].RankWithoutBoost != 1 || res.Hits[1].RankWithoutBoost != 2 {
		t.Errorf("hits %+v", res.Hits)
	}
}

// Without an Adjust nothing changes: no boost, no rank without it.
func TestNoAdjustLeavesHitsAsBefore(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {{"a", "one", "billing", 0.6}, {"b", "two", "infra", 0.62}}}}
	res := engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.4})
	raw, _ := json.Marshal(res.Hits)
	if hitIDs(res.Hits) != "a,b" || strings.Contains(string(raw), "boost") {
		t.Errorf("hits %s", raw)
	}
}

// MinScore sees the boosted score: a boost may lift a hit over it, which
// would not have been returned without the boost (no rank without it),
// while a hit under the server's floor stays out whatever its boost.
func TestBoostCanLiftAHitOverMinScoreNotMinReranker(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {{"ok", "over both", "infra", 0.65}, {"lifted", "under MinScore", "infra", 0.57}, {"refused", "under MinReranker", "infra", 0.45}}}}
	e := engine(t, f)
	e.Adjust = adjust(map[string]float64{"lifted": 0.05, "refused": 0.5})
	res := e.Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.6, MinReranker: 0.5})
	if hitIDs(res.Hits) != "ok,lifted" || res.Hits[0].RankWithoutBoost != 1 || res.Hits[1].RankWithoutBoost != 0 || res.Hits[1].Score != 0.62 {
		t.Errorf("hits %+v", res.Hits)
	}
}

// The rank without the boost is the place in the list recall would have
// returned without it, MinScore applied to the unboosted score: a hit a
// negative boost sinks under MinScore still holds its place there.
func TestRankWithoutBoostCountsAHitTheBoostSank(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{"": {{"sunk", "first by the server", "infra", 0.72}, {"b", "second", "infra", 0.70}, {"c", "third", "infra", 0.65}}}}
	e := engine(t, f)
	e.Adjust = adjust(map[string]float64{"sunk": -0.05})
	res := e.Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinScore: 0.68})
	if hitIDs(res.Hits) != "b" || res.Hits[0].RankWithoutBoost != 2 {
		t.Errorf("hits %+v", res.Hits)
	}
}

// Each query's count of the hits returned (decision 0083 C8): a hit two
// scopes return counts once for its query, a hit two queries return counts
// for both, one under the floor or past the limit for none; a blank query
// is never sent and counts 0.
func TestSearchCountsHitsPerQuery(t *testing.T) {
	f := &fakeBank{byQuery: map[string][]hit{
		"postgres": {{"a", "a", "billing", 0.9}, {"b", "b", "billing", 0.8}},
		"cron":     {{"b", "b", "billing", 0.85}, {"z", "noise", "x", 0.1}},
	}}
	q := Query{Queries: []string{"postgres", "cron", "nothing", "  "}, Current: "billing", MinScore: 0.4, Limit: 10}
	res := engine(t, f).Search(context.Background(), q)
	if fmt.Sprint(res.QueryHits) != "[2 1 0 0]" || len(res.Hits) != 2 {
		t.Errorf("per query %v, hits %+v", res.QueryHits, res.Hits)
	}
	q.Limit = 1
	if res := engine(t, f).Search(context.Background(), q); fmt.Sprint(res.QueryHits) != "[1 0 0 0]" {
		t.Errorf("limit 1: per query %v", res.QueryHits)
	}
}

// A memory's source is one word from the source: tags of the fact, or of
// an observation's source facts: two different words are mixed, an
// unknown source is other, no source tag no word.
func TestSourceOf(t *testing.T) {
	for _, c := range []struct {
		tags [][]string
		want string
	}{
		{[][]string{{"project:p", "source:chat"}}, "session"},
		{[][]string{{"source:note", "kind:decision"}}, "note"},
		{[][]string{{"source:subagent"}}, "subagent"},
		{[][]string{{"source:import"}}, "import"},
		{[][]string{{"source:verify"}}, "other"},
		{[][]string{{"source:"}}, "other"},
		{[][]string{{"project:p"}, {"source:note"}, {"source:note"}}, "note"},
		{[][]string{{"project:p"}, {"source:chat", "source:note"}}, "mixed"},
		{[][]string{{"source:chat"}, {"source:subagent"}}, "mixed"},
		{[][]string{{"project:p", "kind:state"}}, ""},
		{nil, ""},
	} {
		if got := SourceOf(c.tags...); got != c.want {
			t.Errorf("SourceOf(%v) = %q, want %q", c.tags, got, c.want)
		}
	}
}

// Provenance asks for the source facts, as Kinds does, and fills each
// hit's Source; a raw fact's comes from its own tags on any search; an
// observation whose source facts were cut has none.
func TestSearchProvenance(t *testing.T) {
	obs := `{"results":[
		{"id":"o1","text":"PostgreSQL 16 stays.","type":"observation","tags":["project:billing"],"source_fact_ids":["f1","f2"],"scores":{"reranker":0.8}},
		{"id":"o2","text":"Other.","type":"observation","tags":["project:billing"],"source_fact_ids":["gone"],"scores":{"reranker":0.7}},
		{"id":"o3","text":"Noted.","type":"observation","tags":["project:billing"],"source_fact_ids":["f3"],"scores":{"reranker":0.6}}],
		"source_facts":{"f1":{"tags":["kind:state","source:chat"]},"f2":{"tags":["source:note"]},"f3":{"tags":["source:note"]}}}`
	var bodies []string
	res := kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", Provenance: true})
	got := map[string]string{}
	for _, h := range res.Hits {
		got[h.ID] = h.Source
		if h.Kinds != nil {
			t.Errorf("provenance alone filled the kinds: %+v", h)
		}
	}
	// o2's one fact is missing from an answer without the truncation flag
	// (an older server): truncated, so unknown, so mixed
	if got["o1"] != "mixed" || got["o2"] != "mixed" || got["o3"] != "note" {
		t.Errorf("sources %v", got)
	}
	for _, b := range bodies {
		if !strings.Contains(b, "source_facts") {
			t.Errorf("a call did not ask for the source facts: %s", b)
		}
	}
	raw := `{"results":[{"id":"w1","text":"A raw fact.","type":"world","tags":["project:billing","source:import"],"scores":{"reranker":0.9}}]}`
	res = kindsEngine(t, `{"results":[]}`, raw, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing"})
	if len(res.Hits) != 1 || res.Hits[0].Source != "import" {
		t.Errorf("raw fact: %+v", res.Hits)
	}
}

// Each hit's Sources are its source words, each once and sorted, where
// Source sums them up: the facts of a conversation and a note are note and
// session (Source mixed). An observation whose facts the recall did not
// ask for, or the answer left some out (cut or gone without the flag),
// has none: unknown, never a guess. A raw fact's come from its own tags.
func TestSearchSourcesListEveryWord(t *testing.T) {
	obs := `{"results":[
		{"id":"o1","text":"Both.","type":"observation","tags":["project:billing"],"source_fact_ids":["f1","f2","f4"],"scores":{"reranker":0.8}},
		{"id":"o2","text":"Gone.","type":"observation","tags":["project:billing"],"source_fact_ids":["gone"],"scores":{"reranker":0.7}},
		{"id":"o3","text":"Noted.","type":"observation","tags":["project:billing"],"source_fact_ids":["f3"],"scores":{"reranker":0.6}},
		{"id":"o4","text":"Untagged.","type":"observation","tags":["project:billing"],"source_fact_ids":["f5"],"scores":{"reranker":0.5}}],
		"source_facts":{"f1":{"tags":["source:chat"]},"f2":{"tags":["source:note"]},"f3":{"tags":["source:note"]},"f4":{"tags":["source:chat"]},"f5":{"tags":["kind:state"]}}}`
	var bodies []string
	for _, q := range []Query{{Provenance: true}, {Kinds: true}} {
		q.Queries, q.Current = []string{"pg"}, "billing"
		res := kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), q)
		got := map[string]string{}
		for _, h := range res.Hits {
			got[h.ID] = strings.Join(h.Sources, ",")
		}
		if want := map[string]string{"o1": "note,session", "o2": "", "o3": "note", "o4": ""}; !maps.Equal(got, want) {
			t.Errorf("%+v: sources %v, want %v", q, got, want)
		}
	}
	cut := `{"results":[{"id":"o1","text":"Cut.","type":"observation","tags":["project:billing"],"source_fact_ids":["f1","f9"],"scores":{"reranker":0.8}}],
		"source_facts":{"f1":{"tags":["source:chat"]}},"source_facts_truncated":true}`
	res := kindsEngine(t, cut, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", Provenance: true})
	if len(res.Hits) != 1 || res.Hits[0].Sources != nil {
		t.Errorf("facts cut: %+v", res.Hits)
	}
	res = kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing"})
	for _, h := range res.Hits {
		if h.Sources != nil {
			t.Errorf("no source facts asked: %+v", h)
		}
	}
	raw := `{"results":[{"id":"w1","text":"A raw fact.","type":"world","tags":["project:billing","source:subagent","source:chat"],"scores":{"reranker":0.9}}]}`
	res = kindsEngine(t, `{"results":[]}`, raw, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing"})
	if len(res.Hits) != 1 || strings.Join(res.Hits[0].Sources, ",") != "session,subagent" {
		t.Errorf("raw fact: %+v", res.Hits)
	}
}

// The source facts are capped per response: an observation some or all of
// whose facts the response left out may rest on any source, so its word
// is mixed, a claim to verify (0089 review S2 and round 2: lower-ranked
// hits are the ones that lose their facts).
func TestSearchProvenanceWithFactsPastTheCap(t *testing.T) {
	obs := `{"results":[
		{"id":"o1","text":"Mostly chat.","type":"observation","tags":["project:billing"],"source_fact_ids":["f1","f2","f9"],"scores":{"reranker":0.8}},
		{"id":"o2","text":"All cut.","type":"observation","tags":["project:billing"],"source_fact_ids":["g1","g2"],"scores":{"reranker":0.7}},
		{"id":"o3","text":"All there.","type":"observation","tags":["project:billing"],"source_fact_ids":["f3","f4"],"scores":{"reranker":0.6}}],
		"source_facts":{"f1":{"tags":["source:chat"]},"f2":{"tags":["source:chat"]},"f3":{"tags":["source:chat"]},"f4":{"tags":["source:chat"]}},"source_facts_truncated":true}`
	var bodies []string
	res := kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", Provenance: true})
	got := map[string]string{}
	for _, h := range res.Hits {
		got[h.ID] = h.Source
	}
	if got["o1"] != "mixed" || got["o2"] != "mixed" || got["o3"] != "session" {
		t.Errorf("sources %v", got)
	}
}

// Provenance alone (the hook recalls) asks a smaller source-facts budget
// than a search showing kinds: only the tags are read, and the server
// spends the budget in rank order (0089 review S6).
func TestProvenanceAsksTheHookBudget(t *testing.T) {
	var bodies []string
	kindsEngine(t, `{"results":[]}`, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", Provenance: true})
	for _, b := range bodies {
		if strings.Contains(b, "observation") && !strings.Contains(b, `"source_facts":{"max_tokens":2048}`) {
			t.Errorf("provenance call: %s", b)
		}
	}
	bodies = nil
	kindsEngine(t, `{"results":[]}`, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", Kinds: true, Provenance: true})
	for _, b := range bodies {
		if strings.Contains(b, "observation") && !strings.Contains(b, `"source_facts":{"max_tokens":8192}`) {
			t.Errorf("kinds call: %s", b)
		}
	}
}

// A fact missing from a response the server says it did not truncate did
// not resolve (gone): it leaves the word as the other facts give it.
func TestSearchProvenanceIgnoresGoneFactsWhenNotTruncated(t *testing.T) {
	obs := `{"results":[{"id":"o1","text":"Chat.","type":"observation","tags":["project:billing"],"source_fact_ids":["f1","gone"],"scores":{"reranker":0.8}}],
		"source_facts":{"f1":{"tags":["source:chat"]}},"source_facts_truncated":false}`
	var bodies []string
	res := kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", Provenance: true})
	if len(res.Hits) != 1 || res.Hits[0].Source != "session" {
		t.Errorf("%+v", res.Hits)
	}
}

// A recall that asked no source facts knows nothing of them: its
// observations get no word, not mixed.
func TestSearchWithoutSourceFactsLabelsNothing(t *testing.T) {
	obs := `{"results":[{"id":"o1","text":"t","type":"observation","tags":["project:billing"],"source_fact_ids":["f1"],"scores":{"reranker":0.8}}]}`
	var bodies []string
	res := kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing"})
	if len(res.Hits) != 1 || res.Hits[0].Source != "" {
		t.Errorf("%+v", res.Hits)
	}
}

// An observation without source facts has only its own tags, which hold
// the source tags of some of its facts at most: mixed, as the briefing's
// listed observations; a raw fact keeps its exact tags (0089 review
// round 3).
func TestObservationWithoutSourceFactsIsMixed(t *testing.T) {
	obs := `{"results":[{"id":"o1","text":"t","type":"observation","tags":["project:billing","source:chat"],"scores":{"reranker":0.8}}]}`
	var bodies []string
	res := kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", Provenance: true})
	if len(res.Hits) != 1 || res.Hits[0].Source != "mixed" {
		t.Errorf("%+v", res.Hits)
	}
}

// Each hit's ShownKinds are the kinds the feedback journal records with a
// show: those of every source fact of an observation when the recall asked
// for them and the answer listed all of them, a raw fact's own; nil when
// unknown (facts not asked, cut by the budget, gone, or no kind tag), so
// that a show of unknown kind is never counted as a kind.
func TestSearchShownKindsAreKnownOrNil(t *testing.T) {
	obs := `{"results":[
		{"id":"o1","text":"Both.","type":"observation","tags":["project:billing"],"source_fact_ids":["f1","f2"],"scores":{"reranker":0.8}},
		{"id":"o2","text":"Gone.","type":"observation","tags":["project:billing"],"source_fact_ids":["gone"],"scores":{"reranker":0.7}},
		{"id":"o3","text":"Untagged.","type":"observation","tags":["project:billing"],"source_fact_ids":["f3"],"scores":{"reranker":0.6}},
		{"id":"o4","text":"None listed.","type":"observation","tags":["project:billing","kind:state"],"scores":{"reranker":0.5}}],
		"source_facts":{"f1":{"tags":["kind:state","source:chat"]},"f2":{"tags":["kind:decision","kind:state"]},"f3":{"tags":["source:note"]}}}`
	var bodies []string
	for _, q := range []Query{{Provenance: true}, {Kinds: true}} {
		q.Queries, q.Current = []string{"pg"}, "billing"
		res := kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), q)
		got := map[string]string{}
		for _, h := range res.Hits {
			got[h.ID] = strings.Join(h.ShownKinds, ",")
			if h.ShownKinds != nil && len(h.ShownKinds) == 0 {
				t.Errorf("%s: empty, not nil", h.ID)
			}
		}
		if want := map[string]string{"o1": "decision,state", "o2": "", "o3": "", "o4": ""}; !maps.Equal(got, want) {
			t.Errorf("%+v: kinds %v, want %v", q, got, want)
		}
	}
	cut := `{"results":[{"id":"o1","text":"Cut.","type":"observation","tags":["project:billing"],"source_fact_ids":["f1","f9"],"scores":{"reranker":0.8}}],
		"source_facts":{"f1":{"tags":["kind:state"]}},"source_facts_truncated":true}`
	res := kindsEngine(t, cut, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", Provenance: true})
	if len(res.Hits) != 1 || res.Hits[0].ShownKinds != nil {
		t.Errorf("facts cut: %+v", res.Hits)
	}
	res = kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing"})
	for _, h := range res.Hits {
		if h.ShownKinds != nil {
			t.Errorf("no source facts asked: %+v", h)
		}
	}
	raw := `{"results":[{"id":"w1","text":"A raw fact.","type":"world","tags":["project:billing","kind:pitfall","source:chat"],"scores":{"reranker":0.9}}]}`
	res = kindsEngine(t, `{"results":[]}`, raw, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing"})
	if len(res.Hits) != 1 || strings.Join(res.Hits[0].ShownKinds, ",") != "pitfall" {
		t.Errorf("raw fact: %+v", res.Hits)
	}
	js, _ := json.Marshal(res.Hits[0])
	if strings.Contains(string(js), "pitfall") {
		t.Errorf("ShownKinds reached the JSON output: %s", js)
	}
}

// The candidates the floors cut stay in the result, best first (issue
// 401): ids and scores from the answers the search already had, never a
// hit, never another call. A candidate one scope cut and another kept is
// a hit, not a cut one; one cut twice is listed once, at its better score
// whichever answer brought it; one hidden on this machine or of a kind
// the search leaves out could never have been returned: not listed.
func TestSearchKeepsTheCandidatesTheFloorsCut(t *testing.T) {
	f := &fakeBank{scopes: map[string][]hit{
		own: {{"ok", "over the floor", "billing", 0.7}, {"near", "just under", "billing", 0.45}, {"low", "far under", "billing", 0.12},
			{"later", "better in the second answer", "billing", 0.31}, {"split", "kept here", "billing", 0.55}, {"hidden", "hidden here", "billing", 0.4}},
		"": {{"ok", "over the floor", "billing", 0.7}, {"near", "just under", "billing", 0.42}, {"far", "another project", "infra", 0.55},
			{"farok", "another project, strong", "infra", 0.65}, {"later", "better in the second answer", "billing", 0.38}, {"split", "cut here", "billing", 0.45}},
	}}
	e := engine(t, f)
	var asked []string
	e.Adjust = func(ids []string) map[string]Adjustment {
		asked = append(asked, strings.Join(ids, ","))
		return map[string]Adjustment{"hidden": {Hidden: true}}
	}
	res := e.Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing", MinReranker: 0.5, GlobalMinReranker: 0.6})
	if hitIDs(res.Hits) != "ok,farok,split" {
		t.Fatalf("hits %+v", res.Hits)
	}
	want := []Candidate{{ID: "far", Reranker: 0.55}, {ID: "near", Reranker: 0.45}, {ID: "later", Reranker: 0.38}, {ID: "low", Reranker: 0.12}}
	if !slices.Equal(res.Below, want) {
		t.Errorf("below %+v, want %+v", res.Below, want)
	}
	if len(f.requests) != 2 {
		t.Errorf("%d calls, want one per scope", len(f.requests))
	}
	if !slices.Equal(asked, []string{"far,farok,hidden,later,low,near,ok,split"}) {
		t.Errorf("Adjust asked %q, want once with the hits and the cut candidates", asked)
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), "near") {
		t.Errorf("the cut candidates are no part of the result's JSON: %s", raw)
	}
	// A kind the search leaves out is no candidate either.
	res = ranked(t, 0, Query{MinReranker: 0.5, SkipKinds: []string{"state"}},
		obs{"over", "x", 0.7, "", nil}, obs{"state", "x", 0.45, "", []string{"state"}}, obs{"decision", "x", 0.44, "", []string{"decision"}})
	if !slices.Equal(res.Below, []Candidate{{ID: "decision", Reranker: 0.44}}) {
		t.Errorf("with a skipped kind, below %+v", res.Below)
	}
	// Without a floor nothing is cut.
	res = engine(t, f).Search(context.Background(), Query{Queries: []string{"q"}, Current: "billing"})
	if len(res.Below) != 0 {
		t.Errorf("no floor, below %+v", res.Below)
	}
}

// A hit the reader already holds takes no place in the limit (decision
// 0103): the cut goes on until it has limit new hits, and keeps at most
// limit of the others.
func TestShownHitsTakeNoPlace(t *testing.T) {
	var all []Hit
	for _, id := range strings.Split("a,b,c,d,e,f,g,h", ",") {
		all = append(all, Hit{ID: id})
	}
	for _, c := range []struct {
		name  string
		limit int
		shown string
		want  string
	}{
		{"nothing shown", 3, "", "a,b,c"},
		{"repeats kept, three new", 3, "a,b", "a,b,c,d,e"},
		{"stops at the last new hit", 3, "d", "a,b,c"},
		{"at most limit repeats", 2, "a,b,c,d", "a,b,e,f"},
		{"only repeats, capped", 5, "a,b,c,d,e,f,g,h", "a,b,c,d,e"},
		{"fewer hits than the limit", 10, "a,b", "a,b,c,d,e,f,g,h"},
		{"0 is no limit", 0, "a", "a,b,c,d,e,f,g,h"},
	} {
		shown := map[string]bool{}
		for _, id := range strings.Split(c.shown, ",") {
			shown[id] = id != ""
		}
		if got := hitIDs(cutNew(all, c.limit, shown)); got != c.want {
			t.Errorf("%s: limit %d, shown %q: got %s, want %s", c.name, c.limit, c.shown, got, c.want)
		}
	}
}
