package retain

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
)

// The alias line removed by hand (a downgrade, an undo): a folded session
// is neither quarantined nor sent again, with or without its cursor,
// whether it began before the fold or after it; its next turn goes where
// the resolver files it now, also from a directory that only carries the
// session's project; a re-attribution leaves it alone.
func TestAnAliasRemovedLeavesItsSessionsInPlace(t *testing.T) {
	for _, began := range []string{"before the fold", "after the fold", "both"} {
		for _, resync := range []bool{false, true} {
			t.Run(began+map[bool]string{true: ", cursor removed"}[resync], func(t *testing.T) {
				e := newEnv(t)
				if began == "after the fold" {
					e.f.Resolver.WithAliases(map[string]string{"billing": "ledger"})
				}
				e.record("s1", "u1", "user", 0, "Why does the export fail?")
				e.record("s1", "a1", "assistant", 1, "The page size was 1000.")
				expect(t, e.flush("s1", Options{}), Sent, 2, 1)
				segs := 1
				if began != "after the fold" {
					e.foldS1()
				}
				if began == "both" {
					e.record("s1", "u2", "user", 2, "And the import?")
					expect(t, e.flush("s1", Options{}), Sent, 1, 2)
					segs = 2
				}
				for id := range e.hs.docs {
					if got := e.tagsOf(id); got[0] != "project:ledger" {
						t.Fatalf("not set up: %s is tagged %v", id, got)
					}
				}
				e.f.Resolver.WithAliases(nil)
				e.f.Folds = []Fold{{From: "billing", Into: "ledger"}}
				if p := e.plan(); len(p.Retags)+len(p.Resends)+len(p.Held) != 0 {
					t.Errorf("a re-attribution without the alias: %+v", p)
				}
				if resync {
					_ = os.Remove(filepath.Join(e.f.Dirs.CursorsDir(), "s1.json"))
				}
				sent := len(e.hs.retains)
				if r := e.flush("s1", Options{Force: true}); r.Status != Nothing || len(e.hs.retains) != sent {
					t.Fatalf("flushed with nothing new: %+v, sent %+v", r, e.hs.retains[sent:])
				}
				dist := filepath.Join(filepath.Dir(e.cwd), "dist")
				_ = os.MkdirAll(dist, 0o700)
				e.recordIn(dist, "s1", "u3", "user", 3, "And the tax?")
				r := e.flush("s1", Options{Force: true})
				again := e.hs.retains[sent:]
				if r.Status != Sent || len(again) != 1 || again[0].Tags[0] != "project:billing" || !isPart(again[0], "conversation:s1", segs+1) {
					t.Errorf("the next turn: %+v, sent %+v", r, again)
				}
			})
		}
	}
}

// A session that worked in both projects keeps each one's document after
// the fold, both tagged with the project folded into, and loses nothing
// when its cursor goes.
func TestASessionOfBothProjectsKeepsItsTwoDocuments(t *testing.T) {
	e := newEnv(t)
	ledger := e.repo("ledger")
	e.cwd = e.repo("billing")
	e.record("s1", "u1", "user", 0, "Why does the export fail?")
	e.recordIn(ledger, "s1", "u2", "user", 1, "The total is wrong.")
	e.flush("s1", Options{Force: true})
	e.foldS1()
	_ = os.Remove(filepath.Join(e.f.Dirs.CursorsDir(), "s1.json"))
	sent := len(e.hs.retains)
	e.recordIn(ledger, "s1", "u3", "user", 2, "And the tax?")
	e.record("s1", "u4", "user", 3, "And the page size?")
	r := e.flush("s1", Options{Force: true})
	again := e.hs.retains[sent:]
	if r.Status != Sent || len(again) != 2 || !isPart(again[0], "conversation:s1@ledger", 2) || !isPart(again[1], "conversation:s1", 2) ||
		again[0].Tags[0] != "project:ledger" || again[1].Tags[0] != "project:ledger" || again[1].ObservationScopes[0][0] != "project:ledger" {
		t.Errorf("%+v, sent %+v", r, again)
	}
	if p := e.plan(); len(p.Retags)+len(p.Resends) != 0 {
		t.Errorf("a re-attribution: %+v", p)
	}
}

