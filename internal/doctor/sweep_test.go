package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/claudecode"
	"github.com/Barben360/backsight/internal/testtool"
)

// sweepFixture is a Claude Code directory whose transcripts were last
// written on the days given (days before now, one transcript each).
type sweepFixture struct {
	t     *testing.T
	loc   claudecode.Location
	state string
	now   time.Time
	n     int
}

func newSweepFixture(t *testing.T, retentionDays int) *sweepFixture {
	t.Helper()
	root := t.TempDir()
	f := &sweepFixture{t: t, loc: claudecode.Locate(filepath.Join(root, "home"), func(string) string { return "" }), state: filepath.Join(root, "state"),
		now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	_ = os.MkdirAll(f.loc.Dir, 0o700)
	_ = os.MkdirAll(f.state, 0o700)
	if retentionDays > 0 {
		_ = os.WriteFile(f.loc.Settings, fmt.Appendf(nil, `{"cleanupPeriodDays": %d}`, retentionDays), 0o600)
	}
	return f
}

// add writes count transcripts last written daysAgo days before now.
func (f *sweepFixture) add(daysAgo, count int) []string {
	f.t.Helper()
	var paths []string
	for range count {
		f.n++
		p := filepath.Join(f.loc.Projects, "-proj", fmt.Sprintf("s%04d.jsonl", f.n))
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			f.t.Fatal(err)
		}
		at := f.now.Add(-time.Duration(daysAgo) * 24 * time.Hour)
		if err := os.Chtimes(p, at, at); err != nil {
			f.t.Fatal(err)
		}
		paths = append(paths, p)
	}
	return paths
}

