package doctor

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/retain"
)

// failedOp is a failed operation the outage server lists.
type failedOp struct {
	typ, doc string
	at       time.Time
}

// outageServer answers like fakeHandler, with the failed operations
// given (any type, newest first, paged by limit and offset, filtered by
// type when asked), the retains completed at the times given, and
// failedConsolidation in the stats.
func outageServer(t *testing.T, failed []failedOp, completed []time.Time, failedConsolidation int) *httptest.Server {
	t.Helper()
	return stallingServer(t, failed, completed, failedConsolidation, -1)
}

// stallingServer is outageServer whose listing of the failed operations
// (all types) never answers a page from offset stallFrom on (-1: none),
// until the request is given up.
func stallingServer(t *testing.T, failed []failedOp, completed []time.Time, failedConsolidation, stallFrom int) *httptest.Server {
	t.Helper()
	failed = slices.Clone(failed)
	slices.SortFunc(failed, func(a, b failedOp) int { return b.at.Compare(a.at) })
	completed = slices.Clone(completed)
	slices.SortFunc(completed, func(a, b time.Time) int { return b.Compare(a) })
	stats := `{"total_nodes":3,"failed_operations":` + strconv.Itoa(len(failed)) + `,"failed_consolidation":` + strconv.Itoa(failedConsolidation) + `}`
	next := fakeHandler(map[string]reply{statsPath: {200, stats}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/v1/default/banks/coding-agent%3A%3Amemoire/operations" {
			next.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		var all []string
		switch q.Get("status") {
		case "failed":
			for i, op := range failed {
				if typ := q.Get("type"); typ == "" || typ == op.typ {
					ts := op.at.UTC().Format(time.RFC3339)
					all = append(all, `{"id":"f`+strconv.Itoa(i)+`","operation_type":"`+op.typ+`","status":"failed","document_id":"`+op.doc+`","created_at":"`+ts+`","updated_at":"`+ts+`"}`)
				}
			}
		case "completed":
			for i, at := range completed {
				if typ := q.Get("type"); typ == "" || typ == "retain" {
					ts := at.UTC().Format(time.RFC3339)
					all = append(all, `{"id":"c`+strconv.Itoa(i)+`","operation_type":"retain","status":"completed","created_at":"`+ts+`","updated_at":"`+ts+`"}`)
				}
			}
		}
		off, _ := strconv.Atoi(q.Get("offset"))
		if q.Get("status") == "failed" && q.Get("type") == "" && stallFrom >= 0 && off >= stallFrom {
			<-r.Context().Done()
			return
		}
		lim, _ := strconv.Atoi(q.Get("limit"))
		page := []string{}
		for i := off; i < len(all) && len(page) < lim; i++ {
			page = append(page, all[i])
		}
		_, _ = w.Write([]byte(`{"total":` + strconv.Itoa(len(all)) + `,"operations":[` + strings.Join(page, ",") + `]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// day is 2026's day at hour:00 UTC.
func day(month time.Month, d, hour int) time.Time {
	return time.Date(2026, month, d, hour, 0, 0, 0, time.UTC)
}

// sentHere makes session sid one this PC sent: its cursor names a
// transcript still on this PC.
func (f *fixture) sentHere(sid string) {
	f.t.Helper()
	p := filepath.Join(f.home, ".claude", "projects", "-w", sid+".jsonl")
	put(f.t, p, "{}\n", 0o600)
	if err := retain.SaveCursor(f.env.Dirs.CursorsDir(), sid, retain.Cursor{Transcript: p}); err != nil {
		f.t.Fatal(err)
	}
}

// outage: the provider rejected the key from 2026-10-29 to 2026-11-02;
// the retains of three sessions failed (two of this PC, one of another
// PC), then retains completed again.
var (
	outage = []failedOp{
		{"retain", "conversation:aaaaaaaa-1111", day(10, 29, 9)},
		{"retain", "conversation:aaaaaaaa-1111#part2", day(10, 30, 9)},
		{"retain", "conversation:bbbbbbbb-2222@beta", day(11, 2, 8)},
		{"retain", "conversation:cccccccc-other-pc", day(10, 31, 9)},
	}
	afterOutage = []time.Time{day(11, 2, 9), day(12, 7, 9)}
)

// 36 days after an outage, doctor still names the sessions of this PC it
// left missing from memory, and a --since that reaches the outage's
// first failure (issue 403): the plan's default 30 days no longer do. The
// bank check, past its week, says the same day in its fix.
func TestDoctorStillNamesAnOutageMonthsOld(t *testing.T) {
	f := newFixture(t)
	f.env.Now = func() time.Time { return day(12, 8, 12) }
	f.reference(outageServer(t, outage, afterOutage, 0).URL)
	f.sentHere("aaaaaaaa-1111")
	f.sentHere("bbbbbbbb-2222")
	r := f.run()
	c := check(t, r, "replace-unconfirmed")
	if c.Status != Warn || !strings.HasPrefix(c.Summary, "2 session(s) of this PC") ||
		!strings.Contains(c.Detail, "since 2026-10-30: aaaaaaaa, bbbbbbbb") ||
		!strings.Contains(c.Fix, "backsight retain resend-failed --plan --since 2026-10-30") {
		t.Errorf("replace-unconfirmed: %+v", c)
	}
	b := check(t, r, "bank")
	if b.Status != Info || !strings.Contains(b.Detail, "4 failed operations (4 retain)") ||
		!strings.Contains(b.Fix, "backsight retain resend-failed --plan --since 2026-10-29") {
		t.Errorf("bank: %+v", b)
	}
}

// Once each session is sent again (or dismissed), nothing is left: the
// check is ok, however old or recent the outage; a failure after that
// names the session again.
func TestDoctorIsOkOnceTheSessionsAreRecovered(t *testing.T) {
	f := newFixture(t)
	f.env.Now = func() time.Time { return day(12, 8, 12) }
	f.reference(outageServer(t, outage, afterOutage, 0).URL)
	f.sentHere("aaaaaaaa-1111")
	f.sentHere("bbbbbbbb-2222")
	if err := retain.RecordFailedResend(f.env.Dirs.State, "aaaaaaaa-1111", day(12, 8, 10)); err != nil {
		t.Fatal(err)
	}
	if c := check(t, f.run(), "replace-unconfirmed"); c.Status != Warn || !strings.HasPrefix(c.Summary, "1 session(s)") || !strings.Contains(c.Detail, "since 2026-11-02: bbbbbbbb") {
		t.Errorf("one left: %+v", c)
	}
	if err := retain.DismissFailed(f.env.Dirs.State, []string{"bbbbbbbb-2222"}, day(12, 8, 11)); err != nil {
		t.Fatal(err)
	}
	if c := check(t, f.run(), "replace-unconfirmed"); c.Status != OK || c.Detail != "" {
		t.Errorf("all recovered: %+v", c)
	}
	f = newFixture(t)
	f.env.Now = func() time.Time { return day(12, 8, 12) }
	f.reference(outageServer(t, append(slices.Clone(outage), failedOp{"retain", "conversation:aaaaaaaa-1111", day(12, 8, 11)}), afterOutage, 0).URL)
	f.sentHere("aaaaaaaa-1111")
	if err := retain.RecordFailedResend(f.env.Dirs.State, "aaaaaaaa-1111", day(12, 8, 10)); err != nil {
		t.Fatal(err)
	}
	if c := check(t, f.run(), "replace-unconfirmed"); c.Status != Warn || !strings.Contains(c.Detail, "since 2026-12-08: aaaaaaaa") {
		t.Errorf("failed again: %+v", c)
	}
}

// A part this PC gave up, however long ago, is named until its session is
// sent again; one whose transcript is gone from this PC is not (nothing
// to send it from), nor one of a session this PC never sent.
func TestDoctorNamesGivenUpPartsWithNoWindow(t *testing.T) {
	f := newFixture(t)
	now := day(12, 8, 12)
	f.env.Now = func() time.Time { return now }
	old := day(9, 1, 10)
	put(t, filepath.Join(f.env.Dirs.TelemetryDir(), "events-2026-09.jsonl"),
		unconfirmedEvent(old, "dddddddd-4444", "conversation:dddddddd-4444")+unconfirmedEvent(old, "eeeeeeee-5555", "conversation:eeeeeeee-5555"), 0o600)
	f.sentHere("dddddddd-4444")
	c := check(t, f.run(), "replace-unconfirmed")
	if c.Status != Warn || !strings.HasPrefix(c.Summary, "1 session(s)") || !strings.Contains(c.Detail, "since 2026-09-01: dddddddd") ||
		!strings.Contains(c.Fix, "--since 2026-09-01") || !strings.Contains(c.Detail, "the server's failed retains were not read") {
		t.Errorf("%+v", c)
	}
}

// A failed operation that is not a retain is named by its type and count,
// warns for 7 days after its latest failure, then is information (issue
// 403): before, it warned for good.
func TestBankNamesOtherFailedOperationsAndAgesThemOut(t *testing.T) {
	failed := []failedOp{{"consolidation", "", day(11, 15, 10)}}
	for _, tc := range []struct {
		now    time.Time
		status Status
		says   string
	}{
		{day(11, 18, 10), Warn, "this warning ends on 2026-11-22 10:00 UTC"},
		{day(11, 23, 10), Info, "(more than 7 days ago)"},
	} {
		f := newFixture(t)
		f.env.Now = func() time.Time { return tc.now }
		f.reference(outageServer(t, failed, afterOutage, 0).URL)
		c := check(t, f.run(), "bank")
		if c.Status != tc.status || !strings.Contains(c.Detail, "1 failed operations (1 consolidation)") ||
			!strings.Contains(c.Detail, "the last consolidation failed 2026-11-15 10:00 UTC") || !strings.Contains(c.Detail, tc.says) ||
			strings.Contains(c.Fix, "resend-failed") {
			t.Errorf("at %s: %+v", tc.now, c)
		}
	}
}

// Failed consolidations say what they are and what recovers them: the
// server does not retry them, and its UI's Recover all does; they warn
// however old they are, as their facts stay out of recall.
func TestBankExplainsFailedConsolidations(t *testing.T) {
	f := newFixture(t)
	f.env.Now = func() time.Time { return day(12, 8, 12) }
	f.reference(outageServer(t, nil, afterOutage, 10).URL)
	c := check(t, f.run(), "bank")
	if c.Status != Warn || !strings.Contains(c.Detail, "10 failed consolidations") || !strings.Contains(c.Detail, "the server does not retry them") ||
		!strings.Contains(c.Fix, "Recover all") {
		t.Errorf("%+v", c)
	}
}

// Failed consolidations alone leave the failed retains read (there are
// none): replace-unconfirmed counts on, without saying they were not.
func TestFailedConsolidationsAloneKeepTheRetainsRead(t *testing.T) {
	f := newFixture(t)
	f.env.Now = func() time.Time { return day(12, 8, 12) }
	f.reference(outageServer(t, nil, afterOutage, 3).URL)
	f.sentHere("dddddddd-4444")
	put(t, filepath.Join(f.env.Dirs.TelemetryDir(), "events-2026-12.jsonl"), unconfirmedEvent(day(12, 1, 10), "dddddddd-4444", "conversation:dddddddd-4444"), 0o600)
	if c := check(t, f.run(), "replace-unconfirmed"); c.Status != Warn || strings.Contains(c.Detail, "not read") {
		t.Errorf("%+v", c)
	}
}

// The failed operations' read has a budget of its own: a server slow to
// list thousands of them costs doctor that budget, not the run's cut, and
// what was read by then is used, the checks saying it was read in part.
func TestDoctorReadsFailedOperationsWithinABudget(t *testing.T) {
	old := failedReadBudget
	failedReadBudget = 50 * time.Millisecond // the second page never answers: the budget ends the read
	t.Cleanup(func() { failedReadBudget = old })
	var failed []failedOp
	for i := range 150 { // the newest 100 on the first page
		failed = append(failed, failedOp{"retain", "conversation:old-" + strconv.Itoa(i), day(10, 1, 0).Add(time.Duration(i) * time.Minute)})
	}
	failed = append(failed, failedOp{"retain", "conversation:aaaaaaaa-1111", day(10, 29, 9)})
	f := newFixture(t)
	f.env.Now = func() time.Time { return day(12, 8, 12) }
	f.reference(stallingServer(t, failed, afterOutage, 0, 100).URL)
	f.sentHere("aaaaaaaa-1111")
	r := f.run()
	if b := check(t, r, "bank"); !strings.Contains(b.Detail, "151 failed operations (read in part, the newest 100: 100 retain)") {
		t.Errorf("bank: %+v", b)
	}
	if c := check(t, r, "replace-unconfirmed"); c.Status != Warn || !strings.Contains(c.Detail, "since 2026-10-29: aaaaaaaa") || !strings.Contains(c.Detail, "read in part, the newest 100") {
		t.Errorf("replace-unconfirmed: %+v", c)
	}
}

// Nothing left, the check is ok, and says when the server's failed
// retains were not read: only this PC's given-up parts were counted.
func TestReplaceUnconfirmedOkSaysWhatItCounted(t *testing.T) {
	f := newFixture(t)
	c := check(t, f.run(), "replace-unconfirmed")
	if c.Status != OK || !strings.Contains(c.Summary, "the server's failed retains were not read") {
		t.Errorf("%+v", c)
	}
}
