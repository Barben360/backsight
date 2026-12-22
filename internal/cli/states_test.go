package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/output"
)

// fakeGitHub answers ghIssue from items ("owner/repo#n" → item or error;
// absent: not found) and records every call.
func fakeGitHub(t *testing.T, items map[string]any) *[]string {
	t.Helper()
	var calls []string
	oldIssue, oldLook := ghIssue, ghLookPath
	ghLookPath = func(string) (string, error) { return "/usr/bin/gh", nil }
	ghIssue = func(_ context.Context, owner, repo string, n int) (ghItem, error) {
		key := owner + "/" + repo + "#" + itoa(n)
		calls = append(calls, key)
		switch v := items[key].(type) {
		case ghItem:
			return v, nil
		case error:
			return ghItem{}, v
		}
		return ghItem{}, errGHNotFound
	}
	t.Cleanup(func() { ghIssue, ghLookPath = oldIssue, oldLook })
	return &calls
}

func merged(at string) ghItem {
	ts, _ := time.Parse(time.RFC3339, at)
	it := ghItem{State: "closed", ClosedAt: ts}
	it.PullRequest = &struct {
		MergedAt *time.Time `json:"merged_at"`
	}{&ts}
	return it
}

// stateFacts puts facts on the fake server, listed as world facts and
// known to it for curation: id → text, tags.
func stateFacts(t *testing.T, facts ...[3]string) {
	t.Helper()
	var items []string
	for _, f := range facts {
		tags, _ := json.Marshal(strings.Split(f[2], ","))
		text, _ := json.Marshal(f[1])
		item := `{"id":"` + f[0] + `","text":` + string(text) + `,"fact_type":"world","type":"world","tags":` + string(tags) + `,"document_id":"doc-` + f[0] + `"}`
		items = append(items, item)
		memories[f[0]] = item
		for _, tg := range strings.Split(f[2], ",") {
			if p, ok := strings.CutPrefix(tg, "project:"); ok {
				projectEntities[p] = "[]"
			}
		}
	}
	listAnswer["world"] = "[" + strings.Join(items, ",") + "]"
	t.Cleanup(func() { listAnswer["world"] = "" })
}

