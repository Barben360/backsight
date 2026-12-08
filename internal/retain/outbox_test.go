package retain

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/state"
)

func outbox(t *testing.T) Outbox {
	d := t.TempDir()
	return Outbox{Path: filepath.Join(d, "outbox", "notes.jsonl"), LockPath: filepath.Join(d, "locks", "outbox.lock"),
		QuarantinePath: filepath.Join(d, "quarantine", "notes.jsonl")}
}

var at = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

func TestNoteItem(t *testing.T) {
	n := NewNote("b", "decision", "billing", "Billing keeps PostgreSQL 16 for partial indexes.", at)
	it := n.Item("m1")
	if !strings.HasPrefix(n.DocumentID, "note:") || it.Strategy != "document" || it.DocumentID != n.DocumentID ||
		strings.Join(it.Tags, ",") != "project:billing,source:note,kind:decision,harness:claude-code" ||
		it.ObservationScopes[0][0] != "project:billing" || !it.Timestamp.Equal(at) || it.Metadata["kind"] != "decision" {
		t.Errorf("%+v", it)
	}
	if NewNote("b", "decision", "billing", "Billing keeps PostgreSQL 16 for partial indexes.", at).OperationID != n.OperationID {
		t.Error("operation id not deterministic")
	}
	if _, ok := it.Metadata["session"]; ok {
		t.Errorf("a note without a session names one: %v", it.Metadata)
	}
	// the session it was stored from goes with it, for review (memory notes)
	n.Session = "s-42"
	if it := n.Item("m1"); it.Metadata["session"] != "s-42" {
		t.Errorf("session metadata %v", it.Metadata)
	}
}

// A correction names the memories it replaces and what showed them wrong,
// in its document's metadata; any other note names neither.
func TestCorrectionNoteItemCarriesReplacesAndEvidence(t *testing.T) {
	n := NewNote("b", "correction", "billing", "Billing runs PostgreSQL 16.", at)
	if it := n.Item("m1"); len(it.Metadata) != 3 {
		t.Errorf("a plain note carries %v", it.Metadata)
	}
	n.Replaces, n.Evidence = []string{"id-1", "id-2"}, "psql --version printed 16.4"
	it := n.Item("m1")
	if it.Metadata["replaces"] != "id-1,id-2" || it.Metadata["evidence"] != "psql --version printed 16.4" || it.Metadata["kind"] != "correction" {
		t.Errorf("metadata %v", it.Metadata)
	}
	// kept through the outbox
	o := outbox(t)
	if _, err := o.Append(n); err != nil {
		t.Fatal(err)
	}
	notes, err := o.read()
	if err != nil || len(notes) != 1 || strings.Join(notes[0].Replaces, ",") != "id-1,id-2" || notes[0].Evidence != n.Evidence {
		t.Errorf("%+v %v", notes, err)
	}
}

func TestOutboxFlushSendsAndEmpties(t *testing.T) {
	e := newEnv(t)
	o := outbox(t)
	for _, text := range []string{"one", "two"} {
		if _, err := o.Append(NewNote("claude-memory", "lesson", "p", text, at)); err != nil {
			t.Fatal(err)
		}
	}
	res, err := o.Flush(context.Background(), e.f.Client, "claude-memory", "m1")
	if err != nil || res.Sent != 2 || len(e.hs.retains) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if n, _ := o.Pending(); n != 0 {
		t.Errorf("%d notes left", n)
	}
}

// Server busy: the note and everything after it stay, in order.
func TestOutboxKeepsOnRetryableError(t *testing.T) {
	e := newEnv(t)
	o := outbox(t)
	_, _ = o.Append(NewNote("b", "lesson", "p", "one", at))
	_, _ = o.Append(NewNote("b", "lesson", "p", "two", at))
	e.hs.status = http.StatusServiceUnavailable
	res, _ := o.Flush(context.Background(), e.f.Client, "b", "m1")
	notes, _ := o.read()
	if res.Kept != 2 || len(notes) != 2 || notes[0].Content != "one" || notes[0].Attempts != 1 || notes[0].LastError == "" || notes[1].Attempts != 0 {
		t.Errorf("%+v %+v", res, notes)
	}
	e.hs.status = 0
	if res, _ := o.Flush(context.Background(), e.f.Client, "b", "m1"); res.Sent != 2 {
		t.Errorf("%+v", res)
	}
}

