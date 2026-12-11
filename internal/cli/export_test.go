package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/okfexport"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/state"
)

// exportBank is a server that holds a memory and answers the two listings
// an export reads, as Hindsight does; everything else is an error, and
// every request is kept.
type exportBank struct {
	mu       sync.Mutex
	requests []string
	failOn   string // a part of the URL answered 500
	shapeOn  string // a part of the URL answered 200 with no listing
	moving   bool   // a memory is added before each request
	lists    map[string][]map[string]any
}

func (b *exportBank) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.requests = append(b.requests, r.Method+" "+r.URL.String())
	q := r.URL.Query()
	key := q.Get("type")
	if strings.HasSuffix(r.URL.Path, "/mental-models") && q.Get("detail") == "content" {
		key = "page"
	}
	if r.Method != http.MethodGet || b.lists[key] == nil || b.failOn != "" && strings.Contains(r.URL.String(), b.failOn) {
		http.Error(w, `{"detail":"no"}`, http.StatusInternalServerError)
		return
	}
	if b.shapeOn != "" && strings.Contains(r.URL.String(), b.shapeOn) {
		_, _ = w.Write([]byte("{}"))
		return
	}
	if b.moving {
		b.lists[key] = append([]map[string]any{{"id": fmt.Sprintf("new-%d", len(b.requests)), "text": "new", "tags": []string{"project:alpha"}}}, b.lists[key]...)
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	all := b.lists[key]
	if limit <= 0 { // the server's default
		limit = 100
	}
	items := all[min(offset, len(all)):min(offset+min(limit, 1000), len(all))]
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": len(all), "limit": limit, "offset": offset})
}

// newExportBank is a running exportBank an isolated install points at:
// 1200 observations of project alpha, each drawn from its own fact, one
// observation of the folder-kept project hidden, and 120 pages.
func newExportBank(t *testing.T) (*exportBank, string) {
	t.Helper()
	b := &exportBank{lists: map[string][]map[string]any{"experience": {}}}
	id := func(kind string, i int) string { return fmt.Sprintf("%s0000000-0000-4000-8000-%012d", kind, i) }
	add := func(i int, project string) {
		b.lists["observation"] = append(b.lists["observation"], map[string]any{"id": id("a", i), "text": fmt.Sprintf("observation %d of %s", i, project), "fact_type": "observation",
			"tags": []string{"project:" + project}, "mentioned_at": "2026-11-30T10:20:30+00:00", "updated_at": "2026-12-01T00:00:00+00:00", "source_memory_ids": []string{id("f", i)}})
		b.lists["world"] = append(b.lists["world"], map[string]any{"id": id("f", i), "text": fmt.Sprintf("fact %d of %s", i, project), "fact_type": "world",
			"tags": []string{"project:" + project}, "mentioned_at": "2026-11-20T09:08:07+00:00", "updated_at": "2026-11-20T09:08:07+00:00", "document_id": "conversation:s" + strconv.Itoa(i)})
	}
	for i := range 1200 {
		add(i, "alpha")
	}
	add(1200, "hidden")
	for i := range 120 {
		b.lists["page"] = append(b.lists["page"], map[string]any{"id": fmt.Sprintf("page-%d", i), "name": fmt.Sprintf("page %d", i), "content": "text", "tags": []string{"project:alpha"}, "last_refreshed_at": "2026-12-01T00:00:00+00:00"})
	}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	home := devInstall(t, true)
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	pointAt(t, home, port)
	return b, t.TempDir()
}

func exportFiles(t *testing.T, dir, glob string) int {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, filepath.FromSlash(glob)))
	if err != nil {
		t.Fatal(err)
	}
	return len(m)
}

