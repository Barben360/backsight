package retain

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/project"
)

// A fold's move replaces the old project's tag, keeps every other
// tag in order, and takes a conversation's session lock.
func TestFoldRetagReplacesTheProjectTagOnly(t *testing.T) {
	r := FoldRetag(hindsight.DocumentItem{ID: "conversation:0b8f8c1e-1111-4222-8333-444455556666@old", Tags: []string{"source:chat", "project:old", "harness:claude-code"}}, "old", "new")
	if want := []string{"source:chat", "project:new", "harness:claude-code"}; !reflect.DeepEqual(r.Tags, want) {
		t.Errorf("tags %v, want %v", r.Tags, want)
	}
	if r.Kind != KindConversation || r.Session != "0b8f8c1e-1111-4222-8333-444455556666" || r.From != "old" || r.To != "new" {
		t.Errorf("%+v", r)
	}
	if n := FoldRetag(hindsight.DocumentItem{ID: "note:x", Tags: []string{"project:old", "source:note"}}, "old", "new"); n.Kind != KindDocument || n.Session != "" {
		t.Errorf("a note: %+v", n)
	}
}

// After a fold, a session of the folded project is neither moved back nor
// sent again by a re-attribution, and what it says next goes to the
// project it was folded into, also from a directory that only carries
// the session's project.
func TestAFoldedSessionStaysFolded(t *testing.T) {
	e := newEnv(t)
	e.record("s1", "u1", "user", 0, "Why does the export fail?")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	if got := e.tagsOf("conversation:s1"); len(got) == 0 || got[0] != "project:billing" {
		t.Fatalf("sent under %v", got)
	}
	// projects fold billing --into ledger: the move, then the alias
	doc := hindsight.DocumentItem{ID: "conversation:s1", Tags: e.tagsOf("conversation:s1")}
	if err := e.f.ApplyRetag(context.Background(), FoldRetag(doc, "billing", "ledger"), doc.Tags); err != nil {
		t.Fatal(err)
	}
	e.f.Resolver.WithAliases(map[string]string{"billing": "ledger"})
	if p := e.plan(); len(p.Retags)+len(p.Resends) != 0 || p.Unchanged != 1 {
		t.Fatalf("a re-attribution after the fold: %+v", p)
	}
	// a plain directory keeps the project the session carries: the
	// cursor's, named before the fold
	dist := filepath.Join(filepath.Dir(e.cwd), "dist")
	_ = os.MkdirAll(dist, 0o700)
	e.recordIn(dist, "s1", "u2", "user", 1, "And the import?")
	r := e.flush("s1", Options{})
	if r.Status != Sent || r.Project != "ledger" {
		t.Fatalf("the next record: %+v", r)
	}
	last := e.hs.retains[len(e.hs.retains)-1]
	if last.Tags[0] != "project:ledger" || !isPart(last, "conversation:s1", 2) {
		t.Errorf("the next record went to %s under %v, want conversation:s1's part 2", last.DocumentID, last.Tags)
	}
	if p := e.plan(); len(p.Retags)+len(p.Resends) != 0 {
		t.Errorf("a re-attribution after the next record: %+v", p)
	}
}

// A note queued before its project was folded goes out under the project
// it was folded into; its document id stays.
func TestANoteQueuedBeforeAFoldGoesToTheNewProject(t *testing.T) {
	e := newEnv(t)
	ob := NotesOutbox(e.f.Dirs)
	n := NewNote("claude-memory", "decision", "billing", "Keep PostgreSQL 16.", clockAt(10, 0))
	if _, err := ob.Append(n); err != nil {
		t.Fatal(err)
	}
	ob.Canonical = project.New(t.TempDir(), []string{".claude"}).WithAliases(map[string]string{"billing": "ledger"}).Canonical
	if _, err := ob.Flush(context.Background(), e.f.Client, e.f.Bank, "m1"); err != nil {
		t.Fatal(err)
	}
	if len(e.hs.retains) != 1 || e.hs.retains[0].Tags[0] != "project:ledger" || e.hs.retains[0].DocumentID != n.DocumentID ||
		!reflect.DeepEqual(e.hs.retains[0].ObservationScopes, [][]string{{"project:ledger"}}) {
		t.Errorf("sent %+v", e.hs.retains)
	}
}

