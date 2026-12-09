package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
)

// The untagged and noise-transverse checks on a bank the size of a real
// one (about 25k observations): they ask the server to count and filter
// instead of paging through every observation (issue 383). The tests bound
// the requests; the benchmarks below time them, outside the gate.

const bigTrim = 1000 // the server trims a larger page to this

type bigMemory struct {
	text string
	tags []string
}

// bigBank fakes the bank's listing as the server answers it: type and tag
// filters (any_strict, all_strict), pages trimmed at bigTrim, the tags
// histogram; it records every list request.
type bigBank struct {
	byType   map[string][]bigMemory
	tagsFail bool
	// tagFilterStatus, when set, answers a list request with a tag filter
	// of more than one tag (the untagged count) with that status
	tagFilterStatus int
	totalSkew       int // added to the first unfiltered observation count: a memory gone between two reads
	mu              sync.Mutex
	lists           []listReq
}

type listReq struct {
	typ, match    string
	tags          []string
	offset, limit int
}

func (b *bigBank) server(tb testing.TB) *hindsight.Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		offset, _ := strconv.Atoi(q.Get("offset"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		switch {
		case strings.HasSuffix(r.URL.Path, "/tags"):
			if b.tagsFail {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			counts := map[string]int{}
			for _, ms := range b.byType {
				for _, m := range ms {
					for _, t := range m.tags {
						if strings.HasPrefix(t, strings.TrimSuffix(q.Get("q"), "*")) {
							counts[t]++
						}
					}
				}
			}
			names := make([]string, 0, len(counts))
			for t := range counts {
				names = append(names, t)
			}
			sort.Strings(names)
			items := []map[string]any{}
			for i := offset; i < len(names) && i < offset+min(limit, bigTrim); i++ {
				items = append(items, map[string]any{"tag": names[i], "count": counts[names[i]]})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": len(names)})
		case strings.HasSuffix(r.URL.Path, "/memories/list"):
			u := listReq{typ: q.Get("type"), match: q.Get("tags_match"), tags: q["tags"], offset: offset, limit: limit}
			b.mu.Lock()
			b.lists = append(b.lists, u)
			first := len(b.lists) == 1
			b.mu.Unlock()
			if b.tagFilterStatus != 0 && len(u.tags) > 1 {
				http.Error(w, "too long", b.tagFilterStatus)
				return
			}
			var kept []bigMemory
			for _, m := range b.byType[u.typ] {
				if u.keeps(m.tags) {
					kept = append(kept, m)
				}
			}
			total := len(kept)
			if first && len(u.tags) == 0 && u.typ == "observation" {
				total += b.totalSkew
			}
			items := []map[string]any{}
			for i := offset; i < len(kept) && i < offset+min(limit, bigTrim); i++ {
				items = append(items, map[string]any{"id": fmt.Sprintf("%s%d", u.typ, i), "fact_type": u.typ, "text": kept[i].text, "tags": kept[i].tags})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": total})
		default:
			http.NotFound(w, r)
		}
	}))
	tb.Cleanup(srv.Close)
	cl, err := hindsight.New(srv.URL, "fakevalue", time.Minute)
	if err != nil {
		tb.Fatal(err)
	}
	return cl
}

// keeps is the server's tag filter: no tag keeps everything; the strict
// matches leave untagged memories out.
func (u listReq) keeps(tags []string) bool {
	if len(u.tags) == 0 {
		return true
	}
	if len(tags) == 0 {
		return u.match == "any" || u.match == "all"
	}
	switch u.match {
	case "any", "any_strict":
		return slices.ContainsFunc(u.tags, func(t string) bool { return slices.Contains(tags, t) })
	case "all", "all_strict":
		return !slices.ContainsFunc(u.tags, func(t string) bool { return !slices.Contains(tags, t) })
	}
	return false
}

func (b *bigBank) listsOf(typ string) []listReq {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []listReq
	for _, u := range b.lists {
		if u.typ == typ {
			out = append(out, u)
		}
	}
	return out
}

// largeBank is n observations over 20 projects, one in two hundred with
// two project tags; every 1000th has no project tag (no tag at all, or a
// source tag only) when untagged.
func largeBank(n int, untagged bool) *bigBank {
	obs := make([]bigMemory, n)
	for i := range obs {
		tags := []string{fmt.Sprintf("project:proj-%02d", i%20), "source:chat"}
		if i%200 == 7 {
			tags = append(tags, "project:proj-99")
		}
		if untagged && i%1000 == 3 {
			tags = map[bool][]string{true: nil, false: {"source:chat"}}[i%2000 == 3]
		}
		obs[i] = bigMemory{text: fmt.Sprintf("The user prefers short answers (%d).", i), tags: tags}
	}
	return &bigBank{byType: map[string][]bigMemory{"observation": obs}}
}

// 25k observations are counted on the server: two readings of two counts,
// never a page of observations; a memory with two project tags counts once.
func TestUntaggedCountsOnTheServer(t *testing.T) {
	b := largeBank(25000, true)
	expect(t, checkUntagged(context.Background(), b.server(t), "bank"), Warn, "25 of 25000 observations have no project tag")
	lists := b.listsOf("observation")
	if len(lists) == 0 || len(lists) > 4 {
		t.Errorf("%d list requests, want at most 4 counts", len(lists))
	}
	for _, u := range lists {
		if u.limit != 1 || u.offset != 0 {
			t.Errorf("a page of observations was read: %+v", u)
			break
		}
	}

	b = largeBank(25000, false)
	expect(t, checkUntagged(context.Background(), b.server(t), "bank"), OK, "every observation has a project tag (25000)")
	if n := len(b.listsOf("observation")); n != 2 {
		t.Errorf("%d list requests for a clean bank, want 2", n)
	}
}

// A bank without one project tag: every observation is untagged (no tag
// filter would count them all as tagged).
func TestUntaggedWithoutAnyProjectTag(t *testing.T) {
	b := &bigBank{byType: map[string][]bigMemory{"observation": {{tags: nil}, {tags: []string{"source:chat"}}}}}
	expect(t, checkUntagged(context.Background(), b.server(t), "bank"), Warn, "2 of 2 observations have no project tag")
	b = &bigBank{byType: map[string][]bigMemory{}}
	expect(t, checkUntagged(context.Background(), b.server(t), "bank"), OK, "every observation has a project tag (0)")
}

// The counts are separate reads: a memory gone between them reads as one
// untagged. A second reading settles it before any warning.
func TestUntaggedReadsAgainBeforeWarning(t *testing.T) {
	b := largeBank(3000, false)
	b.totalSkew = 1
	expect(t, checkUntagged(context.Background(), b.server(t), "bank"), OK, "every observation has a project tag (3000)")
}

func TestUntaggedTagsFail(t *testing.T) {
	b := largeBank(10, false)
	b.tagsFail = true
	c := checkUntagged(context.Background(), b.server(t), "bank")
	expect(t, c, Error, "cannot list the bank's project tags")
	if c.Detail == "" {
		t.Errorf("the error goes in the detail: %+v", c)
	}
}

// pagedOnce says the check paged through every observation once (pages of
// 200, no tag filter, after the one unfiltered count) and never sent a tag
// filter longer than untaggedQueryMax.
func pagedOnce(t *testing.T, b *bigBank, n int) {
	t.Helper()
	pages := 0
	for _, u := range b.listsOf("observation") {
		if q := tagQuery(u.tags); len(q) > untaggedQueryMax {
			t.Errorf("a tag filter of %d bytes was sent", len(q))
		}
		if len(u.tags) == 0 && u.limit != 1 {
			pages++
		}
	}
	if want := (n + 199) / 200; pages != want {
		t.Errorf("%d pages of observations read, want %d (one pass)", pages, want)
	}
}

// longNamesBank is largeBank's observations spread over 150 projects
// whose names make a tag filter of about 7 KB: under any tag count bound,
// over the bytes a proxy in front of the server may take.
func longNamesBank(n int) *bigBank {
	b := largeBank(n, true)
	for i, m := range b.byType["observation"] {
		if len(m.tags) > 0 && strings.HasPrefix(m.tags[0], "project:") {
			m.tags[0] = fmt.Sprintf("project:a-rather-long-repository-name-%03d", i%150)
		}
	}
	return b
}

// Project names too long for one request: the check pages through the
// observations, once, same verdict.
func TestUntaggedLongProjectNamesPage(t *testing.T) {
	b := longNamesBank(2500)
	if q := tagQuery(projectTags(b)); len(q) <= untaggedQueryMax || len(projectTags(b)) >= 200 {
		t.Fatalf("fixture: %d tags, %d bytes", len(projectTags(b)), len(q))
	}
	expect(t, checkUntagged(context.Background(), b.server(t), "bank"), Warn, "3 of 2500 observations have no project tag")
	pagedOnce(t, b, 2500)
}

// A filter exactly at the bound is still sent; one byte more pages.
func TestUntaggedQueryBound(t *testing.T) {
	b := largeBank(2500, true)
	size := len(tagQuery(projectTags(b)))
	old := untaggedQueryMax
	t.Cleanup(func() { untaggedQueryMax = old })

	untaggedQueryMax = size
	expect(t, checkUntagged(context.Background(), b.server(t), "bank"), Warn, "3 of 2500 observations have no project tag")
	for _, u := range b.listsOf("observation") {
		if u.limit != 1 {
			t.Fatalf("a filter of exactly %d bytes paged: %+v", size, u)
		}
	}

	b = largeBank(2500, true)
	untaggedQueryMax = size - 1
	expect(t, checkUntagged(context.Background(), b.server(t), "bank"), Warn, "3 of 2500 observations have no project tag")
	pagedOnce(t, b, 2500)
}

// A server or proxy refusing the filter as too long (414, 431): the check
// pages instead of failing; another refusal stays an error.
func TestUntaggedPagesWhenTheFilterIsRefused(t *testing.T) {
	for _, status := range []int{http.StatusRequestURITooLong, http.StatusRequestHeaderFieldsTooLarge} {
		b := largeBank(2500, true)
		b.tagFilterStatus = status
		expect(t, checkUntagged(context.Background(), b.server(t), "bank"), Warn, "3 of 2500 observations have no project tag")
		pagedOnce(t, b, 2500)
	}
	b := largeBank(2500, true)
	b.tagFilterStatus = http.StatusBadRequest
	expect(t, checkUntagged(context.Background(), b.server(t), "bank"), Error, "cannot list observations")
}

func projectTags(b *bigBank) []string {
	seen := map[string]bool{}
	for _, m := range b.byType["observation"] {
		for _, t := range m.tags {
			if strings.HasPrefix(t, "project:") {
				seen[t] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// transverseBank is a pool of n transverse observations, the first and
// then one in every `every` naming a project, beside 3000 world facts of
// the pool from chat, one of them (at subagentAt, none when negative) from
// a subagent.
func transverseBank(n, every int, subagentAt int) *bigBank {
	obs := make([]bigMemory, n)
	for i := range obs {
		text := fmt.Sprintf("The user prefers short answers (%d).", i)
		if i%every == 0 {
			text = "backsight is written in Go."
		}
		obs[i] = bigMemory{text: text, tags: []string{"project:.claude"}}
	}
	obs = append(obs, bigMemory{text: "x", tags: []string{"project:backsight"}})
	world := make([]bigMemory, 3000)
	for i := range world {
		world[i] = bigMemory{text: "a raw fact", tags: []string{"project:.claude", "source:chat"}}
	}
	if subagentAt >= 0 {
		world[subagentAt].tags = []string{"project:.claude", "source:subagent"}
	}
	return &bigBank{byType: map[string][]bigMemory{"observation": obs, "world": world}}
}

// The pool is read in pages of the server's largest size, up to the read
// bound, and its size comes from the server's total.
func TestNoiseTransverseReadsThePoolInBigPages(t *testing.T) {
	b := transverseBank(2500, 10, -1)
	c := checkNoiseTransverse(context.Background(), b.server(t), "bank", []string{".claude"})
	expect(t, c, OK, "200 of 2000 transverse observations (project:.claude) name another project: backsight (200)")
	if c.Detail != "only the first 2000 observations were read" {
		t.Errorf("detail %q", c.Detail)
	}
	pool := 0
	for _, u := range b.listsOf("observation") {
		if slices.Equal(u.tags, []string{"project:.claude"}) {
			pool++
		}
	}
	if pool != 2 {
		t.Errorf("%d pool requests, want 2 pages of %d", pool, bigTrim)
	}
}

// Whether a live subagent fact is left is asked of the server, one count
// per type: one past the first 2000 facts is found, and none among 3000 is
// none (the reattribution fix).
func TestNoiseTransverseAsksTheServerForASubagentFact(t *testing.T) {
	for _, tc := range []struct {
		at  int
		fix string
	}{
		{2999, "clean older ones with backsight forget --project .claude --source subagent --plan"},
		{-1, "backsight retain reattribute moves them"},
	} {
		b := transverseBank(100, 3, tc.at)
		c := checkNoiseTransverse(context.Background(), b.server(t), "bank", []string{".claude"})
		expect(t, c, Warn, "34 of 100")
		if !strings.Contains(c.Fix, tc.fix) {
			t.Errorf("subagent fact at %d: fix %q, want %q", tc.at, c.Fix, tc.fix)
		}
		raw := append(b.listsOf("world"), b.listsOf("experience")...)
		if len(raw) == 0 || len(raw) > 2 {
			t.Errorf("%d raw-fact requests, want one count per type", len(raw))
		}
		for _, u := range raw {
			if u.limit != 1 || u.match != "all_strict" || !slices.Equal(u.tags, []string{"project:.claude", "source:subagent"}) {
				t.Errorf("raw-fact request %+v", u)
				break
			}
		}
	}
}

// The folded-text prefilter never drops what the case-insensitive pattern
// matches: the letters whose case folds outside ASCII (long s, Kelvin
// sign, final sigma) included.
func TestProjectNameMatcherAgreesWithThePattern(t *testing.T) {
	cases := []struct {
		name, text string
		want       bool
	}{
		{"stack", "the ſtack runs", true},
		{"STACK", "the stack runs", true},
		{"kelvin", "Kelvin is up", true},
		{"σοφία", "ΣΟΦΊΑ ships", true},
		{"λόγος", "ΛΌΓΟΣ ships", true},
		{"λόγοσ", "λόγος ships", true},
		{"infra", "infrastructure", false},
		{"infra", "(INFRA)", true},
		{"my-garage", "garage", false},
		{"garage", "my-garage", false},
		{"café", "CAFÉ\xff", true},
	}
	for _, c := range cases {
		m := newNameMatcher(c.name)
		got := m.in(foldCase(c.text), c.text)
		if got != c.want || got != wordPattern(c.name).MatchString(c.text) {
			t.Errorf("%q in %q: got %v, want %v (pattern %v)", c.name, c.text, got, c.want, wordPattern(c.name).MatchString(c.text))
		}
	}
}

// BenchmarkUntagged25k times the untagged check on a 25k-observation bank
// (a fake server: the requests and their decoding, not the database).
func BenchmarkUntagged25k(b *testing.B) {
	bank := largeBank(25000, true)
	cl := bank.server(b)
	b.ResetTimer()
	for b.Loop() {
		if c := checkUntagged(context.Background(), cl, "bank"); c.Status != Warn {
			b.Fatal(c)
		}
	}
	b.ReportMetric(float64(len(bank.listsOf("observation")))/float64(b.N), "lists/op")
}

// BenchmarkNoiseTransverse times noise-transverse on a full pool (2000
// read of 2500) that warns, so the subagent question is asked too.
func BenchmarkNoiseTransverse(b *testing.B) {
	bank := transverseBank(2500, 3, -1)
	for i := range 20 {
		bank.byType["observation"] = append(bank.byType["observation"], bigMemory{tags: []string{fmt.Sprintf("project:project-%02d", i)}})
	}
	cl := bank.server(b)
	b.ResetTimer()
	for b.Loop() {
		if c := checkNoiseTransverse(context.Background(), cl, "bank", []string{".claude"}); c.Status != Warn {
			b.Fatal(c)
		}
	}
	b.ReportMetric(float64(len(bank.lists))/float64(b.N), "lists/op")
}