func TestOutboxQuarantinesRefusedNotes(t *testing.T) {
	e := newEnv(t)
	o := outbox(t)
	_, _ = o.Append(NewNote("b", "lesson", "p", "one", at))
	e.hs.status = http.StatusUnprocessableEntity
	res, _ := o.Flush(context.Background(), e.f.Client, "b", "m1")
	if res.Quarantined != 1 {
		t.Errorf("%+v", res)
	}
	if n, _ := o.Pending(); n != 0 {
		t.Error("a refused note stayed queued")
	}
	if raw, _ := os.ReadFile(o.QuarantinePath); !strings.Contains(string(raw), `"content":"one"`) {
		t.Errorf("quarantine: %s", raw)
	}
}

func TestOutboxSizeLimits(t *testing.T) {
	o := outbox(t)
	o.WarnBytes, o.MaxBytes = 300, 600
	warn, err := o.Append(NewNote("b", "lesson", "p", "small", at))
	if warn || err != nil {
		t.Fatalf("%v %v", warn, err)
	}
	for i := 0; i < 5; i++ {
		warn, err = o.Append(NewNote("b", "lesson", "p", strings.Repeat("x", 150), at))
		if err != nil {
			break
		}
	}
	if !errors.Is(err, ErrOutboxFull) || !warn {
		t.Errorf("want a full outbox with a warning, got %v %v", warn, err)
	}
}

// Appenders queue for the lock, each holding it for one fsync'd write. A
// queue longer than a second (eight appends of 200 ms) loses none: each
// waits its turn (windows-latest once kept 15 of 20, the others refused
// after 50 tries of the lock, about 1 s). The wait's bound is the test's
// own, far past the queue: how long a queue the default 3 s drains is the
// disk's speed (on windows-latest under the other packages' tests a turn
// took over 600 ms, 200 ms of it the sleep, and the sixth of six appends
// was refused at 3 s); TestOutboxAppendWaitsPastASecondByDefault holds the
// default wait to its 1.5 s.
func TestOutboxConcurrentAppends(t *testing.T) {
	o := outbox(t)
	o.LockDeadline = time.Now().Add(time.Hour) // out of reach: go test's -timeout ends a hang first
	old := whileAppending
	whileAppending = func() { time.Sleep(200 * time.Millisecond) }
	t.Cleanup(func() { whileAppending = old })
	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := o.Append(NewNote("b", "lesson", "p", strings.Repeat("y", i+1), at))
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("an append was refused: %v", err)
		}
	}
	if got, _ := o.Pending(); got != n {
		t.Errorf("%d of %d notes", got, n)
	}
}

// holdLock takes o's lock as another live holder would, until release.
func holdLock(t *testing.T, o Outbox) (release func()) {
	t.Helper()
	l, err := state.TryAcquire(o.LockPath, "test holder")
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() { once.Do(func() { _ = l.Release() }) }
	t.Cleanup(release)
	return release
}

// stepLock runs the outbox lock's wait on a fake clock that starts at at:
// each pause of the wait moves it by the pause, at once, then calls step
// with the time waited so far. It returns that time.
func stepLock(t *testing.T, step func(waited time.Duration)) (waited func() time.Duration) {
	t.Helper()
	oldNow, oldAfter := lockNow, lockAfter
	t.Cleanup(func() { lockNow, lockAfter = oldNow, oldAfter })
	var mu sync.Mutex
	now := at
	lockNow = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	lockAfter = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		now = now.Add(d)
		w := now.Sub(at)
		mu.Unlock()
		step(w)
		c := make(chan time.Time, 1)
		c <- now
		return c
	}
	return func() time.Duration { mu.Lock(); defer mu.Unlock(); return now.Sub(at) }
}