// learntOwners writes the owners this machine learnt from its sessions.
func learntOwners(t *testing.T, home string, owners ...string) {
	t.Helper()
	dir := pathsOf(home).AttributionDir()
	_ = os.MkdirAll(dir, 0o700)
	raw, _ := json.Marshal(owners)
	if err := os.WriteFile(filepath.Join(dir, "owners.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func statesJSON(t *testing.T, args ...string) (int, statesResult, string) {
	t.Helper()
	code, out, errOut := run(t, append(append([]string{"memory", "states"}, args...), "--json")...)
	var env struct {
		Data statesResult `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	return code, env.Data, out + errOut
}

func outdatedIDs(r statesResult) []string {
	var ids []string
	for _, f := range r.Outdated {
		ids = append(ids, f.ID)
	}
	return ids
}

func TestMemoryStatesListsWhatGitHubContradictsAndChangesNothing(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/Acme")
	stateFacts(t,
		[3]string{"url1", "Tool PR #187 (https://github.com/acme/tool/pull/187) is open and not merged.", "project:tool,kind:state"},
		[3]string{"bare1", "The branch for tool PR #189 is kept open and nothing has been merged.", "project:tool,kind:state"},
		[3]string{"open1", "Tool PR #190 is still open, awaiting the user's review.", "project:tool,kind:state"},
		[3]string{"done1", "Tool PR #176 was not yet merged as of 2026-11-03. It was later squash-merged as 719f94d.", "project:tool,kind:state"},
		[3]string{"dec1", "Tool PR #191 is open and not merged.", "project:tool,kind:decision"},
		[3]string{"plain1", "Tool PR #192 was merged into main.", "project:tool,kind:state"},
	)
	calls := fakeGitHub(t, map[string]any{
		"acme/tool#187": merged("2026-11-04T17:16:40Z"),
		"acme/tool#189": merged("2026-11-04T17:38:49Z"),
		"acme/tool#190": ghItem{State: "open"},
		"acme/tool#191": merged("2026-11-04T17:38:49Z"),
	})
	code, res, out := statesJSON(t)
	if code != output.OK {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if got := outdatedIDs(res); !slices.Equal(got, []string{"url1", "bare1"}) {
		t.Fatalf("outdated %v, want url1 and bare1\n%s", got, out)
	}
	if res.Read != 5 || res.Checked != 4 || res.StillOpen != 1 || res.Skipped[skipSaysDone] != 1 {
		t.Errorf("counts: %+v", res)
	}
	if f := res.Outdated[1]; f.Refs[0].Ref != "acme/tool#189" || f.Refs[0].State != "merged" || f.Command != "backsight forget bare1" {
		t.Errorf("bare ref: %+v", f)
	}
	if slices.Contains(*calls, "acme/tool#191") || slices.Contains(*calls, "acme/tool#176") {
		t.Errorf("checked a fact it must not: %v", *calls)
	}
	if len(curation) != 0 {
		t.Errorf("without --retire nothing is written: %q", curation)
	}
	// the text names each one with its command and the way to retire them
	_, text, _ := run(t, "memory", "states")
	if !strings.Contains(text, "acme/tool#189 merged 2026-11-04") || !strings.Contains(text, "backsight forget bare1") ||
		!strings.Contains(text, "backsight memory states --retire") || !strings.Contains(text, "Read "+itoa(res.Read)+" state and plan memories;") {
		t.Errorf("text:\n%s", text)
	}
}

func TestMemoryStatesRetireInvalidatesWithGitHubsAnswerAsEvidence(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"url1", "PR https://github.com/acme/tool/pull/187 is open and not merged.", "project:tool,kind:state"},
		[3]string{"open1", "Tool PR #190 is still open.", "project:tool,kind:state"},
	)
	fakeGitHub(t, map[string]any{"acme/tool#187": merged("2026-11-04T17:16:40Z"), "acme/tool#190": ghItem{State: "open"}})
	code, res, out := statesJSON(t, "--retire")
	if code != output.OK || !slices.Equal(res.Retired, []string{"url1"}) {
		t.Fatalf("exit %d %+v\n%s", code, res, out)
	}
	got := strings.Join(curation, "\n")
	want := `PATCH /v1/default/banks/claude-memory/memories/url1 {"reason":"outdated (backsight memory states): GitHub says acme/tool#187 merged 2026-11-04T17:16:40Z","state":"invalidated"}`
	if !strings.Contains(got, want) || strings.Contains(got, "open1") {
		t.Errorf("calls:\n%s\nwant:\n%s", got, want)
	}
	// The retirement record keeps the memory's kind: the check retires
	// state-only facts alone.
	if ev := eventsOf(journalEvents(t, home), "forget"); len(ev) != 1 || !slices.Equal(ev[0].IDs, []string{"url1"}) || ev[0].Kinds != "state" {
		t.Errorf("journal: %+v", ev)
	}
	if code, out, _ := run(t, "forget", "--restore", "url1"); code != output.OK || !strings.Contains(strings.Join(curation, "\n"), `"state":"valid"`) {
		t.Errorf("restore: exit %d\n%s", code, out)
	}
}

// A fact whose item GitHub could not read, or that names an item still
// open beside a merged one, is never retired.
func TestMemoryStatesNeverRetiresOnDoubt(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"err1", "Tool PR #1 is open and not merged.", "project:tool,kind:state"},
		[3]string{"half1", "Tool PR #2 fixes https://github.com/acme/tool/issues/3; the PR is not merged yet.", "project:tool,kind:state"},
		[3]string{"gone1", "Tool PR #4 is open and not merged.", "project:tool,kind:state"},
	)
	fakeGitHub(t, map[string]any{
		"acme/tool#1": errors.New("gh api: HTTP 502"),
		"acme/tool#2": merged("2026-11-04T17:16:40Z"),
		"acme/tool#3": ghItem{State: "open"},
	})
	code, res, out := statesJSON(t, "--retire")
	if code != output.OK || len(res.Outdated) != 0 || len(curation) != 0 {
		t.Fatalf("exit %d, retired %q\n%s", code, curation, out)
	}
	if res.Skipped[skipGitHubError] != 1 || res.Skipped[skipNotFound] != 1 || res.StillOpen != 1 {
		t.Errorf("counts: %+v", res)
	}
}

// A bare "PR #N" is looked up in the project the text names before it,
// not in the fact's own project; with no owner known, it is skipped.
func TestMemoryStatesResolvesABareRefByTheProjectItNames(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	stateFacts(t,
		[3]string{"x1", "Clinic-App PR 578 is not merged yet.", "project:my-garage,kind:state"},
		[3]string{"y1", "Other PR #5 is open and not merged.", "project:my-garage,kind:state"},
		[3]string{"z1", "Clinic-app PR #6 and my-garage PR #7 are open.", "project:clinic-app,kind:state"},
	)
	projectEntities["clinic-app"] = "[]"
	calls := fakeGitHub(t, map[string]any{"acme/clinic-app#578": merged("2026-11-08T10:00:00Z"), "acme/my-garage#578": ghItem{State: "open"}})

	// no owner learnt or configured: nothing to look a bare ref up under
	// (y1's name is no known project, whatever the owners)
	if code, res, out := statesJSON(t); code != output.OK || len(*calls) != 0 || res.Skipped[skipNoRepository] != 2 || res.Skipped[skipUnknownName] != 1 {
		t.Fatalf("no owner: exit %d %+v %v\n%s", code, res, *calls, out)
	}
	learntOwners(t, home, "github.com/acme")
	code, res, out := statesJSON(t)
	if code != output.OK || !slices.Equal(outdatedIDs(res), []string{"x1"}) || slices.Contains(*calls, "acme/my-garage#578") {
		t.Fatalf("exit %d %+v %v\n%s", code, res, *calls, out)
	}
	if res.Skipped[skipUnknownName] != 1 || res.Skipped[skipNotFound] != 1 {
		t.Errorf("skipped %v (y1: an unknown name; z1: #6 not found)", res.Skipped)
	}
}

// The same item under two owners is ambiguous: skipped.
func TestMemoryStatesSkipsAnItemFoundUnderSeveralOwners(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme", "github.com/other")
	stateFacts(t, [3]string{"a1", "Tool PR #9 is open and not merged.", "project:tool,kind:state"})
	fakeGitHub(t, map[string]any{"acme/tool#9": merged("2026-11-04T17:16:40Z"), "other/tool#9": merged("2026-11-04T17:16:40Z")})
	if code, res, out := statesJSON(t, "--retire"); code != output.OK || len(curation) != 0 || res.Skipped[skipAmbiguous] != 1 {
		t.Errorf("exit %d %+v %q\n%s", code, res, curation, out)
	}
}

func TestMemoryStatesNeedsALoggedInGh(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t, [3]string{"a1", "Tool PR #9 is open and not merged.", "project:tool,kind:state"})
	fakeGitHub(t, map[string]any{"acme/tool#9": errGHAuth})
	if code, _, out := statesJSON(t, "--retire"); code != output.NeedsUser || !strings.Contains(out, "gh auth login") || len(curation) != 0 {
		t.Errorf("not logged in: exit %d %q\n%s", code, curation, out)
	}
	ghLookPath = func(string) (string, error) { return "", errors.New("not found") }
	before := len(bankCalls)
	if code, _, out := statesJSON(t); code != output.NeedsUser || !strings.Contains(out, "memory states checks GitHub with the gh CLI, which is not installed") || len(bankCalls) != before {
		t.Errorf("no gh: exit %d, %d server calls\n%s", code, len(bankCalls)-before, out)
	}
}

// A pull request closed without a merge may be what a "not merged" fact
// says: skipped. An issue closed is outdated, dated by its closing.
func TestMemoryStatesClosedItems(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"pr1", "Tool PR #1 was not merged; superseded by PR #2.", "project:tool,kind:state"},
		[3]string{"is1", "Tool issue #3 is still open.", "project:tool,kind:state"},
	)
	closedAt, _ := time.Parse(time.RFC3339, "2026-11-05T09:00:00Z")
	unmerged := ghItem{State: "closed", ClosedAt: closedAt}
	unmerged.PullRequest = &struct {
		MergedAt *time.Time `json:"merged_at"`
	}{}
	fakeGitHub(t, map[string]any{"acme/tool#1": unmerged, "acme/tool#2": merged("2026-11-04T17:16:40Z"), "acme/tool#3": ghItem{State: "closed", ClosedAt: closedAt}})
	code, res, out := statesJSON(t)
	if code != output.OK || !slices.Equal(outdatedIDs(res), []string{"is1"}) || res.Skipped[skipClosedUnmerged] != 1 {
		t.Fatalf("exit %d %+v\n%s", code, res, out)
	}
	if r := res.Outdated[0].Refs[0]; r.State != "closed" || !r.At.Equal(closedAt) {
		t.Errorf("issue: %+v", r)
	}
}

// A project named in passing does not send a bare ref to its repository.
func TestMemoryStatesSkipsABareRefNamingAnotherProject(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t, [3]string{"a1", "The fix in PR #330 is not merged until the engine release.", "project:tool,kind:state"})
	projectEntities["engine"] = "[]"
	calls := fakeGitHub(t, map[string]any{"acme/engine#330": merged("2026-11-04T17:16:40Z")})
	if code, res, out := statesJSON(t, "--retire"); code != output.OK || len(*calls) != 0 || len(curation) != 0 || res.Skipped[skipOtherProject] != 1 {
		t.Errorf("exit %d %+v %v\n%s", code, res, *calls, out)
	}
}

// --project keeps one project's facts; experience facts are read too.
func TestMemoryStatesProjectFilterAndExperienceFacts(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t, [3]string{"w1", "Tool PR #1 is open and not merged.", "project:tool,kind:state"})
	listAnswer["experience"] = `[{"id":"e1","text":"Other PR #2 is open and not merged.","fact_type":"experience","tags":["project:other","kind:state"],"document_id":"doc-e1"}]`
	t.Cleanup(func() { listAnswer["experience"] = "" })
	projectEntities["other"] = "[]"
	fakeGitHub(t, map[string]any{"acme/tool#1": merged("2026-11-04T17:16:40Z"), "acme/other#2": merged("2026-11-04T17:16:40Z")})
	if code, res, out := statesJSON(t); code != output.OK || !slices.Equal(outdatedIDs(res), []string{"w1", "e1"}) {
		t.Errorf("all: exit %d %+v\n%s", code, res, out)
	}
	if code, res, out := statesJSON(t, "--project", "other"); code != output.OK || res.Read != 1 || !slices.Equal(outdatedIDs(res), []string{"e1"}) {
		t.Errorf("--project other: exit %d %+v\n%s", code, res, out)
	}
}

// A retirement the server refuses stops the run: exit Partial, only the
// ones done reported retired, the rest left.
func TestMemoryStatesRetireStopsAtARefusedWrite(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"a1", "Tool PR #1 is open and not merged.", "project:tool,kind:state"},
		[3]string{"a2", "Tool PR #2 is open and not merged.", "project:tool,kind:state"},
		[3]string{"a3", "Tool PR #3 is open and not merged.", "project:tool,kind:state"},
	)
	memoryStatus["PATCH a2"] = 500
	fakeGitHub(t, map[string]any{"acme/tool#1": merged("2026-11-04T17:16:40Z"), "acme/tool#2": merged("2026-11-04T17:16:40Z"), "acme/tool#3": merged("2026-11-04T17:16:40Z")})
	code, res, out := statesJSON(t, "--retire")
	if code != output.Partial || !slices.Equal(res.Retired, []string{"a1"}) || strings.Contains(strings.Join(curation, "\n"), "a3") {
		t.Errorf("exit %d %+v %q\n%s", code, res, curation, out)
	}
}

// ghIssue reads gh's answers: the item, a 404, a missing login, a reply
// that is no item.
func TestGhIssueReadsGhsAnswers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for gh")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "gh")
	body := `#!/bin/sh
case "$2" in
repos/a/b/issues/1) echo '{"state":"closed","closed_at":"2026-11-05T09:00:00Z","html_url":"https://github.com/a/b/pull/1","pull_request":{"merged_at":"2026-11-05T09:00:00Z"}}' ;;
repos/a/b/issues/2) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
repos/a/b/issues/3) echo 'To get started with GitHub CLI, please run:  gh auth login' >&2; exit 4 ;;
repos/a/b/issues/4) echo 'not json' ;;
repos/a/b/issues/5) echo 'gh: Server Error (HTTP 502)' >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	old := ghLookPath
	ghLookPath = func(string) (string, error) { return script, nil }
	t.Cleanup(func() { ghLookPath = old })
	ctx := context.Background()
	if it, err := ghIssue(ctx, "a", "b", 1); err != nil || (ghAnswer{item: it}).stateRef().State != "merged" {
		t.Errorf("item: %+v %v", it, err)
	}
	if _, err := ghIssue(ctx, "a", "b", 2); !errors.Is(err, errGHNotFound) {
		t.Errorf("404: %v", err)
	}
	if _, err := ghIssue(ctx, "a", "b", 3); !errors.Is(err, errGHAuth) {
		t.Errorf("login: %v", err)
	}
	for _, n := range []int{4, 5} {
		if _, err := ghIssue(ctx, "a", "b", n); err == nil || errors.Is(err, errGHNotFound) || errors.Is(err, errGHAuth) {
			t.Errorf("#%d: %v", n, err)
		}
	}
}

