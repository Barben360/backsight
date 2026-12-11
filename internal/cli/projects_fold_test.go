package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/doctor"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/state"
)

// foldBank fronts the fake server with a bank that behaves like
// Hindsight for a fold: documents carry tags, their facts carry the same;
// a PATCH of a document's tags re-tags its facts, drops the observations
// built on them and queues the facts for consolidation; the listings
// honour tags, type and document; a recall returns the memories carrying
// any tag asked. Everything else goes on to the fake server.
type foldBank struct {
	mu       sync.Mutex
	docs     map[string][]string // id → tags
	mems     []foldMem
	patches  []string // documents re-tagged, in order
	locked   int      // re-tags made while projects fold held the maintenance lock
	queued   []string // facts queued for consolidation by a re-tag
	fail     map[string]int
	onPatch  func(doc string) // after a re-tag, under the lock of the bank
	onList   func(n int)      // before the n-th listing of documents (from 1), under the lock of the bank
	lists    int
	failList int // the listing of documents refused (from 1)
	lockPath string
	control  func(w http.ResponseWriter, r *http.Request) bool // answers the control bank's requests first
}

type foldMem struct {
	ID, Type, Doc string
	Tags, Sources []string
}

func newFoldBank(t *testing.T, home string) *foldBank {
	t.Helper()
	b := &foldBank{docs: map[string][]string{}, fail: map[string]int{}, lockPath: pathsOf(home).MaintenanceLock()}
	port := proxyHindsight(t, fakeHindsight(t), b.answer)
	pointAt(t, home, port)
	cl, _ := hindsight.New("http://127.0.0.1:"+strconv.Itoa(port), "k", 5*time.Second)
	if err := cl.CreateBank(t.Context(), "claude-memory", "memory", ""); err != nil { // doctor reads an existing bank only
		t.Fatal(err)
	}
	return b
}

// doc adds a document of project p from source src and its facts
// (world), each with an observation drawn from it.
func (b *foldBank) doc(id, p, src string, facts ...string) {
	tags := []string{"project:" + p, "source:" + src}
	b.docs[id] = tags
	for _, f := range facts {
		b.mems = append(b.mems, foldMem{ID: f, Type: "world", Doc: id, Tags: slices.Clone(tags)},
			foldMem{ID: "obs-" + f, Type: "observation", Tags: []string{"project:" + p}, Sources: []string{f}})
	}
}

func (b *foldBank) tagged(typ, tag string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, m := range b.mems {
		if (typ == "" || m.Type == typ) && slices.Contains(m.Tags, tag) {
			out = append(out, m.ID)
		}
	}
	return out
}

