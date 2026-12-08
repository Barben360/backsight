package cli

import (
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

// With the check off, or gh missing, no page is checked: nothing asked,
// nothing recorded, and the page says its open items are not checked.
func TestTickChecksNoPageWithoutTheCheck(t *testing.T) {
	for _, off := range []string{"off", "no gh"} {
		t.Run(off, func(t *testing.T) {
			home := hookHome(t)
			tickClock(t)
			learntOwners(t, home, "github.com/acme")
			id := briefingModelID("billing")
			mentalModels[id] = pageJSON(id, testPage)
			calls := fakeGitHubAPI(t, map[string]any{"repos/acme/billing/issues/5": ghMergedPR("2026-11-20T10:00:00Z")})
			if off == "off" {
				appendConfig(t, home, "[feedback]\nstates_check = \"off\"")
			} else {
				ghLookPath = func(string) (string, error) { return "", errGHNotFound }
			}
			run(t, "jobs", "tick")
			if _, ok := state.LoadBriefingCheck(pathsOf(home), id); ok || len(*calls) != 0 {
				t.Errorf("checked: calls %q", *calls)
			}
			if ctx := startBilling(t, home, "s1").Specific.Context; !strings.Contains(ctx, openPR5) || !slices.Contains(strings.Split(ctx, "\n"), "> Open items (not yet checked)") {
				t.Errorf("page:\n%s", ctx)
			}
		})
	}
}
