package hindsight

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// The body Hindsight answered when invalidate_memory deadlocked against
// the bank's consolidation (issue 436).
const deadlockBody = `{"detail":"deadlock detected\nDETAIL:  Process 104 waits for ShareLock on transaction 2205; blocked by process 106.\nProcess 106 waits for ShareLock on transaction 2201; blocked by process 104."}`

// noPause records the pauses between attempts instead of sleeping.
func noPause(t *testing.T) *[]time.Duration {
	t.Helper()
	var waits []time.Duration
	sleep := retrySleep
	retrySleep = func(_ context.Context, d time.Duration) bool { waits = append(waits, d); return true }
	t.Cleanup(func() { retrySleep = sleep })
	return &waits
}

// failing answers the first fails requests with status and body, then
// 200; fails < 0 fails every time. It counts the requests.
type failing struct {
	mu       sync.Mutex
	requests int
}

func (f *failing) server(t *testing.T, fails, status int, body string) *Client {
	t.Helper()
	return server(t, func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		f.requests++
		n := f.requests
		f.mu.Unlock()
		if fails < 0 || n <= fails {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
}

func (f *failing) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

// writes are the client's calls, by name, each against any path.
var writes = map[string]func(context.Context, *Client) error{
	"Invalidate":        func(ctx context.Context, c *Client) error { return c.Invalidate(ctx, "b", "m1", "r", false) },
	"Restore":           func(ctx context.Context, c *Client) error { return c.Invalidate(ctx, "b", "m1", "r", true) },
	"ClearObservations": func(ctx context.Context, c *Client) error { return c.ClearObservations(ctx, "b", "m1") },
	"DeleteDocument":    func(ctx context.Context, c *Client) error { return c.DeleteDocument(ctx, "b", "d1") },
	"SetDocumentTags":   func(ctx context.Context, c *Client) error { return c.SetDocumentTags(ctx, "b", "d1", []string{"t"}) },
	"DeleteMentalModel": func(ctx context.Context, c *Client) error { return c.DeleteMentalModel(ctx, "b", "p1") },
	"UpdateMentalModel": func(ctx context.Context, c *Client) error {
		return c.UpdateMentalModel(ctx, "b", "p1", "q", MentalModelTrigger{})
	},
	"PatchBankConfig": func(ctx context.Context, c *Client) error {
		return c.PatchBankConfig(ctx, "b", map[string]any{"k": 1})
	},
	"CreateBank": func(ctx context.Context, c *Client) error { return c.CreateBank(ctx, "b", "n", "m") },
	"DeleteBank": func(ctx context.Context, c *Client) error { return c.DeleteBank(ctx, "b") },
	// Not safe to send twice, or not worth it: never retried.
	"Retain": func(ctx context.Context, c *Client) error {
		return c.Retain(ctx, "b", []RetainItem{{Content: "x", DocumentID: "d1"}}, "op1")
	},
	"RetainNow": func(ctx context.Context, c *Client) error {
		return c.RetainNow(ctx, "b", []RetainItem{{Content: "x", DocumentID: "d1"}})
	},
	"CreateMentalModel": func(ctx context.Context, c *Client) error {
		return c.CreateMentalModel(ctx, "b", "p1", "n", "q", nil, 100, MentalModelTrigger{})
	},
	"CreateBankAlias": func(ctx context.Context, c *Client) error { return c.CreateBankAlias(ctx, "b", "a") },
	"Reflect": func(ctx context.Context, c *Client) error {
		_, err := c.Reflect(ctx, "b", "q", nil, 100)
		return err
	},
	"DryRunExtract": func(ctx context.Context, c *Client) error {
		_, err := c.DryRunExtract(ctx, "b", "x", "s", time.Unix(0, 0))
		return err
	},
}

// retried are the writes whose effect is the same sent once or twice.
var retried = map[string]bool{
	"Invalidate": true, "Restore": true, "ClearObservations": true, "DeleteDocument": true, "SetDocumentTags": true,
	"DeleteMentalModel": true, "UpdateMentalModel": true, "PatchBankConfig": true, "CreateBank": true, "DeleteBank": true,
}

// A write the database rolled back (a deadlock) is sent again once and
// succeeds: two requests in all. One whose repeat is not the same effect
// is sent once and fails.
func TestRolledBackWriteIsSentAgain(t *testing.T) {
	for name, call := range writes {
		t.Run(name, func(t *testing.T) {
			waits := noPause(t)
			var f failing
			c := f.server(t, 1, http.StatusInternalServerError, deadlockBody)
			err := call(context.Background(), c)
			if retried[name] {
				if err != nil || f.count() != 2 || len(*waits) != 1 {
					t.Fatalf("err %v, %d requests, %d pauses: want success after 2 requests", err, f.count(), len(*waits))
				}
				return
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusInternalServerError || f.count() != 1 || len(*waits) != 0 {
				t.Fatalf("err %v, %d requests: want the 500 after 1 request", err, f.count())
			}
		})
	}
}

// A serialization failure is rolled back too; SQLSTATE codes alone name
// them.
func TestSerializationFailureIsSentAgain(t *testing.T) {
	for _, body := range []string{
		`{"detail":"could not serialize access due to concurrent update"}`,
		`{"detail":"database error","sqlstate":"40P01"}`,
		`{"detail":"database error (SQLSTATE 40001)"}`,
	} {
		noPause(t)
		var f failing
		c := f.server(t, 1, http.StatusInternalServerError, body)
		if err := c.Invalidate(context.Background(), "b", "m1", "r", false); err != nil || f.count() != 2 {
			t.Errorf("%s: err %v after %d requests, want success after 2", body, err, f.count())
		}
	}
}

// A deadlock every time: three attempts, then the same error as one
// attempt gives (the caller's exit and resume are unchanged).
func TestRolledBackEveryTimeGivesUpAfterThreeAttempts(t *testing.T) {
	waits := noPause(t)
	var f failing
	c := f.server(t, -1, http.StatusInternalServerError, deadlockBody)
	err := c.Invalidate(context.Background(), "b", "m1", "r", false)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != ServerError || !apiErr.Retryable() || !strings.Contains(err.Error(), "deadlock detected") {
		t.Fatalf("err %v: want the server's 500", err)
	}
	if f.count() != 3 || len(*waits) != 2 {
		t.Fatalf("%d requests, %d pauses: want 3 and 2", f.count(), len(*waits))
	}
	if (*waits)[1] <= 0 || (*waits)[0] <= 0 {
		t.Errorf("pauses %v: want each > 0", *waits)
	}
}

// Any other server error is not a rollback: sent once.
func TestOtherServerErrorsAreNotSentAgain(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
	}{
		{http.StatusInternalServerError, `{"detail":"Internal Server Error"}`},
		{http.StatusInternalServerError, `{"detail":"memory a40001b not found in transaction"}`}, // a code inside an id
		{http.StatusBadGateway, `bad gateway`},
		{http.StatusServiceUnavailable, deadlockBody}, // a proxy's 503 is not the database's answer
		{http.StatusConflict, deadlockBody},
	} {
		waits := noPause(t)
		var f failing
		cl := f.server(t, 1, c.status, c.body)
		if err := cl.Invalidate(context.Background(), "b", "m1", "r", false); err == nil || f.count() != 1 || len(*waits) != 0 {
			t.Errorf("%d %s: err %v after %d requests, want the error after 1", c.status, c.body, err, f.count())
		}
	}
}

// A retry never outlives the call's deadline: when what is left of it is
// shorter than the pause, the error comes back with no pause and no
// second request.
func TestRetryStopsWhenTheDeadlineLeavesNoRoom(t *testing.T) {
	waits := noPause(t)
	backoff := retryBackoff
	retryBackoff = func(int) time.Duration { return time.Hour }
	t.Cleanup(func() { retryBackoff = backoff })
	var f failing
	c := f.server(t, 1, http.StatusInternalServerError, deadlockBody)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := c.Invalidate(ctx, "b", "m1", "r", false)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || f.count() != 1 || len(*waits) != 0 {
		t.Fatalf("err %v, %d requests, %d pauses: want the 500 after 1 request and no pause", err, f.count(), len(*waits))
	}
}

// A pause cut by the call's context ends the retries with the server's
// error, not the context's.
func TestRetryPauseCutByTheContextReturnsTheServersError(t *testing.T) {
	sleep := retrySleep
	retrySleep = func(context.Context, time.Duration) bool { return false }
	t.Cleanup(func() { retrySleep = sleep })
	var f failing
	c := f.server(t, 1, http.StatusInternalServerError, deadlockBody)
	err := c.Invalidate(context.Background(), "b", "m1", "r", false)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || f.count() != 1 {
		t.Fatalf("err %v after %d requests: want the 500 after 1", err, f.count())
	}
}

// The real pause returns at once on a context already done.
func TestSleepCtxEndsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sleepCtx(ctx, time.Hour) {
		t.Error("slept through a cancelled context")
	}
	if !sleepCtx(context.Background(), 0) {
		t.Error("a zero pause reported cut")
	}
}

// The pauses grow and stay jittered around 100 ms, 200 ms.
func TestRetryBackoffBounds(t *testing.T) {
	for range 100 {
		for n, base := range map[int]time.Duration{1: 100 * time.Millisecond, 2: 200 * time.Millisecond} {
			if d := retryBackoff(n); d < base/2 || d >= base*3/2 {
				t.Fatalf("pause %d = %s, want in [%s, %s)", n, d, base/2, base*3/2)
			}
		}
	}
}