func (b *foldBank) answer(w http.ResponseWriter, r *http.Request) bool {
	if b.control != nil && strings.HasPrefix(r.URL.Path, "/v1/default/banks/claude-memory-control/") && b.control(w, r) {
		return true
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/v1/default/banks/claude-memory/")
	if !ok {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	q := r.URL.Query()
	page := func(items []map[string]any) {
		off, _ := strconv.Atoi(q.Get("offset"))
		lim, _ := strconv.Atoi(q.Get("limit"))
		if lim == 0 {
			lim = len(items)
		}
		end := min(off+lim, len(items))
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items[min(off, end):end], "total": len(items)})
	}
	switch {
	case r.Method == http.MethodGet && rest == "documents":
		if q.Get("offset") == "" || q.Get("offset") == "0" {
			b.lists++
			if b.onList != nil {
				b.onList(b.lists)
			}
			if b.lists == b.failList {
				http.Error(w, `{"detail":"refused"}`, http.StatusForbidden)
				return true
			}
		}
		var ids []string
		for id, tags := range b.docs {
			if !slices.ContainsFunc(q["tags"], func(t string) bool { return !slices.Contains(tags, t) }) {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		var items []map[string]any
		for _, id := range ids {
			items = append(items, map[string]any{"id": id, "tags": b.docs[id], "created_at": "2026-11-01T10:00:00Z", "document_metadata": map[string]any{}})
		}
		page(items)
	case strings.HasPrefix(rest, "documents/") && !strings.HasSuffix(rest, "/history"):
		id := strings.TrimPrefix(rest, "documents/")
		tags, ok := b.docs[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return true
		}
		if r.Method == http.MethodPatch {
			if b.fail[id] > 0 {
				b.fail[id]--
				http.Error(w, `{"detail":"internal error"}`, http.StatusInternalServerError)
				return true
			}
			var p struct {
				Tags []string `json:"tags"`
			}
			_ = json.Unmarshal(body, &p)
			b.docs[id], tags = p.Tags, p.Tags
			var moved []string
			for i := range b.mems {
				if b.mems[i].Doc == id {
					b.mems[i].Tags = slices.Clone(p.Tags)
					moved = append(moved, b.mems[i].ID)
				}
			}
			b.mems = slices.DeleteFunc(b.mems, func(m foldMem) bool {
				return m.Type == "observation" && slices.ContainsFunc(m.Sources, func(s string) bool { return slices.Contains(moved, s) })
			})
			b.queued = append(b.queued, moved...)
			b.patches = append(b.patches, id)
			if h := state.Inspect(b.lockPath); h != nil && !h.Stale && h.Owner.Command == "projects fold" {
				b.locked++
			}
			if b.onPatch != nil {
				b.onPatch(id)
			}
		}
		n := 0
		for _, m := range b.mems {
			if m.Doc == id {
				n++
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "tags": tags, "memory_unit_count": n, "document_metadata": map[string]any{}})
	case r.Method == http.MethodGet && rest == "memories/list":
		var items []map[string]any
		if q.Get("state") != "invalidated" {
			for _, m := range b.mems {
				if (q.Get("type") != "" && m.Type != q.Get("type")) || (q.Has("tags") && !slices.Contains(m.Tags, q.Get("tags"))) ||
					(q.Get("document_id") != "" && m.Doc != q.Get("document_id")) {
					continue
				}
				items = append(items, map[string]any{"id": m.ID, "text": "t " + m.ID, "fact_type": m.Type, "document_id": m.Doc, "state": "valid",
					"tags": m.Tags, "source_memory_ids": append([]string{}, m.Sources...), "updated_at": "2026-11-01T10:00:00Z"})
			}
		}
		page(items)
	case rest == "tags":
		count := map[string]int{}
		for _, m := range b.mems {
			for _, t := range m.Tags {
				if strings.HasPrefix(t, "project:") {
					count[t]++
				}
			}
		}
		var items []map[string]any
		for _, t := range slices.Sorted(maps.Keys(count)) {
			items = append(items, map[string]any{"tag": t, "count": count[t]})
		}
		page(items)
	case r.Method == http.MethodPost && rest == "memories/recall":
		var p struct {
			Tags []string `json:"tags"`
		}
		_ = json.Unmarshal(body, &p)
		var res []map[string]any
		for _, m := range b.mems {
			if len(p.Tags) == 0 || slices.ContainsFunc(p.Tags, func(t string) bool { return slices.Contains(m.Tags, t) }) {
				res = append(res, map[string]any{"id": m.ID, "text": "fact " + m.ID, "type": m.Type, "tags": m.Tags, "scores": map[string]any{"reranker": 0.9}})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": res})
	default:
		return false
	}
	return true
}

// clientOf is a client of cfg's server.
func clientOf(t *testing.T, cfg config.Config) *hindsight.Client {
	t.Helper()
	cl, err := hindsight.New(cfg.Server.URL, "k", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return cl
}

type foldEnvelope struct {
	OK    bool       `json:"ok"`
	Data  foldResult `json:"data"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Resume  string `json:"resume"`
	} `json:"error"`
}

func fold(t *testing.T, args ...string) (int, foldEnvelope, string) {
	t.Helper()
	code, out, errOut := run(t, append([]string{"projects", "fold", "--json"}, args...)...)
	var env foldEnvelope
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("exit %d, not one envelope: %v\n%s\n%s", code, err, out, errOut)
	}
	return code, env, out
}

// foldEnv: a bank where old holds a conversation another PC sent, a note
// and a subagent report, and new its own conversation.
func foldEnv(t *testing.T) (string, *foldBank, *backupDocker) {
	t.Helper()
	home := devInstall(t, true)
	b := newFoldBank(t, home)
	dk := withBackupDocker(t)
	withClock(t, time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC))
	b.doc("conversation:0b8f8c1e-1111-4222-8333-444455556666", "old", "chat", "c1", "c2")
	b.doc("note:6a0c0a5e-7777-4888-9999-000011112222", "old", "note", "n1")
	b.doc("subagent:0b8f8c1e-1111-4222-8333-444455556666:0c9e8d7f-aaaa-4bbb-8ccc-ddddeeeeffff", "old", "subagent", "s1")
	b.doc("conversation:1c9f9d2f-1111-4222-8333-444455556666", "new", "chat", "k1")
	return home, b, dk
}

func aliasesOf(t *testing.T, home string) map[string]string {
	t.Helper()
	d := pathsOf(home)
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Projects.Aliases
}

// --plan lists the documents, the memories and the consolidation cost,
// and changes nothing: no write, no backup, no alias.
func TestProjectsFoldPlanChangesNothing(t *testing.T) {
	home, b, dk := foldEnv(t)
	code, env, out := fold(t, "old", "--into", "new", "--plan")
	if code != output.OK || env.Data.Action != "planned" || len(env.Data.Documents) != 3 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if m := env.Data.Memories; m.World != 4 || m.Observation != 4 {
		t.Errorf("counts %+v", m)
	}
	if c := env.Data.Consolidation; c.InputTokens != 4*1600 || c.OutputTokens != 4*1600*15/100 {
		t.Errorf("consolidation %+v", c)
	}
	if !env.Data.AliasChanged || env.Data.Aliases["old"] != "new" {
		t.Errorf("alias %+v", env.Data)
	}
	if len(b.patches) != 0 || len(dk.calls) != 0 || len(aliasesOf(t, home)) != 0 {
		t.Errorf("the plan wrote: patches %v, backup %v, aliases %v", b.patches, dk.calls, aliasesOf(t, home))
	}
	if code, out, _ := run(t, "projects", "fold", "old", "--into", "new", "--plan"); code != output.OK ||
		!strings.Contains(out, "would move note:6a0c0a5e-7777-4888-9999-000011112222 (1 fact(s)): old → new") ||
		!strings.Contains(out, "would write projects.aliases: old → new") || strings.Count(out, "an older backsight release refuses") != 1 {
		t.Errorf("text plan: exit %d\n%s", code, out)
	}
}

// The fold moves every document of old, notes and other PCs' included,
// after a verified backup and under the maintenance lock; the old
// observations are gone and their facts queued for consolidation; the
// alias is written; projects shows nothing left under old and a recall of
// new finds the former note. A second run does nothing.
func TestProjectsFoldMovesEverythingOnceAndKeepsTheAlias(t *testing.T) {
	home, b, dk := foldEnv(t)
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.OK || env.Data.Action != "folded" || len(env.Data.Moved) != 3 || env.Data.Backup == "" {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if b.locked != 3 {
		t.Errorf("%d of 3 moves under the maintenance lock", b.locked)
	}
	verified := slices.ContainsFunc(dk.calls, func(c string) bool { return strings.HasPrefix(c, "exec backsight-verify-") })
	if !verified {
		t.Errorf("no verified backup: %q", dk.calls)
	}
	if left := b.tagged("", "project:old"); len(left) != 0 {
		t.Errorf("still under old: %v", left)
	}
	if got := b.tagged("observation", "project:new"); len(got) != 1 {
		t.Errorf("observations of new: %v (old's must be dropped, not moved)", got)
	}
	slices.Sort(b.queued)
	if !slices.Equal(b.queued, []string{"c1", "c2", "n1", "s1"}) {
		t.Errorf("queued for consolidation: %v", b.queued)
	}
	if got := b.docs["note:6a0c0a5e-7777-4888-9999-000011112222"]; !slices.Equal(got, []string{"project:new", "source:note"}) {
		t.Errorf("the note's tags: %v", got)
	}
	if a := aliasesOf(t, home); len(a) != 1 || a["old"] != "new" {
		t.Errorf("aliases %v", a)
	}
	code, out, _ = run(t, "projects", "--json")
	var listed struct {
		Data []projectInfo `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &listed); code != output.OK || err != nil ||
		slices.ContainsFunc(listed.Data, func(p projectInfo) bool { return p.Name == "old" }) ||
		!slices.ContainsFunc(listed.Data, func(p projectInfo) bool { return p.Name == "new" && p.Memories == 6 }) {
		t.Errorf("projects after the fold: exit %d\n%s", code, out)
	}
	code, out, _ = run(t, "search", "--json", "--project", "new", "the decision")
	var found struct {
		Data struct {
			Hits []struct{ ID, Project string } `json:"hits"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &found); code != output.OK || err != nil ||
		!slices.ContainsFunc(found.Data.Hits, func(h struct{ ID, Project string }) bool { return h.ID == "n1" && h.Project == "new" }) {
		t.Errorf("a recall of new: exit %d\n%s", code, out)
	}

	before, calls := len(b.patches), len(dk.calls)
	code, env, out = fold(t, "old", "--into", "new")
	if code != output.OK || env.Data.Action != "nothing" || len(b.patches) != before || len(dk.calls) != calls {
		t.Errorf("a second run: exit %d, %d patch(es), backup %q\n%s", code, len(b.patches)-before, dk.calls[calls:], out)
	}
}

// A run stopped by a failed move, or by a document that arrived under old
// meanwhile, exits 40 with the same command; that command finishes the
// fold, the alias written once.
func TestProjectsFoldResumesWhatIsLeft(t *testing.T) {
	home, b, _ := foldEnv(t)
	b.fail["note:6a0c0a5e-7777-4888-9999-000011112222"] = 99 // past the client's retries
	b.onPatch = func(string) {
		if _, ok := b.docs["note:late"]; !ok {
			b.docs["note:late"] = []string{"project:old", "source:note"} // a retain queued before the lock
		}
	}
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.Partial || env.Data.Action != "partial" || len(env.Data.Moved) != 2 || len(env.Data.Failed) != 1 ||
		!slices.Equal(env.Data.Arrived, []string{"note:late"}) || env.Error == nil || env.Error.Resume != "backsight projects fold old --into new" {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if a := aliasesOf(t, home); a["old"] != "new" {
		t.Errorf("the alias waits for the moves: %v", a)
	}
	b.fail = map[string]int{}
	b.onPatch = nil
	code, env, out = fold(t, "old", "--into", "new")
	if code != output.OK || env.Data.Action != "folded" || !slices.Equal(env.Data.Moved, []string{"note:6a0c0a5e-7777-4888-9999-000011112222", "note:late"}) || env.Data.AliasChanged {
		t.Fatalf("the same command again: exit %d\n%s", code, out)
	}
	if left := b.tagged("", "project:old"); len(left) != 0 || b.docs["note:late"][0] != "project:new" {
		t.Errorf("still under old: %v %v", left, b.docs["note:late"])
	}
}

// What is refused changes nothing: a blank or same name, the transverse
// pool either way, a project kept out of memory, a target already folded
// (a cycle included), a project folded elsewhere already.
func TestProjectsFoldRefusals(t *testing.T) {
	home, b, dk := foldEnv(t)
	cfgPath := pathsOf(home).ConfigFile()
	base, _ := os.ReadFile(cfgPath)
	set := func(extra string) {
		t.Helper()
		if err := os.WriteFile(cfgPath, append(slices.Clone(base), []byte(extra)...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(filepath.Join(home, "work", "secret"), 0o700)
	cases := []struct {
		name, extra string
		args        []string
		code        int
		says        string
	}{
		{"no target", "", []string{"old"}, output.Usage, "--into"},
		{"itself", "", []string{"old", "--into", "old"}, output.Usage, "into itself"},
		{"out of the pool", "", []string{".claude", "--into", "new"}, output.Usage, "transverse pool"},
		{"into the pool", "", []string{"old", "--into", "transverse"}, output.Usage, "transverse pool"},
		{"into the home's pool name", "", []string{"old", "--into", filepath.Base(home)}, output.Usage, "transverse pool"},
		{"bad name", "", []string{"old", "--into", "a\nb"}, output.Usage, "one line"},
		{"kept out", "[privacy]\nexclude_paths = [\"" + filepath.ToSlash(filepath.Join(home, "work", "secret")) + "\"]\n", []string{"secret", "--into", "new"}, output.Blocked, "kept out of memory"},
		{"into a kept-out project", "[privacy]\nexclude_paths = [\"" + filepath.ToSlash(filepath.Join(home, "work", "secret")) + "\"]\n", []string{"old", "--into", "secret"}, output.Blocked, "kept out of memory"},
		{"target folded", "[projects]\naliases = { \"new\" = \"third\" }\n", []string{"old", "--into", "new"}, output.Usage, "fold old into third"},
		{"cycle", "[projects]\naliases = { \"new\" = \"old\" }\n", []string{"old", "--into", "new"}, output.Usage, "cycle"},
		{"folded elsewhere", "[projects]\naliases = { \"old\" = \"third\" }\n", []string{"old", "--into", "new"}, output.Usage, "folded into third already"},
	}
	for _, c := range cases {
		set(c.extra)
		code, env, out := fold(t, c.args...)
		if code != c.code || env.Error == nil || !strings.Contains(env.Error.Message, c.says) {
			t.Errorf("%s: exit %d, want %d saying %q\n%s", c.name, code, c.code, c.says, out)
		}
		if raw, _ := os.ReadFile(cfgPath); string(raw) != string(base)+c.extra {
			t.Errorf("%s: config.toml changed:\n%s", c.name, raw)
		}
	}
	if len(b.patches) != 0 || len(dk.calls) != 0 {
		t.Errorf("a refusal wrote: %v %q", b.patches, dk.calls)
	}
}

// After a fold, what is sent from a directory still named after the old
// project goes to the new one: a note stored there, and an explicit
// --project old.
func TestASendAfterAFoldLandsInTheNewProject(t *testing.T) {
	home, _, _ := foldEnv(t)
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK {
		t.Fatalf("fold: exit %d\n%s", code, out)
	}
	dir := filepath.Join(home, "work", "old")
	_ = os.MkdirAll(dir, 0o700)
	t.Chdir(dir)
	retainedTags = nil
	for _, args := range [][]string{{"store", "--kind", "decision", "Keep PostgreSQL 16 (2026-12-10)."}, {"store", "--kind", "decision", "--project", "old", "Keep Go 1.26 (2026-12-10)."}} {
		if code, out, errOut := run(t, args...); code != output.OK || !strings.Contains(out, "project new") {
			t.Errorf("%v: exit %d\n%s%s", args, code, out, errOut)
		}
	}
	if len(retainedTags) != 2 || slices.ContainsFunc(retainedTags, func(tags string) bool { return !strings.HasPrefix(tags, "project:new,") }) {
		t.Errorf("sent under %q", retainedTags)
	}
}

// An alias another edit wrote to config.toml while the fold ran is kept
// beside the new one: the fold reads the file again under the lock.
func TestProjectsFoldKeepsAnAliasWrittenMeanwhile(t *testing.T) {
	home, b, _ := foldEnv(t)
	cfgPath := pathsOf(home).ConfigFile()
	b.onList = func(n int) {
		if n == 1 {
			raw, _ := os.ReadFile(cfgPath)
			_ = os.WriteFile(cfgPath, append(raw, []byte("\n[projects]\naliases = { \"x\" = \"y\" }\n")...), 0o600)
		}
	}
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.OK || env.Data.Action != "folded" {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if a := aliasesOf(t, home); !maps.Equal(a, map[string]string{"old": "new", "x": "y"}) {
		t.Errorf("aliases %v", a)
	}
}

// Aliases written by hand as a table of their own cannot be edited: the
// plan says so, and the fold stops before any backup or move.
func TestProjectsFoldRefusesAnAliasTableBeforeTheBackup(t *testing.T) {
	home, b, dk := foldEnv(t)
	cfgPath := pathsOf(home).ConfigFile()
	raw, _ := os.ReadFile(cfgPath)
	if err := os.WriteFile(cfgPath, append(raw, []byte("\n[projects.aliases]\nx = \"y\"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(aliasesOf(t, home), map[string]string{"x": "y"}) {
		t.Fatal("not set up")
	}
	for _, args := range [][]string{{"old", "--into", "new", "--plan"}, {"old", "--into", "new"}} {
		code, env, out := fold(t, args...)
		if code != output.Usage || env.Error == nil || !strings.Contains(env.Error.Message, "nothing was changed") {
			t.Errorf("%v: exit %d\n%s", args, code, out)
		}
	}
	if len(b.patches) != 0 || len(dk.calls) != 0 {
		t.Errorf("went on: patches %v, backup %q", b.patches, dk.calls)
	}
}

// A document that arrives under old after the backup is not moved by
// that run, which the backup lacks: the run exits 40, and the same
// command backs it up, then moves it.
func TestProjectsFoldLeavesWhatArrivedAfterTheBackup(t *testing.T) {
	_, b, dk := foldEnv(t)
	b.onList = func(n int) {
		if n == 2 {
			b.docs["note:late"] = []string{"project:old", "source:note"}
		}
	}
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.Partial || len(env.Data.Moved) != 3 || slices.Contains(b.patches, "note:late") ||
		!slices.Equal(env.Data.Arrived, []string{"note:late"}) || env.Error == nil || env.Error.Resume != "backsight projects fold old --into new" {
		t.Fatalf("exit %d\n%s", code, out)
	}
	b.onList = nil
	backups := len(dk.calls)
	code, env, out = fold(t, "old", "--into", "new")
	if code != output.OK || !slices.Equal(env.Data.Moved, []string{"note:late"}) || len(dk.calls) == backups {
		t.Errorf("the same command again: exit %d, backup %q\n%s", code, dk.calls[backups:], out)
	}
}

// A listing that fails once the record and the alias are written leaves a
// fold begun: exit 40, and the same command finishes it.
func TestProjectsFoldResumesAfterAListingFailed(t *testing.T) {
	home, b, _ := foldEnv(t)
	b.failList = 2
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.Partial || env.Data.Action != "partial" || env.Error == nil || env.Error.Resume != "backsight projects fold old --into new" ||
		len(b.patches) != 0 || aliasesOf(t, home)["old"] != "new" || len(recordOf(t, home)) != 1 {
		t.Fatalf("exit %d, patches %v, aliases %v\n%s", code, b.patches, aliasesOf(t, home), out)
	}
	if code, env, out := fold(t, "old", "--into", "new"); code != output.OK || len(env.Data.Moved) != 3 {
		t.Errorf("the same command again: exit %d\n%s", code, out)
	}
}

// A document tagged with both projects, which backsight never sends, is
// left as it is and named, in the plan and after the fold, which is done
// all the same. Neither the fold nor doctor points to forget then, which
// would retire it from the new project too.
func TestProjectsFoldLeavesADocumentOfBothProjects(t *testing.T) {
	home, b, _ := foldEnv(t)
	b.doc("doc:both", "old", "other", "x1", "x2")
	b.docs["doc:both"] = append(b.docs["doc:both"], "project:new")
	b.mems = append(b.mems, foldMem{ID: "lone", Type: "world", Tags: []string{"project:old"}})
	for _, args := range [][]string{{"--plan"}, {}, {}} {
		code, out, errOut := run(t, append([]string{"projects", "fold", "old", "--into", "new"}, args...)...)
		if code != output.OK || !strings.Contains(out, "doc:both (2 fact(s)) carries both projects' tags") || !strings.Contains(out, "1 fact(s) with no document") || strings.Contains(out, "forget --project") {
			t.Errorf("%v: exit %d\n%s%s", args, code, out, errOut)
		}
	}
	if slices.Contains(b.patches, "doc:both") || len(b.patches) != 3 || !slices.Contains(b.docs["doc:both"], "project:old") {
		t.Errorf("moved %v, its tags %v", b.patches, b.docs["doc:both"])
	}
	d := pathsOf(home)
	cfg, _ := config.Load(d.ConfigFile(), d, home)
	foldable := func(memories int) doctor.Check {
		t.Helper()
		idx := recall.Index{BuiltAt: now().Add(time.Hour), Known: []recall.ProjectInfo{{Name: "old", Memories: memories, Last: now()}, {Name: "new", Memories: 9, Last: now()}}}
		if err := idx.Save(d.EntitiesFile()); err != nil {
			t.Fatal(err)
		}
		_, out, _ := run(t, "doctor", "--json")
		var env struct{ Data doctor.Report }
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(env.Data.Checks, func(c doctor.Check) bool { return c.ID == "projects-foldable" })
		if i < 0 {
			t.Fatalf("no such check:\n%s", out)
		}
		return env.Data.Checks[i]
	}
	if c := foldable(5); !strings.Contains(c.Detail, "old, folded into new, keeps 5 memories") || !strings.Contains(c.Detail, "tagged with both projects") ||
		strings.Contains(c.Detail, "stopped") || strings.Contains(c.Fix, "forget") || strings.Contains(c.Fix, "on each PC") {
		t.Errorf("doctor: %+v", c)
	}
	// One more came since: the fold has it to move.
	if c := foldable(6); !strings.Contains(c.Detail, "still holds 6 memories") || !strings.Contains(c.Fix, "on each PC") {
		t.Errorf("doctor with one more: %+v", c)
	}
	// A run with nothing to move counts what is there by then.
	b.mems = append(b.mems, foldMem{ID: "late", Type: "world", Tags: []string{"project:old"}})
	if code, out, _ := run(t, "projects", "fold", "old", "--into", "new"); code != output.OK || !strings.Contains(out, "nothing to fold") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if c := foldable(6); !strings.Contains(c.Detail, "keeps 6 memories") {
		t.Errorf("doctor after it: %+v", c)
	}
	if f := retain.LoadFolds(d.State, retain.SendsTarget(d, cfg)); len(f) != 1 || f[0].Left != 4 || f[0].Both != 2 {
		t.Errorf("left %+v, want 4 (the 2 facts with no document and the 2 observations) and the 2 facts of both", f)
	}
}

// A fold is recorded on the server: another PC sharing it, without the
// alias, learns it in its re-attribution and its doctor tells it to run
// the same fold.
func TestAFoldIsRecordedForTheOtherPCs(t *testing.T) {
	home, _, _ := foldEnv(t)
	cfgPath := pathsOf(home).ConfigFile()
	base, _ := os.ReadFile(cfgPath)
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK {
		t.Fatalf("fold: exit %d\n%s", code, out)
	}
	// the other PC: the same server, its own config and state
	if err := os.WriteFile(cfgPath, base, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(retain.FoldsFile(pathsOf(home).State))
	if code, out, errOut := run(t, "retain", "reattribute", "--plan", "--json"); code != output.OK {
		t.Fatalf("reattribute: exit %d\n%s%s", code, out, errOut)
	}
	d := pathsOf(home)
	cfg, _ := config.Load(d.ConfigFile(), d, home)
	if folds := retain.LoadFolds(d.State, retain.SendsTarget(d, cfg)); len(folds) != 1 || folds[0].From != "old" || folds[0].Into != "new" {
		t.Errorf("the folds read: %+v", folds)
	}
	// its copy is that server's and bank's alone
	cfg.Server.Bank = "other"
	if folds := retain.LoadFolds(d.State, retain.SendsTarget(d, cfg)); len(folds) != 0 {
		t.Errorf("read for another bank: %+v", folds)
	}
	_ = os.Remove(retain.FoldsFile(d.State)) // doctor reads the server's
	_, checks := doctorChecks(t)
	if c := checks["projects-foldable"]; c.Status != doctor.Warn || c.Fix != "backsight projects fold old --into new" {
		t.Errorf("doctor on the other PC: %+v", c)
	}
}

// The alias is in config.toml before the first move: a run stopped by a
// crash mid-way leaves nothing sent under the old name, and the same
// command finishes it.
func TestProjectsFoldWritesTheAliasBeforeAnyMove(t *testing.T) {
	home, b, _ := foldEnv(t)
	var without []string
	b.onPatch = func(doc string) {
		if aliasesOf(t, home)["old"] != "new" {
			without = append(without, doc)
		}
	}
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK || len(without) != 0 {
		t.Errorf("exit %d, moved before the alias: %v\n%s", code, without, out)
	}
}

// A project folded into old is folded into new with it: the aliases stay
// one step.
func TestProjectsFoldRepointsWhatWasFoldedIntoTheOld(t *testing.T) {
	home, _, _ := foldEnv(t)
	appendConfig(t, home, "[projects]\naliases = { \"older\" = \"old\" }")
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if a := aliasesOf(t, home); !maps.Equal(a, map[string]string{"older": "new", "old": "new"}) {
		t.Errorf("aliases %v", a)
	}
	if code, out, _ := run(t, "projects", "fold", "third", "--into", "new"); code != output.OK || strings.Contains(out, "older backsight") {
		t.Errorf("config.toml had aliases already, the downgrade note again: exit %d\n%s", code, out)
	}
}

// Without a backup to take (nothing listed under old the first time), a
// document that arrives under old before the lock is not moved: the run
// exits 40 and the same command backs it up first.
func TestProjectsFoldWithNothingToMoveLeavesWhatArrived(t *testing.T) {
	home := devInstall(t, true)
	b := newFoldBank(t, home)
	dk := withBackupDocker(t)
	withClock(t, time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC))
	b.onList = func(n int) {
		if n == 2 {
			b.docs["note:late"] = []string{"project:old", "source:note"}
		}
	}
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.Partial || len(b.patches) != 0 || len(dk.calls) != 0 || !slices.Equal(env.Data.Arrived, []string{"note:late"}) || aliasesOf(t, home)["old"] != "new" {
		t.Fatalf("exit %d, patches %v, backup %q\n%s", code, b.patches, dk.calls, out)
	}
}

// A document moved, then found under old again by the listing after the
// moves (another PC moved it back meanwhile), is not taken as done.
func TestProjectsFoldChecksWhatItMovedIsGone(t *testing.T) {
	_, b, _ := foldEnv(t)
	const note = "note:6a0c0a5e-7777-4888-9999-000011112222"
	b.onList = func(n int) {
		if n == 3 {
			b.docs[note] = []string{"project:old", "source:note"}
		}
	}
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.Partial || !slices.Contains(env.Data.Moved, note) || !slices.Equal(env.Data.Arrived, []string{note}) || env.Error == nil || env.Error.Resume == "" {
		t.Errorf("exit %d\n%s", code, out)
	}
}

// Nothing is written while it is not safe: a restore not finished stops
// the fold before its backup; a connect during the backup stops it before
// any write.
func TestProjectsFoldWritesNothingWhenItIsNotSafe(t *testing.T) {
	home, b, dk := foldEnv(t)
	d := pathsOf(home)
	_ = os.MkdirAll(filepath.Dir(d.RestoreMarker()), 0o700)
	if err := os.WriteFile(d.RestoreMarker(), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, out := fold(t, "old", "--into", "new"); code != output.Blocked || len(dk.calls) != 0 || len(b.patches) != 0 || len(aliasesOf(t, home)) != 0 {
		t.Errorf("a restore not finished: exit %d, backup %q, patches %v\n%s", code, dk.calls, b.patches, out)
	}
	_ = os.Remove(d.RestoreMarker())
	var once sync.Once
	dk.onCall = func(line string) {
		if strings.Contains(line, "pg_dump") {
			once.Do(func() {
				_ = state.Update(d, "connect", func(s *state.State) error { s.SendsGeneration++; return nil })
			})
		}
	}
	if code, _, out := fold(t, "old", "--into", "new"); code != output.Blocked || len(b.patches) != 0 || len(aliasesOf(t, home)) != 0 || !strings.Contains(out, "started over") {
		t.Errorf("a connect during the backup: exit %d, patches %v\n%s", code, b.patches, out)
	}
}

// The claude-code provider runs the consolidation the moves cause on the
// subscription: the fold waits for --allow-subscription, nothing changed.
func TestProjectsFoldAsksBeforeUsingTheSubscription(t *testing.T) {
	home, b, dk := foldEnv(t)
	appendConfig(t, home, "[llm]\nprovider = \"claude-code\"\nmodel = \"sonnet\"")
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.NeedsUser || env.Error == nil || env.Error.Resume != "backsight projects fold old --into new --allow-subscription" ||
		len(b.patches) != 0 || len(dk.calls) != 0 || len(aliasesOf(t, home)) != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if code, _, out := fold(t, "old", "--into", "new", "--allow-subscription"); code != output.OK || len(b.patches) != 3 {
		t.Errorf("allowed: exit %d\n%s", code, out)
	}
}

// A remote server is backed up on its host: the fold asks for it, then
// goes on with --answer backup=done, taking no backup here.
func TestProjectsFoldOnARemoteServerAsksForItsBackup(t *testing.T) {
	home, b, dk := foldEnv(t)
	cfg := pathsOf(home).ConfigFile()
	raw, _ := os.ReadFile(cfg)
	_ = os.WriteFile(cfg, []byte(strings.Replace(string(raw), "[server]", "[server]\nmode = \"remote\"", 1)), 0o600)
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.NeedsUser || env.Error == nil || env.Error.Resume != "backsight projects fold old --into new --answer backup=done" || len(b.patches) != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if code, _, out := fold(t, "old", "--into", "new", "--answer", "backup=done"); code != output.OK || len(b.patches) != 3 || len(dk.calls) != 0 {
		t.Errorf("answered: exit %d, backup %q\n%s", code, dk.calls, out)
	}
}

// A fold that contradicts one recorded from another PC is refused, plan
// included, before any write: the reverse fold (a cycle between PCs), a
// target folded elsewhere, a project folded into another one already.
func TestProjectsFoldRefusesWhatContradictsTheRecord(t *testing.T) {
	home, b, dk := foldEnv(t)
	cfgPath := pathsOf(home).ConfigFile()
	base, _ := os.ReadFile(cfgPath)
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK {
		t.Fatalf("fold: exit %d\n%s", code, out)
	}
	if err := os.WriteFile(cfgPath, base, 0o600); err != nil { // another PC: no alias
		t.Fatal(err)
	}
	patches, calls := len(b.patches), len(dk.calls)
	for _, c := range []struct{ from, into, says string }{
		{"new", "old", "cycle"},
		{"third", "old", "fold third into new"},
		{"old", "third", "folded into new already"},
	} {
		for _, plan := range []bool{true, false} {
			args := []string{c.from, "--into", c.into}
			if plan {
				args = append(args, "--plan")
			}
			code, env, out := fold(t, args...)
			if code != output.Usage || env.Error == nil || !strings.Contains(env.Error.Message, c.says) {
				t.Errorf("%v: exit %d, want a refusal saying %q\n%s", args, code, c.says, out)
			}
		}
	}
	if raw, _ := os.ReadFile(cfgPath); !bytes.Equal(raw, base) || len(b.patches) != patches || len(dk.calls) != calls {
		t.Errorf("a refusal wrote: patches %v, backup %q\n%s", b.patches[patches:], dk.calls[calls:], raw)
	}
}

// A fold the server cannot record changes nothing, no alias written, and
// the same command records it, then moves. A
// record that cannot be read stops the fold, and a re-attribution, which
// could undo one, before any write.
func TestProjectsFoldWithoutItsRecordMovesNothing(t *testing.T) {
	home, b, _ := foldEnv(t)
	refuse := func(method string) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != method || (method == http.MethodGet && !strings.HasSuffix(r.URL.Path, "backsight:folds")) {
				return false
			}
			http.Error(w, `{"detail":"refused"}`, http.StatusForbidden)
			return true
		}
	}
	b.control = refuse(http.MethodGet)
	if code, _, out := fold(t, "old", "--into", "new"); code != output.Blocked || len(b.patches) != 0 || len(aliasesOf(t, home)) != 0 {
		t.Errorf("an unreadable record: exit %d, patches %v\n%s", code, b.patches, out)
	}
	if code, out, errOut := run(t, "retain", "reattribute"); code != output.Blocked || !strings.Contains(out+errOut, "folds recorded on the server cannot be read") {
		t.Errorf("re-attribution with an unreadable record: exit %d\n%s%s", code, out, errOut)
	}
	b.control = refuse(http.MethodPost)
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.Blocked || len(b.patches) != 0 || len(aliasesOf(t, home)) != 0 || env.Error == nil || env.Error.Resume != "backsight projects fold old --into new" {
		t.Fatalf("a record not written: exit %d, patches %v\n%s", code, b.patches, out)
	}
	b.control = nil
	if code, env, out := fold(t, "old", "--into", "new"); code != output.OK || len(env.Data.Moved) != 3 {
		t.Errorf("the same command again: exit %d\n%s", code, out)
	}
}