// keptOutFold: project p alone is folded into one kept out for good.
func keptOutFold(p, why string) func(string) (string, bool) {
	return func(q string) (string, bool) { return map[string]string{p: why}[q], false }
}

// What an alias would file under a project kept out of memory is not
// sent: the folded project's turns, and those of a directory that carries
// it, go out of memory as an excluded project's do, never under either
// name; another project's go on. A re-attribution leaves such a session
// alone: it deletes nothing for an exclusion that may be a missing disk.
func TestTurnsFoldedIntoAKeptOutProjectAreNotSent(t *testing.T) {
	e := newEnv(t)
	shop := e.repo("shop")
	e.record("s1", "u1", "user", 0, "Why does the export fail?")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.foldS1()
	asked := ""
	e.f.FoldKeptOut = func(p string) (string, bool) {
		asked += p + " "
		return "privacy.exclude_paths contains /x/ledger", false
	}
	if p := e.plan(); len(p.Retags)+len(p.Resends) != 0 || len(p.Held) != 1 || !strings.Contains(p.Held[0].Reason, "privacy.exclude_paths") {
		t.Errorf("a re-attribution while the target is kept out: %+v", p)
	}
	dist := filepath.Join(filepath.Dir(e.cwd), "dist")
	_ = os.MkdirAll(dist, 0o700)
	sent := len(e.hs.retains)
	e.recordIn(dist, "s1", "u2", "user", 1, "carried")
	e.record("s1", "u3", "user", 2, "in the folded project")
	if r := e.flush("s1", Options{Force: true}); r.Status != OptedOut || r.Detail != "privacy.exclude_paths contains /x/ledger" || len(e.hs.retains) != sent {
		t.Fatalf("%+v, sent %+v", r, e.hs.retains[sent:])
	}
	e.recordIn(shop, "s1", "u4", "user", 3, "The cart total is wrong.")
	if r := e.flush("s1", Options{Force: true}); r.Status != Sent || len(e.hs.retains) != sent+1 || e.hs.retains[sent].Tags[0] != "project:shop" ||
		strings.Contains(e.hs.retains[sent].Content, "folded project") {
		t.Errorf("another project's turn: %+v, sent %+v", r, e.hs.retains[sent:])
	}
	if strings.Contains(asked, "shop") {
		t.Errorf("asked of a project no alias names: %q", asked)
	}
}

// A queued note whose project is folded into one kept out of memory waits
// on this PC; a subagent report is dropped, as an excluded project's is
// never queued; the notes after them still go.
func TestTheOutboxSendsNothingToAKeptOutFoldTarget(t *testing.T) {
	e := newEnv(t)
	ob := NotesOutbox(e.f.Dirs)
	kept := NewNote("claude-memory", "decision", "billing", "Keep PostgreSQL 16.", clockAt(10, 0))
	other := NewNote("claude-memory", "decision", "shop", "Keep Go 1.27.", clockAt(10, 1))
	for _, n := range []Note{kept, NewSubagentNote("claude-memory", "s1", "ag1", "general-purpose", "billing", "Fixed the cart.", clockAt(10, 0)), other} {
		if _, err := ob.Append(n); err != nil {
			t.Fatal(err)
		}
	}
	ob.Canonical = func(p string) string { return map[string]string{"billing": "ledger", "shop": "shop"}[p] }
	ob.FoldKeptOut = keptOutFold("billing", "excluded")
	res, err := ob.Flush(context.Background(), e.f.Client, e.f.Bank, "m1")
	if err != nil || len(e.hs.retains) != 1 || e.hs.retains[0].DocumentID != other.DocumentID || res.Kept != 1 || res.Quarantined != 0 {
		t.Fatalf("%+v %v, sent %+v", res, err, e.hs.retains)
	}
	ob.FoldKeptOut = nil
	if _, err := ob.Flush(context.Background(), e.f.Client, e.f.Bank, "m1"); err != nil || len(e.hs.retains) != 2 || e.hs.retains[1].DocumentID != kept.DocumentID {
		t.Errorf("no longer kept out: %v, sent %+v", err, e.hs.retains)
	}
}

