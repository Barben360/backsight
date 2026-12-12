package retain

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A release outlives its session's cursor, lost between the release and
// its flush (removed, or dropped by retain retry-quarantine): the flush
// sends the released turn alone, the one kept out when it ran staying
// held, and the record of the release is dropped once a flush is past it.
func TestAReleaseOutlivesItsLostCursor(t *testing.T) {
	for _, how := range []string{"removed", "retry-quarantine"} {
		t.Run(how, func(t *testing.T) {
			e := neverSentHeld(t)
			e.applyRelease()
			if how == "removed" {
				e.loseCursors()
			} else {
				c, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1")
				c.Quarantined = true
				if err := SaveCursor(e.f.Dirs.CursorsDir(), "s1", c); err != nil {
					t.Fatal(err)
				}
				if got, err := ReleaseQuarantine(e.f.Dirs.CursorsDir(), "s1"); err != nil || len(got) != 1 {
					t.Fatalf("retry-quarantine: %v %v", got, err)
				}
			}
			from := len(e.hs.retains)
			e.clock = e.clock.Add(time.Hour)
			e.flush("s1", Options{})
			if !e.sentText(from, "PENDINGWORK") || e.sentText(from, "VAULTWORK") || e.sentText(from, "alpha later") || e.sentText(from, "alpha one") {
				t.Errorf("after the cursor was %s: %v", how, e.hs.retains[from:])
			}
			e.clock = e.clock.Add(time.Hour)
			e.flush("s1", Options{})
			if m, err := releaseMarks(e.f.Dirs.State); err != nil || len(m) != 0 {
				t.Errorf("the release's record outlives it: %v %v", m, err)
			}
		})
	}
}