// foldS1 folds billing into ledger the way projects fold does.
func (e *env) foldS1() { e.fold("billing", "ledger") }

// fold folds from into into the way projects fold does: every document
// of s1 tagged project:<from> re-tagged, then the alias.
func (e *env) fold(from, into string) {
	e.t.Helper()
	for id := range e.hs.docs {
		if !strings.HasPrefix(id, "conversation:s1") || !slices.Contains(e.tagsOf(id), "project:"+from) {
			continue
		}
		doc := hindsight.DocumentItem{ID: id, Tags: e.tagsOf(id)}
		if err := e.f.ApplyRetag(context.Background(), FoldRetag(doc, from, into), doc.Tags); err != nil {
			e.t.Fatal(err)
		}
	}
	e.f.Resolver.WithAliases(map[string]string{from: into})
}

// A session whose home project was folded resyncs in place once its
// cursor is gone: nothing is sent again, nothing is quarantined, and its
// next turn continues conversation:<sid>, not a second document.
func TestAFoldedSessionResyncsInPlace(t *testing.T) {
	for _, turn := range []bool{false, true} {
		t.Run(map[bool]string{false: "no new turn", true: "a new turn"}[turn], func(t *testing.T) {
			e := newEnv(t)
			e.record("s1", "u1", "user", 0, "Why does the export fail?")
			e.record("s1", "a1", "assistant", 1, "The page size was 1000.")
			expect(t, e.flush("s1", Options{}), Sent, 2, 1)
			e.foldS1()
			if err := os.Remove(filepath.Join(e.f.Dirs.CursorsDir(), "s1.json")); err != nil {
				t.Fatal(err)
			}
			sent := len(e.hs.retains)
			if turn {
				e.record("s1", "u2", "user", 2, "And the import?")
			}
			r := e.flush("s1", Options{})
			again := e.hs.retains[sent:]
			switch {
			case !turn && (r.Status != Nothing || len(again) != 0):
				t.Errorf("a resync with nothing new: %+v, sent %+v", r, again)
			case turn && (r.Status != Sent || len(again) != 1 || !isPart(again[0], "conversation:s1", 2) || again[0].Tags[0] != "project:ledger" || strings.Contains(again[0].Content, "page size")):
				t.Errorf("a resync with a new turn: %+v, sent %+v", r, again)
			}
			for id := range e.hs.docs {
				if strings.Contains(id, "@") {
					t.Errorf("a second document %s", id)
				}
			}
		})
	}
}

// A restore after a fold resends only what the backup lacks, to the
// session's own document, whether this PC's cursor was written before the
// fold or after it.
func TestARestoreAfterAFoldResendsInPlace(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(map[bool]string{false: "cursor before the fold", true: "cursor after the fold"}[after], func(t *testing.T) {
			e := newEnv(t)
			e.record("s1", "u1", "user", 0, "Why does the export fail?")
			e.record("s1", "a1", "assistant", 1, "The page size was 1000.")
			expect(t, e.flush("s1", Options{}), Sent, 2, 1)
			snap := e.hs.backup()
			e.clock = clockAt(13, 0)
			if after {
				e.foldS1()
			}
			e.record("s1", "u2", "user", 60, "sent after the backup")
			expect(t, e.flush("s1", Options{}), Sent, 1, 2)
			if !after {
				e.foldS1()
			}
			e.hs.restore(snap, 1, clockAt(12, 30), clockAt(13, 30))
			e.clock = clockAt(13, 30)
			sent := len(e.hs.retains)
			if rec, err := e.f.Reconcile(context.Background()); err != nil || !reflect.DeepEqual(rec.Resend, []string{"s1"}) {
				t.Fatalf("reconcile: %+v %v", rec, err)
			}
			r := e.flush("s1", Options{})
			again := e.hs.retains[sent:]
			if r.Status != Sent || len(again) != 1 || !isPart(again[0], "conversation:s1", 2) || again[0].Tags[0] != "project:ledger" ||
				strings.Contains(again[0].Content, "page size") {
				t.Errorf("after the restore: %+v, sent %+v", r, again)
			}
		})
	}
}

