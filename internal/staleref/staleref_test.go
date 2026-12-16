package staleref

import (
	"reflect"
	"strings"
	"testing"
)

// The facts below are the ones measured stale on 2026-11-12 (issue 331),
// as the server wrote them, and their look-alikes that must not match.

func TestClaimsOpen(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"Backsight PR #187 (https://github.com/Barben360/backsight/pull/187) is open and not merged, and its branch has been kept.", true},
		{"The branch for backsight PR #189 is kept open and nothing has been merged.", true},
		{"Backsight PR 318 implements the seven fixes. It was ready to merge but not merged, pending the user's review.", true},
		{"Clinic-App PR 578 failed its checks twice; it is not merged yet and a background watch re-runs the CI.", true},
		{"PR #265 was open and not merged as of 2026-11-10.", true},
		{"Issue #143 is still open for an opt-in daily price refresh.", true},
		{"PR #12 has not yet been merged.", true},
		{"PR #12 is unmerged.", true},
		{"PR #12 awaits the user's review.", true},
		// no claim that something is still open
		{"PR #251 was merged into main as commit aeb629b7 on 2026-11-09.", false},
		{"PR #12 was opened on 2026-10-25.", false},
		{"The open items list holds PR #12.", false},
		{"Release v1.0.1 shipped PR #318.", false},
		// a claim about something else, or not about now
		{"PR #12 fixed the parser; the caching question is still open.", false},
		{"PR #12 fixed the parser. The caching question is still open.", false},
		{"The fix from PR #12 awaits the v1.4 release.", false},
		{"backsight is open source; PR #12 adds X.", false},
		{"PR #12 is open-source tooling.", false},
		{"PR #12 was open for two weeks before the merge.", false},
		// the claim in the next sentence, about the same item
		{"PR #265 holds phase 3. The PR is open and not merged.", true},
		{"Clinic-App PR 578 failed its checks; it is not merged yet.", true},
	} {
		if got := ClaimsOpen(tc.text); got != tc.want {
			t.Errorf("ClaimsOpen(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestSaysDone(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"PR #176 was not yet merged as of 2026-11-03: its CI job was re-run. It was later squash-merged as 719f94d.", true},
		{"PR #103 was open and not merged before the cutover, and is merged during the cutover.", true},
		{"PR #258 was opened on 2026-10-25 and was merged to main on 2026-10-26.", true},
		{"PR #12 has been merged.", true},
		{"PR #12 merged into main on 2026-11-02.", true},
		{"Issue #143 is no longer open.", true},
		{"Issue #9 was closed by PR #10.", true},
		{"Issue #143 was delivered by PR #216.", true},
		{"The flake is no longer an open item tracked in issue 248; it is resolved by PR 250.", true},
		{"Issue #9 was superseded by #10.", true},
		// a word between "was" and "merged", and "superseded" without "by"
		{"The earlier note stating that acme/app#12 was awaiting review is superseded: #12 was applied and merged on 2026-01-15.", true},
		{"PR #12 was applied and merged on 2026-01-15.", true},
		{"PR #12 was approved and merged.", true},
		{"PR #12 has been reviewed and merged.", true},
		{"PR #12 was reviewed and squash-merged as abc1234.", true},
		{"The note saying PR #12 awaits review is superseded.", true},
		{"The note saying PR #12 awaits review was superseded on 2026-01-15.", true},
		// negated or not a completion
		{"PR #12 has not been reviewed and merged.", false},
		{"PR #12 has not been reviewed and squash-merged.", false},
		{"PR #12 was never approved and merged.", false},
		{"PR #12 is waiting to be reviewed and merged.", false},
		{"PR #12 awaits review; it has not been superseded.", false},
		{"PR #12 awaits review; nothing is superseded.", false},
		{"The branch for backsight PR #189 is kept open and nothing has been merged.", false},
		{"PR #12 has not been merged.", false},
		{"PR #12 was never merged.", false},
		{"PR #265 was open and not merged as of 2026-11-10.", false},
		{"It was ready to merge but not merged, pending the user's review.", false},
	} {
		if got := SaysDone(tc.text); got != tc.want {
			t.Errorf("SaysDone(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestRefs(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []Ref
	}{
		{"Backsight PR #187 (https://github.com/Barben360/backsight/pull/187) is open.",
			[]Ref{{Owner: "barben360", Repo: "backsight", Number: 187}}},
		{"Phase 3 is in PR #265 (https://github.com/Barben360/backsight/pull/265), which contains `Closes #261`.",
			[]Ref{{Owner: "barben360", Repo: "backsight", Number: 265}}},
		{"See https://github.com/acme/tool/issues/9 and acme/other#4.",
			[]Ref{{Owner: "acme", Repo: "tool", Number: 9}, {Owner: "acme", Repo: "other", Number: 4}}},
		{"The branch for backsight PR #189 is kept open.", []Ref{{Qualifier: "backsight", Number: 189}}},
		{"Backsight PR 318 implements the fixes.", []Ref{{Qualifier: "backsight", Number: 318}}},
		{"Clinic-App PR 578 is not merged yet.", []Ref{{Qualifier: "clinic-app", Number: 578}}},
		{"A merge of PR #255 was queued; pull request #256 and issue 12 too.",
			[]Ref{{Number: 255}, {Number: 256}, {Number: 12}}},
		{"The ledger has 36 alerts (#130 aside); commit 5d41f21f.", nil},
		// a number that counts something is no ref
		{"Merged the PR 3 days ago; issue 2 of the plan.", nil},
		// a single digit without "#" is a count, not a ref
		{"PR 2 for backsight issue #149 is open as PR #152.", []Ref{{Qualifier: "backsight", Number: 149}, {Number: 152}}},
		{"PR #2 is open.", []Ref{{Number: 2}}},
		// another repository's #12 does not hide this one
		{"acme/foo#12 merged; backsight PR #12 still open.",
			[]Ref{{Owner: "acme", Repo: "foo", Number: 12}, {Qualifier: "backsight", Number: 12}}},
		{"acme/foo#12 is merged and backsight PR #12 is open.",
			[]Ref{{Owner: "acme", Repo: "foo", Number: 12}, {Qualifier: "backsight", Number: 12}}},
	} {
		if got := Refs(tc.text); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Refs(%q) =\n%+v, want\n%+v", tc.text, got, tc.want)
		}
	}
}

// The same item named twice (a bare ref and its URL) is checked once.
func TestRefsDropTheBareRefOfAURLAlreadyNamed(t *testing.T) {
	got := Refs("backsight PR #187 (https://github.com/Barben360/backsight/pull/187), PR #187 again")
	want := []Ref{{Owner: "barben360", Repo: "backsight", Number: 187}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// Mentions is what Refs does not take for a ref (issue 368): the rest of a
// list ("issues 401 and 402") and a bare "#368" with no "issue" or "PR"
// before it. A number Refs already has is not repeated.
func TestMentions(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []Ref
	}{
		{"Decide on backsight issues 401 and 402, and check issues 368 and 386 by hand.",
			[]Ref{{Qualifier: "backsight", Number: 401}, {Qualifier: "backsight", Number: 402}, {Qualifier: "check", Number: 368}, {Qualifier: "check", Number: 386}}},
		{"Issues #401, #402 and #403 await a ruling.", []Ref{{Number: 401}, {Number: 402}, {Number: 403}}},
		{"Issue #390 is measured; after the last step of #368, epic #386 can be closed.",
			[]Ref{{Number: 368}, {Qualifier: "epic", Number: 386}}},
		{"PR #461 (#365) and PR 12 and 13.", []Ref{{Number: 365}, {Number: 13}}},
		{"PRs 21 & 22 wait.", []Ref{{Number: 21}, {Number: 22}}},
		// the same item named again is no other one
		{"PR #461 is open; #461 waits for CI.", nil},
		{"https://github.com/acme/tool/issues/9 and acme/other#14, then #9.", nil},
		// numbers that count something, and no ref at all
		{"issues 2 and 3 are easy; PRs 30 days old; #3 of the plan; issues 12 and 40 days.", []Ref{{Number: 12}}},
		{"See page#12, &#39; and commit 5d41f21f.", nil},
	} {
		if got := Mentions(tc.text); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Mentions(%q) =\n%+v, want\n%+v", tc.text, got, tc.want)
		}
	}
}

func TestNames(t *testing.T) {
	projects := []string{"backsight", "clinic-app", "my-garage", "app", ".claude"}
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"Clinic-App PR 578 is not merged yet.", []string{"clinic-app"}},
		{"The my-garage PR #103 and backsight PR #12.", []string{"backsight", "my-garage"}},
		{"backsight-archive PRs are merged.", nil}, // a longer name is not the project
		{"The application is ready.", nil},
		{"Settings in .claude stay.", nil}, // names starting with a dot never count
	} {
		if got := Names(tc.text, projects); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Names(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

// Wordings the measurement of 2026-12-08 found the check missed (issue
// 368): a decision awaited, a release not made, a branch not pushed.
func TestClaimsOpenAwaitingADecision(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"PR #329 is open and awaiting the user's review and merge.", true},
		{"Issue #371 awaits the user's decision on the default.", true},
		{"PR #12 is awaiting a decision.", true},
		{"The decision on PR #12 was taken on 2026-11-03.", false},
	} {
		if got := ClaimsOpen(tc.text); got != tc.want {
			t.Errorf("ClaimsOpen(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestClaimsUnreleased(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"The fix from PR #364 is on main but not yet released.", true},
		{"PR #364 was merged to main and is in no release.", true},
		{"PR #364 is merged but unreleased.", true},
		{"PR #364 is not yet in a release.", true},
		{"The fix from PR #12 awaits the v1.4 release.", true},
		{"backsight v1.10.0 is not yet published.", true},
		{"PR #364 holds the fix. It is not released yet.", true},
		// nothing named, or no claim
		{"The fix is not yet released.", false},
		{"PR #364 was released in v1.9.0.", false},
		{"v1.9.0 was released on 2026-11-30.", false},
		{"PR #12 fixed the parser; the next release is not yet planned.", false},
	} {
		if got := ClaimsUnreleased(tc.text); got != tc.want {
			t.Errorf("ClaimsUnreleased(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestSaysReleased(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"PR #364 was not yet released on 2026-11-20; it was later released in v1.9.0.", true},
		{"PR #364 has been released.", true},
		{"PR #364 shipped in v1.9.0 after being unreleased for a week.", true},
		{"PR #364 has not been released.", false},
		{"PR #364 is merged but not yet released.", false},
		{"PR #364 was merged into main.", false},
	} {
		if got := SaysReleased(tc.text); got != tc.want {
			t.Errorf("SaysReleased(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestClaimsNotPushed(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"The branch feat/368-states-check is not pushed.", true},
		{"Commit 5d41f21f is not yet pushed to origin.", true},
		{"Two commits are unpushed.", true},
		{"The branch was pushed to origin.", false},
	} {
		if got := ClaimsNotPushed(tc.text); got != tc.want {
			t.Errorf("ClaimsNotPushed(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestTags(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []Tag
	}{
		{"backsight v1.10.0 is not yet published.", []Tag{{Name: "v1.10.0", Qualifier: "backsight"}}},
		{"The fix awaits the v1.4 release.", []Tag{{Name: "v1.4"}}},
		{"Release v2.0.0-rc.1 is not out; v2.0.0-rc.1 again.", []Tag{{Name: "v2.0.0-rc.1"}}},
		{"Hindsight 1.3.1 is not released.", nil}, // no "v": no tag
		{"Version 3 of the plan.", nil},
	} {
		if got := Tags(tc.text); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Tags(%q) = %+v, want %+v", tc.text, got, tc.want)
		}
	}
}

// A tag is spoken of as a release in a sentence naming one, or right
// after one; a tag cited as a point in time or a range is not.
func TestReleaseTags(t *testing.T) {
	for text, want := range map[string]string{
		"Verify the latest release. Records show v0.1.30-m7 (raised 2026-10-20)": "v0.1.30-m7",
		"Release v1.9.0 is pending":                            "v1.9.0",
		"tool v1.10.0 is not yet published":                    "v1.10.0",
		"The export regression since v1.8.0 is still unfixed":  "",
		"Fix the parser before release v2.0.0 ships":           "",
		"Release of v1.9.0 is pending":                         "v1.9.0",
		"The fix is not yet in release v1.9.0":                 "v1.9.0",
		"v1.9.0 is not yet released":                           "v1.9.0",
		"The export is awaiting a release, v1.9.0":             "v1.9.0",
		"v1.9.0 unpublished":                                   "v1.9.0",
		"v1.9.0 is in no release":                              "v1.9.0",
		"The lockfile pins v0.9.0 for now":                     "",
		"Bump Go to v1.25.0 in CI":                             "",
		"Released v1.2.0 broke the import. Bisect from v1.1.0": "v1.2.0",
		"Release v1.3.0 and v1.4.0 are pending":                "v1.3.0,v1.4.0",
	} {
		var got []string
		for _, tg := range ReleaseTags(text) {
			got = append(got, tg.Name)
		}
		if strings.Join(got, ",") != want {
			t.Errorf("ReleaseTags(%q) = %q, want %q", text, got, want)
		}
	}
}
