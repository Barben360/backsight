package cli

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/state"
)

// The memory says PR 5 is open and, later, that it was merged; the page
// writer still lists it under Open items. The tick checks the page's
// open items against GitHub (each item once per run, the state memories
// included) and records the page's verdicts; the next session's page has
// no PR 5. A line naming an item still open stays, as does a line naming
// nothing checkable or an item GitHub did not answer for.
func TestTickDropsAnOpenItemGitHubSaysMerged(t *testing.T) {
	home := hookHome(t)
	at := tickClock(t)
	learntOwners(t, home, "github.com/acme")
	id := briefingModelID("billing")
	refreshed := at.Add(-2 * time.Hour).Format("2006-01-02T15:04:05.000000+00:00")
	openPR9 := "- PR https://github.com/acme/billing/pull/9 needs a rebase (raised 2026-11-04)"
	mentalModels[id] = pageAt(id, strings.Replace(testPage, openNoRef, openNoRef+"\n"+openPR9, 1), refreshed)
	stateFacts(t, [3]string{"s5", "Billing PR #5 is still open, awaiting the user's review.", "project:billing,kind:state"})
	calls := fakeGitHubAPI(t, map[string]any{
		"repos/acme/billing/issues/5": ghMergedPR("2026-11-20T10:00:00Z"),
		"repos/acme/billing/issues/7": `{"state":"closed","created_at":"2026-11-01T10:00:00Z","closed_at":"2026-11-21T10:00:00Z"}`,
		"repos/acme/billing/issues/8": `{"state":"open","created_at":"2026-11-01T10:00:00Z","pull_request":{}}`,
		"repos/acme/billing/issues/9": errGitHub502,
	})
	if code, out, errOut := run(t, "jobs", "tick"); code != 0 {
		t.Fatalf("tick %d\n%s\n%s", code, out, errOut)
	}
	if n := ghPaths(calls, "repos/acme/billing/issues/5"); n != 1 {
		t.Errorf("PR 5 asked %d times in one run", n)
	}
	rec, ok := state.LoadBriefingCheck(pathsOf(home), id)
	if !ok || rec.RefreshedAt != refreshed || !rec.At.Equal(*at) || rec.Lines != 4 || rec.Checked != 3 || rec.StillOpen != 1 || rec.Skipped[skipGitHubError] != 1 ||
		len(rec.Contradicted) != 1 || rec.Contradicted[0].Line != state.BriefingLineKey(openPR5) ||
		len(rec.Contradicted[0].Items) != 1 || rec.Contradicted[0].Items[0].Ref != "acme/billing#5" || rec.Contradicted[0].Items[0].State != "merged" {
		t.Fatalf("record %+v (ok %v)", rec, ok)
	}
	if tel := telemetryText(t, home); !strings.Contains(tel, `"open_items":4`) || !strings.Contains(tel, `"open_items_checked":3`) || !strings.Contains(tel, `"open_items_contradicted":1`) {
		t.Errorf("telemetry:\n%s", tel)
	}

	ctx := startBilling(t, home, "s1").Specific.Context
	if strings.Contains(ctx, "PR #5") || !strings.Contains(ctx, "Open items (checked "+at.Local().Format("2006-01-02")+"; 1 closed since, dropped)") ||
		!strings.Contains(ctx, openIssue7) || !strings.Contains(ctx, openNoRef) || !strings.Contains(ctx, openPR9) {
		t.Errorf("page after the check:\n%s", ctx)
	}
}

