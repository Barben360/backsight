package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/state"
)

// tickClock fixes the clock the tick reads; the returned pointer moves it.
func tickClock(t *testing.T) *time.Time {
	t.Helper()
	prev := now
	at := time.Now().UTC().Truncate(time.Second)
	now = func() time.Time { return at }
	t.Cleanup(func() { now = prev })
	return &at
}

func invalidations() []string {
	var out []string
	for _, c := range curation {
		if strings.Contains(c, `"state":"invalidated"`) {
			out = append(out, c)
		}
	}
	return out
}

func ghPaths(calls *[]string, prefix string) int {
	n := 0
	for _, c := range *calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// By default (retire mode, no states_check in config.toml) the tick
// retires the state memories GitHub contradicts, a pull request merged or
// a change released since, with GitHub's answer as the evidence,
// journaled with the check as the actor; it lists, never retires, one
// that also holds another kind; it records what it found; and a memory
// the user restored is never retired again.
func TestTickStatesCheckRetiresWhatGitHubContradicts(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	at := tickClock(t)
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"url1", "PR https://github.com/acme/tool/pull/187 is open and not merged.", "project:tool,kind:state"},
		[3]string{"rel1", "The fix from tool PR #364 is on main but not yet released.", "project:tool,kind:state"},
		[3]string{"open1", "Tool PR #190 is still open, awaiting the user's review.", "project:tool,kind:state"},
		[3]string{"mix1", "Tool issue #130 remains open: litellm caps filelock below 4.0.", "project:tool,kind:state,kind:pitfall"},
	)
	fakeGitHubAPI(t, map[string]any{
		"repos/acme/tool/issues/187":              ghMergedPR("2026-11-04T17:16:40Z"),
		"repos/acme/tool/issues/364":              ghMergedPR("2026-11-02T10:00:00Z"),
		"repos/acme/tool/pulls/364":               `{"merge_commit_sha":"aaa364"}`,
		"repos/acme/tool/releases/latest":         `{"tag_name":"v1.9.0","published_at":"2026-11-05T09:00:00Z"}`,
		"repos/acme/tool/compare/v1.9.0...aaa364": `{"status":"identical"}`,
		"repos/acme/tool/issues/190":              `{"state":"open","created_at":"2026-11-01T10:00:00Z","pull_request":{}}`,
		"repos/acme/tool/issues/130":              `{"state":"closed","created_at":"2026-11-01T10:00:00Z","closed_at":"2026-11-06T10:00:00Z"}`,
	})
	_, out, _ := run(t, "jobs", "tick", "--json")
	got := strings.Join(invalidations(), "\n")
	for _, want := range []string{
		`PATCH /v1/default/banks/claude-memory/memories/url1 {"reason":"outdated (backsight jobs tick): GitHub says acme/tool#187 merged 2026-11-04T17:16:40Z","state":"invalidated"}`,
		`PATCH /v1/default/banks/claude-memory/memories/rel1 {"reason":"outdated (backsight jobs tick): GitHub says acme/tool#364 released in v1.9.0 2026-11-05T09:00:00Z","state":"invalidated"}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s\nin:\n%s\n%s", want, got, out)
		}
	}
	if strings.Contains(got, "open1") || strings.Contains(got, "mix1") || len(invalidations()) != 2 {
		t.Errorf("retired what it must not:\n%s", got)
	}
	if !strings.Contains(out, `"states": "retired 2 state memories GitHub contradicts`) {
		t.Errorf("tick result:\n%s", out)
	}
	rec, ok := state.LoadStatesCheck(pathsOf(home))
	if !ok || rec.Mode != "retire" || rec.Status != "done" || !slices.Equal(rec.Retired, []string{"url1", "rel1"}) || len(rec.Review) != 1 || rec.Review[0].ID != "mix1" || rec.StillOpen != 1 {
		t.Fatalf("record %+v", rec)
	}
	var refs []string
	for _, it := range rec.Contradicted() {
		refs = append(refs, it.Ref+" "+it.State+" "+it.At.Format(time.RFC3339))
	}
	if want := []string{"acme/tool#187 merged 2026-11-04T17:16:40Z", "acme/tool#364 released 2026-11-05T09:00:00Z", "acme/tool#130 closed 2026-11-06T10:00:00Z"}; !slices.Equal(refs, want) {
		t.Errorf("contradicted %q, want %q", refs, want)
	}
	events, _, _, err := feedback.ReadAll(pathsOf(home).FeedbackDir())
	if err != nil || !slices.ContainsFunc(events, func(e feedback.Event) bool {
		return e.Kind == "forget" && e.Source == statesCheckActor && e.Kinds == stateKind && slices.Equal(e.IDs, []string{"url1", "rel1"})
	}) {
		t.Errorf("no forget journaled with the check as the actor: %v %+v", err, events)
	}
	if _, log, _ := run(t, "feedback", "log", "--id", "url1"); !strings.Contains(log, "retired by jobs tick, GitHub contradicting it") {
		t.Errorf("feedback log:\n%s", log)
	}
	if tel := telemetryText(t, home); !strings.Contains(tel, `"event":"states_check"`) || !strings.Contains(tel, `"retired":2`) || !strings.Contains(tel, `"outdated":2`) {
		t.Errorf("telemetry:\n%s", tel)
	}

	// The user restores url1; the next run, 6 hours on, leaves it.
	if code, out, _ := run(t, "forget", "--restore", "url1"); code != 0 {
		t.Fatalf("restore: %s", out)
	}
	curation = nil
	*at = at.Add(statesCheckEvery)
	run(t, "jobs", "tick")
	if got := invalidations(); len(got) != 1 || !strings.Contains(got[0], "rel1") {
		t.Errorf("after the restore: %q", got)
	}
	if rec, _ := state.LoadStatesCheck(pathsOf(home)); rec.Skipped[skipRestored] != 1 {
		t.Errorf("record after the restore %+v", rec)
	}
}

