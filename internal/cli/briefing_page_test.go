package cli

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/state"
)

// The briefing page as the server writes it for these tests: open items,
// a Recent section of its own (the client's replaces it), the rules in
// force.
const (
	openPR5     = "- PR #5 is open, awaiting the user's review (raised 2026-11-01)"
	openIssue7  = "- Issue #7 and PR #8 are not done yet (raised 2026-11-02)"
	openNoRef   = "- Decide the cache size (raised 2026-11-03)"
	pageRecent  = "- Shipped the invoice export, says the page (2026-11-20)"
	inForceRule = "- The project's rule is squash merges only (session)"
	testPage    = "## Open items\n" + openPR5 + "\n" + openIssue7 + "\n" + openNoRef + "\n## Recent\n" + pageRecent + "\n## In force\n" + inForceRule
)

// pageSections splits a session's context into the page's sections, each
// the lines between its heading and the next ("> " kept), by heading.
func pageSections(t *testing.T, ctx string) (headings []string, sections map[string][]string) {
	t.Helper()
	_, page, ok := strings.Cut(ctx, "take precedence):\n")
	if !ok {
		t.Fatalf("no page in:\n%s", ctx)
	}
	page, _, _ = strings.Cut(page, instructions.BriefingModelEnd)
	sections = map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.TrimRight(page, "\n"), "\n") {
		if h := strings.TrimPrefix(l, "> "); h == "Recent" || h == "In force" || strings.HasPrefix(h, "Open items") {
			cur = h
			headings = append(headings, h)
		}
		sections[cur] = append(sections[cur], l)
	}
	return headings, sections
}

// chars is a section's size as the budgets count it: each line with its
// line break.
func chars(lines []string) int {
	n := 0
	for _, l := range lines {
		n += len([]rune(l)) + 1
	}
	return n
}

func startBilling(t *testing.T, home, sid string) hookOut {
	t.Helper()
	return fire(t, "session-start", map[string]any{"session_id": sid, "source": "startup", "cwd": filepath.Join(home, "billing")})
}

// Recent is the client's: the project's three most recent observations,
// each with its tag and date, its text cut at 100 characters; the page's
// own Recent is not shown. They are shown in the briefing as memories:
// journaled as briefing shows, in the session's injected set.
func TestBriefingRecentIsBuiltByTheClient(t *testing.T) {
	home := hookHome(t)
	id := briefingModelID("billing")
	mentalModels[id] = pageJSON(id, testPage)
	long := "Billing moved the invoice export to the nightly job " + strings.Repeat("and kept its retries ", 10)
	recentAnswer["observation"] = "[" + obs("o1aaaaaa-1", long, "2026-11-24T09:00:00Z") + "," + obs("o2bbbbbb-2", "Billing keeps PostgreSQL 16.", "2026-11-23T09:00:00Z") + "," +
		obs("o3cccccc-3", "Billing pins Go 1.25.", "2026-11-22T09:00:00Z") + "," + obs("o4dddddd-4", "Billing dropped the CSV import.", "2026-11-21T09:00:00Z") + "]"
	ctx := startBilling(t, home, "s1").Specific.Context
	headings, sections := pageSections(t, ctx)
	if !slices.Equal(headings, []string{"Open items (not yet checked)", "Recent", "In force"}) {
		t.Fatalf("headings %q:\n%s", headings, ctx)
	}
	recent := sections["Recent"]
	if len(recent) != 4 || !strings.HasPrefix(recent[1], "> - [billing · mixed · o1aaaaaa] Billing moved the invoice export") ||
		!strings.Contains(recent[2], "[billing · mixed · o2bbbbbb] Billing keeps PostgreSQL 16. (updated 2026-11-23") ||
		!strings.Contains(recent[3], "o3cccccc") || strings.Contains(ctx, "o4dddddd") || strings.Contains(ctx, "says the page") {
		t.Errorf("Recent %q", recent)
	}
	// the text, between the tag and the date, is at most 100 characters
	text := recent[1][strings.Index(recent[1], "] ")+2 : strings.LastIndex(recent[1], " (")]
	if n := len([]rune(text)); n > 100 || !strings.HasSuffix(text, "…") {
		t.Errorf("text of %d characters: %q", n, text)
	}
	var shown []string
	for _, e := range eventsOf(journalEvents(t, home), "shows") {
		if e.Path != "briefing" {
			t.Errorf("show on path %q", e.Path)
		}
		for _, it := range e.Items {
			shown = append(shown, it.ID)
		}
	}
	if !slices.Equal(shown, []string{"o1aaaaaa-1", "o2bbbbbb-2", "o3cccccc-3", id}) {
		t.Errorf("shown %q", shown)
	}
	st, _ := sessions(home).Load("s1")
	var injected []string
	for _, in := range st.Injected {
		if in.Rule == "briefing" {
			injected = append(injected, in.ID)
		}
	}
	if !slices.Equal(injected, []string{"o1aaaaaa-1", "o2bbbbbb-2", "o3cccccc-3"}) || !strings.Contains(st.BriefingPage, "Billing keeps PostgreSQL 16.") ||
		!st.Injected[0].Updated || st.Injected[0].Mentioned {
		t.Errorf("injected %q, page %q", injected, st.BriefingPage)
	}
}

