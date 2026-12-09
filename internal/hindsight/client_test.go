package hindsight

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const token = "tok-fake"

// outOfReach bounds the calls of the tests that mean "it answers", not "it
// is fast": go test's -timeout (20 min) ends a hang first, so a busy
// runner never cuts a call to an in-process server.
const outOfReach = time.Hour

func server(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, token, outOfReach)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestVersionSendsBearerAndParses(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"api_version":"1.1.0","features":{"observations":true,"bank_config_api":true}}`)
	})
	v, err := c.Version(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v.APIVersion != "1.1.0" || !v.Features["observations"] {
		t.Errorf("%+v", v)
	}
}

func TestHealth(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"healthy","database":"connected"}`)
	})
	h, err := c.Health(context.Background())
	if err != nil || h.Status != "healthy" || h.Database != "connected" {
		t.Errorf("%+v %v", h, err)
	}
}

// Bank ids contain "::", which must be escaped in the path.
func TestBankStatsEscapesBankID(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/v1/default/banks/coding-agent%3A%3Amemoire/stats" {
			http.Error(w, r.URL.EscapedPath(), http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"bank_id":"coding-agent::memoire","total_nodes":617,"total_documents":24,"nodes_by_fact_type":{"observation":218,"world":244,"experience":155},"pending_operations":2,"failed_operations":1,"last_memory_write_at":"2026-10-24T08:22:37.689498+00:00"}`)
	})
	s, err := c.BankStats(context.Background(), "coding-agent::memoire")
	if err != nil {
		t.Fatal(err)
	}
	if s.TotalNodes != 617 || s.NodesByFactType["observation"] != 218 || s.PendingOperations != 2 || s.FailedOperations != 1 || s.LastMemoryWriteAt.IsZero() {
		t.Errorf("%+v", s)
	}
}

func TestBanks(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"banks":[{"bank_id":"a","name":"A"},{"bank_id":"coding-agent::memoire","name":"m"}]}`)
	})
	banks, err := c.Banks(context.Background())
	if err != nil || len(banks) != 2 || banks[1].ID != "coding-agent::memoire" {
		t.Errorf("%+v %v", banks, err)
	}
}

func TestEachMemoryPaginates(t *testing.T) {
	const total = 450
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("type") != "observation" {
			http.Error(w, "type", http.StatusBadRequest)
			return
		}
		off, _ := strconv.Atoi(q.Get("offset"))
		lim, _ := strconv.Atoi(q.Get("limit"))
		var items []string
		for i := off; i < min(off+lim, total); i++ {
			items = append(items, fmt.Sprintf(`{"id":"m%d","text":"t","fact_type":"observation","tags":["project:p%d"]}`, i, i%3))
		}
		fmt.Fprintf(w, `{"items":[%s],"total":%d,"limit":%d,"offset":%d}`, strings.Join(items, ","), total, lim, off)
	})
	seen := map[string]bool{}
	err := c.EachMemory(context.Background(), "b", "observation", "", func(m Memory) error {
		if seen[m.ID] {
			t.Errorf("duplicate %s", m.ID)
		}
		seen[m.ID] = true
		return nil
	})
	if err != nil || len(seen) != total {
		t.Errorf("%d seen, err %v", len(seen), err)
	}
}

func TestErrorKinds(t *testing.T) {
	cases := []struct {
		status     int
		header     string
		wantKind   Kind
		retryAfter time.Duration
	}{
		{401, "", Unauthorized, 0},
		{404, "", NotFound, 0},
		{503, "7", Unavailable, 7 * time.Second},
		{500, "", ServerError, 0},
		{422, "", BadRequest, 0},
		{429, "3", RateLimited, 3 * time.Second},
		{403, "", Unauthorized, 0},
	}
	for _, c := range cases {
		cl := server(t, func(w http.ResponseWriter, _ *http.Request) {
			if c.header != "" {
				w.Header().Set("Retry-After", c.header)
			}
			http.Error(w, `{"detail":"nope"}`, c.status)
		})
		_, err := cl.Version(context.Background())
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Kind != c.wantKind || apiErr.Status != c.status || apiErr.RetryAfter != c.retryAfter {
			t.Errorf("status %d: got %#v", c.status, err)
		}
		if err != nil && strings.Contains(err.Error(), token) {
			t.Errorf("token leaked in %v", err)
		}
	}
}

func TestUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c, _ := New(url, token, outOfReach)
	_, err := c.Health(context.Background())
	if !errors.Is(err, ErrUnreachable) {
		t.Errorf("want ErrUnreachable, got %v", err)
	}
}

// The server never answers: only the call's own bound ends it (without
// it, the call hangs until go test's -timeout).
func TestDeadline(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	c.http.Timeout = time.Millisecond
	_, err := c.Health(context.Background())
	if !errors.Is(err, ErrTimeout) || errors.Is(err, ErrUnreachable) {
		t.Errorf("want ErrTimeout (not unreachable), got %v", err)
	}
}

func TestNewRefusesBadURL(t *testing.T) {
	for _, u := range []string{"", "ftp://x", "127.0.0.1:8888", "http://", "http://u:fakepw@127.0.0.1:8888"} {
		_, err := New(u, token, time.Second)
		if err == nil {
			t.Errorf("%q accepted", u)
		} else if strings.Contains(err.Error(), "fakepw") {
			t.Errorf("password echoed: %v", err)
		}
	}
	if _, err := New("http://127.0.0.1:8888", token, 0); err == nil {
		t.Error("a zero timeout means no deadline and must be refused")
	}
}

func TestRetryable(t *testing.T) {
	for kind, want := range map[Kind]bool{RateLimited: true, Unavailable: true, ServerError: true,
		Unauthorized: false, NotFound: false, BadRequest: false, Redirected: false} {
		if got := (&APIError{Kind: kind}).Retryable(); got != want {
			t.Errorf("%s: Retryable = %v", kind, got)
		}
	}
}

// A redirect must not carry the bearer token anywhere, even to the same host.
func TestRedirectsAreNotFollowed(t *testing.T) {
	hit := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	t.Cleanup(other.Close)
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/version", http.StatusFound)
	})
	_, err := c.Version(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != Redirected || hit {
		t.Errorf("want a Redirected error and no request to the target, got %v (target hit: %v)", err, hit)
	}
}

func TestOversizedResponseRefused(t *testing.T) {
	old := maxBody
	maxBody = 64
	t.Cleanup(func() { maxBody = old })
	c := server(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"api_version":"` + strings.Repeat("x", 200) + `"}`))
	})
	if _, err := c.Version(context.Background()); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("want a size refusal, got %v", err)
	}
}

func TestInvalidJSON(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"api_version":`)) })
	if _, err := c.Version(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Errorf("got %v", err)
	}
}

func TestNoTokenNoAuthorizationHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Authorization"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"status":"healthy"}`))
	}))
	t.Cleanup(srv.Close)
	c, _ := New(srv.URL, "", outOfReach)
	if _, err := c.Health(context.Background()); err != nil {
		t.Errorf("an empty token must send no Authorization header: %v", err)
	}
}

func TestBasePathPrefixKept(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/hs/v1/default/banks/a%3Ab/stats" {
			t.Errorf("path %s", r.URL.EscapedPath())
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	c, _ := New(srv.URL+"/hs/", token, outOfReach)
	if _, err := c.BankStats(context.Background(), "a:b"); err != nil {
		t.Fatal(err)
	}
}

func TestPostSendsJSONBody(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Items []string }
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Items) != 2 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"success":true}`))
	})
	var out struct{ Success bool }
	if err := c.do(context.Background(), http.MethodPost, "/x", nil, map[string][]string{"items": {"a", "b"}}, &out); err != nil || !out.Success {
		t.Errorf("%v %+v", err, out)
	}
}

// EachTagged asks the server for the tag only (strict: untagged memories
// are left out) and keeps the type and state filters.
func TestEachTaggedFiltersOnTheServer(t *testing.T) {
	var queries []url.Values
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		_, _ = w.Write([]byte(`{"items":[{"id":"a"}],"total":1}`))
	})
	n := 0
	if err := c.EachTagged(context.Background(), "b", "world", "invalidated", "project:billing", func(Memory) error { n++; return nil }); err != nil || n != 1 {
		t.Fatalf("%d seen, err %v", n, err)
	}
	q := queries[0]
	if len(queries) != 1 || q.Get("tags") != "project:billing" || q.Get("tags_match") != "any_strict" || q.Get("type") != "world" || q.Get("state") != "invalidated" {
		t.Errorf("queries: %v", queries)
	}
	queries = nil
	_ = c.EachMemory(context.Background(), "b", "world", "", func(Memory) error { return nil })
	if q := queries[0]; q.Has("tags") || q.Has("tags_match") {
		t.Errorf("EachMemory filters on tags: %v", q)
	}
}

func TestEachMemoryStopsOnCallbackError(t *testing.T) {
	calls := 0
	c := server(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"items":[{"id":"a"},{"id":"b"}],"total":1000}`))
	})
	stop := errors.New("stop")
	seen := 0
	err := c.EachMemory(context.Background(), "b", "observation", "", func(Memory) error { seen++; return stop })
	if !errors.Is(err, stop) || seen != 1 || calls != 1 {
		t.Errorf("err %v, seen %d, calls %d", err, seen, calls)
	}
}