// By default an append waits for a lock held 1.5 s, past the old 50 tries
// (about 1 s), and goes in once it is free.
func TestOutboxAppendWaitsPastASecondByDefault(t *testing.T) {
	o := outbox(t)
	release := holdLock(t, o)
	stepLock(t, func(waited time.Duration) {
		if waited >= 1500*time.Millisecond {
			release()
		}
	})
	if _, err := o.Append(NewNote("b", "lesson", "p", "waited", at)); err != nil {
		t.Fatalf("refused while the lock was held 1.5 s: %v", err)
	}
	if got, _ := o.Pending(); got != 1 {
		t.Errorf("%d notes, want the one", got)
	}
}

// LockDeadline is the caller's bound on the wait: a lock still held then
// refuses the append at that time, the outbox untouched. Without one, the
// wait is lockWait's 3 s.
func TestOutboxLockDeadlineBoundsTheWait(t *testing.T) {
	for _, c := range []struct {
		name     string
		deadline time.Duration // after the wait began; 0: none
		want     time.Duration
	}{
		{"its deadline", 300 * time.Millisecond, 300 * time.Millisecond},
		{"the default", 0, 3 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := outbox(t)
			holdLock(t, o)
			waited := stepLock(t, func(time.Duration) {})
			if c.deadline > 0 {
				o.LockDeadline = at.Add(c.deadline)
			}
			_, err := o.Append(NewNote("b", "lesson", "p", "refused", at))
			var held *state.HeldError
			if !errors.As(err, &held) {
				t.Fatalf("err %v, want the lock's holder", err)
			}
			if w := waited(); w != c.want {
				t.Errorf("refused after waiting %v, want %v", w, c.want)
			}
			if got, _ := o.Pending(); got != 0 {
				t.Errorf("%d notes queued by a refused append", got)
			}
		})
	}
}

// Flush's wait for the lock ends with its context: the context ends during
// the first pause, whose timer never fires, so a wait deaf to its context
// hangs until go test's -timeout.
func TestOutboxFlushWaitEndsWithItsContext(t *testing.T) {
	e := newEnv(t)
	o := outbox(t)
	_, _ = o.Append(NewNote("b", "lesson", "p", "one", at))
	holdLock(t, o)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldAfter := lockAfter
	t.Cleanup(func() { lockAfter = oldAfter })
	pauses := 0
	lockAfter = func(time.Duration) <-chan time.Time {
		pauses++
		cancel()
		return nil
	}
	if _, err := o.Flush(ctx, e.f.Client, "b", "m1"); err == nil || pauses != 1 {
		t.Errorf("flush under a held lock: %v after %d pauses, want an error at the first", err, pauses)
	}
	if got, _ := o.Pending(); got != 1 {
		t.Errorf("%d notes after the refused flush, want the one", got)
	}
}

// A crash mid-write leaves a torn last line: the other notes survive.
func TestOutboxToleratesATornLine(t *testing.T) {
	e := newEnv(t)
	o := outbox(t)
	_, _ = o.Append(NewNote("b", "lesson", "p", "whole", at))
	f, _ := os.OpenFile(o.Path, os.O_WRONLY|os.O_APPEND, 0o600)
	_, _ = f.WriteString(`{"operation_id":"x","conte`)
	_ = f.Close()
	if res, err := o.Flush(context.Background(), e.f.Client, "b", "m1"); err != nil || res.Sent != 1 {
		t.Errorf("%+v %v", res, err)
	}
}

func TestOutboxErrorClasses(t *testing.T) {
	for status, quarantined := range map[int]bool{400: true, 422: true, 401: false, 404: false, 302: false, 500: false} {
		e := newEnv(t)
		o := outbox(t)
		_, _ = o.Append(NewNote("b", "lesson", "p", "one", at))
		e.hs.status = status
		res, _ := o.Flush(context.Background(), e.f.Client, "b", "m1")
		if (res.Quarantined == 1) != quarantined || (res.Kept == 1) == quarantined {
			t.Errorf("HTTP %d: %+v", status, res)
		}
	}
}