// A re-send on a PC without the alias would put a folded session's turns
// back under the old name: it is held, with the command to run here.
func TestAResendWaitsForAFoldRecordedElsewhere(t *testing.T) {
	e := newEnv(t)
	shop := e.repo("shop")
	e.record("s1", "u1", "user", 0, "Why does the export fail?")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.recordIn(shop, "s1", "u2", "user", 1, "The cart total is wrong.")
	e.flush("s1", Options{Force: true})
	named := map[string]time.Time{"s1": clockAt(11, 0)}
	if p := e.planFailed(named, nil); len(p.Resends) != 1 {
		t.Fatalf("not set up: %+v", p)
	}
	e.f.Folds = []Fold{{From: "billing", Into: "ledger"}}
	p := e.planFailed(named, nil)
	if len(p.Resends) != 0 || len(p.Held) != 1 || !strings.Contains(p.Held[0].Reason, "backsight projects fold billing --into ledger") {
		t.Errorf("without the alias: %+v", p)
	}
	e.f.Resolver.WithAliases(map[string]string{"billing": "ledger"})
	if p := e.planFailed(named, nil); len(p.Resends) != 1 || len(p.Resends[0].Projects) != 2 || p.Resends[0].Projects[0] != "ledger" {
		t.Errorf("with it: %+v", p)
	}
	// an undone fold asks nothing
	e.f.Resolver.WithAliases(nil)
	e.f.Folds[0].Undone = true
	if p := e.planFailed(named, nil); len(p.Resends) != 1 {
		t.Errorf("an undone fold: %+v", p)
	}
}

// One document of two projects folded into one another is in its place:
// not a mix to send again.
func TestADocumentOfTwoFoldedProjectsIsNotMixed(t *testing.T) {
	e := mixedSession(t)
	if p := e.plan(); len(p.Resends) != 1 {
		t.Fatalf("not set up: %+v", p)
	}
	e.f.Resolver.WithAliases(map[string]string{"alpha": "beta"})
	if p := e.plan(); len(p.Resends)+len(p.Retags)+len(p.Held) != 0 || p.Unchanged != 1 {
		t.Errorf("%+v", p)
	}
}

// A removed worktree's turns are filed under its own project, before a
// fold and after it: the session can be sent again, whatever was folded or
// undone since.
func TestARemovedWorktreeIsFiledAsBeforeAcrossAFold(t *testing.T) {
	aliases := map[string]string{"billing": "ledger"}
	for name, c := range map[string]struct{ then, now map[string]string }{"folded since": {nil, aliases}, "undone since": {aliases, nil}, "folded all along": {aliases, aliases}} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.attributed()
			billing := e.ownRepo("billing", "")
			e.f.Resolver.WithAliases(c.then)
			wt := filepath.Join(billing, ".claude", "worktrees", "fix")
			addWorktree(t, billing, wt)
			e.recordIn(billing, "s1", "u1", "user", 0, "Plan the export.")
			e.recordIn(wt, "s1", "u2", "user", 1, "Fix it in the worktree.")
			e.recordIn(wt, "s1", "u3", "assistant", 2, "Fixed.")
			expect(t, e.flush("s1", Options{}), Sent, 3, 1)
			if base := e.ledger()[1].Base; base != "billing" {
				t.Errorf("the turn is filed under %s", base)
			}
			e.removeWorktrees(wt)
			e.f.Resolver.WithAliases(c.now)
			e.f.Folds = []Fold{{From: "billing", Into: "ledger", Undone: c.now == nil}}
			if p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil); len(p.Resends) != 1 || p.Resends[0].Gone != 2 {
				t.Errorf("%+v", p)
			}
		})
	}
}