func TestEachMemoryEmptyPageEndsEvenIfTotalLies(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"items":[],"total":1000}`)) })
	if err := c.EachMemory(context.Background(), "b", "observation", "", func(Memory) error { return nil }); err != nil {
		t.Errorf("got %v", err)
	}
}

func TestEachMemoryPageCap(t *testing.T) {
	old := maxPages
	maxPages = 3
	t.Cleanup(func() { maxPages = old })
	calls := 0
	c := server(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"items":[{"id":"a"}],"total":999999}`))
	})
	err := c.EachMemory(context.Background(), "b", "observation", "", func(Memory) error { return nil })
	if err == nil || calls != 3 {
		t.Errorf("want an error after 3 pages, got %v after %d", err, calls)
	}
}

func TestBankWrites(t *testing.T) {
	var got []string
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.EscapedPath()+" "+string(body))
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"config":{"a":1},"overrides":{"retain_default_strategy":"conversation"}}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	ctx := context.Background()
	if err := c.CreateBank(ctx, "a:b", "name", "mission"); err != nil {
		t.Fatal(err)
	}
	ov, err := c.BankConfigOverrides(ctx, "a:b")
	if err != nil || string(ov["retain_default_strategy"]) != `"conversation"` {
		t.Errorf("%v %v", ov, err)
	}
	if err := c.PatchBankConfig(ctx, "a:b", map[string]any{"enable_observations": true}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`PUT /v1/default/banks/a%3Ab {"mission":"mission","name":"name"}`,
		`GET /v1/default/banks/a%3Ab/config `,
		`PATCH /v1/default/banks/a%3Ab/config {"updates":{"enable_observations":true}}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestRetainAndGetDocument(t *testing.T) {
	var got []string
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.EscapedPath()+" "+string(body))
		if r.Method == http.MethodGet {
			if strings.Contains(r.URL.EscapedPath(), "missing") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"id":"conversation:s1","document_metadata":{"last_uuid":"u9","segment":"2"},"original_text":"..."}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"operation_id":"op"}`))
	})
	ts := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	err := c.Retain(context.Background(), "b", []RetainItem{{Content: "x", DocumentID: "conversation:s1", Tags: []string{"project:p"},
		ObservationScopes: [][]string{{"project:p"}}, Timestamp: &ts, Metadata: map[string]string{"segment": "1"}, UpdateMode: "append"}}, "op-1")
	if err != nil {
		t.Fatal(err)
	}
	want := `POST /v1/default/banks/b/memories {"async":true,"items":[{"content":"x","document_id":"conversation:s1","tags":["project:p"],"observation_scopes":[["project:p"]],"timestamp":"2026-10-24T09:00:00Z","metadata":{"segment":"1"},"update_mode":"append"}],"operation_id":"op-1"}`
	if got[0] != want {
		t.Errorf("got  %s\nwant %s", got[0], want)
	}
	d, err := c.GetDocument(context.Background(), "b", "conversation:s1")
	if err != nil || d.Metadata["last_uuid"] != "u9" || !strings.Contains(got[1], "/documents/conversation%3As1") {
		t.Errorf("%+v %v %s", d, err, got[1])
	}
	_, err = c.GetDocument(context.Background(), "b", "conversation:missing")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Kind != NotFound {
		t.Errorf("want NotFound, got %v", err)
	}
}

func TestLLMTokensSumsBuckets(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/default/banks/b/llm-requests/stats" || r.URL.Query().Get("period") != "30d" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"buckets":[{"tokens":{"input":100,"output":10,"cached":40,"thoughts":5}},{"tokens":{"input":50,"output":5,"cached":0,"thoughts":0}}]}`))
	})
	got, err := c.LLMTokens(context.Background(), "b", "30d")
	if err != nil || got != (LLMTokens{Input: 150, Output: 15, Cached: 40, Thoughts: 5}) {
		t.Errorf("%+v %v", got, err)
	}
}