// A note is never dropped because its quarantine record cannot be written.
func TestOutboxKeepsNoteWhenQuarantineFails(t *testing.T) {
	e := newEnv(t)
	o := outbox(t)
	_ = os.MkdirAll(o.QuarantinePath, 0o700) // a directory: appends fail
	_, _ = o.Append(NewNote("b", "lesson", "p", "one", at))
	e.hs.status = 422
	res, _ := o.Flush(context.Background(), e.f.Client, "b", "m1")
	if n, _ := o.Pending(); n != 1 || res.Quarantined != 0 {
		t.Errorf("note lost: pending %d, %+v", n, res)
	}
}

func TestRequeue(t *testing.T) {
	e := newEnv(t)
	o := outbox(t)
	_, _ = o.Append(NewNote("b", "lesson", "p", "one", at))
	e.hs.status = 422
	_, _ = o.Flush(context.Background(), e.f.Client, "b", "m1")
	if n, _ := o.Quarantined(); n != 1 {
		t.Fatalf("quarantined %d", n)
	}
	if n, err := o.Requeue(); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := o.Pending(); n != 1 {
		t.Errorf("pending %d", n)
	}
	if n, _ := o.Quarantined(); n != 0 {
		t.Errorf("still quarantined %d", n)
	}
}

// After a torn line, the next note starts on a new line and both survive.
func TestAppendAfterTornLine(t *testing.T) {
	o := outbox(t)
	_, _ = o.Append(NewNote("b", "lesson", "p", "before", at))
	f, _ := os.OpenFile(o.Path, os.O_WRONLY|os.O_APPEND, 0o600)
	_, _ = f.WriteString(`{"operation_id":"torn","conte`)
	_ = f.Close()
	if _, err := o.Append(NewNote("b", "lesson", "p", "after", at)); err != nil {
		t.Fatal(err)
	}
	notes, _ := o.read()
	if len(notes) != 2 || notes[0].Content != "before" || notes[1].Content != "after" {
		t.Errorf("%+v", notes)
	}
}

// store can append while a flush waits on a slow server; the new note is
// kept after the flush.
func TestAppendDuringSlowFlush(t *testing.T) {
	release := make(chan struct{})
	arrived := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case arrived <- struct{}{}:
		default:
		}
		<-release
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	t.Cleanup(srv.Close)
	c, _ := hindsight.New(srv.URL, "k", 5*time.Second)
	o := outbox(t)
	_, _ = o.Append(NewNote("b", "lesson", "p", "first", at))
	done := make(chan FlushResult)
	go func() { r, _ := o.Flush(context.Background(), c, "b", "m"); done <- r }()
	<-arrived // the flush is now waiting on the server
	if _, err := o.Append(NewNote("b", "lesson", "p", "during", at)); err != nil {
		t.Fatalf("append blocked by a flush in flight: %v", err)
	}
	close(release)
	r := <-done
	notes, _ := o.read()
	if r.Sent != 1 || len(notes) != 1 || notes[0].Content != "during" {
		t.Errorf("%+v %+v", r, notes)
	}
}

// A note failing MaxAttempts times goes to quarantine instead of blocking
// every note queued after it (M2 block 1 review).
func TestOutboxQuarantinesANoteThatKeepsFailing(t *testing.T) {
	e := newEnv(t)
	o := outbox(t)
	_, _ = o.Append(NewNote("b", "lesson", "p", "stuck", at))
	_, _ = o.Append(NewNote("b", "lesson", "p", "next", at))
	notes, _ := o.read()
	notes[0].Attempts = MaxAttempts - 1
	_ = o.rewrite(notes)
	e.hs.status = http.StatusInternalServerError
	res, _ := o.Flush(context.Background(), e.f.Client, "b", "m1")
	left, _ := o.read()
	if res.Quarantined != 1 || len(res.QuarantinedDocs) != 1 || len(left) != 1 || left[0].Content != "next" {
		t.Errorf("%+v %+v", res, left)
	}
	e.hs.status = 0
	if res, _ := o.Flush(context.Background(), e.f.Client, "b", "m1"); res.Sent != 1 || res.SentDocs[0] != left[0].DocumentID {
		t.Errorf("%+v", res)
	}
}

