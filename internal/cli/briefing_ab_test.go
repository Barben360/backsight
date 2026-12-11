package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/feedback/ledgerdb"
	"github.com/Barben360/backsight/internal/stats"
	"github.com/Barben360/backsight/internal/telemetry"
	"github.com/Barben360/backsight/internal/testtool"
)

// setRecall makes lines home's config's [recall] table, in place of the
// one an earlier call wrote.
func setRecall(t *testing.T, home, lines string) {
	t.Helper()
	cfg := filepath.Join(home, "backsight", "config", "config.toml")
	raw, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	base, _, _ := strings.Cut(string(raw), "\n[recall]\n")
	if err := os.WriteFile(cfg, []byte(base+"\n[recall]\n"+lines+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// drawing is a session id the A/B draws arm for, the first of
// "ab-0", "ab-1", …
func drawing(t *testing.T, arm string) string {
	t.Helper()
	r := config.Recall{BriefingAB: true}
	for i := range 64 {
		id := fmt.Sprintf("ab-%d", i)
		if _, a := r.BriefingFor(id); a == arm {
			return id
		}
	}
	t.Fatalf("no id drew %s", arm)
	return ""
}

// pagedProject gives billing a page whose In force holds more rules than
// its budget keeps, and a recent observation.
func pagedProject(t *testing.T) string {
	t.Helper()
	recentAnswer["observation"] = "[" + obs("o1", "Billing keeps PostgreSQL 16.", "2026-10-24T09:00:00Z") + "]"
	id := briefingModelID("billing")
	var rules []string
	for i := range 30 {
		rules = append(rules, fmt.Sprintf("- Rule %02d: pull requests are squash-merged after review, never pushed to main directly.", i))
	}
	refreshed := time.Now().Add(-3 * time.Hour).UTC().Format("2006-01-02T15:04:05.000000+00:00")
	raw, _ := json.Marshal(map[string]any{"id": id, "content": "## Open items\n- Migrate the export job\n## In force\n" + strings.Join(rules, "\n"),
		"tags": []string{"project:billing"}, "last_refreshed_at": refreshed})
	mentalModels[id] = string(raw)
	return id
}

// startAndCalls starts session sid and returns its context and the
// bank-scoped calls the server saw for it, sorted.
func startAndCalls(t *testing.T, home, sid string) (string, []string) {
	t.Helper()
	fakeMu.Lock()
	bankCalls = nil
	fakeMu.Unlock()
	h := fire(t, "session-start", map[string]any{"session_id": sid, "source": "startup", "cwd": filepath.Join(home, "billing")})
	fakeMu.Lock()
	defer fakeMu.Unlock()
	calls := slices.Clone(bankCalls)
	slices.Sort(calls) // the page and its Recent are read in parallel
	return h.Specific.Context, calls
}

// Decision 0100 §4: each arm makes exactly the calls, and injects exactly
// the text, of the setting it stands for: the A/B adds no network call to
// SessionStart, and a session outside it is served as today.
func TestBriefingABArmsCallAndSayWhatTheSettingDoes(t *testing.T) {
	for _, arm := range []string{"model", "recent"} {
		t.Run(arm, func(t *testing.T) {
			home := hookHome(t)
			pagedProject(t)
			sid := drawing(t, arm)
			fire(t, "session-start", map[string]any{"session_id": "warm", "source": "startup", "cwd": filepath.Join(home, "billing")}) // the first-session notice
			setRecall(t, home, "briefing = "+`"`+arm+`"`)
			offText, offCalls := startAndCalls(t, home, sid)
			setRecall(t, home, "briefing = \"model\"\nbriefing_ab = true") // the arm, whatever the setting
			abText, abCalls := startAndCalls(t, home, sid)
			if abText != offText {
				t.Errorf("A/B arm %s says other than briefing = %q:\n--- off\n%s\n--- A/B\n%s", arm, arm, offText, abText)
			}
			if !slices.Equal(abCalls, offCalls) {
				t.Errorf("A/B arm %s calls %q, briefing = %q calls %q", arm, abCalls, arm, offCalls)
			}
			page := slices.ContainsFunc(abCalls, func(c string) bool { return strings.Contains(c, "/mental-models") })
			if page != (arm == "model") || !strings.Contains(abText, "PostgreSQL 16") {
				t.Errorf("arm %s read a page %v:\n%s", arm, page, abText)
			}
		})
	}
}

// The setting decides alone with the A/B off (whatever the session id),
// and the draw holds at a compaction: the recent arm reads no page then.
func TestBriefingABOffIgnoresTheDrawAndCompactionKeepsIt(t *testing.T) {
	home := hookHome(t)
	pagedProject(t)
	recentSid, modelSid := drawing(t, "recent"), drawing(t, "model")
	ctx, _ := startAndCalls(t, home, recentSid)
	if !strings.Contains(ctx, "Rule 00") {
		t.Errorf("off, briefing model: a session drawing recent got no page:\n%s", ctx)
	}
	setRecall(t, home, "briefing_ab = true")
	for sid, wantPage := range map[string]bool{recentSid: false, modelSid: true} {
		startAndCalls(t, home, sid)
		mentalModels[briefingModelID("billing")] = strings.Replace(mentalModels[briefingModelID("billing")], "Migrate", "Ship", 1) // refreshed: a compaction gives it again
		fakeMu.Lock()
		bankCalls = nil
		fakeMu.Unlock()
		h := fire(t, "session-start", map[string]any{"session_id": sid, "source": "compact", "cwd": filepath.Join(home, "billing")})
		fakeMu.Lock()
		read := slices.ContainsFunc(bankCalls, func(c string) bool { return strings.Contains(c, "/mental-models") })
		fakeMu.Unlock()
		if read != wantPage {
			t.Errorf("%s at compaction read the page %v, want %v:\n%s", sid, read, wantPage, h.Specific.Context)
		}
	}
}

// Decision 0100 §2-3: SessionStart journals the briefing with its arm and
// what In force kept, and says it in the briefing event; with the A/B off
// no arm is written.
func TestSessionStartRecordsTheBriefingAndItsInForce(t *testing.T) {
	home := hookHome(t)
	pagedProject(t)
	startAndCalls(t, home, "off-1")
	setRecall(t, home, "briefing_ab = true")
	sid := drawing(t, "model")
	startAndCalls(t, home, sid)
	marks := eventsOf(journalEvents(t, home), feedback.KindBriefing)
	if len(marks) != 2 {
		t.Fatalf("briefing lines %+v", marks)
	}
	off, on := marks[0], marks[1]
	if off.Session != "off-1" || off.Arm != "" || off.Source != "model" || off.InForce != feedback.InForceCut || off.Rules < 1 || off.Rules >= 30 || off.Turn != "" {
		t.Errorf("off: %+v", off)
	}
	if on.Session != sid || on.Arm != "model" || on.InForce != feedback.InForceCut || on.Rules != off.Rules {
		t.Errorf("A/B: %+v", on)
	}
	briefings := map[string]map[string]any{}
	for _, line := range strings.Split(telemetryText(t, home), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["event"] == "briefing" {
			briefings[m["session"].(string)] = m
		}
	}
	rules := float64(off.Rules)
	if b := briefings["off-1"]; b == nil || b["in_force"] != "cut" || b["rules"] != rules || b["arm"] != nil {
		t.Errorf("off: briefing event %v", b)
	}
	if b := briefings[sid]; b == nil || b["in_force"] != "cut" || b["rules"] != rules || b["arm"] != "model" {
		t.Errorf("A/B: briefing event %v", b)
	}
}

// Rules that all fit are kept, a page without In force has none, rules
// that none fit are dropped.
func TestInForceOf(t *testing.T) {
	for _, c := range []struct {
		written, kept int
		want          string
	}{{0, 0, feedback.InForceNone}, {4, 0, feedback.InForceDropped}, {4, 2, feedback.InForceCut}, {4, 4, feedback.InForceKept}} {
		if got := inForceOf(c.written, c.kept); got != c.want {
			t.Errorf("%d written, %d kept: %q, want %q", c.written, c.kept, got, c.want)
		}
	}
}

// Decision 0100 §3: a session whose page is credited in its fifth turn,
// hours after its first, counts it in its briefing outcome, emitted once
// by the tick's settle when the session is over, under its session.
func TestTheTickEmitsTheBriefingOutcome(t *testing.T) {
	home := hookHome(t)
	page := pagedProject(t)
	setRecall(t, home, "briefing_ab = true")
	sid := drawing(t, "model")
	startAndCalls(t, home, sid)
	d := pathsOf(home)
	start := time.Now()
	j := feedback.NewJournal(d.FeedbackDir(), feedback.Common{Session: sid, Project: "billing", Binary: buildinfo.Version})
	for n := 1; n <= 5; n++ {
		if err := j.Append(feedback.Event{Kind: "turn", Turn: fmt.Sprintf("p%d", n), N: n, TS: start.Add(time.Duration(n) * 40 * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	credit := start.Add(200*time.Minute + time.Second)
	if err := j.Append(feedback.Event{Kind: "credit", Turn: "p5", Verdict: "used", IDs: []string{page}, TS: credit}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		t.Fatal(err)
	}
	tw := telemetry.New(d.State, telemetry.Common{})
	old := now
	t.Cleanup(func() { now = old })
	outcomes := func(at time.Time) []map[string]any {
		t.Helper()
		now = func() time.Time { return at }
		settleFeedback(d, home, cfg, tw)
		var out []map[string]any
		for _, line := range strings.Split(telemetryText(t, home), "\n") {
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) == nil && m["event"] == "briefing_outcome" {
				out = append(out, m)
			}
		}
		return out
	}
	if got := outcomes(credit.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("emitted while the session went on: %v", got)
	}
	got := outcomes(credit.Add(2*time.Hour + time.Minute))
	if len(got) != 1 {
		t.Fatalf("outcomes %v", got)
	}
	o := got[0]
	if o["session"] != sid || o["project"] != "billing" || o["arm"] != "model" || o["source"] != "model" || o["page"] != true || o["page_credited"] != true ||
		o["page_turn"] != float64(5) || o["turns"] != float64(5) || o["in_force"] != "cut" || o["items"] != float64(1) {
		t.Errorf("outcome %v", o)
	}
	if ids, ok := o["used_ids"].([]any); !ok || len(ids) != 0 {
		t.Errorf("used_ids %v, want an empty list", o["used_ids"])
	}
	if got := outcomes(credit.Add(4 * time.Hour)); len(got) != 1 {
		t.Errorf("emitted again: %v", got)
	}
}

// outcomeLines writes sessions' briefing_outcome events, every apart back
// from at: n per arm, mu and ru of them using their briefing, every
// tenth page arm session served the list (no page yet), and one more
// session of the page arm nobody typed in.
func outcomeLines(t *testing.T, home string, at time.Time, every time.Duration, n, mu, ru int) {
	t.Helper()
	dir := pathsOf(home).TelemetryDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string][]string{}
	add := func(sess, arm, source string, used bool, turns int, ts time.Time) {
		ids := "[]"
		if used {
			ids = `["o1"]`
		}
		month := ts.Format("2006-01")
		files[month] = append(files[month], fmt.Sprintf(`{"ts":%q,"event":"briefing_outcome","session":%q,"source":%q,"arm":%q,"page":%v,"page_credited":false,"items":3,"used_ids":%s,"turns":%d,"used":1,"first_searched":true,"in_force":"cut"}`,
			ts.Format(time.RFC3339Nano), sess, source, arm, source == "model", ids, turns))
	}
	for i := range n {
		ts := at.Add(-time.Duration(i+1) * every)
		source := "model"
		if i%10 == 9 {
			source = "observations"
		}
		add(fmt.Sprintf("m%d", i), "model", source, i < mu, 4, ts)
		add(fmt.Sprintf("r%d", i), "recent", "observations", i < ru, 4, ts)
	}
	add("too-old", "model", "model", true, 4, at.AddDate(0, 0, -29))
	add("silent", "model", "model", false, 0, at.Add(-time.Minute))
	for month, lines := range files {
		if err := os.WriteFile(filepath.Join(dir, "events-"+month+".jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func atNow(t *testing.T, at time.Time) {
	t.Helper()
	old := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = old })
}

// statsBriefing runs `stats briefing` and returns its text and its --json
// report, with that report's raw data.
func statsBriefing(t *testing.T, args ...string) (string, stats.BriefingReport, string) {
	t.Helper()
	code, text, errOut := run(t, append([]string{"stats", "briefing"}, args...)...)
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, text, errOut)
	}
	_, out, _ := run(t, append([]string{"stats", "briefing", "--json"}, args...)...)
	var env struct {
		Data stats.BriefingReport `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	return text, env.Data, out
}

// Decision 0100 §5-6: `stats briefing` reads the outcomes of the window
// per arm, with the comparison once there are enough; --json gives the
// same figures; a view's flags are refused.
func TestStatsBriefingComparesTheArms(t *testing.T) {
	home := isolate(t)
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	atNow(t, at)
	outcomeLines(t, home, at, time.Hour, 100, 30, 10)
	text, r, _ := statsBriefing(t)
	for _, want := range []string{"page (model)", "list (recent)", "30 of 100 (30%)", "10 of 100 (10%)", "+20.0 points", "these counts detect 15.8 points or more", "the page is ahead by at least that",
		"read once, at the end of the run"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	// How many sessions of the page arm really got one.
	if got := lineIndex(strings.Split(text, "\n"), "Given a page", "90 of 100", "-"); got < 0 {
		t.Errorf("no count of the pages given:\n%s", text)
	}
	if lineIndex(strings.Split(text, "\n"), "Left out, no prompt", "1", "0") < 0 || r.Arms[0].NoPrompt != 1 {
		t.Errorf("the session nobody typed in is not said left out (--json %d):\n%s", r.Arms[0].NoPrompt, text)
	}
	if strings.Contains(text, "outside the A/B") || strings.Contains(text, "too early to tell") {
		t.Errorf("an outside column without such a session, or too early:\n%s", text)
	}
	if len(r.Arms) != 2 || r.Arms[0].Sessions != 100 || r.Arms[0].Pages != 90 || r.TooEarly != nil || r.Comparison == nil || !r.Comparison.ModelAhead {
		t.Errorf("--json %+v", r)
	}
	if text, _, _ := statsBriefing(t, "--days", "60"); !strings.Contains(text, "31 of 101") {
		t.Errorf("--days 60:\n%s", text)
	}
	for _, args := range [][]string{{"--project", "x"}, {"--client", "codex"}, {"--until", "2026-12-01"}, {"--days", "0"}, {"--days", "3", "--since", "2026-12-01"}, {"extra"}} {
		if code, _, _ := run(t, append([]string{"stats", "briefing"}, args...)...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

// Under the least data the rule is read on, the counts and what is still
// needed: no difference in points, nothing detectable, no ruling.
func TestStatsBriefingIsTooEarlyToTell(t *testing.T) {
	home := isolate(t)
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	atNow(t, at)
	outcomeLines(t, home, at, time.Hour, 20, 6, 2)
	text, r, raw := statsBriefing(t)
	for _, want := range []string{"too early to tell", "20 sessions with the page, 20 with the list", "8 used their briefing, 32 did not",
		"80 more with the page", "80 more with the list", "2 more that used it", "read once, at the end of the run"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	for _, not := range []string{"points", "ahead by at least that", "not ahead by that", "more that did not"} {
		if strings.Contains(text, not) {
			t.Errorf("%q in:\n%s", not, text)
		}
	}
	if want := (stats.BriefingTooEarly{ModelSessions: 80, RecentSessions: 80, Used: 2}); r.TooEarly == nil || *r.TooEarly != want || r.Comparison != nil {
		t.Errorf("too early %+v, comparison %+v", r.TooEarly, r.Comparison)
	}
	if !strings.Contains(raw, `"too_early"`) {
		t.Errorf("--json without too_early:\n%s", raw)
	}
}

// A run longer than the default window: the last 28 days alone stay too
// early for ever, so both lines say to give the day it was turned on, and
// that window holds the whole run.
func TestALongRunIsReadFromTheDayItWasTurnedOn(t *testing.T) {
	const since = "--since <the day you turned recall.briefing_ab on>"
	home := isolate(t)
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	atNow(t, at)
	outcomeLines(t, home, at, 12*time.Hour, 100, 30, 10) // 50 days
	text, r, _ := statsBriefing(t)
	if r.TooEarly == nil || r.TooEarly.ModelSessions == 0 {
		t.Fatalf("the last 28 days hold enough: %+v", r.TooEarly)
	}
	for _, label := range []string{"Comparison", "Rule"} {
		if lineIndex(strings.Split(text, "\n"), label, since) < 0 {
			t.Errorf("the %s line does not say %q:\n%s", label, since, text)
		}
	}
	text, r, _ = statsBriefing(t, "--since", "2026-10-20")
	if r.Comparison == nil || lineIndex(strings.Split(text, "\n"), "Rule", since) < 0 {
		t.Errorf("since the start: comparison %+v\n%s", r.Comparison, text)
	}
}

// What the settings make of the comparison: off, how to turn it on; on
// with feedback off, that nothing is recorded, and not to turn on what is
// on; on over "recent", that the pages cost.
func TestStatsBriefingSaysWhatTheSettingsDo(t *testing.T) {
	const turnOn, unrecorded, cost = "turn on recall.briefing_ab", "nothing is recorded", "the server's LLM rewrites"
	for name, c := range map[string]struct {
		conf     string
		says     []string
		not      []string
		ab, feed bool
	}{
		"no config":             {"", []string{turnOn}, []string{unrecorded, cost}, false, true},
		"off":                   {"[recall]\nbriefing = \"recent\"\n", []string{turnOn}, []string{unrecorded, cost}, false, true},
		"on":                    {"[recall]\nbriefing_ab = true\n", []string{"too early to tell"}, []string{turnOn, unrecorded, cost}, true, true},
		"on, over recent":       {"[recall]\nbriefing = \"recent\"\nbriefing_ab = true\n", []string{cost}, []string{turnOn, unrecorded}, true, true},
		"on, feedback off":      {"[recall]\nbriefing_ab = true\n[feedback]\nenabled = false\n", []string{unrecorded, "feedback.enabled"}, []string{turnOn}, true, false},
		"all off, feedback too": {"[feedback]\nenabled = false\n", []string{turnOn, "feedback.enabled"}, []string{cost}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			home := isolate(t)
			atNow(t, time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
			if c.conf != "" {
				f := pathsOf(home).ConfigFile()
				if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f, []byte("[server]\nurl = \"http://127.0.0.1:1\"\nbank = \"b\"\n"+c.conf), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			text, r, _ := statsBriefing(t)
			for _, want := range c.says {
				if !strings.Contains(text, want) {
					t.Errorf("no %q in:\n%s", want, text)
				}
			}
			for _, not := range c.not {
				if strings.Contains(text, not) {
					t.Errorf("%q in:\n%s", not, text)
				}
			}
			if r.BriefingAB != c.ab || r.Feedback != c.feed {
				t.Errorf("--json: briefing_ab %v, feedback_enabled %v", r.BriefingAB, r.Feedback)
			}
		})
	}
}

// requests are the calls one session start makes, every one the server
// sees (health and version included), each as its path in the bank with a
// listing's type and time field, sorted.
func requests(t *testing.T, home, sid string) []string {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	fakeHook = func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		path := r.URL.Path
		if rest, ok := strings.CutPrefix(path, "/v1/default/banks/"); ok {
			_, path, _ = strings.Cut(rest, "/")
		}
		path = strings.ReplaceAll(path, briefingModelID("billing"), "PAGE")
		if q := r.URL.Query(); strings.HasSuffix(path, "/list") {
			path += " " + q.Get("type") + " " + q.Get("time_field") + " " + q.Get("limit")
		}
		calls = append(calls, r.Method+" "+path)
	}
	defer func() { fakeHook = nil }()
	fire(t, "session-start", map[string]any{"session_id": sid, "source": "startup", "cwd": filepath.Join(home, "billing")})
	mu.Lock()
	defer mu.Unlock()
	slices.Sort(calls) // the page and its Recent are read in parallel
	return calls
}

// Every call a session's start makes, per what its briefing is: one more
// is a cost on every session, so a new call fails here. The server
// answers a listing by mention date when its memories have one; else a
// second listing, by update date, follows.
func TestSessionStartCallsPerSource(t *testing.T) {
	const (
		page    = "GET mental-models/PAGE"
		create  = "POST mental-models"
		recent3 = "GET memories/list observation mentioned_at 3"
		list    = "GET memories/list observation mentioned_at 5"
		raw     = "GET memories/list  mentioned_at 5"
		updated = "updated_at"
	)
	byUpdate := func(s string) string { return strings.Replace(s, "mentioned_at", updated, 1) }
	o1 := "[" + obs("o1", "Billing keeps PostgreSQL 16.", "2026-10-24T09:00:00Z") + "]"
	for name, c := range map[string]struct {
		setup  func()
		arm    string
		source string
		want   []string
	}{
		"page":                  {func() { pagedProject(t) }, "model", "model", []string{page, recent3}},
		"page missing":          {func() { recentAnswer["observation"] = o1 }, "model", "observations", []string{page, recent3, list, create}},
		"page missing, raw":     {func() { recentAnswer[""] = o1 }, "model", "raw", []string{page, recent3, byUpdate(recent3), list, byUpdate(list), raw, create}},
		"page and list missing": {func() {}, "model", "empty", []string{page, recent3, byUpdate(recent3), list, byUpdate(list), raw, byUpdate(raw)}},
		"list":                  {func() { pagedProject(t) }, "recent", "observations", []string{list}},
		"list, raw":             {func() { recentAnswer[""] = o1 }, "recent", "raw", []string{list, byUpdate(list), raw}},
		"list, nothing to list": {func() {}, "recent", "empty", []string{list, byUpdate(list), raw, byUpdate(raw)}},
	} {
		for _, ab := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, A/B %v", name, ab), func(t *testing.T) {
				home := hookHome(t)
				recentHasEventTime.Store(true)
				c.setup()
				setRecall(t, home, fmt.Sprintf("briefing = %q\nbriefing_ab = %v", c.arm, ab))
				want := slices.Clone(c.want)
				slices.Sort(want)
				if got := requests(t, home, drawing(t, c.arm)); !slices.Equal(got, want) {
					t.Errorf("calls\n got %q\nwant %q", got, want)
				}
				marks := eventsOf(journalEvents(t, home), feedback.KindBriefing)
				if len(marks) != 1 || marks[0].Source != c.source {
					t.Errorf("briefing lines %+v, want one of source %s", marks, c.source)
				}
			})
		}
	}
}

// An excluded project gets the list whatever the draw: its session has no
// arm, so the comparison never counts it.
func TestAnExcludedProjectHasNoArm(t *testing.T) {
	home := hookHome(t)
	pagedProject(t)
	setRecall(t, home, "briefing_ab = true\n[privacy]\nexclude_paths = ["+testtool.TOMLStr(filepath.Join(home, "billing"))+"]")
	for _, arm := range []string{"model", "recent"} {
		if calls := requests(t, home, drawing(t, arm)); slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "mental-models") }) {
			t.Errorf("drawn %s: an excluded project's page was asked for: %q", arm, calls)
		}
	}
	marks := eventsOf(journalEvents(t, home), feedback.KindBriefing)
	if len(marks) != 2 || marks[0].Arm != "" || marks[1].Arm != "" {
		t.Errorf("briefing lines %+v, want two without an arm", marks)
	}
	if tel := telemetryText(t, home); !strings.Contains(tel, `"event":"briefing"`) || strings.Contains(tel, `"arm"`) {
		t.Errorf("briefing events %s", tel)
	}
}

// A briefing the server did not answer is not journaled: the session got
// none, so there is nothing to report at its end.
func TestAFailedBriefingIsNotJournaled(t *testing.T) {
	for _, arm := range []string{"model", "recent"} {
		home := hookHome(t)
		recentDown.Store(true)
		setRecall(t, home, "briefing_ab = true")
		sid := drawing(t, arm)
		startAndCalls(t, home, sid)
		if marks := eventsOf(journalEvents(t, home), feedback.KindBriefing); len(marks) != 0 {
			t.Errorf("arm %s, the server failing: briefing lines %+v", arm, marks)
		}
	}
}

// The tick's settle reports a session once (its settle line says so), so
// its outcome is emitted even when the fold or the export then fails.
func TestAFailedFoldOrExportStillEmitsTheBriefingOutcome(t *testing.T) {
	for reason, fail := range map[string]error{telemetry.FeedbackReasonLedgerFold: errors.New("disk full"), telemetry.FeedbackReasonLedgerExport: fmt.Errorf("%w: disk full", ledgerdb.ErrExport)} {
		home := hookHome(t)
		d := pathsOf(home)
		cfg, err := config.Load(d.ConfigFile(), d, home)
		if err != nil {
			t.Fatal(err)
		}
		old := settleBriefings
		t.Cleanup(func() { settleBriefings = old })
		settleBriefings = func(context.Context, ledgerdb.Options, feedback.Params, func() time.Time) (feedback.SettleResult, []feedback.BriefingOutcome, error) {
			return feedback.SettleResult{}, []feedback.BriefingOutcome{{Session: "s-out", Source: "observations"}}, fail
		}
		settleFeedback(d, home, cfg, telemetry.New(d.State, telemetry.Common{}))
		if tel := telemetryText(t, home); !strings.Contains(tel, `"briefing_outcome"`) || !strings.Contains(tel, `"s-out"`) || !strings.Contains(tel, reason) {
			t.Errorf("%s: telemetry %s", reason, tel)
		}
	}
}

// `feedback log --session` says what the briefing was: a page or a list,
// its arm, and what its In force kept.
func TestFeedbackLogNamesTheBriefing(t *testing.T) {
	home := hookHome(t)
	j := feedback.NewJournal(pathsOf(home).FeedbackDir(), feedback.Common{Session: "s-log-01", Project: "billing"})
	for _, e := range []feedback.Event{
		{Kind: feedback.KindBriefing, Source: "model", Arm: "model", InForce: feedback.InForceCut, Rules: 9},
		{Kind: feedback.KindBriefing, Source: "model", InForce: feedback.InForceKept, Rules: 1},
		{Kind: feedback.KindBriefing, Source: "observations", Arm: "recent"},
		{Kind: feedback.KindBriefing, Source: "raw"},
		{Kind: feedback.KindBriefing, Source: "empty", Arm: "model"},
	} {
		if err := j.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errOut := run(t, "feedback", "log", "--session", "s-log-01")
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		_, detail, _ := strings.Cut(l, feedback.KindBriefing)
		got = append(got, strings.TrimSpace(detail))
	}
	want := []string{"page, A/B arm model, In force cut (9 rules)", "page, In force kept (1 rule)", "list, A/B arm recent", "list (not consolidated yet)", "nothing to show, A/B arm model"}
	if !slices.Equal(got, want) {
		t.Errorf("details\n got %q\nwant %q", got, want)
	}
	_, out, _ = run(t, "feedback", "log", "--session", "s-log-01", "--json")
	for _, want := range []string{`"source": "model"`, `"arm": "recent"`, `"in_force": "cut"`, `"rules": 9`} {
		if !strings.Contains(out, want) {
			t.Errorf("--json without %s:\n%s", want, out)
		}
	}
}

// Decision 0100 §4: while the A/B may serve a session a page, the tick
// keeps and reconciles the pages as with "model"; the read side off
// drops them whatever the A/B.
func TestPagesAreKeptWhileTheABRuns(t *testing.T) {
	for _, c := range []struct {
		briefing string
		ab, read bool
		want     string
	}{{"recent", false, true, "recent"}, {"recent", true, true, "model"}, {"model", false, true, "model"}, {"model", true, false, "recent"}} {
		var cfg config.Config
		cfg.Recall.Briefing, cfg.Recall.BriefingAB, cfg.Components.Read = c.briefing, c.ab, c.read
		if got := briefingFor(cfg); got != c.want {
			t.Errorf("briefing %q, A/B %v, read %v: %q, want %q", c.briefing, c.ab, c.read, got, c.want)
		}
	}
}

// An outcome is filed under its own session's coding tool, not the
// tick's.
func TestTheBriefingOutcomeKeepsItsCodingTool(t *testing.T) {
	home := isolate(t)
	emitBriefingOutcomes(telemetry.New(pathsOf(home).State, telemetry.Common{}), []feedback.BriefingOutcome{{Session: "c1", Project: "billing", Client: "codex", Source: "observations"}})
	if tel := telemetryText(t, home); !strings.Contains(tel, `"client":"codex"`) || !strings.Contains(tel, `"session":"c1"`) {
		t.Errorf("outcome %s", tel)
	}
}

// A page whose In force is one line longer than the room left is clipped:
// cut, not kept; the same line when it fits is kept.
func TestAClippedRuleIsCut(t *testing.T) {
	h := &hookEnv{}
	for rule, want := range map[string]string{
		"- " + strings.Repeat("a rule that goes on ", 120): feedback.InForceCut,
		"- Pull requests are squash-merged.":               feedback.InForceKept,
	} {
		if a := h.assemblePage("## In force\n"+rule, "", nil); a.inForce != want || a.rules != 1 {
			t.Errorf("%d characters: %s, %d rules, want %s", len(rule), a.inForce, a.rules, want)
		}
	}
}