// When the Recent read fails, the page is served without it: no heading,
// no show but the page's, and the session is not reported unavailable.
func TestBriefingPageWithoutRecentWhenItsReadFails(t *testing.T) {
	home := hookHome(t)
	id := briefingModelID("billing")
	mentalModels[id] = pageJSON(id, testPage)
	recentDown.Store(true)
	h := startBilling(t, home, "s1")
	headings, _ := pageSections(t, h.Specific.Context)
	if !slices.Equal(headings, []string{"Open items (not yet checked)", "In force"}) || strings.Contains(h.Specific.Context, "says the page") ||
		!strings.Contains(h.Specific.Context, inForceRule) || strings.Contains(h.SystemMessage, "unavailable") {
		t.Errorf("headings %q, banner %q:\n%s", headings, h.SystemMessage, h.Specific.Context)
	}
	shows := eventsOf(journalEvents(t, home), "shows")
	if len(shows) != 1 || len(shows[0].Items) != 1 || shows[0].Items[0].ID != id {
		t.Errorf("shows %+v", shows)
	}
}

// Each section is cut at its last whole line within its budget (open
// items 400, Recent 400, In force 800 and what the others leave, 1,600 in
// all): open items longer than theirs never push In force out.
func TestBriefingSectionsKeepTheirBudgets(t *testing.T) {
	home := hookHome(t)
	id := briefingModelID("billing")
	var open, rules []string
	for i := range 12 {
		open = append(open, "- PR #"+itoa(100+i)+" waits for a decision on the export format of the ledger (raised 2026-11-0"+itoa(1+i%9)+")")
	}
	for i := range 40 {
		rules = append(rules, "- The project's rule number "+itoa(i)+" is to keep the invoice export idempotent (session)")
	}
	mentalModels[id] = pageJSON(id, "## Open items\n"+strings.Join(open, "\n")+"\n## In force\n"+strings.Join(rules, "\n"))
	recentAnswer["observation"] = "[" + obs("o1", "Billing keeps PostgreSQL 16 for its partial indexes and the reporting views.", "2026-11-24T09:00:00Z") + "," +
		obs("o2", "Billing pins Go 1.25 in the toolchain line of go.mod and in CI.", "2026-11-23T09:00:00Z") + "," +
		obs("o3", "Billing dropped the CSV import in favour of the JSON one.", "2026-11-22T09:00:00Z") + "]"
	ctx := startBilling(t, home, "s1").Specific.Context
	headings, sections := pageSections(t, ctx)
	if !slices.Equal(headings, []string{"Open items (not yet checked)", "Recent", "In force"}) {
		t.Fatalf("headings %q:\n%s", headings, ctx)
	}
	o, r, f := sections["Open items (not yet checked)"], sections["Recent"], sections["In force"]
	// In force fills its room but the last line that did not fit (and the
	// cut mark): what the others left included.
	if room := 1600 - chars(o) - chars(r); chars(o) > 400 || chars(r) > 400 || chars(f) > room || chars(f) < room-pageCost(rules[0])-pageCost(pageCutMark) || room <= 800 {
		t.Errorf("sizes: open %d, recent %d, in force %d", chars(o), chars(r), chars(f))
	}
	if len(r) != 4 {
		t.Errorf("Recent lost a line: %q", r)
	}
	// whole lines, then the cut mark
	for name, sec := range map[string][]string{"open": o, "in force": f} {
		body := sec[1:]
		if len(body) < 2 || body[len(body)-1] != "> …" {
			t.Errorf("%s not marked as cut: %q", name, sec)
			continue
		}
		for _, l := range body[:len(body)-1] {
			if !slices.Contains(open, strings.TrimPrefix(l, "> ")) && !slices.Contains(rules, strings.TrimPrefix(l, "> ")) {
				t.Errorf("%s: a line not whole: %q", name, l)
			}
		}
	}
	// The cut of the open items leaves In force its own room and more.
	if !strings.Contains(ctx, rules[0]) || !strings.Contains(ctx, rules[8]) {
		t.Errorf("In force pushed out:\n%s", ctx)
	}
}

