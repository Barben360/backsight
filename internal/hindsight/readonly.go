package hindsight

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrNotGET is returned by the read-only client for any other method.
var ErrNotGET = errors.New("this client only reads: a method other than GET was refused")

// getOnly refuses every request that is not a GET before it dials.
type getOnly struct{ next http.RoundTripper }

func (g getOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, ErrNotGET
	}
	return g.next.RoundTrip(req)
}

// ReadOnly is the dashboard's and the export's view of the server: GET
// only, by transport and by method set. It never decodes error messages,
// LLM inputs or outputs; a memory's text only in Memory (the dashboard's
// "Show text"), MemoriesPage and PagesPage (the export).
type ReadOnly struct {
	c    *Client
	bank string
}

// NewReadOnly returns a read-only client of bank with a per-call timeout.
func NewReadOnly(baseURL, token, bank string, timeout time.Duration) (*ReadOnly, error) {
	c, err := New(baseURL, token, timeout)
	if err != nil {
		return nil, err
	}
	c.http.Transport = getOnly{next: c.http.Transport}
	return &ReadOnly{c: c, bank: bank}, nil
}

func (r *ReadOnly) Version(ctx context.Context) (Version, error) { return r.c.Version(ctx) }

func (r *ReadOnly) BankStats(ctx context.Context) (BankStats, error) {
	return r.c.BankStats(ctx, r.bank)
}

func (r *ReadOnly) Memory(ctx context.Context, id string) (MemoryDetail, error) {
	return r.c.GetMemory(ctx, r.bank, id)
}

// ProjectTags lists every "project:" tag of the bank with its memory count.
func (r *ReadOnly) ProjectTags(ctx context.Context) ([]TagCount, error) {
	return r.c.Tags(ctx, r.bank, "project:")
}

// ProjectLastMemory is when project's latest memory happened: its event
// time (mentioned_at), else, when no memory of the project has one, when
// the server last wrote the latest; the zero time when it holds none. It
// asks for one memory and decodes its times only, never its text.
func (r *ReadOnly) ProjectLastMemory(ctx context.Context, project string) (time.Time, error) {
	for _, field := range []string{"mentioned_at", "updated_at"} {
		var out struct {
			Items []struct {
				MentionedAt time.Time `json:"mentioned_at"`
				UpdatedAt   time.Time `json:"updated_at"`
			} `json:"items"`
		}
		q := url.Values{"time_field": {field}, "limit": {"1"}, "tags": {"project:" + project}, "tags_match": {"any_strict"}}
		if err := r.c.get(ctx, bankPath(r.bank, "/memories/list"), q, &out); err != nil {
			return time.Time{}, err
		}
		if len(out.Items) > 0 {
			if m := out.Items[0]; !m.MentionedAt.IsZero() {
				return m.MentionedAt, nil
			}
			return out.Items[0].UpdatedAt, nil
		}
	}
	return time.Time{}, nil
}

// SeriesBucket is the memories created in one bucket, by fact type.
type SeriesBucket struct {
	Time                           time.Time
	World, Experience, Observation int64
}

// Timeseries is the memories created over a period, padded by the server.
type Timeseries struct {
	Period, Trunc string
	Buckets       []SeriesBucket
}

// MemoriesTimeseries reads the memories created over period (1h, 12h, 1d,
// 7d, 30d, 90d).
func (r *ReadOnly) MemoriesTimeseries(ctx context.Context, period string) (Timeseries, error) {
	var raw struct {
		Period  string `json:"period"`
		Trunc   string `json:"trunc"`
		Buckets []struct {
			Time        string `json:"time"`
			World       int64  `json:"world"`
			Experience  int64  `json:"experience"`
			Observation int64  `json:"observation"`
		} `json:"buckets"`
	}
	q := url.Values{"period": {period}, "time_field": {"created_at"}}
	if err := r.c.get(ctx, bankPath(r.bank, "/stats/memories-timeseries"), q, &raw); err != nil {
		return Timeseries{}, err
	}
	out := Timeseries{Period: raw.Period, Trunc: raw.Trunc, Buckets: make([]SeriesBucket, 0, len(raw.Buckets))}
	for _, b := range raw.Buckets {
		out.Buckets = append(out.Buckets, SeriesBucket{Time: serverTime(b.Time), World: b.World, Experience: b.Experience, Observation: b.Observation})
	}
	return out, nil
}