// A fact older than GitHub's item under its number is about another
// item (the repository was recreated and the number reused): skipped,
// whereas the same item created before the fact is outdated.
func TestMemoryStatesSkipsAnItemNewerThanTheFact(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	listAnswer["world"] = `[{"id":"old1","text":"PR https://github.com/acme/tool/pull/258 is not yet merged.","fact_type":"world","tags":["project:tool","kind:state"],"document_id":"d1","mentioned_at":"2026-10-25T10:00:00Z"},
		{"id":"new1","text":"PR https://github.com/acme/tool/pull/259 is not yet merged.","fact_type":"world","tags":["project:tool","kind:state"],"document_id":"d2","mentioned_at":"2026-11-09T12:00:00Z"}]`
	t.Cleanup(func() { listAnswer["world"] = "" })
	created, _ := time.Parse(time.RFC3339, "2026-11-09T09:00:00Z")
	recent := merged("2026-11-09T10:00:00Z")
	recent.CreatedAt = created
	fakeGitHub(t, map[string]any{"acme/tool#258": recent, "acme/tool#259": recent})
	code, res, out := statesJSON(t)
	if code != output.OK || !slices.Equal(outdatedIDs(res), []string{"new1"}) || res.Skipped[skipNewerItem] != 1 {
		t.Errorf("exit %d %+v\n%s", code, res, out)
	}
}

