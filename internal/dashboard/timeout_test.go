package dashboard

import (
	"net/http"
	"testing"
	"time"
)

// A page slower than the old 10 s bound but well under the shipped one is
// served, not answered "took too long" (issue 374: the Overview waits for a
// doctor run of 7 to 11 s on a real install). The server writes past the
// bound too: its WriteTimeout would otherwise cut the page the bound let
// through. Real time: the bound is a real deadline.
func TestPageSlowerThan10sIsServed(t *testing.T) {
	if prodRenderTimeout < 30*time.Second {
		t.Errorf("shipped render bound %v, want 30 s or more", prodRenderTimeout)
	}
	// The shipped bound, a hair longer so that the harness keeps it rather
	// than raising it to servedRenderTimeout.
	t.Cleanup(SetRenderTimeout(prodRenderTimeout + time.Millisecond))
	h := dataHarness(t)
	if w := h.s.srv.WriteTimeout; w <= renderTimeout {
		t.Errorf("server WriteTimeout %v, want more than the render bound %v", w, renderTimeout)
	}
	ck := h.login()
	block := make(chan struct{})
	h.ix.set(func(f *fakeIndex) { f.block = block })
	const slow = 10*time.Second + 500*time.Millisecond
	release := time.AfterFunc(slow, func() { close(block) })
	defer release.Stop()
	r := h.do("GET", "/", cookieHdr(ck)...)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("GET /: status %d, want 200 (the page took %v to compute)", r.StatusCode, slow)
	}
	select {
	case <-block:
	default:
		t.Fatal("GET / was served before the index was released: the test did not hold it")
	}
	if doc := parseHTML(t, body(t, r)); doc.first("main") == nil {
		t.Errorf("GET /: no main in the page served")
	}
}

// A page that gives up still lets its computation finish and keep its
// result: the retry is served from the cache, not computed again, even when
// the computation ended after the result's 30 s would have run out had they
// counted from the miss.
func TestComputationOutlivesTheRequestAndFillsTheCache(t *testing.T) {
	t.Cleanup(SetRenderTimeout(50 * time.Millisecond))
	oldGrace := computeGrace
	computeGrace = time.Hour
	t.Cleanup(func() { computeGrace = oldGrace })
	h := dataHarness(t)
	ck := h.login()
	if r, _ := apiGet(t, h, ck, "/api/v1/quality"); r.StatusCode != http.StatusOK { // the index caught up, outside the test
		t.Fatalf("first GET: status %d", r.StatusCode)
	}
	block := make(chan struct{})
	h.ix.set(func(f *fakeIndex) { f.block = block })
	r, m := apiGet(t, h, ck, "/api/v1/overview")
	wantError(t, r, m, http.StatusServiceUnavailable, "stats overview", 20, "the page took too long: try again")
	cu, _, _ := h.ix.counts()

	// The user waits, then tries again: the computation ends in between.
	h.clock.add(40 * time.Second)
	close(block)
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.s.data.results.mu.Lock()
		n := len(h.s.data.results.calls)
		h.s.data.results.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the overview's computation never ended")
		}
		time.Sleep(5 * time.Millisecond)
	}

	r, _ = apiGet(t, h, ck, "/api/v1/overview")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("retry: status %d, want 200 from the cache", r.StatusCode)
	}
	if again, _, _ := h.ix.counts(); again != cu {
		t.Errorf("retry: %d computations after %d, want the kept result (no new one)", again, cu)
	}
}