// The pages keep their share of the step's budget: a check of the
// memories that spends its own (GitHub hangs on the memory's PR until the
// share ends) still leaves the pages checked, and the PR it could not get
// is asked again for the page rather than read from the run's cache.
func TestTickPagesKeepTheirShareOfTheBudget(t *testing.T) {
	home := hookHome(t)
	at := tickClock(t)
	learntOwners(t, home, "github.com/acme")
	old := briefingCheckShare
	briefingCheckShare = statesCheckBudget // the memories' share is spent from the start
	t.Cleanup(func() { briefingCheckShare = old })
	id := briefingModelID("billing")
	mentalModels[id] = pageAt(id, testPage, at.Add(-2*time.Hour).Format("2006-01-02T15:04:05.000000+00:00"))
	stateFacts(t, [3]string{"s5", "Billing PR #5 is still open, awaiting the user's review.", "project:billing,kind:state"})
	asked := 0
	fakeGitHubAPI(t, map[string]any{"repos/acme/billing/issues/5": func(ctx context.Context) ([]byte, error) {
		if asked++; asked == 1 { // the memory's ask: until its share ends
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []byte(ghMergedPR("2026-11-20T10:00:00Z")), nil
	}})
	if code, out, errOut := run(t, "jobs", "tick"); code != 0 {
		t.Fatalf("tick %d\n%s\n%s", code, out, errOut)
	}
	if rec, _ := state.LoadStatesCheck(pathsOf(home)); rec.Status != "done" || rec.Skipped[skipGitHubError] != 1 || rec.BriefingError != "" {
		t.Errorf("states record %+v", rec)
	}
	rec, ok := state.LoadBriefingCheck(pathsOf(home), id)
	if !ok || len(rec.Contradicted) != 1 || rec.Contradicted[0].Line != state.BriefingLineKey(openPR5) {
		t.Fatalf("page record %+v (ok %v), PR 5 asked %d times", rec, ok, asked)
	}
	if ctx := startBilling(t, home, "s1").Specific.Context; strings.Contains(ctx, "PR #5") || !strings.Contains(ctx, "1 closed since, dropped") {
		t.Errorf("page after the check:\n%s", ctx)
	}
}

// A listing of the pages that fails is recorded on the run, not passed
// over as a clean run: the memories' verdicts stand, the page has no
// verdict and reads as not yet checked.
func TestTickRecordsAFailedPageListing(t *testing.T) {
	home := hookHome(t)
	at := tickClock(t)
	learntOwners(t, home, "github.com/acme")
	id := briefingModelID("billing")
	mentalModels[id] = pageAt(id, testPage, at.Add(-2*time.Hour).Format("2006-01-02T15:04:05.000000+00:00"))
	stateFacts(t, [3]string{"s5", "Billing PR #5 is still open, awaiting the user's review.", "project:billing,kind:state"})
	fakeGitHubAPI(t, map[string]any{"repos/acme/billing/issues/5": ghMergedPR("2026-11-20T10:00:00Z")})
	mentalListStatus.Store(http.StatusInternalServerError)
	run(t, "jobs", "tick")
	rec, _ := state.LoadStatesCheck(pathsOf(home))
	if !strings.Contains(rec.BriefingError, "listing the briefing pages") || len(rec.Outdated) != 1 {
		t.Errorf("states record %+v", rec)
	}
	if _, ok := state.LoadBriefingCheck(pathsOf(home), id); ok {
		t.Error("a page recorded without its listing")
	}
	if tel := telemetryText(t, home); !strings.Contains(tel, `"briefing_failed":true`) {
		t.Errorf("telemetry:\n%s", tel)
	}
	mentalListStatus.Store(0)
	if ctx := startBilling(t, home, "s1").Specific.Context; !strings.Contains(ctx, "> Open items (not yet checked)") {
		t.Errorf("page:\n%s", ctx)
	}
}

// errGitHub502 is a GitHub answer that is no answer (a server error).
var errGitHub502 = errGitHubDown{}

type errGitHubDown struct{}

func (errGitHubDown) Error() string { return "gh api: HTTP 502" }

// The page refreshed: until the next run its open items read as not yet
// checked; the first tick after the refresh checks it again, before the
// six hours are up. A page the server no longer has loses its record.
func TestTickChecksAPageAgainAfterItRefreshed(t *testing.T) {
	home := hookHome(t)
	at := tickClock(t)
	learntOwners(t, home, "github.com/acme")
	id := briefingModelID("billing")
	first := at.Add(-2 * time.Hour).Format("2006-01-02T15:04:05.000000+00:00")
	mentalModels[id] = pageAt(id, testPage, first)
	fakeGitHubAPI(t, map[string]any{"repos/acme/billing/issues/5": ghMergedPR("2026-11-20T10:00:00Z")})
	run(t, "jobs", "tick")
	if rec, ok := state.LoadBriefingCheck(pathsOf(home), id); !ok || rec.RefreshedAt != first {
		t.Fatalf("first run %+v", rec)
	}

	*at = at.Add(10 * time.Minute)
	second := at.Add(-time.Minute).Format("2006-01-02T15:04:05.000000+00:00")
	mentalModels[id] = pageAt(id, testPage, second)
	if ctx := startBilling(t, home, "s1").Specific.Context; !strings.Contains(ctx, "Open items (not yet checked)") || !strings.Contains(ctx, openPR5) {
		t.Errorf("refreshed, not yet checked:\n%s", ctx)
	}
	run(t, "jobs", "tick")
	if rec, ok := state.LoadBriefingCheck(pathsOf(home), id); !ok || rec.RefreshedAt != second || !rec.At.Equal(*at) || len(rec.Contradicted) != 1 {
		t.Errorf("after the refresh %+v", rec)
	}

	delete(mentalModels, id)
	*at = at.Add(statesCheckEvery)
	run(t, "jobs", "tick")
	if _, ok := state.LoadBriefingCheck(pathsOf(home), id); ok {
		t.Error("a deleted page kept its record")
	}
}

// With the check off, or gh missing or logged out, no page is checked:
// nothing recorded (nothing asked but the call that found gh logged out),
// and the page's open items come under the plain heading, since no check
// is coming to tell them apart.
func TestTickChecksNoPageWithoutTheCheck(t *testing.T) {
	for _, off := range []string{"off", "no gh", "logged out"} {
		t.Run(off, func(t *testing.T) {
			home := hookHome(t)
			tickClock(t)
			learntOwners(t, home, "github.com/acme")
			id := briefingModelID("billing")
			mentalModels[id] = pageJSON(id, testPage)
			answer := any(ghMergedPR("2026-11-20T10:00:00Z"))
			if off == "logged out" {
				answer = errGHAuth
			}
			calls := fakeGitHubAPI(t, map[string]any{"repos/acme/billing/issues/5": answer})
			switch off {
			case "off":
				appendConfig(t, home, "[feedback]\nstates_check = \"off\"")
			case "no gh":
				ghLookPath = func(string) (string, error) { return "", errGHNotFound }
			}
			run(t, "jobs", "tick")
			if _, ok := state.LoadBriefingCheck(pathsOf(home), id); ok || (off != "logged out" && len(*calls) != 0) {
				t.Errorf("checked: calls %q", *calls)
			}
			lines := strings.Split(startBilling(t, home, "s1").Specific.Context, "\n")
			if !slices.Contains(lines, "> "+openPR5) || !slices.Contains(lines, "> Open items") {
				t.Errorf("page:\n%s", strings.Join(lines, "\n"))
			}
		})
	}
}

// In open items a version tag is an item only when the line speaks of it
// as a release: the issue's own line (the release named the sentence
// before, the tag after a word that names no project) is dropped once
// GitHub has the release published, as is "release vX is pending"; a tag
// cited as context ("a regression since v1.8.0") is no item, and the line
// stays without GitHub being asked about it. A release GitHub does not
// have keeps its line.
func TestTickOpenItemTagsNeedAReleaseClaim(t *testing.T) {
	home := hookHome(t)
	at := tickClock(t)
	learntOwners(t, home, "github.com/acme")
	id := briefingModelID("billing")
	verify := "- Verify the latest release. Records show v0.1.30-m7 (raised 2026-10-20)"
	since := "- The export regression since v1.8.0 is still unfixed (raised 2026-11-05)"
	pending := "- Release v1.9.0 is pending (raised 2026-11-06)"
	unknown := "- Release v2.0.0 is pending (raised 2026-11-07)"
	mentalModels[id] = pageAt(id, "## Open items\n"+strings.Join([]string{verify, since, pending, unknown}, "\n")+"\n## In force\n"+inForceRule,
		at.Add(-time.Hour).Format("2006-01-02T15:04:05.000000+00:00"))
	calls := fakeGitHubAPI(t, map[string]any{
		"repos/acme/billing/releases/tags/v0.1.30-m7": `{"tag_name":"v0.1.30-m7","published_at":"2026-10-21T09:00:00Z","draft":false}`,
		"repos/acme/billing/releases/tags/v1.8.0":     `{"tag_name":"v1.8.0","published_at":"2026-11-01T09:00:00Z","draft":false}`,
		"repos/acme/billing/releases/tags/v1.9.0":     `{"tag_name":"v1.9.0","published_at":"2026-11-23T09:00:00Z","draft":false}`,
	})
	run(t, "jobs", "tick")
	rec, ok := state.LoadBriefingCheck(pathsOf(home), id)
	var dropped []string
	for _, l := range rec.Contradicted {
		dropped = append(dropped, l.Line)
	}
	if !ok || rec.Checked != 3 || rec.Skipped[skipNotFound] != 1 || !slices.Equal(dropped, []string{state.BriefingLineKey(verify), state.BriefingLineKey(pending)}) {
		t.Errorf("record %+v, ok %v", rec, ok)
	}
	if slices.Contains(*calls, "repos/acme/billing/releases/tags/v1.8.0") {
		t.Errorf("a tag cited as context was asked: %q", *calls)
	}
	ctx := startBilling(t, home, "s1").Specific.Context
	if strings.Contains(ctx, "v0.1.30-m7") || strings.Contains(ctx, "v1.9.0") || !strings.Contains(ctx, since) || !strings.Contains(ctx, unknown) {
		t.Errorf("page:\n%s", ctx)
	}
}

// Issue 368: an open-item line that also mentions an item still open, in a
// list or as a bare "#7", stays on the page though the pull request it
// names is merged.
func TestTickKeepsALineThatMentionsAnOpenItem(t *testing.T) {
	home := hookHome(t)
	at := tickClock(t)
	learntOwners(t, home, "github.com/acme")
	id := briefingModelID("billing")
	kept := "- After PR #5, the last step of #7 is to do (raised 2026-11-05)"
	dropped := "- PR #5 for #8 awaits a review (raised 2026-11-05)"
	mentalModels[id] = pageAt(id, "## Open items\n"+kept+"\n"+dropped+"\n## In force\n"+inForceRule,
		at.Add(-time.Hour).Format("2006-01-02T15:04:05.000000+00:00"))
	fakeGitHubAPI(t, map[string]any{
		"repos/acme/billing/issues/5": ghMergedPR("2026-11-20T10:00:00Z"),
		"repos/acme/billing/issues/7": `{"state":"open","created_at":"2026-11-01T10:00:00Z"}`,
		"repos/acme/billing/issues/8": `{"state":"closed","created_at":"2026-11-01T10:00:00Z","closed_at":"2026-11-21T10:00:00Z"}`,
	})
	run(t, "jobs", "tick")
	rec, ok := state.LoadBriefingCheck(pathsOf(home), id)
	if !ok || rec.StillOpen != 1 || len(rec.Contradicted) != 1 || rec.Contradicted[0].Line != state.BriefingLineKey(dropped) {
		t.Errorf("record %+v, ok %v", rec, ok)
	}
	if ctx := startBilling(t, home, "s1").Specific.Context; !strings.Contains(ctx, kept) || strings.Contains(ctx, dropped) {
		t.Errorf("page:\n%s", ctx)
	}
}