// record is jobs maintain's daily count, daysAgo days before now.
func (f *sweepFixture) record(daysAgo int) {
	f.t.Helper()
	if err := f.recordAt(f.now.Add(-time.Duration(daysAgo) * 24 * time.Hour)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sweepFixture) recordAt(at time.Time) error {
	return RecordTranscripts(f.state, f.loc, f.managed(), at)
}

func (f *sweepFixture) managed() string { return filepath.Join(filepath.Dir(f.state), "managed") }

func (f *sweepFixture) retention(days int) {
	f.t.Helper()
	if err := os.WriteFile(f.loc.Settings, fmt.Appendf(nil, `{"cleanupPeriodDays": %d}`, days), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sweepFixture) check() Check {
	return checkRetentionSweep(f.loc, f.managed(), f.state, f.now)
}

func remove(t *testing.T, paths []string) {
	t.Helper()
	for _, p := range paths {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRetentionSweepFirstRunIsInformation(t *testing.T) {
	f := newSweepFixture(t, 3650)
	if c := f.check(); c.Status != Info || !strings.Contains(c.Summary, "no Claude Code transcripts") { // Codex only, say
		t.Errorf("none: %+v", c)
	}
	f.add(100, 50)
	if c := f.check(); c.ID != "retention-sweep" || c.Status != Info || !strings.Contains(c.Summary, "no daily transcript count yet") {
		t.Errorf("%+v", c)
	}
}

// A sweep takes the old transcripts: doctor warns, says what to do, and
// keeps warning after the next daily count, until they are back.
func TestRetentionSweepWarnsOnABigDropUntilRestored(t *testing.T) {
	f := newSweepFixture(t, 3650)
	old := f.add(400, 30)
	f.add(40, 20)
	f.add(5, 10)
	f.record(1)
	backup := map[string]bool{}
	for _, p := range old {
		backup[p] = true
	}
	remove(t, old)
	c := f.check()
	if c.Status != Warn || !strings.Contains(c.Summary, "30 ") || !strings.Contains(c.Fix, "backup") || !strings.Contains(c.Fix, "cleanupPeriodDays") {
		t.Fatalf("%+v", c)
	}
	f.record(0) // the next jobs maintain counts what is left
	if c := f.check(); c.Status != Warn {
		t.Errorf("after the next count: %+v", c)
	}
	for p := range backup { // restored from a backup
		_ = os.WriteFile(p, []byte("{}\n"), 0o600)
		at := f.now.Add(-400 * 24 * time.Hour)
		_ = os.Chtimes(p, at, at)
	}
	if c := f.check(); c.Status != OK {
		t.Errorf("restored: %+v", c)
	}
}

// Transcripts copied back without their dates are no loss: as many are
// there as before, all written today.
func TestRetentionSweepIgnoresTranscriptsWhoseDatesChanged(t *testing.T) {
	f := newSweepFixture(t, 3650)
	old := f.add(400, 30)
	f.record(1)
	remove(t, old)
	f.add(0, 30)
	if c := f.check(); c.Status != OK {
		t.Errorf("%+v", c)
	}
}

func TestRetentionSweepIgnoresSmallDrops(t *testing.T) {
	f := newSweepFixture(t, 3650)
	gone := f.add(300, 19) // 19 of 1000: under 20
	f.add(200, 981)
	f.record(1)
	remove(t, gone)
	if c := f.check(); c.Status != OK || !strings.Contains(c.Detail, "19") {
		t.Errorf("19 of 1000: %+v", c)
	}
	f = newSweepFixture(t, 3650)
	gone = f.add(300, 25) // 25 of 1000: under 10 %
	f.add(200, 975)
	f.record(1)
	remove(t, gone)
	if c := f.check(); c.Status != OK {
		t.Errorf("25 of 1000: %+v", c)
	}
}

// Claude Code's own sweep at a short retention, recent sessions written
// again since the count, and a count kept past 8 days: no warning.
func TestRetentionSweepIgnoresWhatIsExplained(t *testing.T) {
	f := newSweepFixture(t, 30)
	expiring := f.add(32, 40) // within 30 days at the count 5 days ago, past it now
	f.add(10, 20)
	f.record(5)
	remove(t, expiring)
	if c := f.check(); c.Status != OK {
		t.Errorf("Claude Code's own retention: %+v", c)
	}

	f = newSweepFixture(t, 3650)
	recent := f.add(1, 40) // written the day before the count: may still change
	f.add(100, 20)
	f.record(0)
	for _, p := range recent { // resumed since: their date moved to today
		_ = os.Chtimes(p, f.now, f.now)
	}
	if c := f.check(); c.Status != OK {
		t.Errorf("recent sessions written again: %+v", c)
	}

}

// 8 counts are kept: a sweep warns while one from before it is left, and
// no longer.
func TestRetentionSweepStaysForEightCounts(t *testing.T) {
	for last, want := range map[int]Status{7: Warn, 8: OK} { // the last count before the sweep
		f := newSweepFixture(t, 3650)
		old := f.add(400, 40)
		for i := 12; i >= 0; i-- {
			f.record(i)
			if i == last {
				remove(t, old)
			}
		}
		if c := f.check(); c.Status != want {
			t.Errorf("swept after the count %d days ago: %+v, want %s", last, c, want)
		}
	}
}

// 20 transcripts is the least a sweep is told by, whatever their share.
func TestRetentionSweepNeedsTwentyTranscripts(t *testing.T) {
	for n, want := range map[int]Status{19: OK, 20: Warn} {
		f := newSweepFixture(t, 3650)
		gone := f.add(300, n)
		f.add(200, 100-n)
		f.record(1)
		remove(t, gone)
		if c := f.check(); c.Status != want {
			t.Errorf("%d of 100: %+v, want %s", n, c, want)
		}
	}
}

// The retention bound is exact: at 30 days, the transcripts last written
// 29 days ago are compared, those of 30 days ago may be Claude Code's own
// removals.
func TestRetentionSweepBoundIsTheRetentionLessADay(t *testing.T) {
	for daysAgo, want := range map[int]Status{29: Warn, 30: OK} {
		f := newSweepFixture(t, 30)
		gone := f.add(daysAgo, 40)
		f.add(10, 20)
		f.record(5)
		remove(t, gone)
		if c := f.check(); c.Status != want {
			t.Errorf("written %d days ago: %+v, want %s", daysAgo, c, want)
		}
	}
}

// What Claude Code removed while its retention was short is no sweep once
// the user raised it, whichever count saw the short one; a retention
// lowered since is judged as it is now.
func TestRetentionSweepJudgesWithTheSmallestRetentionSince(t *testing.T) {
	for name, days := range map[string][3]int{ // in effect at each count, then now
		"raised since the count":    {30, 30, 3650},
		"short between two counts":  {3650, 30, 3650},
		"lowered since both counts": {3650, 3650, 30},
	} {
		f := newSweepFixture(t, days[0])
		old := f.add(100, 40)
		f.add(10, 20)
		f.record(3)
		f.retention(days[1])
		f.record(2)
		remove(t, old)
		f.retention(days[2])
		if c := f.check(); c.Status != OK {
			t.Errorf("%s: %+v", name, c)
		}
	}
}

// A sweep leaves nothing older than its period: a loss that spares the
// oldest days is a project deleted, however large; one that takes every
// day up to one it cuts in two is a sweep.
func TestRetentionSweepTakesTheOldestDaysFirst(t *testing.T) {
	f := newSweepFixture(t, 3650)
	f.add(400, 5)
	project := f.add(300, 60)
	f.add(200, 35)
	f.record(1)
	remove(t, project)
	if c := f.check(); c.Status != OK {
		t.Errorf("the oldest days intact: %+v", c)
	}

	f = newSweepFixture(t, 3650)
	remains := f.add(400, 5)
	project = append(f.add(400, 5), f.add(300, 60)...)
	f.record(1)
	remove(t, project)
	if c := f.check(); c.Status != OK {
		t.Errorf("a project with old transcripts deleted, others as old left: %+v", c)
	}

	remove(t, remains)
	if c := f.check(); c.Status != Warn || !strings.Contains(c.Summary, "70 of 70") {
		t.Errorf("nothing left: %+v", c)
	}

	f = newSweepFixture(t, 3650)
	swept := append(f.add(400, 10), f.add(300, 15)...)
	f.add(300, 5) // the sweep's hour falls on this day
	f.add(200, 10)
	f.record(1)
	remove(t, swept)
	if c := f.check(); c.Status != Warn || !strings.Contains(c.Summary, "25 of 40") {
		t.Errorf("a day cut in two: %+v", c)
	}
}

// A directory that cannot be read says nothing of its transcripts: no
// count is recorded, and doctor does not call them gone.
func TestRetentionSweepAnUnreadableDirectoryIsNotAllGone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file its permissions deny")
	}
	f := newSweepFixture(t, 3650)
	f.add(100, 40)
	f.record(1)
	for name, dir := range map[string]string{"projects": f.loc.Projects, "a project": filepath.Join(f.loc.Projects, "-proj")} {
		restore := testtool.DenyRead(t, dir)
		if err := f.recordAt(f.now); err == nil {
			t.Errorf("%s unreadable: recorded", name)
		}
		if counts, _ := LoadTranscriptCounts(f.state); len(counts) != 1 {
			t.Errorf("%s unreadable: %d counts", name, len(counts))
		}
		if c := f.check(); c.Status != Info || !strings.Contains(c.Summary, "not counted") {
			t.Errorf("%s unreadable: %+v", name, c)
		}
		restore()
	}
}

// One count per UTC day, the first: a second run the same day, after a
// sweep, does not replace the count from before it.
func TestRetentionSweepKeepsTheDaysFirstCount(t *testing.T) {
	f := newSweepFixture(t, 3650)
	old := f.add(400, 40)
	f.record(0)
	remove(t, old)
	for h := range 11 { // until 23:00 the same UTC day
		if err := f.recordAt(f.now.Add(time.Duration(h+1) * time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if counts, _ := LoadTranscriptCounts(f.state); len(counts) != 1 || !counts[0].At.Equal(f.now) {
		t.Errorf("counts %+v", counts)
	}
	if c := f.check(); c.Status != Warn {
		t.Errorf("%+v", c)
	}
	if err := f.recordAt(f.now.Add(12 * time.Hour)); err != nil { // the next day
		t.Fatal(err)
	}
	if counts, _ := LoadTranscriptCounts(f.state); len(counts) != 2 {
		t.Errorf("the next day's count: %+v", counts)
	}
}

// Counts are compared within one directory: another profile's, recorded
// the same day too, is neither a baseline nor evicts this one's.
func TestRetentionSweepComparesOneDirectory(t *testing.T) {
	f := newSweepFixture(t, 3650)
	f.add(400, 40)
	f.record(1)
	home := f.loc
	f.loc = claudecode.Locate("", func(string) string { return filepath.Join(filepath.Dir(f.state), "work") })
	if c := f.check(); c.Status != Info {
		t.Errorf("a profile never counted: %+v", c)
	}
	f.add(5, 1)
	for i := 8; i >= 0; i-- {
		f.record(i)
	}
	counts, _ := LoadTranscriptCounts(f.state)
	yesterday := f.now.AddDate(0, 0, -1)
	if n := len(slices.DeleteFunc(counts, func(c TranscriptCount) bool { return !c.At.Equal(yesterday) })); n != 2 {
		t.Errorf("%d counts of the day both were counted, want one each", n)
	}
	if c := f.check(); c.Status != OK {
		t.Errorf("the other profile: %+v", c)
	}
	f.loc = home
	_ = os.RemoveAll(filepath.Join(home.Projects, "-proj"))
	if c := f.check(); c.Status != Warn || !strings.Contains(c.Summary, "40 of 40") {
		t.Errorf("the first profile, swept: %+v", c)
	}
}