// A state fact that is also a decision, convention, pitfall or correction
// is checked, and listed for review when GitHub contradicts it, but never
// retired, not even by --retire: retiring it would lose its durable part.
// A ref named twice is shown once.
func TestMemoryStatesListsMixedKindsForReviewAndShowsARefOnce(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"mix1", "Tool issue #130 remains open: litellm caps filelock below 4.0.", "project:tool,kind:state,kind:pitfall"},
		[3]string{"two1", "Tool issue #131 is still open; the image is tracked in issue #131.", "project:tool,kind:state"},
	)
	fakeGitHub(t, map[string]any{"acme/tool#130": ghItem{State: "closed"}, "acme/tool#131": ghItem{State: "closed"}})
	code, res, out := statesJSON(t, "--retire")
	if code != output.OK || !slices.Equal(outdatedIDs(res), []string{"two1"}) || len(res.Review) != 1 || res.Review[0].ID != "mix1" {
		t.Fatalf("exit %d %+v\n%s", code, res, out)
	}
	if got := strings.Join(curation, "\n"); strings.Contains(got, "mix1") || !strings.Contains(got, "two1") {
		t.Errorf("only the state-only memory is retired:\n%s", got)
	}
	if n := len(res.Outdated[0].Refs); n != 1 {
		t.Errorf("refs %+v, want #131 once", res.Outdated[0].Refs)
	}
	_, text, _ := run(t, "memory", "states")
	if !strings.Contains(text, "also hold") || !strings.Contains(text, "backsight forget mix1") {
		t.Errorf("text:\n%s", text)
	}
}

// fakeGitHubAPI answers gh api from answers (path → a JSON string, or an
// error; absent: 404), every item through it, and records each path.
func fakeGitHubAPI(t *testing.T, answers map[string]any) *[]string {
	t.Helper()
	var calls []string
	oldGet, oldIssue, oldLook := ghGet, ghIssue, ghLookPath
	ghLookPath = func(string) (string, error) { return "/usr/bin/gh", nil }
	ghIssue = ghIssueAPI
	ghGet = func(ctx context.Context, path string) ([]byte, error) {
		calls = append(calls, path)
		switch v := answers[path].(type) {
		case string:
			return []byte(v), nil
		case error:
			return nil, v
		case func(context.Context) ([]byte, error): // an answer that reads the call's context
			return v(ctx)
		}
		return nil, errGHNotFound
	}
	t.Cleanup(func() { ghGet, ghIssue, ghLookPath = oldGet, oldIssue, oldLook })
	return &calls
}