func TestSubagentNoteWithoutAgentTypeHasNoAgentTag(t *testing.T) {
	it := NewSubagentNote("b", "s1", "agent-7", "", "billing", "Found the leak.", at).Item("m1")
	if strings.Contains(strings.Join(it.Tags, ","), "agent:") || it.Metadata["agent_type"] != "" {
		t.Errorf("%+v", it)
	}
}

func TestSubagentNoteItem(t *testing.T) {
	n := NewSubagentNote("b", "s1", "agent-7", "Explore", "billing", "Found the leak in pool.go.", at)
	it := n.Item("m1")
	if n.DocumentID != "subagent:s1:agent-7" || it.Strategy != "subagent" || strings.Join(it.Tags, ",") != "project:billing,source:subagent,harness:claude-code,agent:Explore" ||
		len(it.ObservationScopes) != 1 || len(it.ObservationScopes[0]) != 1 || it.ObservationScopes[0][0] != "project:billing" ||
		it.Metadata["source"] != "subagent" || it.Metadata["agent_type"] != "Explore" {
		t.Errorf("%+v %+v", n, it)
	}
	// the session it came from, in the metadata key a note uses
	if n.Session != "s1" || it.Metadata["session"] != "s1" {
		t.Errorf("session: %q %v", n.Session, it.Metadata)
	}
}

func TestOutboxLimitsDefaultsAndMB(t *testing.T) {
	if w, m := (Outbox{}).Limits(); w != 50<<20 || m != 500<<20 {
		t.Errorf("defaults: %d %d", w, m)
	}
	if w, m := (Outbox{}).WithLimitsMB(3, 7).Limits(); w != 3<<20 || m != 7<<20 {
		t.Errorf("configured: %d %d", w, m)
	}
	if w, m := (Outbox{}).WithLimitsMB(0, 0).Limits(); w != 50<<20 || m != 500<<20 {
		t.Errorf("zero keeps the defaults: %d %d", w, m)
	}
}

