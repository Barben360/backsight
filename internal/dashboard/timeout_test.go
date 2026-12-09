package dashboard

import (
	"net/http"
	"testing"
	"time"
)

// The shipped bound leaves room for a page slower than the old 10 s (issue
// 374: the Overview waits for a doctor run of 7 to 11 s on a real install),
// and the server writes past it: its WriteTimeout would otherwise cut the
// page the bound let through.
func TestShippedRenderBoundIs30s(t *testing.T) {
	if prodRenderTimeout < 30*time.Second {
		t.Errorf("shipped render bound %v, want 30 s or more", prodRenderTimeout)
	}
	// The shipped bound, a hair longer so that the harness keeps it rather
	// than raising it to servedRenderTimeout.
	t.Cleanup(SetRenderTimeout(prodRenderTimeout + time.Millisecond))
	h := newHarness(t)
	if w := h.s.srv.WriteTimeout; w <= prodRenderTimeout {
		t.Errorf("server WriteTimeout %v under the shipped bound, want more than %v", w, prodRenderTimeout)
	}
}

// A page slower than a second but under the render bound is served, not
// answered "took too long", the WriteTimeout above the bound. The bound is
// scaled down from the shipped 30 s (TestShippedRenderBoundIs30s): real
// time, the bound is a real deadline.
func TestPageSlowerThanASecondIsServed(t *testing.T) {
	t.Cleanup(SetRenderTimeout(4 * time.Second))
	h := dataHarness(t)
	if w := h.s.srv.WriteTimeout; w <= renderTimeout {
		t.Errorf("server WriteTimeout %v, want more than the render bound %v", w, renderTimeout)
	}
	ck := h.login()
	block := make(chan struct{})
	h.ix.set(func(f *fakeIndex) { f.block = block })
	const slow = 1200 * time.Millisecond
	release := time.AfterFunc(slow, func() { close(block) })
	defer release.Stop()
	r := h.do("GET", "/", cookieHdr(ck)...)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("GET /: status %d, want 200 (the page took %v to compute, the bound is %v)", r.StatusCode, slow, renderTimeout)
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
	oldGrace := computeGrace
	computeGrace = time.Hour
	t.Cleanup(func() { computeGrace = oldGrace })
	h := dataHarness(t) // the served bound: the warm-up is not timed
	ck := h.login()
	if r, _ := apiGet(t, h, ck, "/api/v1/quality"); r.StatusCode != http.StatusOK { // the index caught up, outside the test
		t.Fatalf("first GET: status %d", r.StatusCode)
	}
	block := make(chan struct{})
	h.ix.set(func(f *fakeIndex) { f.block = block })
	served := SetRenderTimeout(50 * time.Millisecond) // the blocked request alone gives up
	r, m := apiGet(t, h, ck, "/api/v1/overview")
	served()
	wantError(t, r, m, http.StatusServiceUnavailable, "stats overview", 20, "the page took too long: try again")
	// The computation the request left, still in flight: it may not have
	// started yet on a loaded runner, so nothing is counted before it ends.
	h.s.data.results.mu.Lock()
	var left []*resultCall
	for _, call := range h.s.data.results.calls {
		left = append(left, call)
	}
	h.s.data.results.mu.Unlock()
	if len(left) == 0 {
		t.Fatal("the request that gave up left no computation running")
	}

	// The user waits, then tries again: the computation ends in between.
	h.clock.add(40 * time.Second)
	close(block)
	for _, call := range left {
		<-call.done
	}
	cu, _, _ := h.ix.counts()

	r, _ = apiGet(t, h, ck, "/api/v1/overview")
	if r.StatusCode != http.StatusOK {
		t.Fatalf("retry: status %d, want 200 from the cache", r.StatusCode)
	}
	if again, _, _ := h.ix.counts(); again != cu {
		t.Errorf("retry: %d computations after %d, want the kept result (no new one)", again, cu)
	}
}