// ghMergedPR is GitHub's issue answer for a pull request created on
// 2026-11-01 and merged at mergedAt.
func ghMergedPR(mergedAt string) string {
	return `{"state":"closed","created_at":"2026-11-01T10:00:00Z","closed_at":"` + mergedAt + `","html_url":"https://github.com/acme/tool/pull/1","pull_request":{"merged_at":"` + mergedAt + `"}}`
}

// A state saying a change is not yet released is outdated once the latest
// release holds its merge commit (GitHub's compare of the release's tag
// with the commit says behind or identical), and holds while it does not
// or while there is no release; a named release found published
// contradicts it, a draft does not.
func TestMemoryStatesChecksReleaseClaims(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"rel1", "The fix from tool PR #364 is on main but not yet released.", "project:tool,kind:state"},
		[3]string{"rel2", "Tool PR #365 was merged to main and is in no release.", "project:tool,kind:state"},
		[3]string{"rel3", "Other PR #7 is merged but unreleased.", "project:other,kind:state"},
		[3]string{"tag1", "tool v1.10.0 is not yet published.", "project:tool,kind:state"},
		[3]string{"tag2", "tool v1.11.0 is not yet published.", "project:tool,kind:state"},
		[3]string{"iss1", "The fix for tool issue #366 is not yet released.", "project:tool,kind:state"},
		[3]string{"done1", "Tool PR #367 was not yet released on 2026-11-20; it was later released in v1.9.0.", "project:tool,kind:state"},
	)
	projectEntities["other"] = "[]"
	calls := fakeGitHubAPI(t, map[string]any{
		"repos/acme/tool/issues/364":              ghMergedPR("2026-11-02T10:00:00Z"),
		"repos/acme/tool/pulls/364":               `{"merge_commit_sha":"aaa364"}`,
		"repos/acme/tool/issues/365":              ghMergedPR("2026-11-03T10:00:00Z"),
		"repos/acme/tool/pulls/365":               `{"merge_commit_sha":"bbb365"}`,
		"repos/acme/tool/releases/latest":         `{"tag_name":"v1.9.0","published_at":"2026-11-05T09:00:00Z","draft":false}`,
		"repos/acme/tool/compare/v1.9.0...aaa364": `{"status":"behind"}`,
		"repos/acme/tool/compare/v1.9.0...bbb365": `{"status":"ahead"}`,
		"repos/acme/other/issues/7":               ghMergedPR("2026-11-02T10:00:00Z"),
		"repos/acme/other/pulls/7":                `{"merge_commit_sha":"ccc7"}`,
		"repos/acme/tool/releases/tags/v1.10.0":   `{"tag_name":"v1.10.0","published_at":"2026-12-01T09:00:00Z","draft":false}`,
		"repos/acme/tool/releases/tags/v1.11.0":   `{"tag_name":"v1.11.0","draft":true}`,
		"repos/acme/tool/issues/366":              `{"state":"closed","created_at":"2026-11-01T10:00:00Z","closed_at":"2026-11-02T10:00:00Z"}`,
	})
	code, res, out := statesJSON(t)
	if code != output.OK || !slices.Equal(outdatedIDs(res), []string{"rel1", "tag1"}) {
		t.Fatalf("exit %d, outdated %v, want rel1 and tag1\n%s", code, outdatedIDs(res), out)
	}
	if r := res.Outdated[0].Refs[0]; r.Ref != "acme/tool#364" || r.State != "released" || r.Release != "v1.9.0" || r.At.Format(time.RFC3339) != "2026-11-05T09:00:00Z" {
		t.Errorf("release evidence: %+v", r)
	}
	if r := res.Outdated[1].Refs[0]; r.Ref != "acme/tool@v1.10.0" || r.State != "published" {
		t.Errorf("tag evidence: %+v", r)
	}
	// rel2 (ahead of the release), rel3 (no release: 404) hold; tag2 is a
	// draft, iss1 names an issue (no commit), done1 says released since
	if res.Checked != 7 || res.StillOpen != 2 || res.Skipped[skipNotFound] != 1 || res.Skipped[skipNotAPullRequest] != 1 || res.Skipped[skipSaysDone] != 1 {
		t.Errorf("counts: %+v", res)
	}
	if slices.Contains(*calls, "repos/acme/tool/issues/367") {
		t.Errorf("a fact saying it was released since is not checked: %v", *calls)
	}
	// the latest release is read once per repository and run
	n := 0
	for _, c := range *calls {
		if c == "repos/acme/tool/releases/latest" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("latest release of acme/tool read %d times: %v", n, *calls)
	}
	code, res, out = statesJSON(t, "--retire")
	want := `"reason":"outdated (backsight memory states): GitHub says acme/tool#364 released in v1.9.0 2026-11-05T09:00:00Z"`
	if code != output.OK || !strings.Contains(strings.Join(curation, "\n"), want) {
		t.Errorf("exit %d %+v\n%q\n%s", code, res, curation, out)
	}
}

// A memory saying a branch or commit is not pushed is never decided (no
// remote tells it), and the measured wording "awaits the user's decision"
// is checked like "awaiting review".
func TestMemoryStatesNotPushedAndAwaitingADecision(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"push1", "Tool PR #20 is open; its last commit is not pushed.", "project:tool,kind:state"},
		[3]string{"push2", "The branch feat/x of tool is not yet pushed.", "project:tool,kind:state"},
		[3]string{"dec1", "Tool issue #21 awaits the user's decision.", "project:tool,kind:state"},
	)
	calls := fakeGitHub(t, map[string]any{"acme/tool#20": merged("2026-11-04T17:16:40Z"), "acme/tool#21": ghItem{State: "closed"}})
	code, res, out := statesJSON(t, "--retire")
	if code != output.OK || !slices.Equal(outdatedIDs(res), []string{"dec1"}) || res.Skipped[skipNotPushed] != 2 || res.Checked != 3 {
		t.Fatalf("exit %d %+v\n%s", code, res, out)
	}
	if slices.Contains(*calls, "acme/tool#20") || strings.Contains(strings.Join(curation, "\n"), "push1") {
		t.Errorf("a not-pushed claim is decided: %v %q", *calls, curation)
	}
}