// A session whose project is folded into one kept out of memory is shown
// as opted out, with why; one in doubt of it is still to send.
func TestASurveyShowsAKeptOutFold(t *testing.T) {
	e := newEnv(t)
	e.record("s1", "u1", "user", 0, "Why does the export fail?")
	e.f.Resolver.WithAliases(map[string]string{"billing": "ledger"})
	e.f.FoldKeptOut = keptOutFold("billing", "ledger is paused")
	if c, _ := e.f.Survey(filepath.Join(e.dir, "s1.jsonl")); c.Status != "opted_out" || c.Reason != "ledger is paused" {
		t.Errorf("%+v", c)
	}
	e.doubt("billing")
	if c, _ := e.f.Survey(filepath.Join(e.dir, "s1.jsonl")); c.Status != "send" {
		t.Errorf("in doubt, still to send: %+v", c)
	}
}

// A session whose turns a kept-out fold target holds back in part is not
// sent again: that would delete its documents and send the rest only.
func TestAFailedSessionOfAKeptOutFoldIsHeld(t *testing.T) {
	e := newEnv(t)
	shop := e.repo("shop")
	e.record("s1", "u1", "user", 0, "Why does the export fail?")
	e.recordIn(shop, "s1", "u2", "user", 1, "The cart total is wrong.")
	expect(t, e.flush("s1", Options{}), Sent, 2, 1)
	named := map[string]time.Time{"s1": clockAt(12, 30)}
	e.f.Resolver.WithAliases(map[string]string{"billing": "ledger"})
	if p := e.planFailed(named, nil); len(p.Resends) != 1 || p.Resends[0].Records != 2 {
		t.Fatalf("not set up: %+v", p)
	}
	e.f.FoldKeptOut = keptOutFold("billing", "ledger is paused")
	p := e.planFailed(named, nil)
	if len(p.Resends) != 0 || len(p.Held) != 1 || !strings.Contains(p.Held[0].Reason, "billing is folded into a project kept out of memory: ledger is paused") {
		t.Errorf("%+v", p)
	}
}

// A replayed note naming a project is judged by that project's own
// directories, not through the aliases: the folded project excluded keeps
// its notes out, and not those of the project it was folded into.
func TestAReplayedNoteIsJudgedByItsOwnProject(t *testing.T) {
	e := newEnv(t)
	shop := filepath.Join(e.f.Resolver.Home(), "src", "shop")
	if err := os.MkdirAll(shop, 0o700); err != nil {
		t.Fatal(err)
	}
	e.f.Exclude = []string{shop}
	e.f.Resolver.WithAliases(map[string]string{"shop": "ledger"})
	if got := contents(e.f.Notes("s1", e.savesIn(storeCall("t1", "shop", "folded", ""), storeCall("t2", "ledger", "target", "")))); got != "target" {
		t.Errorf("replayed %q, want the target's only", got)
	}
}

// A subagent report is not moved to a project kept out of memory.
func TestAReportIsNotMovedToAKeptOutFoldTarget(t *testing.T) {
	e, billing, shop, _ := subagentEnv(t)
	e.cwd = billing
	e.record("s1", "u1", "user", 0, "Fix the cart.")
	e.flush("s1", Options{})
	e.agent("s1", "ag1", billing, "Fix the cart.", [3]string{"Edit", "file_path", filepath.Join(shop, "cart.go")})
	ob := NotesOutbox(e.f.Dirs)
	if _, err := ob.Append(NewSubagentNote("claude-memory", "s1", "ag1", "general-purpose", "billing", "Fixed the cart.", clockAt(10, 0))); err != nil {
		t.Fatal(err)
	}
	if _, err := ob.Flush(context.Background(), e.f.Client, e.f.Bank, "m1"); err != nil {
		t.Fatal(err)
	}
	e.f.Resolver.WithAliases(map[string]string{"shop": "ledger"})
	if p := e.plan(); len(p.Retags) != 1 || p.Retags[0].To != "ledger" {
		t.Fatalf("not set up: %+v", p)
	}
	e.f.FoldKeptOut = keptOutFold("shop", "paused")
	if p := e.plan(); len(p.Retags) != 0 {
		t.Errorf("%+v", p.Retags)
	}
}