func TestQueuedOperationsCountsPendingAndProcessing(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/default/banks/b/operations" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		total := map[string]string{"pending": "139", "processing": "9"}[r.URL.Query().Get("status")]
		_, _ = w.Write([]byte(`{"total":` + total + `,"operations":[]}`))
	})
	if n, err := c.QueuedOperations(context.Background(), "b"); err != nil || n != 148 {
		t.Errorf("%d %v", n, err)
	}
}

func TestLLMTokensByDay(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"buckets":[{"time":"2026-10-23T00:00:00+00:00","tokens":{"input":100,"output":10}},{"time":"2026-10-24T00:00:00+00:00","tokens":{"input":50,"cached":5}}]}`))
	})
	days, err := c.LLMTokensByDay(context.Background(), "b", "30d")
	if err != nil || days["2026-10-23"].Input != 100 || days["2026-10-24"].Cached != 5 || len(days) != 2 {
		t.Errorf("%+v %v", days, err)
	}
}

func TestListMemoriesFiltersByDocumentTypeAndUpdateTime(t *testing.T) {
	since := time.Date(2026, 10, 25, 9, 30, 0, 0, time.UTC)
	var queries []url.Values
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		fmt.Fprint(w, `{"items":[{"id":"f1","fact_type":"world","document_id":"conversation:s1","consolidated_at":"2026-10-25T10:00:00+00:00","source_memory_ids":null},`+
			`{"id":"f2","fact_type":"experience","document_id":"conversation:s1","consolidated_at":null,"consolidation_failed_at":"2026-10-25T10:01:00+00:00"}],"total":2,"limit":200,"offset":0}`)
	})
	var got []Memory
	err := c.ListMemories(context.Background(), "b", MemoryQuery{DocumentID: "conversation:s1"}, func(m Memory) error { got = append(got, m); return nil })
	if err != nil || len(got) != 2 || got[0].ConsolidatedAt == "" || got[1].ConsolidatedAt != "" || got[1].ConsolidationFailedAt == "" {
		t.Fatalf("%+v %v", got, err)
	}
	q := queries[0]
	if q.Get("document_id") != "conversation:s1" || q.Has("type") || q.Has("time_field") || q.Has("start_date") {
		t.Errorf("document query %v", q)
	}
	_ = c.ListMemories(context.Background(), "b", MemoryQuery{Type: "observation", UpdatedSince: since}, func(Memory) error { return nil })
	q = queries[1]
	if q.Get("type") != "observation" || q.Has("document_id") || q.Get("time_field") != "updated_at" || q.Get("start_date") != "2026-10-25T09:30:00Z" {
		t.Errorf("observation query %v", q)
	}
}

// A session's per-project document id (conversation:<sid>@<project>) reaches
// the server whole: "@" stays literal in the path segment, and the decoded
// path is the id itself (what Hindsight looks up).
func TestGetDocumentKeepsPerProjectIDs(t *testing.T) {
	var escaped, decoded string
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		escaped, decoded = r.URL.EscapedPath(), r.URL.Path
		_, _ = w.Write([]byte(`{"id":"x","document_metadata":{}}`))
	})
	if _, err := c.GetDocument(context.Background(), "b", "conversation:s1@my project"); err != nil {
		t.Fatal(err)
	}
	if escaped != "/v1/default/banks/b/documents/conversation%3As1@my%20project" || decoded != "/v1/default/banks/b/documents/conversation:s1@my project" {
		t.Errorf("escaped %s, decoded %s", escaped, decoded)
	}
}

// A server that silently drops the SYN: the call's dial is bounded by the
// connect bound, far below its 20 s budget, and the dial's deadline error
// (what net.Dialer returns at its Timeout, given at once by the fake)
// reads as a timeout like any other.
func TestClientFailsAtTheConnectBoundOnASilentServer(t *testing.T) {
	old := dialContext
	t.Cleanup(func() { dialContext = old })
	dials := 0
	dialContext = func(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error) {
		dials++
		if d.Timeout != connectTimeout {
			t.Errorf("dialer timeout = %s, want %s", d.Timeout, connectTimeout)
		}
		return nil, &net.OpError{Op: "dial", Net: network, Err: os.ErrDeadlineExceeded}
	}
	c, err := New("http://192.0.2.1:9", token, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Health(context.Background())
	if !errors.Is(err, ErrTimeout) || errors.Is(err, ErrUnreachable) {
		t.Errorf("want ErrTimeout, got %v", err)
	}
	if dials == 0 {
		t.Error("the call never dialled")
	}
}

func TestClientConnectBoundNeverExceedsTheCallTimeout(t *testing.T) {
	c, _ := New("http://192.0.2.1:9", token, time.Second)
	old := dialContext
	t.Cleanup(func() { dialContext = old })
	var got time.Duration
	dialContext = func(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error) {
		got = d.Timeout
		return nil, errors.New("stop")
	}
	_, _ = c.Health(context.Background())
	if got != time.Second {
		t.Errorf("dialer timeout = %s, want 1s (the call timeout)", got)
	}
}

func TestClientKeepsTheEnvironmentsProxy(t *testing.T) {
	c, _ := New("http://127.0.0.1:1", token, time.Second)
	tr, ok := c.http.Transport.(*http.Transport)
	// ProxyFromEnvironment reads the environment once per process, so the
	// presence of the hook is what can be asserted here.
	if !ok || tr.Proxy == nil {
		t.Fatalf("transport = %#v, want an http.Transport with Proxy set", c.http.Transport)
	}
}

// CountMemories reads the listing's total in one request of one item,
// with the type and the tag filter as given; no tag means no filter.
func TestCountMemoriesAsksForTheTotal(t *testing.T) {
	var queries []url.Values
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		_, _ = w.Write([]byte(`{"items":[{"id":"a"}],"total":24072}`))
	})
	n, err := c.CountMemories(context.Background(), "b", "observation", []string{"project:a", "project:b"}, "any_strict")
	if err != nil || n != 24072 {
		t.Fatalf("got %d, %v", n, err)
	}
	q := queries[0]
	if len(queries) != 1 || q.Get("type") != "observation" || q.Get("limit") != "1" || strings.Join(q["tags"], ",") != "project:a,project:b" || q.Get("tags_match") != "any_strict" {
		t.Errorf("queries: %v", queries)
	}
	queries = nil
	if _, err := c.CountMemories(context.Background(), "b", "world", nil, ""); err != nil {
		t.Fatal(err)
	}
	if q := queries[0]; q.Has("tags") || q.Has("tags_match") || q.Get("type") != "world" {
		t.Errorf("no tag must mean no filter: %v", q)
	}
	c = server(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) })
	if _, err := c.CountMemories(context.Background(), "b", "observation", nil, ""); err == nil {
		t.Error("a failed request must be an error")
	}
}

// ListTagged reads at most max memories in pages of up to 1000 (the
// server trims larger ones), and gives the server's total.
func TestListTaggedReadsBigPagesUpToMax(t *testing.T) {
	const total, trim = 2500, 1000
	var queries []url.Values
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		queries = append(queries, q)
		off, _ := strconv.Atoi(q.Get("offset"))
		lim, _ := strconv.Atoi(q.Get("limit"))
		var items []string
		for i := off; i < min(off+min(lim, trim), total); i++ {
			items = append(items, fmt.Sprintf(`{"id":"m%d"}`, i))
		}
		fmt.Fprintf(w, `{"items":[%s],"total":%d}`, strings.Join(items, ","), total)
	})
	got, n, err := c.ListTagged(context.Background(), "b", "observation", "project:x", 2000)
	if err != nil || n != total || len(got) != 2000 || got[1999].ID != "m1999" {
		t.Fatalf("got %d items, total %d, err %v", len(got), n, err)
	}
	if len(queries) != 2 {
		t.Errorf("%d requests, want 2 pages of 1000: %v", len(queries), queries)
	}
	for _, q := range queries {
		if q.Get("tags") != "project:x" || q.Get("tags_match") != "any_strict" || q.Get("type") != "observation" || q.Get("limit") != "1000" {
			t.Errorf("query %v", q)
		}
	}
	// a pool smaller than max: everything, and the total says so
	queries = nil
	got, n, err = c.ListTagged(context.Background(), "b", "observation", "project:x", 5000)
	if err != nil || len(got) != total || n != total || len(queries) != 3 {
		t.Errorf("got %d items, total %d, %d requests, err %v", len(got), n, len(queries), err)
	}
	// the last page asks only for what is left under max
	queries = nil
	if _, _, err = c.ListTagged(context.Background(), "b", "observation", "project:x", 1200); err != nil || len(queries) != 2 || queries[1].Get("limit") != "200" {
		t.Errorf("queries %v, err %v", queries, err)
	}
}