// The item a memory names was opened the same day as the memory, after
// the start of the day the memory is dated: it is checked (the memory may
// have been written at any hour of that day), whereas an item opened days
// after is another item (a recreated repository) and skipped.
func TestMemoryStatesChecksAnItemOpenedTheSameDay(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	listAnswer["world"] = `[{"id":"day1","text":"PR https://github.com/acme/tool/pull/329 is open and awaiting the user's review and merge.","fact_type":"world","tags":["project:tool","kind:state"],"document_id":"d1","mentioned_at":"2026-11-12T00:00:00+00:00","updated_at":"2026-11-12T16:00:00Z"},
		{"id":"day2","text":"PR https://github.com/acme/tool/pull/330 is not yet merged.","fact_type":"world","tags":["project:tool","kind:state"],"document_id":"d2","mentioned_at":"2026-11-12T00:00:00+00:00","updated_at":"2026-11-20T16:00:00Z"}]`
	t.Cleanup(func() { listAnswer["world"] = "" })
	sameDay := merged("2026-11-12T18:00:00Z")
	sameDay.CreatedAt, _ = time.Parse(time.RFC3339, "2026-11-12T14:00:00Z")
	later := merged("2026-11-14T18:00:00Z")
	later.CreatedAt, _ = time.Parse(time.RFC3339, "2026-11-14T09:00:00Z")
	fakeGitHub(t, map[string]any{"acme/tool#329": sameDay, "acme/tool#330": later})
	code, res, out := statesJSON(t)
	if code != output.OK || !slices.Equal(outdatedIDs(res), []string{"day1"}) || res.Skipped[skipNewerItem] != 1 {
		t.Errorf("exit %d %+v\n%s", code, res, out)
	}
}

// A memory the user restored after a retirement is never listed again:
// the restore read from the server (its document's history, on any PC)
// or from this PC's journal; a history that cannot be read leaves the
// memory undecided.
func TestMemoryStatesSkipsWhatTheUserRestored(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"srv1", "Tool PR #1 is open and not merged.", "project:tool,kind:state"},
		[3]string{"loc1", "Tool PR #2 is open and not merged.", "project:tool,kind:state"},
		[3]string{"unk1", "Tool PR #3 is open and not merged.", "project:tool,kind:state"},
		[3]string{"new1", "Tool PR #4 is open and not merged.", "project:tool,kind:state"},
	)
	documentHistory["doc-srv1"] = `{"total":2,"limit":1000,"offset":0,"items":[{"kind":"fact_restored","fact_id":"srv1"},{"kind":"fact_invalidated","fact_id":"srv1"}]}`
	documentHistory["doc-unk1"] = "503"
	documentHistory["doc-new1"] = `{"total":1,"limit":1000,"offset":0,"items":[{"kind":"fact_restored","fact_id":"another"}]}`
	fakeGitHub(t, map[string]any{"acme/tool#1": merged("2026-11-04T17:16:40Z"), "acme/tool#2": merged("2026-11-04T17:16:40Z"),
		"acme/tool#3": merged("2026-11-04T17:16:40Z"), "acme/tool#4": merged("2026-11-04T17:16:40Z")})
	if code, out, _ := run(t, "forget", "--restore", "loc1"); code != output.OK {
		t.Fatalf("restore: %s", out)
	}
	curation = nil
	code, res, out := statesJSON(t, "--retire")
	if code != output.OK || !slices.Equal(outdatedIDs(res), []string{"new1"}) || res.Skipped[skipRestored] != 2 || res.Skipped[skipRestoreUnknown] != 1 {
		t.Fatalf("exit %d %+v\n%s", code, res, out)
	}
	if got := strings.Join(curation, "\n"); strings.Contains(got, "srv1") || strings.Contains(got, "loc1") || strings.Contains(got, "unk1") {
		t.Errorf("retired a restored or undecided memory:\n%s", got)
	}
}

// A word before a tag that names no project ("Records show v1.12.0") is
// no repository: the fact's own project is looked up, as for a tag with
// no word before it; a word naming a known project still targets that
// project's repository.
func TestMemoryStatesTagAfterAWordThatNamesNoProject(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"tag1", "Records show v1.12.0 is not yet published.", "project:tool,kind:state"},
		[3]string{"tag2", "The other v2.0.0 is not yet published.", "project:tool,kind:state"},
	)
	projectEntities["other"] = "[]"
	calls := fakeGitHubAPI(t, map[string]any{
		"repos/acme/tool/releases/tags/v1.12.0": `{"tag_name":"v1.12.0","published_at":"2026-12-01T09:00:00Z","draft":false}`,
		"repos/acme/other/releases/tags/v2.0.0": `{"tag_name":"v2.0.0","published_at":"2026-12-02T09:00:00Z","draft":false}`,
	})
	code, res, out := statesJSON(t)
	if code != output.OK || !slices.Equal(outdatedIDs(res), []string{"tag1", "tag2"}) || res.Skipped[skipUnknownName] != 0 {
		t.Fatalf("exit %d, outdated %v, skipped %v\n%s", code, outdatedIDs(res), res.Skipped, out)
	}
	if r := res.Outdated[0].Refs[0]; r.Ref != "acme/tool@v1.12.0" {
		t.Errorf("unknown word: %+v", r)
	}
	if r := res.Outdated[1].Refs[0]; r.Ref != "acme/other@v2.0.0" || slices.Contains(*calls, "repos/acme/tool/releases/tags/v2.0.0") {
		t.Errorf("known project: %+v, calls %q", r, *calls)
	}
}