// states_check = "list", set in config.toml, checks and records but
// retires nothing, as when it was the default.
func TestTickStatesCheckListsOnlyWhenSetToList(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	appendConfig(t, home, "[feedback]\nstates_check = \"list\"")
	tickClock(t)
	learntOwners(t, home, "github.com/acme")
	stateFacts(t, [3]string{"url1", "PR https://github.com/acme/tool/pull/187 is open and not merged.", "project:tool,kind:state"})
	fakeGitHubAPI(t, map[string]any{"repos/acme/tool/issues/187": ghMergedPR("2026-11-04T17:16:40Z")})
	_, out, _ := run(t, "jobs", "tick", "--json")
	if len(curation) != 0 {
		t.Errorf("list mode wrote: %q", curation)
	}
	rec, ok := state.LoadStatesCheck(pathsOf(home))
	if !ok || rec.Mode != "list" || len(rec.Outdated) != 1 || rec.Outdated[0].ID != "url1" || len(rec.Retired) != 0 {
		t.Errorf("record %+v", rec)
	}
	if !strings.Contains(out, `"states": "1 state or plan memory GitHub contradicts, listed (backsight memory states)`) {
		t.Errorf("tick result:\n%s", out)
	}
	if d := pathsOf(home); !ownEntry(d, d.State, "states-check.json") {
		t.Error("uninstall would leave the record behind")
	}
}

// A memory the check cannot verify is never retired: GitHub not
// answering, an unknown repository, a bare ref with no owner, gh logged
// out (nothing checked), gh missing (nothing asked).
func TestTickStatesCheckNeverRetiresWhatItCannotVerify(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	appendConfig(t, home, "[feedback]\nstates_check = \"retire\"")
	at := tickClock(t)
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"err1", "Tool PR #1 is open and not merged.", "project:tool,kind:state"},
		[3]string{"unk1", "PR https://github.com/nobody/gone/pull/2 is open and not merged.", "project:tool,kind:state"},
		[3]string{"own1", "Mystery PR #3 is open and not merged.", "project:tool,kind:state"},
	)
	calls := fakeGitHubAPI(t, map[string]any{"repos/acme/tool/issues/1": errors.New("gh api: HTTP 502")})
	run(t, "jobs", "tick")
	if len(invalidations()) != 0 || ghPaths(calls, "repos/") == 0 {
		t.Fatalf("retired on doubt: %q (asked %v)", curation, *calls)
	}
	if rec, _ := state.LoadStatesCheck(pathsOf(home)); rec.Status != "done" || len(rec.Outdated) != 0 || rec.Skipped[skipGitHubError] != 1 || rec.Skipped[skipNotFound] != 1 || rec.Skipped[skipUnknownName] != 1 {
		t.Errorf("record %+v", rec)
	}

	// gh logged out: the run stops, nothing retired, recorded for doctor
	*at = at.Add(statesCheckEvery)
	fakeGitHubAPI(t, map[string]any{"repos/acme/tool/issues/1": errGHAuth, "repos/nobody/gone/issues/2": errGHAuth})
	run(t, "jobs", "tick")
	if rec, _ := state.LoadStatesCheck(pathsOf(home)); len(invalidations()) != 0 || rec.Status != "gh_logged_out" {
		t.Errorf("logged out: %q %+v", curation, rec)
	}

	// gh missing: nothing asked, recorded for doctor
	*at = at.Add(statesCheckEvery)
	calls = fakeGitHubAPI(t, nil)
	ghLookPath = func(string) (string, error) { return "", errors.New("not found") }
	run(t, "jobs", "tick")
	if rec, _ := state.LoadStatesCheck(pathsOf(home)); len(*calls) != 0 || rec.Status != "no_gh" {
		t.Errorf("no gh: %v %+v", *calls, rec)
	}
}