// LLMBucket is the LLM calls of one bucket: counts by status and tokens.
type LLMBucket struct {
	// Trunc is the bucket width the response named ("hour", "day"), the
	// same for every bucket of one response.
	Trunc                           string
	Time                            time.Time
	Statuses                        map[string]int64
	Total                           int64
	Input, Output, Cached, Thoughts int64
}

// LLMWindow is one LLM stats answer: the bucket width it names ("hour",
// "day"), the start of the window it covers (zero when it names none) and
// its buckets.
type LLMWindow struct {
	Trunc   string
	Start   time.Time
	Buckets []LLMBucket
}

// LLMStats reads the LLM request counts and tokens over period (1d, 7d,
// 30d), for one operation or, when operation is "", all of them.
func (r *ReadOnly) LLMStats(ctx context.Context, period, operation string) ([]LLMBucket, error) {
	w, err := r.LLMStatsWindow(ctx, period, operation)
	return w.Buckets, err
}

// LLMStatsWindow is LLMStats with what the answer says of its window.
func (r *ReadOnly) LLMStatsWindow(ctx context.Context, period, operation string) (LLMWindow, error) {
	var raw struct {
		Trunc   string `json:"trunc"`
		Start   string `json:"start"`
		Buckets []struct {
			Time     string           `json:"time"`
			Statuses map[string]int64 `json:"statuses"`
			Total    int64            `json:"total"`
			Tokens   struct {
				Input    int64  `json:"input"`
				Output   int64  `json:"output"`
				Cached   int64  `json:"cached"`
				Thoughts *int64 `json:"thoughts"`
			} `json:"tokens"`
		} `json:"buckets"`
	}
	q := url.Values{"period": {period}}
	if operation != "" {
		q.Set("operation", operation)
	}
	if err := r.c.get(ctx, bankPath(r.bank, "/llm-requests/stats"), q, &raw); err != nil {
		return LLMWindow{}, err
	}
	out := LLMWindow{Trunc: raw.Trunc, Start: serverTime(raw.Start), Buckets: make([]LLMBucket, 0, len(raw.Buckets))}
	for _, b := range raw.Buckets {
		lb := LLMBucket{Trunc: raw.Trunc, Time: serverTime(b.Time), Statuses: b.Statuses, Total: b.Total, Input: b.Tokens.Input, Output: b.Tokens.Output, Cached: b.Tokens.Cached}
		if b.Tokens.Thoughts != nil {
			lb.Thoughts = *b.Tokens.Thoughts
		}
		out.Buckets = append(out.Buckets, lb)
	}
	return out, nil
}

// OperationPage is one page of the operations list, most recent first.
type OperationPage struct {
	Total      int
	Operations []Operation
}

// OperationsPage lists operations filtered by status and type ("" = any).
func (r *ReadOnly) OperationsPage(ctx context.Context, status, typ string, limit, offset int) (OperationPage, error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	if status != "" {
		q.Set("status", status)
	}
	if typ != "" {
		q.Set("type", typ)
	}
	var raw struct {
		Total      int         `json:"total"`
		Operations []Operation `json:"operations"`
	}
	if err := r.c.get(ctx, bankPath(r.bank, "/operations"), q, &raw); err != nil {
		return OperationPage{}, err
	}
	return OperationPage{Total: raw.Total, Operations: raw.Operations}, nil
}

// ListedMemory is one item of a memory listing: its id, fact type and
// document ("" when it has none, as observations). Nothing else of the
// item is decoded: no text, context, entities, metadata or tags.
type ListedMemory struct {
	ID         string `json:"id"`
	FactType   string `json:"fact_type"`
	DocumentID string `json:"document_id"`
}

// ListCreatedMemories reads one page of the memories the server created in
// [start, end), limit items from offset, and how many the window holds. A
// zero start or end leaves that bound out. One request per call: the
// caller pages.
func (r *ReadOnly) ListCreatedMemories(ctx context.Context, start, end time.Time, offset, limit int) (items []ListedMemory, total int, err error) {
	q := url.Values{"time_field": {"created_at"}, "limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	if !start.IsZero() {
		q.Set("start_date", start.UTC().Format(time.RFC3339))
	}
	if !end.IsZero() {
		q.Set("end_date", end.UTC().Format(time.RFC3339))
	}
	var raw struct {
		Total int            `json:"total"`
		Items []ListedMemory `json:"items"`
	}
	if err := r.c.get(ctx, bankPath(r.bank, "/memories/list"), q, &raw); err != nil {
		return nil, 0, err
	}
	return raw.Items, raw.Total, nil
}