// Decision 0096 §8: a plan naming a pull request, issue or release is
// checked as a state saying it is not done is: listed once GitHub says
// every item it names is done, retired as a plan (its kind journaled),
// listed for review when it also holds another kind; a plan naming no
// item is not checked.
func TestMemoryStatesChecksPlansThatNameAnItem(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"plan1", "Plan (2026-11-02): merge tool PR #187 once the review passes.", "project:tool,kind:plan"},
		[3]string{"plan2", "Plan (2026-11-02): rewrite the tool docs index before the next release.", "project:tool,kind:plan"},
		[3]string{"plan3", "Plan (2026-11-02): land tool PR #190 next week.", "project:tool,kind:plan"},
		[3]string{"plan4", "Plan (2026-11-02): ship tool PR #193 behind a flag, because the old path stays for a release.", "project:tool,kind:plan,kind:decision"},
		[3]string{"state1", "Tool PR #194 is open and not merged.", "project:tool,kind:state"},
		// tagged both: read once, judged as a state, listed for review
		[3]string{"both1", "Tool PR #195 is open and not merged; the plan is to merge it after the review.", "project:tool,kind:state,kind:plan"},
		[3]string{"done1", "Plan (2026-11-02): merge tool PR #196; it was merged since.", "project:tool,kind:plan"},
	)
	fakeGitHub(t, map[string]any{
		"acme/tool#187": merged("2026-11-04T17:16:40Z"),
		"acme/tool#190": ghItem{State: "open"},
		"acme/tool#193": merged("2026-11-04T17:38:49Z"),
		"acme/tool#194": merged("2026-11-04T17:38:49Z"),
		"acme/tool#195": merged("2026-11-04T17:38:49Z"),
		"acme/tool#196": merged("2026-11-04T17:38:49Z"),
	})
	code, res, out := statesJSON(t, "--retire")
	if code != output.OK {
		t.Fatalf("exit %d\n%s", code, out)
	}
	outdated := map[string]string{}
	for _, f := range res.Outdated {
		outdated[f.ID] = f.Kind
	}
	if len(outdated) != 2 || outdated["plan1"] != "plan" || outdated["state1"] != "state" {
		t.Fatalf("outdated %v, want plan1 as a plan and state1 as a state\n%s", outdated, out)
	}
	var review []string
	for _, f := range res.Review {
		review = append(review, f.ID+" "+f.Kind)
	}
	if slices.Sort(review); !slices.Equal(review, []string{"both1 state", "plan4 plan"}) {
		t.Errorf("review %v, want both1 as a state and plan4 as a plan", review)
	}
	if res.Read != 7 || res.Checked != 6 || res.StillOpen != 1 || res.Skipped[skipSaysDone] != 1 {
		t.Errorf("counts: %+v", res)
	}
	got := strings.Join(curation, "\n")
	if !strings.Contains(got, "memories/plan1") || !strings.Contains(got, "memories/state1") || strings.Contains(got, "plan2") || strings.Contains(got, "plan3") || strings.Contains(got, "plan4") || strings.Contains(got, "both1") || strings.Contains(got, "done1") {
		t.Errorf("retired:\n%s", got)
	}
	// each retirement keeps its memory's kind
	kinds := map[string]string{}
	for _, ev := range eventsOf(journalEvents(t, home), "forget") {
		for _, id := range ev.IDs {
			kinds[id] = ev.Kinds
		}
	}
	if kinds["plan1"] != "plan" || kinds["state1"] != "state" || len(kinds) != 2 {
		t.Errorf("journal kinds %v", kinds)
	}
}

// A plan naming a release (a tag spoken of as one) is settled once GitHub
// has it published; a draft one is not found, so the plan is kept
// (decision 0096 §8).
func TestMemoryStatesChecksAPlanNamingARelease(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"rel1", "Plan (2026-11-02): publish the v1.10.0 release next.", "project:tool,kind:plan"},
		[3]string{"rel2", "Plan (2026-11-02): publish the v1.11.0 release next week.", "project:tool,kind:plan"},
	)
	fakeGitHubAPI(t, map[string]any{
		"repos/acme/tool/releases/tags/v1.10.0": `{"tag_name":"v1.10.0","published_at":"2026-12-01T09:00:00Z","draft":false}`,
		"repos/acme/tool/releases/tags/v1.11.0": `{"tag_name":"v1.11.0","draft":true}`,
	})
	code, res, out := statesJSON(t)
	if code != output.OK || !slices.Equal(outdatedIDs(res), []string{"rel1"}) || res.Outdated[0].Kind != "plan" || res.Skipped[skipNotFound] != 1 || res.Checked != 2 {
		t.Fatalf("exit %d %+v\n%s", code, res, out)
	}
}

