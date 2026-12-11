package doctor

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/Barben360/backsight/internal/claudecode"
	"github.com/Barben360/backsight/internal/fsutil"
)

// A retention sweep (decision 0099 §5): a Claude Code session started
// with its own cleanupPeriodDays deletes the user's transcripts older than
// that, which backsight rebuilds from. jobs maintain counts the
// transcripts by the day they were last written, once a day, from their
// metadata alone (never their contents); doctor compares today's count
// with the counts kept, and only reads.

const (
	transcriptCountsKept = 8    // daily counts: a sweep stays visible about a week
	sweepMinLost         = 20   // a user deleting a few sessions is no sweep
	sweepMinShare        = 0.10 // of the transcripts the count compared
	dayLayout            = "2006-01-02"
)

// TranscriptCount is one daily count: how many transcripts of Dir were
// last written on each UTC day, and the retention in effect then.
type TranscriptCount struct {
	At        time.Time      `json:"at"`
	Dir       string         `json:"dir"`
	Retention int            `json:"retention_days"`
	Days      map[string]int `json:"days"`
}

func (c TranscriptCount) day() string { return c.At.UTC().Format(dayLayout) }

// TranscriptCountsFile keeps the daily counts, oldest first.
func TranscriptCountsFile(stateDir string) string {
	return filepath.Join(stateDir, "transcript-days.jsonl")
}

// countTranscripts counts projects/<project>/<session>.jsonl, as
// claudecode.ScanTranscripts does, by the UTC day each was last written.
// A missing directory counts none; one that cannot be read, or a project
// in it, is an error: its transcripts are not known to be gone.
func countTranscripts(projectsDir string) (map[string]int, error) {
	days := map[string]int{}
	projects, err := os.ReadDir(projectsDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, p := range projects {
		dir := filepath.Join(projectsDir, p.Name())
		if fi, err := os.Stat(dir); err == nil && !fi.IsDir() {
			continue
		}
		files, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed meanwhile, or a dangling link
		}
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if filepath.Ext(f.Name()) != ".jsonl" {
				continue
			}
			fi, err := os.Stat(filepath.Join(dir, f.Name()))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if fi.Mode().IsRegular() {
				days[fi.ModTime().UTC().Format(dayLayout)]++
			}
		}
	}
	return days, nil
}

// RecordTranscripts keeps the count of loc's transcripts at at (jobs
// maintain), one per directory and UTC day, the day's first: a second run
// after a sweep must not replace the count from before it. It keeps the
// directory's last transcriptCountsKept, and those of another profile for
// as many days. Nothing is recorded without a projects directory, for one
// or a retention that cannot be read, nor over a file that cannot be read.
func RecordTranscripts(stateDir string, loc claudecode.Location, managedDir string, at time.Time) error {
	if fi, err := os.Stat(loc.Projects); err != nil || !fi.IsDir() {
		return nil
	}
	all, err := LoadTranscriptCounts(stateDir)
	if err != nil {
		return err
	}
	c := TranscriptCount{At: at.UTC(), Dir: loc.Projects}
	if slices.ContainsFunc(all, func(o TranscriptCount) bool { return o.Dir == c.Dir && o.day() == c.day() }) {
		return nil
	}
	ret, err := claudecode.ReadRetention(loc, managedDir)
	if err != nil {
		return err
	}
	c.Retention = ret.EffectiveDays
	if c.Days, err = countTranscripts(loc.Projects); err != nil {
		return err
	}
	all = append(all, c)
	own := len(countsOf(all, c.Dir))
	all = slices.DeleteFunc(all, func(o TranscriptCount) bool {
		if o.Dir != c.Dir {
			return o.At.Before(at.AddDate(0, 0, -transcriptCountsKept))
		}
		own--
		return own >= transcriptCountsKept
	})
	var buf []byte
	for _, c := range all {
		raw, _ := json.Marshal(c)
		buf = append(append(buf, raw...), '\n')
	}
	return fsutil.WriteAtomic(TranscriptCountsFile(stateDir), buf, 0o600)
}

// countsOf are the counts of dir, in order.
func countsOf(all []TranscriptCount, dir string) []TranscriptCount {
	var out []TranscriptCount
	for _, c := range all {
		if c.Dir == dir {
			out = append(out, c)
		}
	}
	return out
}

// LoadTranscriptCounts reads the kept counts, oldest first; lines that do
// not parse are skipped.
func LoadTranscriptCounts(stateDir string) ([]TranscriptCount, error) {
	fh, err := os.Open(TranscriptCountsFile(stateDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = fh.Close() }()
	var out []TranscriptCount
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		var c TranscriptCount
		if json.Unmarshal(sc.Bytes(), &c) == nil && !c.At.IsZero() {
			out = append(out, c)
		}
	}
	return out, sc.Err()
}