// listing is one page of a listing as the export needs it: both keys sent,
// every item with its id. An answer of another shape (a proxy's, another
// server's) must not read as an empty memory.
type listing[T any] struct {
	Items *[]T `json:"items"`
	Total *int `json:"total"`
}

func (l listing[T]) read(path string, id func(T) string) ([]T, int, error) {
	if l.Items == nil || l.Total == nil {
		return nil, 0, fmt.Errorf("GET %s: the server's answer is not a listing: no \"items\" or no \"total\"", path)
	}
	for _, it := range *l.Items {
		if id(it) == "" {
			return nil, 0, fmt.Errorf("GET %s: the server's answer is not a listing: an item without an id", path)
		}
	}
	return *l.Items, *l.Total, nil
}

// MemoriesPage reads one page of the live memories of factType
// (observation, world, experience), text included, limit items (at most
// 1000) from offset, and how many there are. Newest created first: an order
// no later write to a memory changes. One request per call: the caller
// pages, and checks nothing was added or deleted between two pages.
func (r *ReadOnly) MemoriesPage(ctx context.Context, factType string, offset, limit int) (items []Memory, total int, err error) {
	var page listing[listedMemory]
	path := bankPath(r.bank, "/memories/list")
	q := url.Values{"type": {factType}, "time_field": {"created_at"}, "limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	if err := r.c.get(ctx, path, q, &page); err != nil {
		return nil, 0, err
	}
	listed, total, err := page.read(path, func(m listedMemory) string { return m.ID })
	if err != nil {
		return nil, 0, err
	}
	for _, m := range listed {
		// A memory without its text, or of another type than asked, would
		// be exported blank or misplaced as if whole. An empty text is a
		// text: older servers left a few.
		if m.TextKey == nil || m.FactType != "" && m.FactType != factType {
			return nil, 0, fmt.Errorf("GET %s: the server's answer is not a listing of %s memories with their text", path, factType)
		}
		m.Text = *m.TextKey
		items = append(items, m.Memory)
	}
	return items, total, nil
}

// listedMemory is a Memory as a listing gives it, telling a missing text
// from an empty one.
type listedMemory struct {
	Memory
	TextKey *string `json:"text"`
}

// PagesPage reads one page of the bank's mental models with their content,
// limit items (at most 1000) from offset, and how many there are.
func (r *ReadOnly) PagesPage(ctx context.Context, offset, limit int) (items []MentalModel, total int, err error) {
	var page listing[MentalModel]
	path := bankPath(r.bank, "/mental-models")
	q := url.Values{"detail": {"content"}, "limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	if err := r.c.get(ctx, path, q, &page); err != nil {
		return nil, 0, err
	}
	return page.read(path, func(m MentalModel) string { return m.ID })
}

// DocumentUnits reads how many memories a document made; ok is false when
// the server gives no memory_unit_count. Only that count is decoded, never
// the document's text. An *APIError of kind NotFound when absent.
func (r *ReadOnly) DocumentUnits(ctx context.Context, id string) (units int, ok bool, err error) {
	var raw struct {
		Units *int `json:"memory_unit_count"`
	}
	path := bankPath(r.bank, "/documents/"+strings.ReplaceAll(url.PathEscape(id), ":", "%3A"))
	if err := r.c.get(ctx, path, nil, &raw); err != nil {
		return 0, false, err
	}
	if raw.Units == nil {
		return 0, false, nil
	}
	return *raw.Units, true, nil
}

// opsPage is the page size of RetainOperations.
const opsPage = 100

// RetainOperations lists the retain operations with status ("" = any), most
// recent first, reading at most pages pages of opsPage. Operations of any
// other type are dropped even when the server's type filter lets them by.
func (r *ReadOnly) RetainOperations(ctx context.Context, status string, pages int) ([]Operation, error) {
	var out []Operation
	for p := range pages {
		page, err := r.OperationsPage(ctx, status, "retain", opsPage, p*opsPage)
		if err != nil {
			return out, err
		}
		for _, o := range page.Operations {
			if o.Type == "retain" {
				out = append(out, o)
			}
		}
		if len(page.Operations) < opsPage || (p+1)*opsPage >= page.Total {
			break
		}
	}
	return out, nil
}