// A run that finds more than it may retire retires none, and doctor names
// the command that lets the user review and retire them.
func TestTickStatesCheckOverTheCapRetiresNone(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	appendConfig(t, home, "[feedback]\nstates_check = \"retire\"")
	tickClock(t)
	learntOwners(t, home, "github.com/acme")
	var facts [][3]string
	answers := map[string]any{}
	for i := 1; i <= statesRetireCap+1; i++ {
		facts = append(facts, [3]string{fmt.Sprintf("f%d", i), fmt.Sprintf("Tool PR #%d is open and not merged.", 100+i), "project:tool,kind:state"})
		answers[fmt.Sprintf("repos/acme/tool/issues/%d", 100+i)] = ghMergedPR("2026-11-04T17:16:40Z")
	}
	stateFacts(t, facts...)
	fakeGitHubAPI(t, answers)
	_, out, _ := run(t, "jobs", "tick", "--json")
	if len(invalidations()) != 0 {
		t.Fatalf("over the cap retired %d", len(invalidations()))
	}
	rec, _ := state.LoadStatesCheck(pathsOf(home))
	if !rec.OverCap || rec.Status != "over_cap" || len(rec.Outdated) != statesRetireCap+1 || len(rec.Retired) != 0 {
		t.Errorf("record %+v", rec)
	}
	if !strings.Contains(out, "backsight memory states --retire") {
		t.Errorf("tick result:\n%s", out)
	}
	_, doc, _ := run(t, "doctor", "--json")
	if !strings.Contains(doc, `"id": "states-check"`) || !strings.Contains(doc, "backsight memory states --retire") {
		t.Errorf("doctor:\n%s", doc)
	}
}