// What a fold moved stays where it is once undone, whatever is folded
// next: into where its target is folded then, or beside the same project
// folded elsewhere; on a PC with the alias and on one without.
func TestWhatAnUndoneFoldMovedIsNotMovedBack(t *testing.T) {
	for name, c := range map[string]struct {
		from, at string // the second fold, and where the session is then
	}{
		"its target folded on":              {"ledger", "third"},
		"the same project folded elsewhere": {"billing", "ledger"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.record("s1", "u1", "user", 0, "Why does the export fail?")
			expect(t, e.flush("s1", Options{}), Sent, 1, 1)
			e.foldS1()
			folds, _ := MergeFold(nil, "billing", "ledger", clockAt(10, 0))
			folds[0].Undone = true
			e.fold(c.from, "third")
			folds, _ = MergeFold(folds, c.from, "third", clockAt(11, 0))
			if err := checkFolds(folds); err != nil {
				t.Fatal(err)
			}
			if got := e.tagsOf("conversation:s1"); got[0] != "project:"+c.at {
				t.Fatalf("not set up: %v", got)
			}
			e.f.Folds = folds
			for _, aliases := range []map[string]string{nil, {c.from: "third"}} {
				e.f.Resolver.WithAliases(aliases)
				if p := e.plan(); len(p.Retags)+len(p.Resends)+len(p.Held) != 0 || p.Unchanged != 1 {
					t.Errorf("aliases %v: %+v", aliases, p)
				}
			}
		})
	}
}

// The record of folds: what is not a list of folds backsight writes is
// damaged, with why; another server error is not.
func TestReadFoldsTellsADamagedRecord(t *testing.T) {
	status, record, name := 0, "", ControlMarker.Name
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/documents/"+FoldsDocument) && status != 0:
			w.WriteHeader(status)
		case strings.HasSuffix(r.URL.Path, "/documents/"+FoldsDocument):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": FoldsDocument, "document_metadata": map[string]string{"folds": record}})
		case strings.HasSuffix(r.URL.Path, "/documents"):
			_, _ = w.Write([]byte(`{"items":[{"id":"backsight:folds"}],"total":1}`))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"banks": []map[string]string{{"bank_id": "b-control", "name": name}}, "total": 1})
		}
	}))
	t.Cleanup(srv.Close)
	cl, _ := hindsight.New(srv.URL, "k", 2*time.Second)
	read := func() ([]Fold, error) { return ReadFolds(context.Background(), cl, "b") }
	for rec, why := range map[string]string{
		``:                                    "JSON",
		`{"from":"a"}`:                        "cannot unmarshal",
		`[{"from":"a","into":"b\u001b[31m"}]`: "not two project names",
		`[{"from":"","into":"b"}]`:            "not two project names",
		`[{"from":"a","into":"a"}]`:           "into itself",
		`[{"from":"a","into":"b"},{"from":"a","into":"c"}]`:               "folded twice",
		`[{"from":"a","into":"b"},{"from":"a","into":"b","undone":true}]`: "folded twice",
		`[{"from":"a","into":"b"},{"from":"b","into":"c"}]`:               "which is folded into",
		`[{"from":"a","into":"b"},{"from":"b","into":"a"}]`:               "which is folded into",
	} {
		record = rec
		folds, err := read()
		if d := (*FoldsDamaged)(nil); !errors.As(err, &d) || !strings.Contains(d.Error(), why) || strings.Contains(d.Error(), "\x1b") {
			t.Errorf("%s: %v %v, want damaged saying %q", rec, folds, err, why)
		}
	}
	record = `[{"from":"a","into":"b","undone":true},{"from":"a","into":"c","undone":true},{"from":"b","into":"a"}]`
	if folds, err := read(); err != nil || len(folds) != 3 || !reflect.DeepEqual(FoldMap(folds), map[string]string{"b": "a"}) {
		t.Errorf("an undone fold and its reverse: %v %v", folds, err)
	}
	name = "my notes"
	if _, err := read(); err == nil || !strings.Contains(err.Error(), "is not backsight's") {
		t.Errorf("someone else's control bank: %v", err)
	}
	status = http.StatusUnauthorized
	if _, err := read(); err == nil || strings.Contains(err.Error(), "damaged") {
		t.Errorf("a server that does not answer: %v", err)
	}
	status = http.StatusNotFound
	if folds, err := read(); err != nil || folds != nil {
		t.Errorf("no record: %v %v", folds, err)
	}
}