// The room Open items and Recent leave goes to In force; a section with
// no line is left out with its heading.
func TestBriefingRoomGoesToInForce(t *testing.T) {
	home := hookHome(t)
	id := briefingModelID("billing")
	var rules []string
	for i := range 40 {
		rules = append(rules, "- The project's rule number "+itoa(i)+" is to keep the invoice export idempotent (session)")
	}
	mentalModels[id] = pageJSON(id, "## Open items\n## Recent\n## In force\n"+strings.Join(rules, "\n"))
	ctx := startBilling(t, home, "s1").Specific.Context
	headings, sections := pageSections(t, ctx)
	if !slices.Equal(headings, []string{"In force"}) {
		t.Fatalf("headings %q:\n%s", headings, ctx)
	}
	if n := chars(sections["In force"]); n > 1600 || n < 1500 {
		t.Errorf("In force got %d characters of the 1,600", n)
	}
}

// The tick's check of the page (same refresh time): a line every item of
// which GitHub contradicts is dropped, the heading says when it was
// checked and how many were dropped; the others stay as written. A
// check of an earlier refresh drops nothing and says the page is not yet
// checked; so does a page never checked.
func TestBriefingOpenItemsFollowTheirCheck(t *testing.T) {
	home := hookHome(t)
	d := pathsOf(home)
	id := briefingModelID("billing")
	refreshed := "2026-12-08T09:00:00.000000+00:00"
	mentalModels[id] = pageAt(id, testPage, refreshed)
	checked := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	day := checked.Local().Format("2006-01-02")
	save := func(c state.BriefingCheck) {
		t.Helper()
		c.Page = id
		if err := state.SaveBriefingCheck(d, c); err != nil {
			t.Fatal(err)
		}
	}
	dropPR5 := []state.BriefingCheckLine{{Line: state.BriefingLineKey(openPR5), Items: []state.StatesItem{{Ref: "acme/billing#5", State: "merged"}}}}

	save(state.BriefingCheck{RefreshedAt: refreshed, At: checked, Contradicted: dropPR5})
	ctx := startBilling(t, home, "s1").Specific.Context
	headings, sections := pageSections(t, ctx)
	want := "Open items (checked " + day + "; 1 closed since, dropped)"
	if len(headings) == 0 || headings[0] != want || strings.Contains(ctx, "PR #5") ||
		!slices.Equal(sections[want][1:], []string{"> " + openIssue7, "> " + openNoRef}) {
		t.Errorf("checked page, headings %q:\n%s", headings, ctx)
	}

	save(state.BriefingCheck{RefreshedAt: refreshed, At: checked})
	if headings, _ := pageSections(t, startBilling(t, home, "s2").Specific.Context); headings[0] != "Open items (checked "+day+")" {
		t.Errorf("nothing dropped: %q", headings)
	}

	save(state.BriefingCheck{RefreshedAt: "2026-12-07T09:00:00.000000+00:00", At: checked, Contradicted: dropPR5})
	ctx = startBilling(t, home, "s3").Specific.Context
	if headings, _ := pageSections(t, ctx); headings[0] != "Open items (not yet checked)" || !strings.Contains(ctx, openPR5) {
		t.Errorf("refreshed after its check: %q\n%s", headings, ctx)
	}

	all := slices.Clone(dropPR5)
	for _, l := range []string{openIssue7, openNoRef} {
		all = append(all, state.BriefingCheckLine{Line: state.BriefingLineKey(l)})
	}
	save(state.BriefingCheck{RefreshedAt: refreshed, At: checked, Contradicted: all})
	if headings, _ := pageSections(t, startBilling(t, home, "s4").Specific.Context); !slices.Equal(headings, []string{"In force"}) {
		t.Errorf("every open item dropped: %q", headings)
	}
}

