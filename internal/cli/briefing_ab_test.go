package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/stats"
	"github.com/Barben360/backsight/internal/telemetry"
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

// Decision 0100 §5: `stats briefing` reads the outcomes of the window per
// arm, with the comparison once both arms have sessions; --json gives the
// same figures; a view's flags are refused.
func TestStatsBriefingComparesTheArms(t *testing.T) {
	home := isolate(t)
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	old := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = old })
	dir := pathsOf(home).TelemetryDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var lines []string
	add := func(sess, arm string, used, page, credited bool, ts time.Time) {
		ids := "[]"
		if used {
			ids = `["o1"]`
		}
		lines = append(lines, fmt.Sprintf(`{"ts":%q,"event":"briefing_outcome","session":%q,"source":"observations","arm":%q,"page":%v,"page_credited":%v,"items":3,"used_ids":%s,"turns":4,"used":1,"first_searched":true,"in_force":"cut"}`,
			ts.Format(time.RFC3339Nano), sess, arm, page, credited, ids))
	}
	for i := range 20 {
		add(fmt.Sprintf("m%d", i), "model", i < 6, true, i < 2, at.Add(-time.Duration(i+1)*time.Hour))
		add(fmt.Sprintf("r%d", i), "recent", i < 2, false, false, at.Add(-time.Duration(i+1)*time.Hour))
	}
	add("too-old", "model", true, true, true, at.AddDate(0, 0, -29))
	if err := os.WriteFile(filepath.Join(dir, "events-2026-12.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run(t, "stats", "briefing")
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	for _, want := range []string{"page (model)", "list (recent)", "6 of 20 (30%)", "2 of 20 (10%)", "Page credited             2 of 20", "+20.0 points", "the page is not ahead by that"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "outside the A/B") {
		t.Errorf("an outside column without such a session:\n%s", out)
	}
	code, out, _ = run(t, "stats", "briefing", "--json")
	var env struct {
		Data stats.BriefingReport `json:"data"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &env) != nil || len(env.Data.Arms) != 2 || env.Data.Arms[0].Sessions != 20 || env.Data.Comparison == nil ||
		env.Data.Comparison.ModelAhead || env.Data.Comparison.Detectable < 0.2 {
		t.Errorf("--json %d:\n%s", code, out)
	}
	if code, out, _ = run(t, "stats", "briefing", "--days", "60"); code != 0 || !strings.Contains(out, "7 of 21") {
		t.Errorf("--days 60 (exit %d):\n%s", code, out)
	}
	for _, args := range [][]string{{"--project", "x"}, {"--client", "codex"}, {"--until", "2026-12-01"}, {"--days", "0"}, {"--days", "3", "--since", "2026-12-01"}, {"extra"}} {
		if code, _, _ := run(t, append([]string{"stats", "briefing"}, args...)...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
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