// A retirement the server refuses part way leaves the run partial: the
// record says so with what failed, the tick's line and doctor say how
// many were retired of how many, and the ones retired are journaled.
func TestTickStatesCheckPartialRetirementIsNotHealthy(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	appendConfig(t, home, "[feedback]\nstates_check = \"retire\"")
	at := tickClock(t)
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"f1", "Tool PR #101 is open and not merged.", "project:tool,kind:state"},
		[3]string{"f2", "Tool PR #102 is open and not merged.", "project:tool,kind:state"},
		[3]string{"f3", "Tool PR #103 is open and not merged.", "project:tool,kind:state"},
	)
	fakeGitHubAPI(t, map[string]any{
		"repos/acme/tool/issues/101": ghMergedPR("2026-11-04T17:16:40Z"),
		"repos/acme/tool/issues/102": ghMergedPR("2026-11-04T17:16:40Z"),
		"repos/acme/tool/issues/103": ghMergedPR("2026-11-04T17:16:40Z"),
	})
	memoryStatus["PATCH f2"] = 503
	_, out, _ := run(t, "jobs", "tick", "--json")
	rec, _ := state.LoadStatesCheck(pathsOf(home))
	if rec.Status != "partial" || !slices.Equal(rec.Retired, []string{"f1"}) || !strings.Contains(rec.Error, "retired 1 of 3") {
		t.Fatalf("record %+v", rec)
	}
	if !strings.Contains(out, "retired 1 of 3 state memories GitHub contradicts") {
		t.Errorf("tick result:\n%s", out)
	}
	_, doc, _ := run(t, "doctor", "--json")
	i := strings.Index(doc, `"id": "states-check"`)
	if i < 0 || !strings.Contains(doc[i:min(len(doc), i+600)], `"status": "warn"`) || !strings.Contains(doc[i:min(len(doc), i+600)], "retired 1 of 3") {
		t.Errorf("doctor must warn on a partial run:\n%s", doc)
	}
	events, _, _, err := feedback.ReadAll(pathsOf(home).FeedbackDir())
	if err != nil || !slices.ContainsFunc(events, func(e feedback.Event) bool { return e.Kind == "forget" && slices.Equal(e.IDs, []string{"f1"}) }) {
		t.Errorf("the retired one is not journaled: %v %+v", err, events)
	}

	// None retired at all: still partial, never "listed".
	memoryStatus["PATCH f1"], memoryStatus["PATCH f3"] = 503, 503
	*at = at.Add(statesCheckEvery)
	_, out, _ = run(t, "jobs", "tick", "--json")
	if rec, _ := state.LoadStatesCheck(pathsOf(home)); rec.Status != "partial" || len(rec.Retired) != 0 || !strings.Contains(rec.Error, "retired 0 of 3") {
		t.Errorf("record with none retired %+v", rec)
	}
	if !strings.Contains(out, "retired 0 of 3 state memories GitHub contradicts") || strings.Contains(out, "listed (backsight memory states)") {
		t.Errorf("tick result with none retired:\n%s", out)
	}
}

// The check runs at most every 6 hours, and at the first tick after a
// briefing page refreshed; off, it asks GitHub nothing.
func TestTickStatesCheckRunsEverySixHoursAndAfterABriefingRefresh(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	at := tickClock(t)
	learntOwners(t, home, "github.com/acme")
	stateFacts(t, [3]string{"o1", "Tool PR #190 is still open.", "project:tool,kind:state"})
	calls := fakeGitHubAPI(t, map[string]any{"repos/acme/tool/issues/190": `{"state":"open","created_at":"2026-11-01T10:00:00Z"}`})
	asked := func() int { return ghPaths(calls, "repos/acme/tool/issues/190") }
	run(t, "jobs", "tick")
	if asked() != 1 {
		t.Fatalf("first tick asked %d", asked())
	}
	*at = at.Add(time.Hour)
	run(t, "jobs", "tick")
	if asked() != 1 {
		t.Errorf("a tick within 6 hours ran again: %d", asked())
	}
	// a briefing page refreshed since the last run
	page := briefingModelID("tool")
	mentalModels[page] = `{"id":"` + page + `","content":"x","tags":["project:tool"],"last_refreshed_at":"` + at.Add(-time.Minute).Format(time.RFC3339Nano) + `"}`
	*at = at.Add(15 * time.Minute)
	run(t, "jobs", "tick")
	if asked() != 2 {
		t.Errorf("the tick after a briefing refresh did not run: %d", asked())
	}
	*at = at.Add(15 * time.Minute)
	run(t, "jobs", "tick")
	if asked() != 2 {
		t.Errorf("the same refresh ran it twice: %d", asked())
	}
	*at = at.Add(statesCheckEvery)
	run(t, "jobs", "tick")
	if asked() != 3 {
		t.Errorf("6 hours on, no run: %d", asked())
	}
	appendConfig(t, home, "[feedback]\nstates_check = \"off\"")
	*at = at.Add(statesCheckEvery)
	run(t, "jobs", "tick")
	if asked() != 3 {
		t.Errorf("off asked GitHub: %d", asked())
	}
}