// The hook reads the tick's verdicts only: no GitHub call, whatever the
// page names.
func TestSessionStartMakesNoGitHubCall(t *testing.T) {
	home := hookHome(t)
	id := briefingModelID("billing")
	mentalModels[id] = pageJSON(id, testPage)
	calls := fakeGitHubAPI(t, nil)
	looked := 0
	ghLookPath = func(string) (string, error) { looked++; return "/usr/bin/gh", nil }
	issues := 0
	ghIssue = func(context.Context, string, string, int) (ghItem, error) { issues++; return ghItem{}, errGHNotFound }
	startBilling(t, home, "s1")
	fire(t, "session-start", map[string]any{"session_id": "s1", "source": "compact", "cwd": filepath.Join(home, "billing")})
	if len(*calls) != 0 || looked != 0 || issues != 0 {
		t.Errorf("GitHub reached from the hook: %q, look %d, issues %d", *calls, looked, issues)
	}
}

// After a compaction the page is served assembled the same way: the
// client's Recent and the checked open items.
func TestCompactServesThePageAssembledTheSameWay(t *testing.T) {
	home := hookHome(t)
	compactSession(t, home)
	id := briefingModelID("billing")
	t2 := time.Now().Add(-2 * time.Hour).UTC().Format("2006-01-02T15:04:05.000000+00:00")
	mentalModels[id] = pageAt(id, testPage, t2)
	checked := time.Now().Add(-time.Hour).UTC()
	_ = state.SaveBriefingCheck(pathsOf(home), state.BriefingCheck{Page: id, RefreshedAt: t2, At: checked,
		Contradicted: []state.BriefingCheckLine{{Line: state.BriefingLineKey(openPR5)}}})
	recentAnswer["observation"] = "[" + obs("o9", "Billing keeps PostgreSQL 16.", "2026-11-23T09:00:00Z") + "]"
	c := compact(t, home)
	if !strings.Contains(c, "> Open items (checked "+checked.Local().Format("2006-01-02")+"; 1 closed since, dropped)") || strings.Contains(c, "PR #5") ||
		!strings.Contains(c, "> Recent\n> - [billing · mixed · o9] Billing keeps PostgreSQL 16.") || strings.Contains(c, "says the page") {
		t.Errorf("compact:\n%s", c)
	}
	var shown []string
	for _, e := range eventsOf(journalEvents(t, home), "shows") {
		for _, it := range e.Items {
			shown = append(shown, it.ID)
		}
	}
	if !slices.Contains(shown, "o9") {
		t.Errorf("the compaction's Recent not journaled: %q", shown)
	}
	if st, _ := sessions(home).Load("s1"); !slices.Contains(st.Seen, "o9") {
		t.Errorf("seen after the compaction %q", st.Seen)
	}
}

// After a compaction under a refreshed page, a Recent item the page shows
// again is not repeated among the memories shown earlier, and stays once
// in the session's injected set; one it no longer shows is replayed there
// with the date it was shown with.
func TestCompactShowsARecentItemOnce(t *testing.T) {
	home := hookHome(t)
	id := briefingModelID("billing")
	mentalModels[id] = pageAt(id, testPage, time.Now().Add(-3*time.Hour).UTC().Format("2006-01-02T15:04:05.000000+00:00"))
	recentAnswer["observation"] = "[" + obs("o1aaaaaa-1", "Billing keeps PostgreSQL 16.", "2026-11-23T09:00:00Z") + "," +
		obs("o2bbbbbb-2", "Billing pins Go 1.25.", "2026-11-22T09:00:00Z") + "]"
	startBilling(t, home, "s1")
	mentalModels[id] = pageAt(id, testPage, time.Now().Add(-time.Hour).UTC().Format("2006-01-02T15:04:05.000000+00:00"))
	recentAnswer["observation"] = "[" + obs("o1aaaaaa-1", "Billing keeps PostgreSQL 16.", "2026-11-23T09:00:00Z") + "]"
	c := compact(t, home)
	_, earlier, _ := strings.Cut(c, "Memories shown earlier in this session")
	if !strings.Contains(c, "> - [billing · mixed · o1aaaaaa] Billing keeps PostgreSQL 16.") || strings.Contains(earlier, "o1aaaaaa") ||
		!strings.Contains(earlier, "[billing · mixed · o2bbbbbb] Billing pins Go 1.25. (updated 2026-11-22") {
		t.Errorf("compact:\n%s", c)
	}
	st, _ := sessions(home).Load("s1")
	n := 0
	for _, in := range st.Injected {
		if in.ID == "o1aaaaaa-1" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("o1 is %d times in the injected set: %+v", n, st.Injected)
	}
}