// Issue 368, the hand check of 2026-12-16: a memory naming an item that is
// still open in a list ("issues 401 and 402") or as a bare "#368" was
// listed as done from the other items it names. Such a mention keeps the
// memory, and never lists one by itself.
func TestMemoryStatesKeepsAMemoryThatMentionsAnOpenItem(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	stateFacts(t,
		[3]string{"list1", "Plan: the user decides on tool issues 401 and 402, waiting after the v1.14.0 release.", "project:tool,kind:plan"},
		[3]string{"bare1", "Issue #390's measurement is due; after the last step of #368, epic #386 can be closed.", "project:tool,kind:plan"},
		[3]string{"state1", "Tool PR #190 (#368) is open and not merged.", "project:tool,kind:state"},
		[3]string{"fail1", "Plan: merge tool PR #190, then look at #500.", "project:tool,kind:plan"},
		// every item done, or a number GitHub does not know: still listed
		[3]string{"done1", "Plan: merge tool PR #190 (#402), step #77 in the list.", "project:tool,kind:plan"},
		// mentions alone make no memory a candidate
		[3]string{"only1", "Plan: after #402, rest.", "project:tool,kind:plan"},
	)
	fakeGitHubAPI(t, map[string]any{
		"repos/acme/tool/releases/tags/v1.14.0": `{"tag_name":"v1.14.0","published_at":"2026-12-01T09:00:00Z","draft":false}`,
	})
	fakeGitHub(t, map[string]any{
		"acme/tool#190": merged("2026-12-02T09:00:00Z"),
		"acme/tool#390": ghItem{State: "closed"},
		"acme/tool#368": ghItem{State: "open"},
		"acme/tool#386": ghItem{State: "open"},
		"acme/tool#401": ghItem{State: "open"},
		"acme/tool#402": ghItem{State: "closed"},
		"acme/tool#500": errors.New("gh api: HTTP 502"),
	})
	code, res, out := statesJSON(t, "--retire")
	if code != output.OK || !slices.Equal(outdatedIDs(res), []string{"done1"}) || !slices.Equal(res.Retired, []string{"done1"}) {
		t.Fatalf("exit %d, outdated %v, retired %v, want done1 alone\n%s", code, outdatedIDs(res), res.Retired, out)
	}
	if res.StillOpen != 3 || res.Skipped[skipGitHubError] != 1 || res.Checked != 5 {
		t.Errorf("counts: %+v", res)
	}
}

// Issue 368, the hand check of 2026-12-21: a plan citing an issue closed
// four months before it was written ("a stale note on PR 15") was listed
// as done. What was done before a plan was written is its context, not its
// pending step: a plan naming nothing else is kept, and one naming a step
// done since is still listed. A state saying an item is open is a claim
// about that item, wrong whenever it was done: listed as before.
func TestMemoryStatesKeepsAPlanWhoseItemsWereDoneBeforeIt(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	learntOwners(t, home, "github.com/acme")
	fact := func(id, text, kinds, mentioned string) string {
		return `{"id":"` + id + `","text":"` + text + `","fact_type":"world","tags":["project:tool",` + kinds + `],"document_id":"d-` + id + `","mentioned_at":"` + mentioned + `"}`
	}
	projectEntities["tool"] = "[]"
	const plan, written = `"kind:plan"`, "2026-12-17T20:51:46Z"
	listAnswer["world"] = "[" + strings.Join([]string{
		fact("context1", "The notes need a cleanup: a stale pending line on PR 15, a wrong room.", plan, written),
		fact("context2", "Plan: check the update by hand on a PC that got the v1.10.0 release.", plan, written),
		fact("review1", "Plan: clean the stale line on PR 15, because the notes are full.", plan+`,"kind:decision"`, written),
		// written on a day given without its hour: the item done that day may
		// have come first
		fact("day1", "Plan: tidy up after tool PR #192.", plan, "2026-12-17T00:00:00Z"),
		// done after the plan was written, alone or next to a context item
		fact("done1", "Plan: merge tool PR #192.", plan, "2026-12-17T19:35:02Z"),
		fact("mixed1", "Plan: after tool PR #15, merge tool PR #192.", plan, "2026-12-17T19:35:02Z"),
		fact("state1", "Tool PR #15 is open and not merged.", `"kind:state"`, written),
	}, ",") + "]"
	t.Cleanup(func() { listAnswer["world"] = "" })
	fakeGitHubAPI(t, map[string]any{
		"repos/acme/tool/releases/tags/v1.10.0": `{"tag_name":"v1.10.0","published_at":"2026-12-01T09:00:00Z","draft":false}`,
	})
	fakeGitHub(t, map[string]any{
		"acme/tool#15":  merged("2026-08-20T18:39:14Z"),
		"acme/tool#192": merged("2026-12-17T20:17:07Z"),
	})
	code, res, out := statesJSON(t)
	ids := outdatedIDs(res)
	slices.Sort(ids)
	if code != output.OK || !slices.Equal(ids, []string{"done1", "mixed1", "state1"}) || len(res.Review) != 0 {
		t.Fatalf("exit %d, outdated %v, review %+v, want done1, mixed1 and state1 alone\n%s", code, ids, res.Review, out)
	}
	if res.Skipped["done_before"] != 4 || res.Checked != 7 {
		t.Errorf("counts: %+v", res)
	}
	if _, text, _ := run(t, "memory", "states"); !strings.Contains(text, "4 a plan naming only items done before it was written") {
		t.Errorf("the skip is not explained:\n%s", text)
	}
}