// A damaged record is written again from this PC's aliases and its copy,
// its aliases first where they disagree.
func TestLocalFoldsPutTheAliasesFirst(t *testing.T) {
	at := clockAt(10, 0)
	got := LocalFolds([]Fold{{From: "a", Into: "x", At: at}, {From: "b", Into: "a", At: at}, {From: "c", Into: "d", At: at}, {From: "e", Into: "f", At: at, Undone: true}},
		map[string]string{"a": "b"}, at)
	want := []Fold{{From: "a", Into: "b", At: at}, {From: "c", Into: "d", At: at}, {From: "e", Into: "f", At: at, Undone: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// A fold undone, then made the other way round, leaves one fold in force.
func TestMergeFoldAfterAnUndo(t *testing.T) {
	at := clockAt(10, 0)
	folds, changed := MergeFold([]Fold{{From: "a", Into: "b", At: at, Undone: true}, {From: "z", Into: "b", At: at, Undone: true}}, "b", "a", at)
	if want := []Fold{{From: "b", Into: "a", At: at}, {From: "z", Into: "a", At: at, Undone: true}}; !changed || !reflect.DeepEqual(folds, want) {
		t.Errorf("%v %+v", changed, folds)
	}
	folds, changed = MergeFold([]Fold{{From: "a", Into: "b", At: at, Undone: true}}, "a", "b", clockAt(11, 0))
	if want := []Fold{{From: "a", Into: "b", At: clockAt(11, 0)}}; !changed || !reflect.DeepEqual(folds, want) {
		t.Errorf("the same fold again: %v %+v", changed, folds)
	}
	// both of a's folds come to the same one: the one in force is kept
	folds, _ = MergeFold([]Fold{{From: "a", Into: "b", At: at, Undone: true}, {From: "a", Into: "c", At: at}}, "b", "c", at)
	if want := []Fold{{From: "a", Into: "c", At: at}, {From: "b", Into: "c", At: at}}; !reflect.DeepEqual(folds, want) {
		t.Errorf("two folds of one project: %+v", folds)
	}
}

// doubt puts the target of project p's fold in doubt, until the func
// returned is called.
func (e *env) doubt(p string) (settle func()) {
	e.f.Resolver.WithAliases(map[string]string{p: "ledger"})
	e.f.FoldKeptOut = func(q string) (string, bool) {
		if q == p {
			return "a namesake is excluded", true
		}
		return "", false
	}
	return func() { e.f.FoldKeptOut = nil }
}

// A turn that waits on its fold's target stops its session there: what
// precedes it goes, what follows it goes later, in order, once. Meanwhile
// the session is listed as waiting with why, also behind the append gate,
// and the turns are in this PC's record once they went.
func TestATurnInDoubtStopsItsSessionThere(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	shop, billing := e.repo("shop"), e.repo("billing")
	settle := e.doubt("billing")
	e.recordIn(shop, "s1", "u1", "user", 0, "shop one")
	e.recordIn(billing, "s1", "u2", "user", 1, "billing two")
	e.recordIn(shop, "s1", "u3", "user", 2, "shop three")
	file := []string{filepath.Join(e.dir, "s1.jsonl")}
	waits := func(when string) {
		t.Helper()
		if w := e.f.Waiting(file); len(w) != 1 || w[0].Reason != WaitFold || w[0].Detail != "a namesake is excluded" {
			t.Errorf("%s, waiting: %+v", when, w)
		}
	}
	waits("before any flush")
	if r := e.flush("s1", Options{}); r.Status != Sent || r.Records != 1 || r.FoldWait != "a namesake is excluded" || r.Stop {
		t.Errorf("%+v", r)
	}
	e.f.Append = AppendGate{MinChars: 1 << 20, MaxWait: 1000 * time.Hour}
	waits("partly sent")
	e.f.Append = AppendGate{}
	reads := e.hs.gets
	for range 2 { // nothing may go: the server is asked nothing either
		if r := e.flush("s1", Options{Force: true}); r.Status != Waiting || r.Detail != "a namesake is excluded" || len(e.hs.retains) != 1 || e.hs.gets != reads {
			t.Errorf("still in doubt: %+v, %d sent, %d read", r, len(e.hs.retains), e.hs.gets-reads)
		}
	}
	if l := e.ledger(); len(l) != 1 || l[0].Turn != "u1" {
		t.Errorf("recorded in doubt: %+v", l)
	}
	settle()
	if r := e.flush("s1", Options{}); r.Status != Sent || r.Records != 2 || r.FoldWait != "" || len(e.hs.retains) != 3 || !e.sentText(1, "billing two") || !e.sentText(2, "shop three") {
		t.Errorf("settled: %+v, %d sent", r, len(e.hs.retains))
	}
	if w := e.f.Waiting(file); len(w) != 0 || len(e.ledger()) != 3 {
		t.Errorf("settled, waiting %+v, recorded %+v", w, e.ledger())
	}
}

// The append gate judges what may go now: a small append before a turn that
// waits stays held.
func TestASmallAppendBeforeATurnInDoubtStaysHeld(t *testing.T) {
	e := newEnv(t)
	shop, billing := e.repo("shop"), e.repo("billing")
	e.recordIn(shop, "s1", "u1", "user", 0, "shop one")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.doubt("billing")
	e.f.Append = AppendGate{MinChars: 1 << 20, MaxWait: 1000 * time.Hour}
	e.recordIn(shop, "s1", "u2", "user", 1, "shop two")
	e.recordIn(billing, "s1", "u3", "user", 2, "billing three")
	if r := e.flush("s1", Options{}); r.Status != Waiting || !strings.Contains(r.Detail, "characters pending") || len(e.hs.retains) != 1 {
		t.Errorf("%+v, %d sent", r, len(e.hs.retains))
	}
}

// A fork holds copies of its parent's turns: flushed while the parent
// waits, it still sends none of them once the parent has.
func TestAForkOfAWaitingSessionSendsNoCopy(t *testing.T) {
	e := newEnv(t)
	settle := e.doubt("billing")
	for _, sid := range []string{"a-parent", "fork"} {
		e.record(sid, "u1", "user", 0, "shared question")
	}
	e.record("fork", "u9", "user", 30, "fork's own question")
	for _, sid := range []string{"a-parent", "fork"} {
		if r := e.flush(sid, Options{}); r.Status != Waiting || len(e.hs.retains) != 0 {
			t.Fatalf("%s: %+v", sid, r)
		}
	}
	settle()
	expect(t, e.flush("a-parent", Options{}), Sent, 1, 1)
	expect(t, e.flush("fork", Options{}), Sent, 1, 1)
	if e.sentText(1, "shared question") {
		t.Error("the fork sent its parent's turn again")
	}
}

// A session released from quarantine is sent again whole, its first
// segment lost on the server: in doubt of its fold's target, it keeps
// waiting for that.
func TestAReleasedSessionInDoubtIsSentAgainAfterwards(t *testing.T) {
	e := newEnv(t)
	e.record("s1", "u1", "user", 0, "Why does the export fail?")
	e.hs.hide = map[string]bool{"conversation:s1": true}
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.loseCursors()
	e.waitThenQuarantine(1)
	settle := e.doubt("billing")
	for i := range 2 {
		r := Result{}
		if i == 0 {
			r = e.releaseAndResend("conversation:s1")
		} else {
			r = e.flush("s1", Options{})
		}
		if r.Status != Waiting || r.FoldWait == "" || len(e.hs.retains) != 1 {
			t.Fatalf("in doubt: %+v", r)
		}
	}
	settle()
	if r := e.flush("s1", Options{}); r.Status != Sent || len(e.hs.retains) != 2 || !e.sentText(1, "export fail") {
		t.Errorf("settled: %+v, %d sent", r, len(e.hs.retains))
	}
}

// What a resync keeps out for a removed directory stays out when its
// record also waits on a fold's target.
func TestARemovedDirectorysRecordInDoubtStaysOutAfterwards(t *testing.T) {
	e, wt := excludedWorktreeSession(t)
	snap := e.hs.backup()
	expect(t, e.flush("s1", Options{}), Sent, 2, 1)
	e.removeWorktrees(wt)
	e.restoredTo(snap, clockAt(11, 30), clockAt(12, 30))
	settle := e.doubt("alpha")
	from := len(e.hs.retains)
	if r := e.flush("s1", Options{}); r.Status != Waiting || len(e.hs.retains) != from {
		t.Fatalf("in doubt: %+v", r)
	}
	settle()
	if r := e.flush("s1", Options{}); r.Status != Sent || !e.sentText(from, "alpha one") {
		t.Errorf("settled: %+v", r)
	}
	e.leaked(from)
}

// The same with a part of the session sent before the turns that wait:
// the cursor it leaves keeps the removed directory's records out, those
// this PC kept out when they ran and, its sent index lost, those it cannot
// tell of.
func TestARemovedDirectorysRecordInDoubtStaysOutOfALaterAppend(t *testing.T) {
	for name, indexLost := range map[string]bool{"kept out when it ran": false, "no proof": true} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.attributed()
			alpha, beta, shop := e.ownRepo("alpha", ""), e.ownRepo("beta", ""), e.ownRepo("shop", "")
			e.f.Exclude = []string{beta}
			wt := filepath.Join(filepath.Dir(beta), "beta-secret")
			addWorktree(t, beta, wt)
			e.recordIn(shop, "s1", "u1", "user", 0, "shop one")
			e.recordIn(alpha, "s1", "u2", "user", 1, "alpha two")
			e.recordIn(wt, "s1", "u3", "user", 2, "the secret beta work")
			snap := e.hs.backup()
			expect(t, e.flush("s1", Options{}), Sent, 2, 1)
			e.removeWorktrees(wt)
			e.restoredTo(snap, clockAt(11, 30), clockAt(12, 30))
			if indexLost {
				if err := os.RemoveAll(e.f.Dirs.SentIndexDir()); err != nil {
					t.Fatal(err)
				}
				idx, err := LoadSentIndex(e.f.Dirs.SentIndexDir())
				if err != nil {
					t.Fatal(err)
				}
				e.f.Index = idx
			}
			settle := e.doubt("alpha")
			from := len(e.hs.retains)
			if r := e.flush("s1", Options{}); r.Status != Sent || r.FoldWait == "" || !e.sentText(from, "shop one") || e.sentText(from, "alpha two") {
				t.Fatalf("in doubt: %+v", r)
			}
			settle()
			if r := e.flush("s1", Options{}); r.Status != Sent || !e.sentText(from, "alpha two") {
				t.Errorf("settled: %+v", r)
			}
			e.leaked(from)
		})
	}
}