// jobs tick retires state memories only: a plan-only memory GitHub
// settled is listed (record, tick line, doctor) and left live, until plans
// are hand-checked too (issue 368); memory states --retire, which the
// user runs after reading the list, still retires it, journaled as a plan.
func TestTickStatesCheckListsASettledPlanWithoutRetiringIt(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	appendConfig(t, home, "[feedback]\nstates_check = \"retire\"")
	tickClock(t)
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"plan1", "Plan (2026-11-02): merge tool PR #187 once the review passes.", "project:tool,kind:plan"},
		[3]string{"plan2", "Plan (2026-11-02): rewrite the tool docs index.", "project:tool,kind:plan"},
		[3]string{"state1", "Tool PR #188 is open and not merged.", "project:tool,kind:state"},
	)
	fakeGitHubAPI(t, map[string]any{
		"repos/acme/tool/issues/187": ghMergedPR("2026-11-04T17:16:40Z"),
		"repos/acme/tool/issues/188": ghMergedPR("2026-11-04T17:16:40Z"),
	})
	_, out, _ := run(t, "jobs", "tick", "--json")
	if got := invalidations(); len(got) != 1 || !strings.Contains(got[0], "memories/state1") {
		t.Fatalf("the tick must retire the state only: %q", got)
	}
	rec, ok := state.LoadStatesCheck(pathsOf(home))
	if !ok || rec.Status != "done" || len(rec.Outdated) != 2 || !slices.Equal(rec.Retired, []string{"state1"}) || rec.ListedPlans() != 1 || rec.Read != 3 || rec.Checked != 2 {
		t.Fatalf("record %+v", rec)
	}
	if !slices.ContainsFunc(rec.Outdated, func(f state.StatesFact) bool { return f.ID == "plan1" && f.Kind == planKind }) {
		t.Errorf("the plan is not listed: %+v", rec.Outdated)
	}
	if !strings.Contains(out, `"states": "retired 1 state memory GitHub contradicts`) || !strings.Contains(out, "1 plan memory GitHub says is done: listed, never retired automatically") {
		t.Errorf("tick result:\n%s", out)
	}
	events, _, _, err := feedback.ReadAll(pathsOf(home).FeedbackDir())
	if err != nil || slices.ContainsFunc(events, func(e feedback.Event) bool { return e.Kind == "forget" && e.Kinds == planKind }) {
		t.Errorf("a plan retirement journaled by the tick: %v %+v", err, events)
	}
	_, doc, _ := run(t, "doctor", "--json")
	if i := strings.Index(doc, `"id": "states-check"`); i < 0 || !strings.Contains(doc[i:min(len(doc), i+800)], "1 plan memory GitHub says is done") {
		t.Errorf("doctor does not name the listed plan:\n%s", doc)
	}

	// the user, having read the list, retires it by hand
	curation = nil
	if code, out, _ := run(t, "memory", "states", "--retire"); code != 0 {
		t.Fatalf("memory states --retire: %s", out)
	}
	// (the fake server keeps state1 live, so the command retires it again)
	if got := strings.Join(invalidations(), "\n"); !strings.Contains(got, "memories/plan1") {
		t.Fatalf("memory states --retire must retire the plan: %q", got)
	}
	events, _, _, err = feedback.ReadAll(pathsOf(home).FeedbackDir())
	if err != nil || !slices.ContainsFunc(events, func(e feedback.Event) bool {
		return e.Kind == "forget" && e.Source == "" && e.Kinds == planKind && slices.Equal(e.IDs, []string{"plan1"})
	}) {
		t.Errorf("no forget journaled as a plan: %v %+v", err, events)
	}
}

// The cap counts what the tick may retire: 20 state memories and a plan
// GitHub settled retire the 20, the plan listed.
func TestTickStatesCheckCapCountsStatesOnly(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	tickClock(t)
	learntOwners(t, home, "github.com/acme")
	facts := [][3]string{{"plan1", "Plan (2026-11-02): merge tool PR #100 once the review passes.", "project:tool,kind:plan"}}
	answers := map[string]any{"repos/acme/tool/issues/100": ghMergedPR("2026-11-04T17:16:40Z")}
	for i := 1; i <= statesRetireCap; i++ {
		facts = append(facts, [3]string{fmt.Sprintf("f%d", i), fmt.Sprintf("Tool PR #%d is open and not merged.", 100+i), "project:tool,kind:state"})
		answers[fmt.Sprintf("repos/acme/tool/issues/%d", 100+i)] = ghMergedPR("2026-11-04T17:16:40Z")
	}
	stateFacts(t, facts...)
	fakeGitHubAPI(t, answers)
	run(t, "jobs", "tick")
	rec, _ := state.LoadStatesCheck(pathsOf(home))
	if rec.OverCap || len(rec.Retired) != statesRetireCap || slices.Contains(rec.Retired, "plan1") || len(invalidations()) != statesRetireCap {
		t.Errorf("record %+v, %d retired", rec, len(invalidations()))
	}
}