// A release changes nothing when the session's transcript cannot be read
// to place an earlier release's hold: neither the cursor nor the record of
// the release.
func TestAReleaseThatCannotReadItsTranscriptChangesNothing(t *testing.T) {
	e := neverSentHeld(t)
	p := e.release()
	r := p.Resends[0]
	if err := e.f.ApplyResendNamed(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	before, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1")
	marks, _ := releaseMarks(e.f.Dirs.State)
	r.Transcript, r.Release = filepath.Join(e.dir, "gone.jsonl"), []string{"u9"}
	err := e.f.ApplyResendNamed(t.Context(), r)
	if err == nil || !ChangedNothing(err) {
		t.Fatalf("a transcript that cannot be read: %v", err)
	}
	after, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1")
	if !reflect.DeepEqual(before.Release, after.Release) {
		t.Errorf("the cursor's release changed: %+v, was %+v", after.Release, before.Release)
	}
	if now, _ := releaseMarks(e.f.Dirs.State); !reflect.DeepEqual(now, marks) {
		t.Errorf("the record of the release changed: %+v, was %+v", now, marks)
	}
	var unchanged unchangedError
	if !errors.As(err, &unchanged) {
		t.Errorf("not reported as changing nothing: %T", err)
	}
}

// A release sent again whole leaves no mark behind: the session is sent
// by today's rules.
func TestAWholeResendDropsAReleasesMark(t *testing.T) {
	e := neverSentHeld(t)
	e.applyRelease()
	if m, _ := releaseMarks(e.f.Dirs.State); len(m["s1"].Records) == 0 {
		t.Fatalf("the release is not recorded: %+v", m)
	}
	e.f.Failed = map[string]time.Time{"s1": e.clock}
	p := e.release()
	if p.Resends[0].ReleaseOnly {
		t.Fatalf("a failed session released alone: %+v", p.Resends[0])
	}
	if err := e.f.ApplyResendNamed(t.Context(), p.Resends[0]); err != nil {
		t.Fatal(err)
	}
	if m, err := releaseMarks(e.f.Dirs.State); err != nil || len(m) != 0 {
		t.Errorf("a whole re-send keeps the release's mark: %v %v", m, err)
	}
}

// A record of the releases that cannot be read makes a released session
// without a cursor wait, sending nothing; a session never released is
// flushed as usual.
func TestAnUnreadableReleaseRecordStopsOnlyAReleasedSession(t *testing.T) {
	for _, released := range []bool{true, false} {
		e := neverSentHeld(t)
		if released {
			e.applyRelease()
		}
		e.loseCursors()
		if err := os.WriteFile(releaseMarksFile(e.f.Dirs.State), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		from := len(e.hs.retains)
		e.clock = e.clock.Add(time.Hour)
		r := e.flush("s1", Options{})
		if stopped := r.Status == Retry && len(e.hs.retains) == from; stopped != released {
			t.Errorf("released %v: %+v, %d sent", released, r, len(e.hs.retains)-from)
		}
	}
}

// A transcript rewritten without the last record a release holds up to
// leaves nothing to hold: its flush drops the mark, the record of it too.
func TestAReleaseWhoseLastRecordIsGoneIsDropped(t *testing.T) {
	e := neverSentHeld(t)
	e.applyRelease()
	file := filepath.Join(e.dir, "s1.jsonl")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for l := range strings.Lines(string(raw)) {
		if !strings.Contains(l, `"u4"`) {
			kept = append(kept, l)
		}
	}
	if len(kept) == len(strings.Split(strings.TrimSpace(string(raw)), "\n")) {
		t.Fatal("no record u4 in the transcript")
	}
	if err := os.WriteFile(file, []byte(strings.Join(kept, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	e.clock = e.clock.Add(time.Hour)
	e.flush("s1", Options{})
	c, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1")
	if m, err := releaseMarks(e.f.Dirs.State); err != nil || len(m) != 0 || c.Release != nil {
		t.Errorf("a mark left: %v %v, cursor %+v", m, err, c.Release)
	}
}

// A release pending when connect moves to another server holds back only
// what this PC never sent: the turns it sent the server before go to the
// new one, the one kept out when it ran stays out. So does a mark left
// behind once its flush was done (a failed drop).
func TestAReleasePendingAcrossConnectHoldsOnlyWhatWasNeverSent(t *testing.T) {
	for _, stale := range []bool{false, true} {
		e := neverSentHeld(t)
		e.applyRelease()
		if stale {
			e.clock = e.clock.Add(time.Hour)
			e.flush("s1", Options{})
			if err := setReleaseMark(e.f.Dirs.State, "s1", ReleaseMark{Records: []string{"u2"}, Last: "u4"}); err != nil {
				t.Fatal(err)
			}
		}
		e.connectAside(true, true)
		from := len(e.hs.retains)
		e.clock = e.clock.Add(time.Hour)
		e.flush("s1", Options{IgnoreSince: true})
		if !e.sentText(from, "alpha one") || !e.sentText(from, "alpha later") || !e.sentText(from, "PENDINGWORK") || e.sentText(from, "VAULTWORK") {
			t.Errorf("stale %v: %v", stale, e.hs.retains[from:])
		}
	}
}

// With the record of the releases and that of the turns released both
// unreadable, a flush without a cursor cannot tell whether its session was
// released: it waits, naming both files.
func TestBothReleaseRecordsUnreadableWaitNamingBoth(t *testing.T) {
	e := neverSentHeld(t)
	e.loseCursors()
	for _, f := range []string{releaseMarksFile(e.f.Dirs.State), releasedHeldFile(e.f.Dirs.State)} {
		if err := os.WriteFile(f, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	from := len(e.hs.retains)
	r := e.flush("s1", Options{})
	if r.Status != Retry || len(e.hs.retains) != from || !strings.Contains(r.Detail, releaseMarksFile(e.f.Dirs.State)) || !strings.Contains(r.Detail, releasedHeldFile(e.f.Dirs.State)) {
		t.Errorf("%+v, %d sent", r, len(e.hs.retains)-from)
	}
}
