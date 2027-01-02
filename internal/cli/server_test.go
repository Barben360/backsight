package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/server"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
)

// closedPort is a loopback port where no server answers: tests must never
// reach a real server (the author's dev install listens on 18888).
func closedPort(t *testing.T) int {
	t.Helper()
	ln := hangUpListener()
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// hangUpListener is a port where nothing answers: it closes every
// connection at once. Unlike a port listened on then closed, no other
// process can take it while the test runs.
func hangUpListener() net.Listener {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return ln
}

// devInstall writes a dev config pointing at a closed port and every secret
// under an isolated home; tests needing a server call pointAt.
func devInstall(t *testing.T, withLLMKey bool) string {
	t.Helper()
	home := isolate(t)
	_ = os.MkdirAll(filepath.Join(home, "backsight", "config"), 0o700)
	pointAt(t, home, closedPort(t))
	_ = config.UpdateSecrets(secretsFile(home), func(s *config.Secrets) error {
		config.GenerateMissing(s)
		if withLLMKey {
			return s.Set("llm_api_key", "fakellmkey")
		}
		return nil
	})
	return home
}

func composeDir(home string) string { return filepath.Join(home, "backsight", "data", "server") }

func TestServerRenderWritesFiles(t *testing.T) {
	home := devInstall(t, true)
	code, out, errOut := run(t, "server", "render", "--json")
	if code != output.OK {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	if strings.Contains(out, "fakellmkey") {
		t.Error("a secret reached the output")
	}
	c, err := os.ReadFile(filepath.Join(composeDir(home), "compose.yaml"))
	if err != nil || !strings.Contains(string(c), `"127.0.0.1:`) || !strings.Contains(string(c), `:8888"`) {
		t.Errorf("%v\n%s", err, c)
	}
	if e, _ := os.ReadFile(filepath.Join(composeDir(home), ".env")); !strings.Contains(string(e), "fakellmkey") {
		t.Error(".env lacks the LLM key")
	}
	_, out, _ = run(t, "server", "render", "--json")
	var env struct {
		Data struct {
			Compose bool `json:"compose_changed"`
			Env     bool `json:"env_changed"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	if env.Data.Compose || env.Data.Env {
		t.Errorf("second render changed files: %s", out)
	}
}

func TestServerRenderMissingSecretNeedsUser(t *testing.T) {
	devInstall(t, false)
	code, out, _ := run(t, "server", "render", "--json")
	if code != output.NeedsUser || !strings.Contains(out, "llm_api_key") || !strings.Contains(out, "secret set") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestServerRenderWithoutConfig(t *testing.T) {
	isolate(t)
	if code, _, errOut := run(t, "server", "render"); code != output.NeedsUser || !strings.Contains(errOut, "run backsight setup") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

// With no config, the hint names setup (0067 block 4), the command that
// writes one; server install alone leaves Claude Code unwired.
func TestRecallPromptWithoutConfigNamesSetup(t *testing.T) {
	home := isolate(t)
	code, _, errOut := run(t, "recall-prompt", "--cwd", home, "a prompt")
	if code != output.NeedsUser || !strings.Contains(errOut, "run backsight setup") || strings.Contains(errOut, "server install") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

type fakeCompose struct {
	calls        [][]string
	owners       []string // the working dirs of the project's containers
	ownerChecks  int      // owner checks (read-only), not in calls
	ps           string
	failOn       string // subcommand that fails like a port clash
	volumeExists bool
	logs         string
}

func (f *fakeCompose) Run(_ context.Context, args ...string) ([]byte, error) {
	if args[0] == "volume" {
		if f.volumeExists {
			return []byte(`[{"Name":"backsight_pg_data"}]`), nil
		}
		return []byte("Error: no such volume"), errors.New("exit status 1")
	}
	if args[0] == "ps" && slices.Contains(args, "--format") { // the owner check
		f.ownerChecks++
		return []byte(strings.Join(f.owners, "\n")), nil
	}
	f.calls = append(f.calls, args)
	for _, a := range args {
		if a == "logs" {
			return []byte(f.logs), nil
		}
	}
	for _, a := range args {
		if f.failOn != "" && a == f.failOn {
			return []byte("Error: port is already allocated"), errors.New("exit status 1")
		}
	}
	for _, a := range args {
		if a == "ps" {
			return []byte(f.ps), nil
		}
	}
	return nil, nil
}

func (f *fakeCompose) subcommands() []string {
	var out []string
	for _, c := range f.calls {
		for i, a := range c {
			if a == "compose.yaml" || strings.HasSuffix(a, "compose.yaml") {
				out = append(out, strings.Join(c[i+1:], " "))
				break
			}
		}
	}
	return out
}

// retained counts retain items the fake server accepted; llmInput is the
// bank's LLM input-token total the fake reports, raised by llmPerRetain on
// each accepted item.
var retained, llmInput, llmPerRetain, queued, processing, failRetains, statsCalls, statsFailAfter, retainStatus, recallStatus atomic.Int64

// recallArrived, when set, runs as each recall reaches the fake server.
var recallArrived atomic.Pointer[func()]

// fakeMu guards the fake server's state; a test whose hook returned while
// a hanging answer still runs (its budget ended on cue) reads and changes
// that state under it (fakeLocked).
var fakeMu sync.Mutex

// fakeLocked runs f under the fake server's lock.
func fakeLocked(f func()) {
	fakeMu.Lock()
	defer fakeMu.Unlock()
	f()
}

// fakeOperations are the operations the fake lists as failed or completed
// (each one a JSON object with operation_type, status, created_at,
// updated_at, retry_count, error_message); nil lists none. fakeSeriesDown
// makes the memories time series fail.
var (
	fakeOperations []string
	fakeSeriesDown bool
	// fakeQueuedOps are the pending operations the fake lists (each a
	// JSON object, as fakeOp writes one), beside the queued count;
	// fakeQueueStatus non-zero: listing the queue answers it.
	fakeQueuedOps   []string
	fakeQueueStatus int
)

// The created-day listing of the memory-docs step: fakeCreated is the bank
// GET /memories/list?time_field=created_at lists, sorted by creation time
// (nil: that listing answers like the plain one, empty); fakeListCap is
// the largest page the fake returns (0: as asked); fakeListFilter makes
// the fake ignore a bound ("none": both, "start": start_date);
// fakeListStatus answers every such listing with that status;
// fakeListPage, when set, may change a page before it is sent (its items,
// total and a status, 0 for 200); fakeListLog is every such query, in
// order. documentNoUnits are documents GET /documents/{id} answers without
// memory_unit_count. fakeCalls counts the requests per endpoint
// ("GET /memories/list", "GET /documents/{id}", …); fakeMaxInFlight is
// the most requests the fake held at once; with fakeOverlap the document
// reads wait until 4 requests were in flight at once.
type fakeMem struct {
	ID, FactType, Document string // "" leaves the field out, "<null>" sends null
	Created                time.Time
}

var (
	fakeCreated     []fakeMem
	fakeListCap     int
	fakeListFilter  string
	fakeListStatus  int
	fakeListPage    func(q url.Values, page []fakeMem, total int) ([]fakeMem, int, int)
	fakeListLog     []url.Values
	documentNoUnits map[string]bool
	fakeCalls       map[string]int
	fakeInFlight    atomic.Int64
	fakeMaxInFlight atomic.Int64
	fakeOverlap     atomic.Bool
	fakeOverlapMet  atomic.Bool // fakeOverlap's 4 were in flight
)

// fakeEndpoint names a request's endpoint for fakeCalls: the bank-scoped
// path with the id of a document or memory left out.
func fakeEndpoint(r *http.Request) string {
	p := r.URL.Path
	if rest, ok := strings.CutPrefix(p, "/v1/default/banks/"); ok {
		_, sub, _ := strings.Cut(rest, "/")
		p = "/" + sub
		switch {
		case strings.HasPrefix(p, "/documents/"):
			p = "/documents/{id}"
		case strings.HasPrefix(p, "/memories/") && p != "/memories/list" && p != "/memories/recall":
			p = "/memories/{id}"
		}
	}
	return r.Method + " " + p
}

// createdListing answers GET /memories/list?time_field=created_at from
// fakeCreated: the memories created in [start_date, end_date) (a bound
// left out is open), limit items from offset, and their total.
func createdListing(w http.ResponseWriter, q url.Values) {
	fakeListLog = append(fakeListLog, q)
	if fakeListStatus != 0 {
		w.WriteHeader(fakeListStatus)
		_, _ = w.Write([]byte(`{"detail":"not here"}`))
		return
	}
	start, _ := time.Parse(time.RFC3339, q.Get("start_date"))
	end, _ := time.Parse(time.RFC3339, q.Get("end_date"))
	switch fakeListFilter {
	case "none":
		start, end = time.Time{}, time.Time{}
	case "start":
		start = time.Time{}
	}
	lo, hi := 0, len(fakeCreated)
	if !start.IsZero() {
		lo, _ = slices.BinarySearchFunc(fakeCreated, start, func(m fakeMem, t time.Time) int { return m.Created.Compare(t) })
	}
	if !end.IsZero() {
		hi, _ = slices.BinarySearchFunc(fakeCreated, end, func(m fakeMem, t time.Time) int { return m.Created.Compare(t) })
	}
	window := fakeCreated[min(lo, hi):hi]
	off, _ := strconv.Atoi(q.Get("offset"))
	lim, _ := strconv.Atoi(q.Get("limit"))
	if fakeListCap > 0 && lim > fakeListCap {
		lim = fakeListCap
	}
	page, total, status := window[min(off, len(window)):min(off+lim, len(window))], len(window), 0
	if fakeListPage != nil {
		page, total, status = fakeListPage(q, page, total)
	}
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	items := make([]map[string]any, 0, len(page))
	for _, m := range page {
		it := map[string]any{"id": m.ID, "text": "CANARY-LISTED-TEXT", "context": "CANARY-LISTED-CONTEXT", "tags": []string{"project:x", "CANARY-LISTED-TAG"},
			"entities": []string{"CANARY-LISTED-ENTITY"}, "metadata": map[string]string{"note": "CANARY-LISTED-META"}, "chunk_id": "CANARY-LISTED-CHUNK",
			"mentioned_at": m.Created.Add(-time.Hour).Format(time.RFC3339), "date": m.Created.Format(time.RFC3339)}
		for k, v := range map[string]string{"fact_type": m.FactType, "document_id": m.Document} {
			switch v {
			case "":
			case "<null>":
				it[k] = nil
			default:
				it[k] = v
			}
		}
		items = append(items, it)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": total, "limit": lim, "offset": off})
}

// statsDown makes the LLM usage endpoint fail; retainedTags records the
// tags of every accepted item.
var (
	statsDown    atomic.Bool
	llmThoughts  atomic.Int64 // thoughts tokens in /llm-requests/stats
	llmPeriod    string       // the period of the last /llm-requests/stats
	llmOldInput  atomic.Int64 // input tokens 10 days ago, in the 30d answer only
	extractFails atomic.Bool
	// queueAtRetain: pending + processing seen by each accepted retain.
	queueAtRetain []int64
	// recallAnswer answers every recall (JSON results array); recallTags
	// records the tags of each recall request; memories answers GET
	// /memories/{id}; projectEntities answers /tags and /entities.
	recallAnswer string
	recallTags   []string
	// recallFailTag: a recall asking for this tag fails (500), the others
	// answer: one scope down, the rest up.
	recallFailTag string
	// recallSourceFacts is the "source_facts" JSON object added to every
	// recall answer when set; recallAskedSources counts the recalls that
	// asked for source facts in their include.
	recallSourceFacts  string
	recallAskedSources int
	recallQueries      []string
	recallMaxTokens    []int // the max_tokens of each recall request
	// recallByQuery answers the recalls of the queries it names, in place
	// of recallAnswer.
	recallByQuery      map[string]string
	recentAnswer       map[string]string // memories/list items by type ("" = any)
	recentByTag        map[string]string // memories/list items by tags (wins over recentAnswer)
	tagCounts          map[string]int    // /tags count by project (default 1)
	listAnswer         map[string]string // memories/list (paged listing) items by type; "invalidated:<type>" for the archive
	documentUnits      map[string]int    // GET /documents/{id} memory_unit_count, for documents not retained in the test
	curation           []string          // PATCH/DELETE calls on memories and documents
	recentDown         atomic.Bool
	recentHasEventTime atomic.Bool       // memories/list answers time_field=mentioned_at too
	mentalModels       map[string]string // id → mental model JSON
	mentalCalls        []string          // POST/PATCH/DELETE on mental models, with the body
	mentalGetDelay     time.Duration     // a slow page read
	recallDelay        time.Duration     // a recall that hangs (a saturated reranker)
	recallDelayTag     string            // only the recalls asking for this tag hang ("": all)
	recentDelay        time.Duration     // a memories/list read that hangs
	mentalCreateStatus atomic.Int32      // non-zero: answer page creation with this status
	mentalPatchStatus  atomic.Int32      // non-zero: answer a page update with this status
	mentalListStatus   atomic.Int32      // non-zero: answer a mental-model listing with this status
	mentalLists        []string          // the query of each mental-model listing
	docDeleteFails     atomic.Bool       // DELETE /documents/… answers 500
	docPatchFails      atomic.Bool       // PATCH /documents/… answers 503
	queueOnWrite       atomic.Bool       // a document PATCH or DELETE leaves an operation processing (a consolidation)
	docPatches         []string          // documents whose tags a PATCH replaced
	epochDoc           string            // GET /documents/backsight:epoch answers this metadata ("" = 404)
	epochStatus        atomic.Int32      // non-zero: reading the restore epoch answers this status
	serverIDStatus     atomic.Int32      // non-zero: reading the server id answers this status
	fakeAPIVersion     string            // what /version answers; "": it fails
	requireKey         atomic.Bool       // the fake checks the bearer key against acceptedKey
	acceptedKey        atomic.Value      // the API key the fake server runs on (a string), set by compose up
	refusedCalls       atomic.Int64      // requests the fake refused for their key
	bankCalls          []string          // "METHOD bank /rest" of every bank-scoped request
	retainBody         string            // body of a refused retain
	memories           map[string]string
	memoryStatus       map[string]int    // "<METHOD> <memory id>" → the status that call answers ("GET <id>/history" for a history)
	memoryHistory      map[string]string // GET /memories/{id}/history answer (a JSON list) by id; absent: 404
	// fakeCurates: a PATCH of a memory's state is kept like the server
	// keeps it (state and invalidation_reason on GET, the reason dropped
	// on a revert), and a recall leaves out the invalidated memories.
	fakeCurates bool
	// documentHistory: GET /documents/{id}/history answers by document id
	// (a JSON object; a number: that status); absent: no event.
	documentHistory    map[string]string
	projectEntities    map[string]string
	retainedTags       []string
	retainedContents   []string     // the content of every accepted item
	retainedDocIDs     []string     // the document of every accepted item
	retainedStrategies []string     // the strategy of every accepted item
	retainedTimestamps []time.Time  // the timestamp of every accepted item (zero: none sent)
	sharedSends        atomic.Int64 // shared ledger documents retained (not in retained)
	// fakeDocCreated overrides a document's created_at (default: when the
	// fake accepted it).
	fakeDocCreated   map[string]time.Time
	bankConfigStatus atomic.Int32 // non-zero: bank claude-memory's /config answers this status
	// fakeStatsNow is the clock of the LLM stats and the memories series
	// (nil: time.Now).
	fakeStatsNow func() time.Time
	// fakeHook, when not nil, sees every request before the fake answers
	// it (outside the fake's lock).
	fakeHook func(r *http.Request)
	// bankOverrides reads a bank's config overrides on the fake server,
	// after replacing them with set when it is not nil.
	bankOverrides func(bank string, set map[string]json.RawMessage) map[string]json.RawMessage
)

// fakeHindsight answers like a started server: health, version, banks and
// bank config (overrides kept in memory).
// fakeWait holds a fake answer for d, or until the client gives up
// (false then).
func fakeWait(r *http.Request, d time.Duration) bool {
	select {
	case <-time.After(d): //nolint:forbidigo // the fake server's slowness is the stimulus, not a check
		return true
	case <-r.Context().Done():
		return false
	}
}

func fakeHindsight(t *testing.T) (port int) {
	t.Helper()
	// Shared counters start clean for every test.
	retained.Store(0)
	sharedSends.Store(0)
	llmInput.Store(0)
	llmPerRetain.Store(0)
	queued.Store(0)
	processing.Store(0)
	failRetains.Store(0)
	statsCalls.Store(0)
	statsFailAfter.Store(0)
	retainStatus.Store(0)
	recallStatus.Store(0)
	statsDown.Store(false)
	llmThoughts.Store(0)
	llmOldInput.Store(0)
	fakeStatsNow = nil
	llmPeriod = ""
	extractFails.Store(false)
	retainedTags, queueAtRetain, retainedContents = nil, nil, nil
	retainedDocIDs, retainedStrategies, retainedTimestamps = nil, nil, nil
	fakeDocCreated = map[string]time.Time{}
	recallFailTag = ""
	recallAnswer, recallTags, memories, projectEntities = "[]", nil, map[string]string{}, map[string]string{}
	memoryStatus, memoryHistory, documentHistory = map[string]int{}, map[string]string{}, map[string]string{}
	fakeCurates = false
	recallQueries, recallSourceFacts, recallAskedSources, recallByQuery, recallMaxTokens = nil, "", 0, nil, nil
	recentAnswer, listAnswer, curation = map[string]string{}, map[string]string{}, nil
	recentByTag, tagCounts, documentUnits = map[string]string{}, map[string]int{}, map[string]int{}
	recentDown.Store(false)
	recentHasEventTime.Store(false)
	mentalModels, mentalCalls, mentalGetDelay, mentalLists = map[string]string{}, nil, 0, nil
	recallDelay, recentDelay, recallDelayTag = 0, 0, ""
	recallArrived.Store(nil)
	mentalCreateStatus.Store(0)
	mentalPatchStatus.Store(0)
	mentalListStatus.Store(0)
	docDeleteFails.Store(false)
	docPatchFails.Store(false)
	queueOnWrite.Store(false)
	docPatches = nil
	epochDoc = ""
	epochStatus.Store(0)
	serverIDStatus.Store(0)
	fakeAPIVersion = "1.1.0"
	requireKey.Store(false)
	acceptedKey.Store("")
	refusedCalls.Store(0)
	bankCalls, retainBody = nil, `{"detail":"refused"}`
	fakeHook = nil
	fakeOperations, fakeSeriesDown, fakeQueuedOps, fakeQueueStatus = nil, false, nil, 0
	fakeCreated, fakeListCap, fakeListFilter, fakeListStatus, fakeListPage, fakeListLog = nil, 0, "", 0, nil, nil
	documentNoUnits, fakeCalls = map[string]bool{}, map[string]int{}
	fakeInFlight.Store(0)
	fakeMaxInFlight.Store(0)
	fakeOverlap.Store(false)
	fakeOverlapMet.Store(false)
	mu := &fakeMu
	banks := map[string]string{} // bank → name
	bankDocs := map[string]map[string]bool{}
	overrides := map[string]map[string]json.RawMessage{} // bank → its config overrides
	bankConfigStatus.Store(0)
	bankOverrides = func(bank string, set map[string]json.RawMessage) map[string]json.RawMessage {
		mu.Lock()
		defer mu.Unlock()
		if set != nil {
			overrides[bank] = set
		}
		out := map[string]json.RawMessage{}
		for k, v := range overrides[bank] {
			out[k] = v
		}
		return out
	}
	docs := map[string]json.RawMessage{}
	type docInfo struct {
		tags    []string
		text    string
		created time.Time
	}
	docInfos := map[string]docInfo{} // "<bank>/<id>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if k, _ := acceptedKey.Load().(string); requireKey.Load() && r.Header.Get("Authorization") != "Bearer "+k {
			refusedCalls.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"invalid API key"}`))
			return
		}
		if fakeHook != nil {
			fakeHook(r)
		}
		n := fakeInFlight.Add(1)
		defer fakeInFlight.Add(-1)
		for m := fakeMaxInFlight.Load(); n > m && !fakeMaxInFlight.CompareAndSwap(m, n); m = fakeMaxInFlight.Load() {
		}
		// Held, no timer, until 4 are in flight: fewer workers hang the
		// test, more show in fakeMaxInFlight.
		if fakeOverlap.Load() && fakeEndpoint(r) == "GET /documents/{id}" {
			for !fakeOverlapMet.Load() {
				if fakeInFlight.Load() >= 4 {
					fakeOverlapMet.Store(true)
					break
				}
				time.Sleep(time.Millisecond)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		fakeCalls[fakeEndpoint(r)]++
		if rest, ok := strings.CutPrefix(r.URL.Path, "/v1/default/banks/"); ok {
			bank, sub, _ := strings.Cut(rest, "/")
			bankCalls = append(bankCalls, r.Method+" "+bank+" /"+sub)
		}
		switch {
		case strings.Contains(r.URL.Path, "/memories/") && memoryStatus[r.Method+" "+r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]] != 0:
			w.WriteHeader(memoryStatus[r.Method+" "+r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]])
			_, _ = w.Write([]byte(`{"detail":"internal error"}`))
		case r.URL.Path == "/health":
			_, _ = w.Write([]byte(`{"status":"healthy","database":"connected"}`))
		case r.URL.Path == "/version" && fakeAPIVersion == "":
			w.WriteHeader(http.StatusInternalServerError)
		case r.URL.Path == "/version":
			_, _ = w.Write([]byte(`{"api_version":"` + fakeAPIVersion + `"}`))
		case r.URL.Path == "/v1/default/banks":
			var items []string
			for b, name := range banks {
				items = append(items, `{"bank_id":"`+b+`","name":"`+name+`"}`)
			}
			_, _ = w.Write([]byte(`{"banks":[` + strings.Join(items, ",") + `],"total":` + strconv.Itoa(len(items)) + `}`))
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/default/banks/"):
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			banks[strings.TrimPrefix(r.URL.Path, "/v1/default/banks/")] = body.Name
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/documents") && r.URL.Query().Has("tags"):
			// Like the server: the documents carrying every tag asked,
			// created at or after start_date (time_field=created_at).
			bank := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/default/banks/"), "/documents")
			q := r.URL.Query()
			since, _ := time.Parse(time.RFC3339, q.Get("start_date"))
			var items []map[string]any
			for id := range bankDocs[bank] {
				in := docInfos[bank+"/"+id]
				created := in.created
				if c, ok := fakeDocCreated[id]; ok {
					created = c
				}
				if q.Get("time_field") == "created_at" && created.Before(since) {
					continue
				}
				keep := true
				for _, tg := range q["tags"] {
					keep = keep && slices.Contains(in.tags, tg)
				}
				if keep {
					var meta map[string]any
					_ = json.Unmarshal(docs[bank+"/"+id], &meta)
					items = append(items, map[string]any{"id": id, "tags": in.tags, "created_at": created.Format(time.RFC3339Nano), "document_metadata": meta})
				}
			}
			off, _ := strconv.Atoi(q.Get("offset"))
			lim, _ := strconv.Atoi(q.Get("limit"))
			page := items[min(off, len(items)):min(off+lim, len(items))]
			_ = json.NewEncoder(w).Encode(map[string]any{"items": page, "total": len(items)})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/documents"):
			bank := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/default/banks/"), "/documents")
			var items []string
			for id := range bankDocs[bank] {
				tags, _ := json.Marshal(docInfos[bank+"/"+id].tags)
				meta := docs[bank+"/"+id]
				if len(meta) == 0 {
					meta = json.RawMessage(`{}`)
				}
				items = append(items, `{"id":"`+id+`","tags":`+string(tags)+`,"document_metadata":`+string(meta)+`}`)
			}
			if epochDoc != "" && strings.HasSuffix(bank, "-control") && !bankDocs[bank]["backsight:epoch"] {
				items = append(items, `{"id":"backsight:epoch","tags":[]}`)
			}
			_, _ = w.Write([]byte(`{"items":[` + strings.Join(items, ",") + `],"total":` + strconv.Itoa(len(items)) + `}`))
		case strings.HasSuffix(r.URL.Path, "/config") && bankConfigStatus.Load() != 0 && configBank(r.URL.Path) == "claude-memory":
			w.WriteHeader(int(bankConfigStatus.Load()))
			_, _ = w.Write([]byte(`{"detail":"config refused"}`))
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/config"):
			var body struct {
				Updates map[string]json.RawMessage `json:"updates"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			bank := configBank(r.URL.Path)
			if overrides[bank] == nil {
				overrides[bank] = map[string]json.RawMessage{}
			}
			for k, v := range body.Updates {
				if string(v) == "null" { // the server's default again
					delete(overrides[bank], k)
					continue
				}
				overrides[bank][k] = v
			}
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/memories/recall"):
			var body struct {
				Query     string         `json:"query"`
				Tags      []string       `json:"tags"`
				Include   map[string]any `json:"include"`
				MaxTokens int            `json:"max_tokens"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, ok := body.Include["source_facts"]; ok {
				recallAskedSources++
			}
			recallTags = append(recallTags, strings.Join(body.Tags, ","))
			recallQueries = append(recallQueries, body.Query)
			recallMaxTokens = append(recallMaxTokens, body.MaxTokens)
			if f := recallArrived.Load(); f != nil {
				(*f)()
			}
			if recallFailTag != "" && slices.Contains(body.Tags, recallFailTag) {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if st := recallStatus.Load(); st != 0 {
				w.WriteHeader(int(st))
				return
			}
			if recallDelay > 0 && (recallDelayTag == "" || slices.Contains(body.Tags, recallDelayTag)) && !fakeWait(r, recallDelay) {
				return
			}
			extra := ""
			if recallSourceFacts != "" {
				extra = `,"source_facts":` + recallSourceFacts
			}
			answer := recallAnswer
			if a, ok := recallByQuery[body.Query]; ok {
				answer = a
			}
			if fakeCurates {
				answer = withoutInvalidated(answer)
			}
			_, _ = w.Write([]byte(`{"results":` + answer + extra + `}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/memories/list") && r.URL.Query().Get("time_field") == "created_at" && fakeCreated != nil:
			createdListing(w, r.URL.Query())
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/memories/list") && r.URL.Query().Get("time_field") != "":
			// Like the server: only memories with a value on the asked
			// time field (the fake's items carry updated_at, and
			// mentioned_at when the test says so).
			if f := r.URL.Query().Get("time_field"); f != "updated_at" && !recentHasEventTime.Load() {
				_, _ = w.Write([]byte(`{"items":[]}`))
				return
			}
			if recentDown.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if recentDelay > 0 && !fakeWait(r, recentDelay) {
				return
			}
			items := recentAnswer[r.URL.Query().Get("type")]
			if !strings.HasPrefix(r.URL.Query().Get("tags"), "project:") {
				items = "" // like the server: the answer depends on the tag asked
			}
			if v, ok := recentByTag[r.URL.Query().Get("tags")]; ok {
				items = v
			}
			if items == "" {
				items = "[]"
			}
			_, _ = w.Write([]byte(`{"items":` + items + `}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/memories/list"):
			key := r.URL.Query().Get("type")
			if st := r.URL.Query().Get("state"); st != "" {
				key = st + ":" + key
			}
			items := listAnswer[key]
			if items == "" || r.URL.Query().Get("offset") != "0" {
				items = "[]"
			}
			if doc := r.URL.Query().Get("document_id"); doc != "" { // like the server: that document's facts only
				var all, keep []json.RawMessage
				_ = json.Unmarshal([]byte(items), &all)
				for _, it := range all {
					var m struct {
						DocumentID string `json:"document_id"`
					}
					if json.Unmarshal(it, &m) == nil && m.DocumentID == doc {
						keep = append(keep, it)
					}
				}
				raw, _ := json.Marshal(keep)
				if items = string(raw); items == "null" {
					items = "[]"
				}
			}
			_, _ = w.Write([]byte(`{"items":` + items + `,"total":` + strconv.Itoa(strings.Count(items, `"id"`)) + `}`))
		case strings.Contains(r.URL.Path, "/mental-models"):
			id := ""
			if i := strings.Index(r.URL.Path, "/mental-models/"); i >= 0 {
				id = r.URL.Path[i+len("/mental-models/"):]
			}
			body, _ := io.ReadAll(r.Body)
			switch {
			case r.Method == http.MethodGet && id == "" && mentalListStatus.Load() != 0:
				w.WriteHeader(int(mentalListStatus.Load()))
			case r.Method == http.MethodGet && id == "":
				mentalLists = append(mentalLists, r.URL.RawQuery)
				var items []string
				for _, m := range mentalModels {
					items = append(items, m)
				}
				_, _ = w.Write([]byte(`{"items":[` + strings.Join(items, ",") + `]}`))
			case r.Method == http.MethodGet:
				if mentalGetDelay > 0 {
					select {
					case <-time.After(mentalGetDelay): //nolint:forbidigo // the fake server's slowness is the stimulus, not a check
					case <-r.Context().Done():
						return
					}
				}
				m, ok := mentalModels[id]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = w.Write([]byte(m))
			case r.Method == http.MethodPost && mentalCreateStatus.Load() != 0:
				mentalCalls = append(mentalCalls, r.Method+" "+id+" "+string(body))
				w.WriteHeader(int(mentalCreateStatus.Load()))
			case r.Method == http.MethodPatch && mentalPatchStatus.Load() != 0:
				mentalCalls = append(mentalCalls, r.Method+" "+id+" "+string(body))
				w.WriteHeader(int(mentalPatchStatus.Load()))
			default:
				mentalCalls = append(mentalCalls, r.Method+" "+id+" "+string(body))
				if r.Method == http.MethodDelete {
					delete(mentalModels, id)
				}
				if m, ok := mentalModels[id]; ok && r.Method == http.MethodPatch { // an update replaces the fields it sends
					var cur, in map[string]any
					_ = json.Unmarshal([]byte(m), &cur)
					_ = json.Unmarshal(body, &in)
					for k, v := range in {
						cur[k] = v
					}
					raw, _ := json.Marshal(cur)
					mentalModels[id] = string(raw)
				}
				_, _ = w.Write([]byte(`{"operation_id":"op1"}`))
			}
		case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/documents/"):
			bank, id, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/default/banks/"), "/documents/")
			in, ok := docInfos[bank+"/"+id]
			switch {
			case docPatchFails.Load():
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			case !ok:
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var body struct {
				Tags []string `json:"tags"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			in.tags = body.Tags
			docInfos[bank+"/"+id] = in
			docPatches = append(docPatches, id)
			if queueOnWrite.Load() {
				processing.Store(1)
			}
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/documents/") && docDeleteFails.Load():
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodPatch || r.Method == http.MethodDelete:
			body, _ := io.ReadAll(r.Body)
			if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/documents/") {
				bank, id, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/default/banks/"), "/documents/")
				delete(bankDocs[bank], id)
				delete(docs, bank+"/"+id)
				if queueOnWrite.Load() {
					processing.Store(1)
				}
			}
			// Strict like Hindsight 1.1.0: unknown memories are 404 and an
			// observation cannot be curated (400).
			if strings.Contains(r.URL.Path, "/memories/") && !strings.Contains(r.URL.Path, "/documents/") { // a document id may hold "/memories/"
				id := strings.TrimSuffix(r.URL.Path[strings.Index(r.URL.Path, "/memories/")+len("/memories/"):], "/observations")
				m, ok := memories[id]
				switch {
				case !ok:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"detail":"Memory unit '` + id + `' not found"}`))
					return
				case r.Method == http.MethodPatch && strings.Contains(m, `"type":"observation"`):
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"detail":"only world/experience facts can be curated"}`))
					return
				}
			}
			curation = append(curation, r.Method+" "+r.URL.EscapedPath()+" "+string(body))
			if fakeCurates && r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/memories/") {
				curate(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], body)
			}
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reflect"):
			body, _ := io.ReadAll(r.Body)
			recallTags = append(recallTags, string(body))
			_, _ = w.Write([]byte(`{"text":"Billing keeps PostgreSQL 16.","usage":{"input_tokens":1200,"output_tokens":40}}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/memories/") && strings.HasSuffix(r.URL.Path, "/history"):
			id := strings.TrimSuffix(r.URL.Path[strings.Index(r.URL.Path, "/memories/")+len("/memories/"):], "/history")
			h, ok := memoryHistory[id]
			switch {
			case memoryStatus["GET "+id+"/history"] != 0:
				w.WriteHeader(memoryStatus["GET "+id+"/history"])
			case !ok:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"detail":"Memory unit '` + id + `' not found"}`))
			default:
				_, _ = w.Write([]byte(h))
			}
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/memories/") && !strings.HasSuffix(r.URL.Path, "/list") && !strings.Contains(r.URL.Path, "/documents/"):
			m, ok := memories[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(m))
		case strings.HasSuffix(r.URL.Path, "/tags"):
			var items []string
			for p := range projectEntities {
				n := tagCounts[p]
				if n == 0 {
					n = 1
				}
				items = append(items, `{"tag":"project:`+p+`","count":`+strconv.Itoa(n)+`}`)
			}
			_, _ = w.Write([]byte(`{"items":[` + strings.Join(items, ",") + `],"total":` + strconv.Itoa(len(items)) + `}`))
		case strings.HasSuffix(r.URL.Path, "/entities"):
			_, _ = w.Write([]byte(`{"items":` + projectEntities[strings.TrimPrefix(r.URL.Query().Get("tags"), "project:")] + `}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/memories"):
			var body struct {
				Items []struct {
					DocumentID string          `json:"document_id"`
					Content    string          `json:"content"`
					Metadata   json.RawMessage `json:"metadata"`
					Tags       []string        `json:"tags"`
					Strategy   string          `json:"strategy"`
					Timestamp  *time.Time      `json:"timestamp"`
				} `json:"items"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if st := retainStatus.Load(); st != 0 {
				w.WriteHeader(int(st))
				_, _ = w.Write([]byte(retainBody))
				return
			}
			if failRetains.Load() > 0 && retained.Load() >= failRetains.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			queueAtRetain = append(queueAtRetain, queued.Load()+processing.Load())
			bank := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/default/banks/"), "/memories")
			if bankDocs[bank] == nil {
				bankDocs[bank] = map[string]bool{}
			}
			for _, it := range body.Items {
				bankDocs[bank][it.DocumentID] = true
				docs[bank+"/"+it.DocumentID] = it.Metadata // documents are per bank, like the server's
				docInfos[bank+"/"+it.DocumentID] = docInfo{tags: it.Tags, text: it.Content, created: time.Now().UTC()}
				if strings.HasPrefix(it.DocumentID, sharedDocPrefix) {
					sharedSends.Add(1)
					continue // a machine's shared counts, not a memory sent
				}
				retained.Add(1)
				llmInput.Add(llmPerRetain.Load())
				retainedTags = append(retainedTags, strings.Join(it.Tags, ","))
				retainedContents = append(retainedContents, it.Content)
				retainedDocIDs = append(retainedDocIDs, it.DocumentID)
				retainedStrategies = append(retainedStrategies, it.Strategy)
				var ts time.Time
				if it.Timestamp != nil {
					ts = it.Timestamp.UTC()
				}
				retainedTimestamps = append(retainedTimestamps, ts)
			}
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/documents/") && strings.HasSuffix(r.URL.Path, "/history"):
			id := strings.TrimSuffix(r.URL.Path[strings.Index(r.URL.Path, "/documents/")+len("/documents/"):], "/history")
			h, ok := documentHistory[id]
			if st, err := strconv.Atoi(h); err == nil {
				w.WriteHeader(st)
				return
			}
			if !ok {
				h = `{"document_id":"` + id + `","total":0,"limit":1000,"offset":0,"items":[]}`
			}
			_, _ = w.Write([]byte(h))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/documents/"):
			id := r.URL.Path[strings.Index(r.URL.Path, "/documents/")+len("/documents/"):]
			if id == "backsight:epoch" && epochStatus.Load() != 0 {
				w.WriteHeader(int(epochStatus.Load()))
				return
			}
			if id == "backsight:server" && serverIDStatus.Load() != 0 {
				w.WriteHeader(int(serverIDStatus.Load()))
				return
			}
			if id == "backsight:epoch" && epochDoc != "" {
				_, _ = w.Write([]byte(`{"id":"` + id + `","document_metadata":` + epochDoc + `}`))
				return
			}
			// per bank: "<bank>/<id>", or the bare id for claude-memory and
			// verify's scratch bank (named at random)
			bank, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/default/banks/"), "/documents/")
			n, ok := documentUnits[bank+"/"+id]
			if !ok && (bank == "claude-memory" || strings.HasPrefix(bank, "backsight-verify-")) {
				n, ok = documentUnits[id]
			}
			if ok {
				_, _ = w.Write([]byte(`{"id":"` + id + `","memory_unit_count":` + strconv.Itoa(n) + `,"original_text":"CANARY-DOC-TEXT"}`))
				return
			}
			if documentNoUnits[id] {
				_, _ = w.Write([]byte(`{"id":"` + id + `","original_text":"CANARY-DOC-TEXT"}`))
				return
			}
			bank, _, _ = strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/default/banks/"), "/documents/")
			meta, ok := docs[bank+"/"+id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			text, _ := json.Marshal(docInfos[bank+"/"+id].text)
			tags, _ := json.Marshal(docInfos[bank+"/"+id].tags)
			_, _ = w.Write([]byte(`{"id":"` + id + `","document_metadata":` + string(meta) + `,"original_text":` + string(text) + `,"tags":` + string(tags) + `}`))
		case strings.HasSuffix(r.URL.Path, "/llm-requests/stats"):
			calls := statsCalls.Add(1)
			if statsDown.Load() || (statsFailAfter.Load() > 0 && calls > statsFailAfter.Load()) {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			// Like Hindsight 1.1.0: 1d or 30d; any other period is 7 days.
			llmPeriod = r.URL.Query().Get("period")
			now := time.Now().UTC()
			if fakeStatsNow != nil {
				now = fakeStatsNow().UTC()
			}
			day := now.Format("2006-01-02")
			buckets := `{"time":"` + day + `T00:00:00+00:00","tokens":{"input":` + strconv.FormatInt(llmInput.Load(), 10) +
				`,"output":0,"cached":0,"thoughts":` + strconv.FormatInt(llmThoughts.Load(), 10) + `}}`
			if llmPeriod == "30d" {
				old := now.AddDate(0, 0, -10).Format("2006-01-02")
				buckets += `,{"time":"` + old + `T00:00:00+00:00","tokens":{"input":` + strconv.FormatInt(llmOldInput.Load(), 10) + `,"output":0,"cached":0,"thoughts":0}}`
			}
			trunc := "" // a 1d answer is hourly on the server: left unnamed as before
			if llmPeriod != "1d" {
				trunc = `"trunc":"day",`
			}
			// The window's start, as the server names it.
			span := map[string]time.Duration{"1d": 24 * time.Hour, "30d": 30 * 24 * time.Hour}[llmPeriod]
			if span == 0 {
				span = 7 * 24 * time.Hour
			}
			start := `"start":"` + now.Add(-span).Format("2006-01-02T15:04:05.000000+00:00") + `",`
			_, _ = w.Write([]byte(`{` + trunc + start + `"buckets":[` + buckets + `]}`))
		case strings.HasSuffix(r.URL.Path, "/stats/memories-timeseries"):
			if fakeSeriesDown {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			now := time.Now().UTC()
			if fakeStatsNow != nil {
				now = fakeStatsNow().UTC()
			}
			day := now.Format("2006-01-02")
			_, _ = w.Write([]byte(`{"period":"` + r.URL.Query().Get("period") + `","trunc":"day","buckets":[{"time":"` + day + `T00:00:00+00:00","world":1,"experience":0,"observation":2}]}`))
		case strings.HasSuffix(r.URL.Path, "/operations") && fakeOperations != nil && (r.URL.Query().Get("status") == "failed" || r.URL.Query().Get("status") == "completed"):
			var items []string
			for _, op := range fakeOperations {
				var o struct {
					Status string `json:"status"`
					Type   string `json:"operation_type"`
				}
				_ = json.Unmarshal([]byte(op), &o)
				if o.Status == r.URL.Query().Get("status") && (r.URL.Query().Get("type") == "" || o.Type == r.URL.Query().Get("type")) {
					items = append(items, op)
				}
			}
			total := len(items)
			if lim, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && lim > 0 { // paged like the server
				off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
				items = items[min(off, len(items)):min(off+lim, len(items))]
			}
			_, _ = w.Write([]byte(`{"total":` + strconv.Itoa(total) + `,"operations":[` + strings.Join(items, ",") + `]}`))
		case strings.HasSuffix(r.URL.Path, "/operations") && fakeQueueStatus != 0 && (r.URL.Query().Get("status") == "pending" || r.URL.Query().Get("status") == "processing"):
			w.WriteHeader(fakeQueueStatus)
		case strings.HasSuffix(r.URL.Path, "/operations"):
			// Pending and processing are reported separately, like Hindsight;
			// only pending drains as it is polled.
			var n int64
			var listed []string
			switch r.URL.Query().Get("status") {
			case "pending":
				n = queued.Load()
				if n > 0 {
					queued.Add(-1)
				}
				listed = fakeQueuedOps
				n += int64(len(listed))
			case "processing":
				n = processing.Load()
			}
			_, _ = w.Write([]byte(`{"total":` + strconv.FormatInt(n, 10) + `,"operations":[` + strings.Join(listed, ",") + `]}`))
		case strings.HasSuffix(r.URL.Path, "/stats"):
			_, _ = w.Write([]byte(`{"total_nodes":0,"nodes_by_fact_type":{},"pending_operations":0,"pending_consolidation":0,"failed_consolidation":0}`))
		case strings.HasSuffix(r.URL.Path, "/memories/dry-run-extract") && extractFails.Load():
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"detail":"provider said: invalid api key fakellmkey"}`))
		case strings.HasSuffix(r.URL.Path, "/memories/dry-run-extract"):
			_, _ = w.Write([]byte(`{"facts":[{"text":"The billing service keeps PostgreSQL 16 for partial indexes.","fact_type":"world"}],"usage":{"input_tokens":900,"output_tokens":40}}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/config"):
			ov, _ := json.Marshal(overrides[configBank(r.URL.Path)])
			_, _ = w.Write([]byte(`{"config":{},"overrides":` + string(ov) + `}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	port, _ = strconv.Atoi(u.Port())
	return port
}

// configBank is the bank of a /v1/default/banks/<bank>/config path.
func configBank(path string) string {
	return strings.TrimSuffix(strings.TrimPrefix(path, "/v1/default/banks/"), "/config")
}

// pointAt rewrites the dev config to use the fake server's port.
func pointAt(t *testing.T, home string, port int) {
	t.Helper()
	cfgPath := filepath.Join(home, "backsight", "config", "config.toml")
	_ = os.WriteFile(cfgPath, []byte("[server]\nurl = \"http://127.0.0.1:"+strconv.Itoa(port)+"\"\nui_port = 19999\n"), 0o600)
}

func withCompose(t *testing.T) *fakeCompose {
	t.Helper()
	f := &fakeCompose{ps: `{"Service":"db","State":"running","Health":"healthy"}` + "\n" + `{"Service":"hindsight","State":"running","Health":""}`}
	old, oldPoll := composeRunner, healthPoll
	composeRunner, healthPoll = f, 10*time.Millisecond
	t.Cleanup(func() { composeRunner, healthPoll = old, oldPoll })
	return f
}

func TestServerInstallFromScratch(t *testing.T) {
	home := isolate(t)
	f := withCompose(t)
	port := fakeHindsight(t)
	t.Setenv("LLM", "fakellmkey")
	if code, _, errOut := run(t, "secret", "set", "llm_api_key", "--from-env", "LLM"); code != output.OK {
		t.Fatal(errOut)
	}
	code, out, errOut := run(t, "server", "install", "--api-port", strconv.Itoa(port), "--ui-port", "19999")
	if code != output.OK {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	if got := strings.Join(f.subcommands(), " | "); got != "pull | up -d --wait" {
		t.Errorf("compose calls: %s", got)
	}
	cfg, err := config.Load(filepath.Join(home, "backsight", "config", "config.toml"), pathsOf(home), home)
	if err != nil || cfg.Server.UIPort != 19999 || !strings.HasSuffix(cfg.Server.URL, ":"+strconv.Itoa(port)) {
		t.Errorf("%+v %v", cfg.Server, err)
	}
	s, _ := config.LoadSecrets(secretsFile(home))
	if s.APIKey == "" || s.UIKey == "" || s.DBPassword == "" || s.LLMAPIKey != "fakellmkey" {
		t.Errorf("secrets: %v", s.Names())
	}
	if !strings.Contains(out, "bank") || !strings.Contains(out, "provider") || !strings.Contains(out, "healthy") || strings.Contains(out+errOut, s.APIKey) {
		t.Errorf("output:\n%s", out)
	}
	// Idempotent: a second run keeps config and secrets.
	before := s
	if code, _, errOut := run(t, "server", "install"); code != output.OK {
		t.Fatalf("rerun: %s", errOut)
	}
	if s2, _ := config.LoadSecrets(secretsFile(home)); s2 != before {
		t.Error("a rerun regenerated secrets")
	}
}

func TestServerInstallPreviewAckPrecedesEveryHomeWrite(t *testing.T) {
	for _, tc := range []struct {
		name         string
		answer       string
		wantCode     int
		wantDeclined bool
	}{
		{name: "missing", wantCode: output.NeedsUser},
		{name: "refused", answer: "no", wantCode: output.OK, wantDeclined: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolate(t)
			f := withCompose(t)
			args := []string{"server", "install", "--provider", "mistral", "--model", "mistral-5-flash", "--json"}
			if tc.answer != "" {
				args = append(args, "--answer", "ack_preview="+tc.answer)
			}
			code, out, errOut := run(t, args...)
			var env struct {
				Error *output.Error `json:"error"`
				Data  struct {
					Declined bool `json:"declined"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(out), &env); err != nil {
				t.Fatalf("envelope: %v\n%s%s", err, out, errOut)
			}
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d\n%s%s", code, tc.wantCode, out, errOut)
			}
			if tc.wantCode == output.NeedsUser && (env.Error == nil || !strings.Contains(out, "ack_preview")) {
				t.Errorf("missing acknowledgment error: %+v\n%s", env.Error, out)
			}
			if tc.wantDeclined && !env.Data.Declined {
				t.Errorf("refusal was not declined: %+v", env.Data)
			}
			for name, path := range map[string]string{"config": pathsOf(home).ConfigFile(), "secrets": pathsOf(home).SecretsFile(), "state": pathsOf(home).StateFile(), "setup record": pathsOf(home).SetupFile()} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s was written before acknowledgment: %s", name, path)
				}
			}
			if len(f.calls) != 0 {
				t.Errorf("compose ran before acknowledgment: %v", f.calls)
			}
		})
	}
}

func TestServerInstallPreviewAckRecordsAndResumesTheExactScope(t *testing.T) {
	home := isolate(t)
	f := withCompose(t)
	args := []string{"server", "install", "--provider", "mistral", "--model", "mistral-5-flash", "--json"}
	code, out, errOut := run(t, append(args, "--answer", "ack_preview=yes")...)
	if code != output.NeedsUser || !strings.Contains(out, "llm_api_key") || strings.Contains(out, "ack_preview") {
		t.Fatalf("accepted install did not reach the existing key gate: exit %d\n%s%s", code, out, errOut)
	}
	rec, err := setup.Load(pathsOf(home).SetupFile())
	if err != nil || rec == nil {
		t.Fatalf("setup record: %+v, %v", rec, err)
	}
	st, err := state.Load(pathsOf(home).StateFile())
	if err != nil || st.ConsentHostID == "" {
		t.Fatalf("host state: %+v, %v", st, err)
	}
	scope, ok := rec.PreviewConsents[st.ConsentHostID]
	if !ok || !scope.Acknowledged || scope.HostID != st.ConsentHostID || scope.Provider != "openai" || scope.Model != "mistral-5-flash" ||
		scope.EndpointHost != "api.mistral.ai" || scope.TermsVersion != "2027-01-01" || scope.Kind != "mistral-public-preview" || len(scope.ConsentEpoch) != 32 {
		t.Fatalf("recorded Preview scope: %+v, host %q", scope, st.ConsentHostID)
	}
	if len(f.calls) != 0 {
		t.Fatalf("the missing-key stop ran compose: %v", f.calls)
	}

	code, out, errOut = run(t, args...)
	if code != output.NeedsUser || !strings.Contains(out, "llm_api_key") || strings.Contains(out, "ack_preview") {
		t.Errorf("the same scope asked again instead of reaching the key gate: exit %d\n%s%s", code, out, errOut)
	}
}

func TestServerInstallPreviewAckInteractive(t *testing.T) {
	for _, tc := range []struct {
		name      string
		input     string
		wantCode  int
		wantScope bool
	}{
		{name: "decline", input: "n\n", wantCode: output.OK},
		{name: "accept", input: "y\n", wantCode: output.NeedsUser, wantScope: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolate(t)
			f := withCompose(t)
			atATerminal(t, tc.input)
			code, out, errOut := run(t, "server", "install", "--provider", "mistral", "--model", "mistral-5-flash")
			if code != tc.wantCode || !strings.Contains(out, "Public Preview") {
				t.Fatalf("exit %d, want %d\n%s%s", code, tc.wantCode, out, errOut)
			}
			if !tc.wantScope {
				if !strings.Contains(out, "nothing changed") {
					t.Errorf("decline did not say nothing changed: %s", out)
				}
				for _, path := range []string{pathsOf(home).ConfigFile(), pathsOf(home).SecretsFile(), pathsOf(home).StateFile(), pathsOf(home).SetupFile()} {
					if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("decline wrote %s", path)
					}
				}
			} else {
				rec, err := setup.Load(pathsOf(home).SetupFile())
				if err != nil || rec == nil || len(rec.PreviewConsents) != 1 {
					t.Errorf("accepted prompt recorded no scope: %+v, %v", rec, err)
				}
			}
			if len(f.calls) != 0 {
				t.Errorf("compose ran before the missing-key stop: %v", f.calls)
			}
		})
	}
}

func TestServerInstallStopsForTheLLMKey(t *testing.T) {
	home := isolate(t)
	f := withCompose(t)
	code, out, _ := run(t, "server", "install", "--json")
	var env struct {
		Error output.Error `json:"error"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	if code != output.NeedsUser || strings.Join(env.Error.Secrets, ",") != "llm_api_key" || env.Error.Resume != "backsight server install" ||
		len(env.Error.Actions) != 1 || env.Error.Actions[0].Cmd != "backsight secret set llm_api_key" || env.Error.Actions[0].Kind != "run_as_user" {
		t.Errorf("exit %d\n%s", code, out)
	}
	if len(f.calls) != 0 {
		t.Errorf("nothing may start without the key: %v", f.calls)
	}
	// Config and generated secrets are kept, so the rerun resumes.
	if s, _ := config.LoadSecrets(secretsFile(home)); s.APIKey == "" {
		t.Error("generated secrets were not kept")
	}
}

func TestServerInstallRefusesConflictingFlags(t *testing.T) {
	devInstall(t, true)
	withCompose(t)
	if code, _, errOut := run(t, "server", "install", "--api-port", "28888"); code != output.Usage || !strings.Contains(errOut, "server.url") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

func TestServerInstallPlanDoesNothing(t *testing.T) {
	home := isolate(t)
	f := withCompose(t)
	t.Setenv("LLM", "fakellmkey")
	run(t, "secret", "set", "llm_api_key", "--from-env", "LLM")
	code, out, _ := run(t, "server", "install", "--plan")
	if code != output.OK || !strings.Contains(out, "would write") || !strings.Contains(out, "would generate api_key, db_password, ui_key") || len(f.calls) != 0 {
		t.Errorf("exit %d calls %v\n%s", code, f.calls, out)
	}
	if _, err := os.Stat(filepath.Join(home, "backsight", "config", "config.toml")); err == nil {
		t.Error("--plan wrote the config")
	}
}

func TestServerInstallComposeFailure(t *testing.T) {
	isolate(t)
	f := withCompose(t)
	f.failOn = "up"
	t.Setenv("LLM", "fakellmkey")
	run(t, "secret", "set", "llm_api_key", "--from-env", "LLM")
	code, _, errOut := run(t, "server", "install", "--api-port", strconv.Itoa(closedPort(t)), "--ui-port", "19999")
	if code != output.Blocked || !strings.Contains(errOut, "port is already allocated") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

func TestServerInstallHealthTimeout(t *testing.T) {
	isolate(t)
	withCompose(t)
	old := healthTimeout
	healthTimeout = 50 * time.Millisecond
	t.Cleanup(func() { healthTimeout = old })
	t.Setenv("LLM", "fakellmkey")
	run(t, "secret", "set", "llm_api_key", "--from-env", "LLM")
	code, _, errOut := run(t, "server", "install", "--api-port", strconv.Itoa(closedPort(t)), "--ui-port", "19999")
	if code != output.Blocked || !strings.Contains(errOut, "health") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

func TestServerStatus(t *testing.T) {
	home := devInstall(t, true)
	withCompose(t)
	pointAt(t, home, fakeHindsight(t))
	code, out, _ := run(t, "server", "status", "--json")
	var env struct {
		Data struct {
			Containers []server.Container `json:"containers"`
			API        struct {
				Healthy bool   `json:"healthy"`
				Version string `json:"version"`
			} `json:"api"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || code != output.OK {
		t.Fatalf("exit %d %v\n%s", code, err, out)
	}
	if len(env.Data.Containers) != 2 || !env.Data.API.Healthy || env.Data.API.Version != "1.1.0" {
		t.Errorf("%s", out)
	}
}

func TestServerStatusAPIDown(t *testing.T) {
	devInstall(t, true) // a closed port
	f := withCompose(t)
	f.ps = ""
	code, out, _ := run(t, "server", "status")
	if code != output.Blocked || !strings.Contains(out, "not running") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestServerStartStop(t *testing.T) {
	devInstall(t, true)
	f := withCompose(t)
	if code, _, errOut := run(t, "server", "start"); code != output.OK {
		t.Fatal(errOut)
	}
	if code, _, errOut := run(t, "server", "stop"); code != output.OK {
		t.Fatal(errOut)
	}
	if got := strings.Join(f.subcommands(), " | "); got != "up -d --wait | stop" {
		t.Errorf("%s", got)
	}
}

func pathsOf(home string) paths.Dirs {
	d, _ := paths.Resolve(runtime.GOOS, home, func(k string) string {
		if k == "BACKSIGHT_HOME" {
			return filepath.Join(home, "backsight")
		}
		return ""
	})
	return d
}

func TestErrorEnvelopeNamesTheFullCommand(t *testing.T) {
	isolate(t)
	_, out, _ := run(t, "server", "render", "--json")
	if !strings.Contains(out, `"command": "server render"`) {
		t.Errorf("%s", out)
	}
}

func TestBankApply(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	code, out, errOut := run(t, "bank", "apply", "--json")
	if code != output.OK || !strings.Contains(out, `"created": true`) || !strings.Contains(out, `"sent": true`) {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	st, _ := state.Load(filepath.Join(home, "backsight", "state", "state.json"))
	if st.BankConfigHash != server.TemplateHash("") {
		t.Errorf("hash not recorded: %q", st.BankConfigHash)
	}
	_, out, _ = run(t, "bank", "apply", "--json")
	if !strings.Contains(out, `"sent": false`) {
		t.Errorf("an unchanged template was re-sent:\n%s", out)
	}
	_, out, _ = run(t, "bank", "apply", "--plan")
	if !strings.Contains(out, "unchanged") {
		t.Errorf("plan: %s", out)
	}
}

func TestBankApplyServerDown(t *testing.T) {
	devInstall(t, true)
	if code, _, errOut := run(t, "bank", "apply"); code != output.Blocked || !strings.Contains(errOut, "unreachable") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

func TestServerLLMCheck(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	code, out, errOut := run(t, "server", "llm", "check")
	if code != output.OK || !strings.Contains(out, "1 fact") || !strings.Contains(out, "PostgreSQL 16") {
		t.Errorf("exit %d\n%s\n%s", code, out, errOut)
	}
}

func TestServerLLMCheckServerDown(t *testing.T) {
	devInstall(t, true)
	if code, _, errOut := run(t, "server", "llm", "check"); code != output.Blocked || !strings.Contains(errOut, "LLM") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

// A state hash with no bank on the server (volume wiped) must recreate and
// reconfigure the bank.
func TestBankApplyRecreatesAWipedBank(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	d := pathsOf(home)
	_ = state.Update(d, "test", func(s *state.State) error { s.BankConfigHash = server.TemplateHash(""); return nil })
	_, out, _ := run(t, "bank", "apply", "--json")
	if !strings.Contains(out, `"created": true`) || !strings.Contains(out, `"sent": true`) {
		t.Errorf("%s", out)
	}
}

func TestInstallRefusesNewDBPasswordForAnExistingVolume(t *testing.T) {
	isolate(t)
	f := withCompose(t)
	f.volumeExists = true
	t.Setenv("LLM", "fakellmkey")
	run(t, "secret", "set", "llm_api_key", "--from-env", "LLM")
	code, _, errOut := run(t, "server", "install", "--api-port", strconv.Itoa(closedPort(t)), "--ui-port", "19999")
	if code != output.Blocked || !strings.Contains(errOut, "backsight_pg_data") || !strings.Contains(errOut, "restore the secrets.toml") {
		t.Errorf("exit %d: %s", code, errOut)
	}
	if len(f.calls) != 0 {
		t.Errorf("nothing may start: %v", f.calls)
	}
}

func TestInstallHeldLock(t *testing.T) {
	home := devInstall(t, true)
	withCompose(t)
	l, err := state.TryAcquire(filepath.Join(pathsOf(home).LocksDir(), "server.lock"), "server install")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Release() }()
	for _, args := range [][]string{{"server", "install"}, {"server", "start"}, {"server", "render"}} {
		if code, _, errOut := run(t, args...); code != output.Blocked || !strings.Contains(errOut, "server install") {
			t.Errorf("%v: exit %d: %s", args, code, errOut)
		}
	}
}

// A crash loop fails fast with the container's last lines, secrets masked.
func TestInstallCrashLoopFailsFastWithRedactedLogs(t *testing.T) {
	home := devInstall(t, true)
	f := withCompose(t)
	f.ps = `{"Service":"hindsight","State":"restarting","Health":""}`
	s, _ := config.LoadSecrets(secretsFile(home))
	f.logs = "FATAL: password authentication failed; url postgresql://hindsight:" + s.DBPassword + "@db"
	code, _, errOut := run(t, "server", "install")
	if code != output.Blocked || !strings.Contains(errOut, "restarting") || !strings.Contains(errOut, "password authentication failed") {
		t.Errorf("exit %d: %s", code, errOut)
	}
	if strings.Contains(errOut, s.DBPassword) {
		t.Error("the database password reached the output")
	}
	// The first look at the containers ends the wait: a crash loop has no
	// health to wait for.
	ps := 0
	for _, c := range f.subcommands() {
		if strings.HasPrefix(c, "ps") {
			ps++
		}
	}
	if ps != 1 {
		t.Errorf("%d container looks (%q), want the wait cut at the first", ps, f.subcommands())
	}
}

func TestInstallWarnsAboutRemoteDockerHost(t *testing.T) {
	home := devInstall(t, true)
	withCompose(t)
	pointAt(t, home, fakeHindsight(t))
	t.Setenv("DOCKER_HOST", "tcp://10.0.0.5:2375")
	_, out, _ := run(t, "server", "install")
	if !strings.Contains(out, "warning  DOCKER_HOST=tcp://10.0.0.5:2375") {
		t.Errorf("%s", out)
	}
}

func TestServerInstallPlanRunsTheRealChecks(t *testing.T) {
	devInstall(t, true)
	withCompose(t)
	if code, _, _ := run(t, "server", "install", "--plan", "--ui-port", "29999"); code != output.Usage {
		t.Errorf("conflicting flag under --plan: exit %d", code)
	}
	isolate(t)
	if code, out, _ := run(t, "server", "install", "--plan", "--json"); code != output.NeedsUser || !strings.Contains(out, `"resume": "backsight server install"`) {
		t.Errorf("missing key under --plan: exit %d\n%s", code, out)
	}
}

func TestServerCommandsRefuseRemoteMode(t *testing.T) {
	home := isolate(t)
	withCompose(t)
	cfg := filepath.Join(home, "backsight", "config", "config.toml")
	_ = os.MkdirAll(filepath.Dir(cfg), 0o700)
	_ = os.WriteFile(cfg, []byte("[server]\nmode = \"remote\"\nurl = \"https://mem.example\"\n"), 0o600)
	for _, args := range [][]string{{"server", "render"}, {"server", "start"}, {"server", "stop"}, {"server", "status"}, {"server", "install"}} {
		if code, _, errOut := run(t, args...); code != output.Usage || !strings.Contains(errOut, "https://mem.example") || !strings.Contains(errOut, "backsight "+strings.Join(args, " ")) {
			t.Errorf("%v: exit %d: %s", args, code, errOut)
		}
	}
}

func TestServerInstallStreamsStepsInTextMode(t *testing.T) {
	home := devInstall(t, true)
	withCompose(t)
	pointAt(t, home, fakeHindsight(t))
	_, out, _ := run(t, "server", "install")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 10 || !strings.HasPrefix(lines[0], "skipped  config") || !strings.HasPrefix(lines[7], "done     server-id: ") || !strings.HasPrefix(lines[8], "done     provider") || !strings.Contains(out, "UI http://127.0.0.1:19999") {
		t.Errorf("%s", out)
	}
	if strings.Count(out, "skipped  config:") != 1 || strings.Count(out, "done     provider:") != 1 {
		t.Errorf("each step must be printed once:\n%s", out)
	}
}

// The server id is a step, not a gate: when it cannot be read the install
// finishes with a warning.
func TestServerInstallServerIDFailureIsAWarning(t *testing.T) {
	home := devInstall(t, true)
	withCompose(t)
	pointAt(t, home, fakeHindsight(t))
	serverIDStatus.Store(http.StatusInternalServerError)
	code, out, _ := run(t, "server", "install")
	if code != output.OK || !strings.Contains(out, "warning  server-id: ") || !strings.Contains(out, "done     provider") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestServerInstallFailureKeepsTheStepsDone(t *testing.T) {
	isolate(t)
	withCompose(t)
	old := healthTimeout
	healthTimeout = 50 * time.Millisecond
	t.Cleanup(func() { healthTimeout = old })
	t.Setenv("LLM", "fakellmkey")
	run(t, "secret", "set", "llm_api_key", "--from-env", "LLM")
	code, out, _ := run(t, "server", "install", "--json", "--api-port", strconv.Itoa(closedPort(t)), "--ui-port", "19999")
	var env struct {
		OK   bool          `json:"ok"`
		Data installResult `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	if code != output.Blocked || env.OK || len(env.Data.Steps) < 3 || env.Data.Steps[len(env.Data.Steps)-1].Name != "start" {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestServerStartAndStopPlanTouchNothing(t *testing.T) {
	home := devInstall(t, true)
	f := withCompose(t)
	for _, args := range [][]string{{"server", "start", "--plan"}, {"server", "stop", "--plan"}} {
		code, out, _ := run(t, args...)
		if code != output.OK || !strings.Contains(out, "would") {
			t.Errorf("%v: exit %d\n%s", args, code, out)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("docker called: %v", f.calls)
	}
	if _, err := os.Stat(filepath.Join(pathsOf(home).Data, "server", ".env")); !os.IsNotExist(err) {
		t.Error("start --plan rendered the server files")
	}
}

func TestServerLLMCheckMasksSecretsInErrors(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	extractFails.Store(true)
	code, out, errOut := run(t, "server", "llm", "check")
	if code == output.OK || strings.Contains(out+errOut, "fakellmkey") {
		t.Errorf("exit %d\n%s%s", code, out, errOut)
	}
}

// A second install's server commands act on its own Compose project and
// volume, never the first's (block 4 review).
func TestServerCommandsUseTheConfiguredProject(t *testing.T) {
	home := devInstall(t, true)
	cfg := filepath.Join(home, "backsight", "config", "config.toml")
	raw, _ := os.ReadFile(cfg)
	_ = os.WriteFile(cfg, []byte(strings.Replace(string(raw), "[server]\n", "[server]\nproject = \"bs-fresh\"\n", 1)), 0o600)
	f := withCompose(t)
	if code, out, errOut := run(t, "server", "stop"); code != output.OK {
		t.Fatalf("exit %d %s %s", code, out, errOut)
	}
	if len(f.calls) == 0 {
		t.Fatal("no compose call")
	}
	for _, c := range f.calls {
		if j := strings.Join(c, " "); c[0] == "compose" && !strings.Contains(j, "-p bs-fresh ") {
			t.Errorf("compose call outside the project: %s", j)
		}
	}
	// Without db_password, install checks the project's volume and names it.
	_ = os.Remove(secretsFile(home))
	f.volumeExists = true
	code, out, errOut := run(t, "server", "install")
	if code != output.Blocked || !strings.Contains(out+errOut, "bs-fresh_pg_data") || strings.Contains(out+errOut, "backsight_pg_data") {
		t.Errorf("exit %d: %s %s", code, out, errOut)
	}
}

// The marker can vanish between the check and the refusal's own look: the
// lock must still refuse, never return (nil, "", nil), and leave no lock.
func TestMaintenanceLockRefusesWhenTheMarkerVanishes(t *testing.T) {
	home := legacyInstall(t)
	d := pathsOf(home)
	old := restoreIncomplete
	t.Cleanup(func() { restoreIncomplete = old })
	restoreIncomplete = func(paths.Dirs) bool { return true }
	unlock, _, err := serverMaintenanceLock(d, "server expose")
	var oe *output.Error
	if !errors.As(err, &oe) || oe.Code != output.Blocked || !strings.Contains(oe.Message, "restore-incomplete.json") {
		t.Fatalf("err = %v", err)
	}
	if unlock != nil {
		t.Error("an unlock came back with the refusal")
	}
	if h := state.Inspect(d.MaintenanceLock()); h != nil {
		t.Errorf("maintenance lock left: %+v", h)
	}
}

// curate keeps a state PATCH on memory id as Hindsight 1.2.0 does: an
// invalidated memory reads back with its state and reason; a revert
// moves it back to valid, its reason gone (fakeCurates).
func curate(id string, body []byte) {
	var patch struct{ State, Reason string }
	var m map[string]any
	if json.Unmarshal(body, &patch) != nil || patch.State == "" || json.Unmarshal([]byte(memories[id]), &m) != nil {
		return
	}
	m["state"] = patch.State
	delete(m, "invalidation_reason")
	if patch.State == "invalidated" {
		m["invalidation_reason"] = patch.Reason
	}
	b, _ := json.Marshal(m)
	memories[id] = string(b)
}

// withoutInvalidated is a recall answer without the memories curate
// invalidated.
func withoutInvalidated(answer string) string {
	var hits []map[string]any
	if json.Unmarshal([]byte(answer), &hits) != nil {
		return answer
	}
	kept := hits[:0]
	for _, h := range hits {
		id, _ := h["id"].(string)
		if !strings.Contains(memories[id], `"state":"invalidated"`) {
			kept = append(kept, h)
		}
	}
	b, _ := json.Marshal(kept)
	return string(b)
}

func TestServerInstallConfigNormalizesProviderPresets(t *testing.T) {
	tests := []struct {
		name         string
		flags        installFlags
		wantProvider string
		wantModel    string
		wantBaseURL  string
	}{
		{name: "Mistral defaults", flags: installFlags{provider: "mistral"}, wantProvider: "openai", wantModel: "mistral-5-flash", wantBaseURL: "https://api.mistral.ai/v1"},
		{name: "Mistral explicit overrides", flags: installFlags{provider: "mistral", model: "mistral-large", base: "https://mistral.example.test/v1", modelSet: true, baseSet: true}, wantProvider: "openai", wantModel: "mistral-large", wantBaseURL: "https://mistral.example.test/v1"},
		{name: "OpenAI preset defaults", flags: installFlags{provider: "openai"}, wantProvider: "openai", wantModel: "gpt-6-luna"},
		{name: "custom OpenAI endpoint", flags: installFlags{provider: "openai", model: "house-model", base: "https://llm.example.test/v1", modelSet: true, baseSet: true}, wantProvider: "openai", wantModel: "house-model", wantBaseURL: "https://llm.example.test/v1"},
		{name: "explicit empty base URL wins", flags: installFlags{provider: "ollama", baseSet: true}, wantProvider: "ollama", wantModel: "qwen3:8b"},
		{name: "unlisted provider stays free text", flags: installFlags{provider: "groq", model: "llama", modelSet: true}, wantProvider: "groq", wantModel: "llama"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.flags.apiPort, tc.flags.uiPort = 8888, 9999 // Cobra's real defaults
			raw := initialConfig(tc.flags)
			if strings.Contains(string(raw), `provider = "mistral"`) {
				t.Fatalf("the setup alias leaked into native config:\n%s", raw)
			}
			if strings.Contains(string(raw), "reasoning_effort") {
				t.Fatalf("empty reasoning effort was written:\n%s", raw)
			}
			d := paths.Dirs{Data: t.TempDir(), Config: t.TempDir(), State: t.TempDir()}
			cfg, err := configFromFlags(tc.flags, d, "/home/u")
			if err != nil {
				t.Fatal(err)
			}
			if cfg.LLM.Provider != tc.wantProvider || cfg.LLM.Model != tc.wantModel || cfg.LLM.BaseURL != tc.wantBaseURL {
				t.Errorf("LLM = (%q, %q, %q), want (%q, %q, %q)\nconfig:\n%s",
					cfg.LLM.Provider, cfg.LLM.Model, cfg.LLM.BaseURL, tc.wantProvider, tc.wantModel, tc.wantBaseURL, raw)
			}
		})
	}
}

func TestServerInstallConflictsCompareNormalizedNativeValues(t *testing.T) {
	mistralConfig := config.Config{LLM: config.LLM{Provider: "openai", Model: "mistral-small-2603", BaseURL: "https://api.mistral.ai/v1"}}
	tests := []struct {
		name    string
		cfg     config.Config
		flags   installFlags
		changed map[string]string
		want    []string
	}{
		{
			name:  "Mistral alias matches its native config",
			cfg:   config.Config{LLM: config.LLM{Provider: "openai", Model: "mistral-5-flash", BaseURL: "https://api.mistral.ai/v1"}},
			flags: installFlags{provider: "mistral"}, changed: map[string]string{"provider": "mistral"},
		},
		{
			name: "the alias alone never moves a GA install to the Preview default", cfg: mistralConfig,
			flags: installFlags{provider: "mistral"}, changed: map[string]string{"provider": "mistral"},
			want: []string{"llm model"},
		},
		{
			name:  "Mistral defaults do not match the OpenAI preset",
			cfg:   config.Config{LLM: config.LLM{Provider: "openai", Model: "gpt-6-luna"}},
			flags: installFlags{provider: "mistral"}, changed: map[string]string{"provider": "mistral"},
			want: []string{"llm model", "llm base-url"},
		},
		{
			name: "explicit model override conflicts without an alias conflict", cfg: mistralConfig,
			flags:   installFlags{provider: "mistral", model: "other-model", modelSet: true},
			changed: map[string]string{"provider": "mistral", "model": "other-model"},
			want:    []string{"llm model"},
		},
		{
			name:    "custom OpenAI endpoint matches itself",
			cfg:     config.Config{LLM: config.LLM{Provider: "openai", Model: "house-model", BaseURL: "https://llm.example.test/v1"}},
			flags:   installFlags{provider: "openai", model: "house-model", base: "https://llm.example.test/v1", modelSet: true, baseSet: true},
			changed: map[string]string{"provider": "openai", "model": "house-model", "base-url": "https://llm.example.test/v1"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newServerInstallCmd(&env{})
			for flag, value := range tc.changed {
				if err := cmd.Flags().Set(flag, value); err != nil {
					t.Fatal(err)
				}
			}
			got := conflicts(cmd, tc.cfg, tc.flags)
			if len(got) != len(tc.want) {
				t.Fatalf("conflicts = %q, want %d entries containing %q", got, len(tc.want), tc.want)
			}
			joined := strings.Join(got, "; ")
			for _, want := range tc.want {
				if !strings.Contains(joined, want) {
					t.Errorf("conflicts %q do not contain %q", joined, want)
				}
			}
		})
	}
}

func writeMistralLLM(t *testing.T, home string) {
	t.Helper()
	path := pathsOf(home).ConfigFile()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, []byte("\n[llm]\nprovider = \"openai\"\nmodel = \"mistral-small-2603\"\nbase_url = \"https://api.mistral.ai/v1\"\n")...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestServerInstallStopsAndRecoversForChangedLLMKeyScope(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	compose := withCompose(t)
	writeMistralLLM(t, home)
	rec := &setup.Record{SchemaVersion: setup.RecordVersion, Finished: true, Answers: map[string]string{}, Steps: []setup.Step{}}
	rec.ConfirmLLMKey("deepseek", "")
	if err := rec.Save(pathsOf(home).SetupFile()); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := run(t, "server", "install", "--json")
	if code != output.NeedsUser || !strings.Contains(out+errOut, "backsight secret set llm_api_key") {
		t.Fatalf("changed scope was not refused: exit %d\n%s%s", code, out, errOut)
	}
	if len(compose.calls) != 0 {
		t.Errorf("Compose started before key reconfirmation: %v", compose.calls)
	}

	withStdin(t, "fake-new-scope-key\n")
	if code, _, errOut := run(t, "secret", "set", "llm_api_key"); code != output.OK {
		t.Fatalf("secret set: exit %d %s", code, errOut)
	}
	compose.calls = nil
	code, out, errOut = run(t, "server", "install", "--json")
	if code != output.OK {
		t.Fatalf("reconfirmed install: exit %d\n%s%s", code, out, errOut)
	}
	got, err := setup.Load(pathsOf(home).SetupFile())
	if err != nil || got == nil || !got.LLMKeyConfirmed("mistral", "https://api.mistral.ai/v1") {
		t.Errorf("confirmed scope = %+v, %v", got, err)
	}
}

func TestServerInstallAdoptionRecordsScopeAfterProviderCheck(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	withCompose(t)
	writeMistralLLM(t, home)
	extractFails.Store(true)
	if code, out, errOut := run(t, "server", "install", "--json"); code == output.OK {
		t.Fatalf("the fake provider check passed when it should fail:\n%s%s", out, errOut)
	}
	if rec, _ := setup.Load(pathsOf(home).SetupFile()); rec != nil && rec.LLMKey != nil {
		t.Errorf("a failed provider check confirmed the scope: %+v", rec.LLMKey)
	}

	extractFails.Store(false)
	if code, out, errOut := run(t, "server", "install", "--json"); code != output.OK {
		t.Fatalf("adoption after the passing check: exit %d\n%s%s", code, out, errOut)
	}
	rec, err := setup.Load(pathsOf(home).SetupFile())
	if err != nil || rec == nil || !rec.LLMKeyConfirmed("mistral", "https://api.mistral.ai/v1") {
		t.Errorf("adopted scope = %+v, %v", rec, err)
	}
}

func TestMistralServerLLMCheckDisplayIdentity(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		home := devInstall(t, true)
		pointAt(t, home, fakeHindsight(t))
		writeMistralLLM(t, home)
		code, out, errOut := run(t, "server", "llm", "check")
		if code != output.OK || !strings.Contains(out, "mistral/mistral-small-2603: 1 fact(s) in English") || strings.Contains(out, "openai/mistral-small-2603") {
			t.Errorf("exit %d\n%s%s", code, out, errOut)
		}
	})
	t.Run("rejected key", func(t *testing.T) {
		home := devInstall(t, true)
		pointAt(t, home, fakeHindsight(t))
		writeMistralLLM(t, home)
		extractFails.Store(true)
		code, out, errOut := run(t, "server", "llm", "check")
		combined := out + errOut
		if code == output.OK || !strings.Contains(combined, "the mistral API rejected the key") || strings.Contains(combined, "the openai API") || strings.Contains(combined, "fakellmkey") {
			t.Errorf("exit %d\n%s%s", code, out, errOut)
		}
	})
}

func TestMistralServerInstallDisplayIdentity(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	withCompose(t)
	writeMistralLLM(t, home)
	code, out, errOut := run(t, "server", "install")
	if code != output.OK || !strings.Contains(out, "mistral/mistral-small-2603 extracted 1 English fact(s)") || strings.Contains(out, "openai/mistral-small-2603") {
		t.Errorf("exit %d\n%s%s", code, out, errOut)
	}
}
