package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/paths"
)

// A page's check is kept under its id, read back as written, and holds
// line keys, never a line's text.
func TestBriefingCheckRoundTrip(t *testing.T) {
	d := paths.Dirs{State: t.TempDir()}
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	in := BriefingCheck{Page: "backsight-brief-billing-1a2b3c4d", RefreshedAt: "2026-12-08T09:00:00.000000+00:00", At: at, Lines: 3, Checked: 2, StillOpen: 1,
		Contradicted: []BriefingCheckLine{{Line: BriefingLineKey("- PR #5 is open (2026-11-01)"), Items: []StatesItem{{Ref: "acme/billing#5", State: "merged", At: at}}}}}
	if err := SaveBriefingCheck(d, in); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.State, "briefing-check", in.Page+".json")); err != nil {
		t.Fatalf("not at its path: %v", err)
	}
	got, ok := LoadBriefingCheck(d, in.Page)
	if !ok || got.RefreshedAt != in.RefreshedAt || !got.At.Equal(at) || got.Lines != 3 || len(got.Contradicted) != 1 || got.Contradicted[0].Line != in.Contradicted[0].Line {
		t.Errorf("read back %+v, ok %v", got, ok)
	}
	raw, _ := os.ReadFile(filepath.Join(d.State, "briefing-check", in.Page+".json"))
	if strings.Contains(string(raw), "PR #5") || len(raw) == 0 {
		t.Errorf("file %s", raw)
	}
	if _, ok := LoadBriefingCheck(d, "backsight-brief-other-00000000"); ok {
		t.Error("a page never checked reads as checked")
	}
}

// A page id that is no plain file name is refused: nothing is written
// outside the folder.
func TestBriefingCheckRefusesAnUnsafePageID(t *testing.T) {
	d := paths.Dirs{State: t.TempDir()}
	for _, id := range []string{"", "../x", "a/b", `a\b`, ".hidden", "x..y/z"} {
		if err := SaveBriefingCheck(d, BriefingCheck{Page: id}); err == nil {
			t.Errorf("%q saved", id)
		}
		if _, ok := LoadBriefingCheck(d, id); ok {
			t.Errorf("%q read", id)
		}
	}
	if entries, _ := os.ReadDir(d.State); len(entries) != 0 {
		t.Errorf("wrote %v", entries)
	}
}

// The key of a line ignores the spacing and the heading marks a page's
// writer may vary; two different lines never share one.
func TestBriefingLineKey(t *testing.T) {
	a := BriefingLineKey("- PR #5 is open   (2026-11-01)")
	if a != BriefingLineKey("  - PR #5 is open (2026-11-01)  ") || a == BriefingLineKey("- PR #6 is open (2026-11-01)") || len(a) != 16 {
		t.Errorf("keys %q", a)
	}
}

// Pages no longer listed lose their check; the others keep it.
func TestPruneBriefingChecks(t *testing.T) {
	d := paths.Dirs{State: t.TempDir()}
	for _, p := range []string{"backsight-brief-a-1", "backsight-brief-b-2"} {
		if err := SaveBriefingCheck(d, BriefingCheck{Page: p}); err != nil {
			t.Fatal(err)
		}
	}
	PruneBriefingChecks(d, []string{"backsight-brief-b-2"})
	if _, ok := LoadBriefingCheck(d, "backsight-brief-a-1"); ok {
		t.Error("a gone page kept its check")
	}
	if _, ok := LoadBriefingCheck(d, "backsight-brief-b-2"); !ok {
		t.Error("a listed page lost its check")
	}
}