// A session's other project folded: its next records continue that
// project's document, with or without a cursor, never a second one.
func TestAFoldedProjectOfASessionContinuesItsDocument(t *testing.T) {
	for _, resync := range []bool{false, true} {
		t.Run(map[bool]string{false: "cursor", true: "cursor removed"}[resync], func(t *testing.T) {
			e := newEnv(t)
			shop := e.repo("shop")
			e.record("s1", "u1", "user", 0, "Why does the export fail?")
			e.recordIn(shop, "s1", "u2", "user", 1, "The cart total is wrong.")
			e.flush("s1", Options{Force: true})
			if _, ok := e.hs.docs["conversation:s1@shop"]; !ok {
				t.Fatalf("not set up: %v", e.hs.docs)
			}
			e.fold("shop", "ledger")
			if p := e.plan(); len(p.Retags)+len(p.Resends) != 0 {
				t.Errorf("a re-attribution after the fold: %+v", p)
			}
			if resync {
				_ = os.Remove(filepath.Join(e.f.Dirs.CursorsDir(), "s1.json"))
			}
			sent := len(e.hs.retains)
			e.recordIn(shop, "s1", "u3", "user", 2, "And the tax?")
			r := e.flush("s1", Options{Force: true})
			again := e.hs.retains[sent:]
			if r.Status != Sent || len(again) != 1 || !isPart(again[0], "conversation:s1@shop", 2) || again[0].Tags[0] != "project:ledger" {
				t.Errorf("the next record: %+v, sent %+v", r, again)
			}
			if _, ok := e.hs.docs["conversation:s1@ledger"]; ok {
				t.Error("a second document conversation:s1@ledger")
			}
			sent = len(e.hs.retains)
			if r := e.flush("s1", Options{Force: true}); r.Status != Nothing || len(e.hs.retains) != sent {
				t.Errorf("flushed again: %+v", r)
			}
		})
	}
}

// A PC without the alias never moves back what a fold recorded on the
// server moved: the session it judges stays where the fold put it, and so
// does its subagent report. Without the record, the same plan moves it.
func TestARecordedFoldIsNeverUndone(t *testing.T) {
	e := newEnv(t)
	e.record("s1", "u1", "user", 0, "Why does the export fail?")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	doc := hindsight.DocumentItem{ID: "conversation:s1", Tags: e.tagsOf("conversation:s1")}
	if err := e.f.ApplyRetag(context.Background(), FoldRetag(doc, "billing", "ledger"), doc.Tags); err != nil {
		t.Fatal(err)
	}
	if p := e.plan(); len(p.Retags) != 1 || p.Retags[0].To != "billing" {
		t.Fatalf("not set up: without the record the fold is undone: %+v", p)
	}
	e.f.Folds = []Fold{{From: "billing", Into: "ledger"}}
	if p := e.plan(); len(p.Retags)+len(p.Resends) != 0 || p.Unchanged != 1 {
		t.Errorf("a recorded fold undone: %+v", p)
	}
}

// Recording a fold keeps the others, re-points those into the folded
// project, and says when nothing changed.
func TestMergeFold(t *testing.T) {
	at := clockAt(10, 0)
	folds, changed := MergeFold(nil, "a", "b", at)
	if !changed || !reflect.DeepEqual(folds, []Fold{{From: "a", Into: "b", At: at}}) {
		t.Fatalf("%v %+v", changed, folds)
	}
	if _, changed := MergeFold(folds, "a", "b", clockAt(11, 0)); changed {
		t.Error("the same fold again changed the record")
	}
	folds, changed = MergeFold(folds, "b", "c", clockAt(11, 0))
	if !changed || !reflect.DeepEqual(folds, []Fold{{From: "a", Into: "c", At: at}, {From: "b", Into: "c", At: clockAt(11, 0)}}) {
		t.Errorf("%v %+v", changed, folds)
	}
}

// A subagent report a recorded fold moved stays where it is, though this
// PC, without the alias, would file it under the folded project.
func TestARecordedFoldKeepsAReportWhereItIs(t *testing.T) {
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
	if p := e.plan(); len(p.Retags) != 1 || p.Retags[0].To != "shop" {
		t.Fatalf("not set up: %+v", p)
	}
	e.f.Folds = []Fold{{From: "shop", Into: "billing"}} // folded on another PC
	if p := e.plan(); len(p.Retags) != 0 {
		t.Errorf("a recorded fold undone: %+v", p.Retags)
	}
}