// sweepLoss compares an earlier count with today's, over the days at least
// two days before the count's own (a recent session may still be written)
// and within retention, less a day (older ones Claude Code's own sweep may
// remove): of is how many transcripts the count had there, lost how many a
// sweep can have taken, first and last the days those were last written
// on. A sweep leaves nothing older than its period, so the days are read
// from the oldest and a loss past the first one that still has a
// transcript is something else: a project deleted, sessions resumed.
func sweepLoss(prev TranscriptCount, now map[string]int, retention int, at time.Time) (lost, of int, first, last string) {
	upper := prev.At.UTC().Truncate(24*time.Hour).AddDate(0, 0, -2).Format(dayLayout)
	lower := at.UTC().Truncate(24*time.Hour).AddDate(0, 0, -(retention - 1)).Format(dayLayout)
	var days []string
	for day, n := range prev.Days {
		if day >= lower && day <= upper && n > 0 {
			days = append(days, day)
			of += n
		}
	}
	slices.Sort(days)
	for _, day := range days {
		if gone := prev.Days[day] - now[day]; gone > 0 {
			lost += gone
			if first == "" {
				first = day
			}
			last = day
		}
		if now[day] > 0 {
			break
		}
	}
	return lost, of, first, last
}

// checkRetentionSweep is the retention-sweep check: today's transcripts
// compared with each daily count kept of the same directory, warning on the
// largest loss. A loss is judged with the smallest retention in effect
// from that count to now: raising it later does not make a sweep of what
// Claude Code itself removed before.
func checkRetentionSweep(loc claudecode.Location, managedDir, stateDir string, now time.Time) Check {
	c := Check{ID: "retention-sweep", Status: OK}
	counts, err := LoadTranscriptCounts(stateDir)
	if err != nil {
		c.Status, c.Summary, c.Detail = Warn, "cannot read the daily transcript counts", err.Error()
		return c
	}
	if counts = countsOf(counts, loc.Projects); len(counts) == 0 {
		c.Status, c.Summary = Info, "no daily transcript count yet: jobs maintain records one each day"
		if _, err := os.Stat(loc.Projects); errors.Is(err, fs.ErrNotExist) {
			c.Summary = "no Claude Code transcripts on this PC" // Codex only, say
		}
		return c
	}
	ret, err := claudecode.ReadRetention(loc, managedDir)
	if err != nil {
		c.Status, c.Summary, c.Detail = Info, "cannot read the transcript retention", err.Error()
		return c
	}
	today, err := countTranscripts(loc.Projects)
	if err != nil {
		c.Status, c.Summary, c.Detail = Info, "transcripts not counted", err.Error()
		return c
	}
	var worst struct {
		lost, of    int
		first, last string
		since       time.Time
	}
	retention := ret.EffectiveDays
	for _, prev := range slices.Backward(counts) {
		retention = min(retention, prev.Retention)
		if total(today) >= total(prev.Days) {
			// as many as then: copied back without their dates, not
			// swept (a small sweep hidden by new sessions is the cost)
			continue
		}
		lost, of, first, last := sweepLoss(prev, today, retention, now)
		if lost >= worst.lost && lost > 0 {
			worst.lost, worst.of, worst.first, worst.last, worst.since = lost, of, first, last, prev.At
		}
	}
	oldest := counts[0].At.UTC().Format(dayLayout)
	if worst.lost == 0 {
		c.Summary = "no transcript gone since " + oldest
		return c
	}
	span := worst.first
	if worst.last != worst.first {
		span += " to " + worst.last
	}
	gone := fmt.Sprintf("%d of %d transcripts last written %s are gone since %s", worst.lost, worst.of, span, worst.since.UTC().Format(dayLayout))
	if worst.lost < sweepMinLost || float64(worst.lost) < sweepMinShare*float64(worst.of) {
		c.Summary, c.Detail = "no retention sweep since "+oldest, gone
		return c
	}
	c.Status, c.Summary = Warn, gone+": a retention sweep may have deleted them"
	c.Detail = "backsight rebuilds and backfills from these transcripts; a Claude Code session started with its own --settings naming a short cleanupPeriodDays sweeps the whole config directory"
	c.Fix = "restore " + loc.Projects + " from a backup while one still holds them, keeping the files' dates (cp -a, rsync -a); then look for the program that starts sessions with its own cleanupPeriodDays (leave it out, or set 36500)"
	return c
}

// total is how many transcripts a count holds, all days together.
func total(days map[string]int) int {
	n := 0
	for _, d := range days {
		n += d
	}
	return n
}

// WiredLocation is the Claude Code directory whose transcripts backsight
// reads (Profile, else the one Getenv names): what jobs maintain counts
// and doctor compares. A scheduled job has no CLAUDE_CONFIG_DIR of its own.
func (e Env) WiredLocation() claudecode.Location {
	if e.Profile == "" {
		return claudecode.Locate(e.Home, e.Getenv)
	}
	return claudecode.Locate(e.Home, func(k string) string {
		if k == "CLAUDE_CONFIG_DIR" {
			return e.Profile
		}
		return ""
	})
}