func TestExportWritesTheWholeMemoryAndOnlyReads(t *testing.T) {
	b, dir := newExportBank(t)
	target := filepath.Join(dir, "out")
	code, out, errOut := run(t, "export", target, "--json")
	if code != output.OK {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	if n := exportFiles(t, target, "projects/alpha/observations/a0*.md"); n != 1200 {
		t.Errorf("%d observation files, want 1200", n)
	}
	if n := exportFiles(t, target, "projects/alpha/pages/page-*.md"); n != 120 {
		t.Errorf("%d page files, want 120", n)
	}
	raw, err := os.ReadFile(filepath.Join(target, "projects", "alpha", "observations", "a0000000-0000-4000-8000-000000001100.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"observation 1100 of alpha", "fact 1100 of alpha", `resource: "hindsight:document/conversation:s1100"`, `mentioned_at: "2026-11-20T09:08:07Z"`, `date: "2026-11-30T10:20:30Z"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the file lacks %q:\n%s", want, raw)
		}
	}
	for _, r := range b.requests {
		if !strings.HasPrefix(r, "GET ") {
			t.Errorf("not a read: %s", r)
		}
	}
	if len(b.requests) != 6 { // two pages of observations and of facts, then experience, then pages
		t.Errorf("%d requests: %q", len(b.requests), b.requests)
	}
	var env struct {
		Data struct {
			Path         string
			Observations int
			Pages        int
			Files        int
		}
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || env.Data.Path != target || env.Data.Observations != 1201 || env.Data.Pages != 120 || env.Data.Files < 1321 {
		t.Errorf("answer %+v (%v)", env.Data, err)
	}
}

// The answer says the files are in clear, and who can read them when the
// disk does not keep them to the user.
func TestExportSaysWhatTheFilesAre(t *testing.T) {
	_, dir := newExportBank(t)
	code, out, errOut := run(t, "export", filepath.Join(dir, "out"))
	if code != output.OK {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	for _, want := range []string{"exported 1201 observations and 120 pages", "hold your memory in clear", "Only you can read them"} {
		if !strings.Contains(out, want) {
			t.Errorf("the answer lacks %q:\n%s", want, out)
		}
	}
	old := otherReaders
	t.Cleanup(func() { otherReaders = old })
	otherReaders = func(string) ([]string, error) { return []string{"group", "others"}, nil }
	if _, out, _ = run(t, "export", filepath.Join(dir, "shared")); strings.Contains(out, "Only you") || !strings.Contains(out, "can also be read by: group, others") {
		t.Errorf("on a disk without permissions:\n%s", out)
	}
	otherReaders = func(string) ([]string, error) { return nil, errors.New("no") }
	if _, out, _ = run(t, "export", filepath.Join(dir, "unknown")); strings.Contains(out, "Only you") {
		t.Errorf("readers unknown:\n%s", out)
	}
}

func TestExportPlanWritesNothing(t *testing.T) {
	_, dir := newExportBank(t)
	code, out, errOut := run(t, "export", filepath.Join(dir, "out"), "--plan")
	if code != output.OK || !strings.Contains(out, "would export 1201 observations and 120 pages") || !strings.Contains(out, "nothing was written") || strings.Contains(out, "in clear") {
		t.Errorf("exit %d: %s %s", code, out, errOut)
	}
	if n := exportFiles(t, dir, "*"); n != 0 {
		t.Errorf("%d entries written", n)
	}
}

// Whatever goes wrong, the command fails and the folder asked for does not
// exist; a folder in use is refused before the server is asked.
func TestExportFailsWithoutLeavingAnExport(t *testing.T) {
	b, dir := newExportBank(t)
	target := filepath.Join(dir, "out")
	for _, failOn := range []string{"type=observation", "offset=999&time_field=created_at&type=world", "type=experience", "mental-models"} {
		b.failOn = failOn
		code, _, errOut := run(t, "export", target)
		if code != output.Blocked || !strings.Contains(errOut, "no export was written") {
			t.Errorf("failing on %s: exit %d: %s", failOn, code, errOut)
		}
	}
	b.failOn = ""
	if code, _, errOut := run(t, "export", target, "--project", "nope"); code != output.Usage || !strings.Contains(errOut, `no project "nope"`) {
		t.Errorf("an unknown project: exit %d: %s", code, errOut)
	}
	if n := exportFiles(t, dir, "*"); n != 0 {
		t.Errorf("%d entries left", n)
	}
	if err := os.WriteFile(filepath.Join(dir, "mine"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.requests = nil
	if code, _, errOut := run(t, "export", dir); code != output.Usage || !strings.Contains(errOut, "is not empty") || len(b.requests) != 0 {
		t.Errorf("a folder in use: exit %d, %d requests: %s", code, len(b.requests), errOut)
	}
}

// An exported project goes back through `import` as text: each file one
// document, dated as the observation was, whatever the files' own time.
func TestAnExportedObservationKeepsItsDateThroughImport(t *testing.T) {
	b, dir := newExportBank(t)
	for k, l := range b.lists {
		b.lists[k] = l[:min(len(l), 2)]
	}
	target := filepath.Join(dir, "out")
	if code, out, errOut := run(t, "export", target); code != output.OK {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	importHome(t)
	fastBackfill(t)
	if code, _, errOut := run(t, "import", filepath.Join(target, "projects", "alpha"), "--project", "alpha", "--exclude", "**/index.md", "--exclude", "about.md"); code != output.OK {
		t.Fatalf("import: exit %d %s", code, errOut)
	}
	tick(t)
	if docs := importDocs(); len(docs) != 4 { // two observations, two pages
		t.Fatalf("sent %q", docs)
	}
	dated := 0
	for i, d := range retainedDocIDs {
		if strings.Contains(retainedContents[i], "type: \"Observation\"") {
			if !retainedTimestamps[i].Equal(time.Date(2026, 11, 30, 10, 20, 30, 0, time.UTC)) {
				t.Errorf("%s is dated %s", d, retainedTimestamps[i])
			}
			dated++
		}
	}
	if dated != 2 {
		t.Errorf("%d observations among %q", dated, retainedDocIDs)
	}
}

// An answer of another shape is a failure, in whichever listing it comes.
func TestExportRefusesAnAnswerThatIsNoListing(t *testing.T) {
	b, dir := newExportBank(t)
	for _, b.shapeOn = range []string{"type=observation", "type=world", "type=experience", "mental-models"} {
		code, _, errOut := run(t, "export", filepath.Join(dir, "out"))
		if code != output.Blocked || !strings.Contains(errOut, "no export was written") || !strings.Contains(errOut, "not a listing") {
			t.Errorf("on %s: exit %d: %s", b.shapeOn, code, errOut)
		}
	}
	if n := exportFiles(t, dir, "*"); n != 0 {
		t.Errorf("%d entries left", n)
	}
}

func TestExportOfAnEmptyMemorySaysSo(t *testing.T) {
	b, dir := newExportBank(t)
	for k := range b.lists {
		b.lists[k] = []map[string]any{}
	}
	code, out, errOut := run(t, "export", filepath.Join(dir, "out"))
	if code != output.OK || !strings.Contains(out, "The memory on this server is empty") {
		t.Errorf("exit %d: %s %s", code, out, errOut)
	}
}

func TestExportSaysWhyItStopped(t *testing.T) {
	b, dir := newExportBank(t)
	b.moving = true
	old := okfexport.ListPause
	okfexport.ListPause = 0
	t.Cleanup(func() { okfexport.ListPause = old })
	code, _, errOut := run(t, "export", filepath.Join(dir, "out"))
	if code != output.Blocked || !strings.Contains(errOut, "kept changing") || !strings.Contains(errOut, "run it again") || !strings.Contains(errOut, "stats pipeline") {
		t.Errorf("a moving memory: exit %d: %s", code, errOut)
	}
	b.moving = false
	ctx, cancel := context.WithCancel(context.Background())
	_, err := runExport(ctx, filepath.Join(dir, "out"), nil, false, func(s string) {
		if strings.HasPrefix(s, "writing") {
			cancel()
		}
	})
	var oe *output.Error
	if !errors.As(err, &oe) || oe.Code != output.Blocked || !strings.HasPrefix(oe.Message, "interrupted: no export was written") {
		t.Errorf("interrupted: %v", err)
	}
	if n := exportFiles(t, dir, "*"); n != 0 {
		t.Errorf("%d entries left", n)
	}
}

func TestExportRefusesUnderMaintenance(t *testing.T) {
	b, dir := newExportBank(t)
	l, err := state.TryAcquire(pathsOf(os.Getenv("HOME")).MaintenanceLock(), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Release() }()
	if code, _, errOut := run(t, "export", filepath.Join(dir, "out")); code != output.Blocked || len(b.requests) != 0 {
		t.Errorf("exit %d after %d requests: %s", code, len(b.requests), errOut)
	}
}

// Progress is for a person: a program reading --json gets the answer alone.
func TestExportProgressStaysOutOfJSON(t *testing.T) {
	_, dir := newExportBank(t)
	if _, _, errOut := run(t, "export", filepath.Join(dir, "a"), "--plan"); !strings.Contains(errOut, "reading 1201 observation") {
		t.Errorf("no progress: %q", errOut)
	}
	if _, _, errOut := run(t, "export", filepath.Join(dir, "a"), "--plan", "--json"); errOut != "" {
		t.Errorf("under --json: %q", errOut)
	}
}

// The shared pool goes by the names the other commands take for it.
func TestExportTakesTheSharedPoolsNames(t *testing.T) {
	b, dir := newExportBank(t)
	b.lists["page"][0]["tags"] = []string{"project:.claude"}
	for i, name := range []string{"transverse", ".claude"} {
		target := filepath.Join(dir, strconv.Itoa(i))
		code, _, errOut := run(t, "export", target, "--project", name)
		if code != output.OK || exportFiles(t, target, "projects/*/pages/page-0.md") != 1 || exportFiles(t, target, "projects/*") != 1 {
			t.Errorf("--project %s: exit %d: %s", name, code, errOut)
		}
	}
}