// A max of 1 MB refuses at 1 MB, where the default would take the note;
// a warn of 1 MB warns where the default would not.
func TestOutboxConfiguredLimitsAreHonoured(t *testing.T) {
	o := outbox(t).WithLimitsMB(1, 2)
	_ = os.MkdirAll(filepath.Dir(o.Path), 0o700)
	big := strings.Repeat("x", 1<<20+10)
	if err := os.WriteFile(o.Path, []byte(big+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	warn, err := o.Append(NewNote("b", "lesson", "p", "past warn", at))
	if err != nil || !warn {
		t.Fatalf("1 MB queued, warn 1 MB: want a warning and the note kept, got %v %v", warn, err)
	}
	if err := os.WriteFile(o.Path, []byte(strings.Repeat("x", 2<<20)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Append(NewNote("b", "lesson", "p", "refused", at)); !errors.Is(err, ErrOutboxFull) {
		t.Fatalf("2 MB queued, max 2 MB: want ErrOutboxFull, got %v", err)
	}
	if _, err := outbox(t).Append(NewNote("b", "lesson", "p", "default", at)); err != nil {
		t.Errorf("the default still takes notes: %v", err)
	}
}

// A gate that refuses (connect started this PC's sends over) sends no
// note: every note stays as it was, and Flush says why. It is asked
// before each note: one that refuses from the second note on lets the
// first go, and keeps the second unsent.
func TestOutboxGateKeepsEveryNote(t *testing.T) {
	e := newEnv(t)
	o := outbox(t)
	_, _ = o.Append(NewNote("b", "lesson", "p", "one", at))
	_, _ = o.Append(NewNote("b", "lesson", "p", "two", at))
	gate := errors.New("started over")
	o.Gate = func() error { return gate }
	_, err := o.Flush(context.Background(), e.f.Client, "b", "m1")
	if !errors.Is(err, gate) || len(e.hs.retains) != 0 {
		t.Fatalf("flush: %v, %d retained", err, len(e.hs.retains))
	}
	notes, _ := o.read()
	if len(notes) != 2 || notes[0].Content != "one" || notes[1].Content != "two" || notes[0].Attempts != 0 || notes[1].Attempts != 0 || notes[0].LastError != "" {
		t.Errorf("kept: %+v", notes)
	}

	// Open for the first note, its send and the look after it; shut from
	// the second note on.
	asked := 0
	o.Gate = func() error {
		if asked++; asked > 2 {
			return gate
		}
		return nil
	}
	res, err := o.Flush(context.Background(), e.f.Client, "b", "m1")
	if !errors.Is(err, gate) || len(e.hs.retains) != 1 || res.Sent != 1 {
		t.Fatalf("flush: %+v %v, %d retained", res, err, len(e.hs.retains))
	}
	if notes, _ := o.read(); len(notes) != 1 || notes[0].Content != "two" || notes[0].Attempts != 0 {
		t.Errorf("kept: %+v, want the second note unsent", notes)
	}
}

// A gate that shuts during a send (connect started over while the note
// went to the old server) keeps that note queued for the next server,
// operation ids being per server, and sends nothing more.
func TestOutboxGateShutDuringASendKeepsTheNote(t *testing.T) {
	e := newEnv(t)
	o := outbox(t)
	_, _ = o.Append(NewNote("b", "lesson", "p", "one", at))
	_, _ = o.Append(NewNote("b", "lesson", "p", "two", at))
	gate := errors.New("started over")
	asked := 0
	o.Gate = func() error {
		if asked++; asked > 1 {
			return gate
		}
		return nil
	}
	res, err := o.Flush(context.Background(), e.f.Client, "b", "m1")
	if !errors.Is(err, gate) || len(e.hs.retains) != 1 || res.Sent != 0 || len(res.SentDocs) != 0 {
		t.Fatalf("flush: %+v %v, %d retained (want the first note's send only)", res, err, len(e.hs.retains))
	}
	notes, _ := o.read()
	if len(notes) != 2 || notes[0].Content != "one" || notes[1].Content != "two" || notes[0].Attempts != 0 || notes[1].Attempts != 0 {
		t.Errorf("kept: %+v, want both notes as they were", notes)
	}
}

func TestOutboxOldest(t *testing.T) {
	o := outbox(t)
	if got, err := o.Oldest(); err != nil || !got.IsZero() {
		t.Errorf("no outbox: %v, %v; want zero", got, err)
	}
	later := NewNote("b", "decision", "p", "later", at.Add(time.Hour))
	earlier := NewNote("b", "decision", "p", "earlier", at)
	for _, n := range []Note{later, earlier} { // the earlier one second
		if _, err := o.Append(n); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := o.Oldest(); err != nil || !got.Equal(at) {
		t.Errorf("oldest %v, %v; want %v", got, err, at)
	}
	if err := os.WriteFile(o.Path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := o.Oldest(); err != nil || !got.IsZero() {
		t.Errorf("empty outbox: %v, %v; want zero", got, err)
	}
}

// Decision 0096 §8: the bank labels plans (kind plan) from sessions, but
// a note never offers it: sessions hold plans, agents store durable facts.
func TestNoteKindsLeavePlansToSessions(t *testing.T) {
	want := []string{"convention", "correction", "decision", "lesson", "pitfall", "state"}
	var got []string
	for k := range Kinds {
		got = append(got, k)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("note kinds = %v, want %v (no plan)", got, want)
	}
}
