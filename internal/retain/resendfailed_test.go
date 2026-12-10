package retain

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/project"
	"github.com/Barben360/backsight/internal/stats"
)

func (e *env) planFailed(named, resent map[string]time.Time) FailedPlan {
	e.t.Helper()
	return e.planFailedDismissed(named, resent, nil)
}

func (e *env) planFailedDismissed(named, resent, dismissed map[string]time.Time) FailedPlan {
	e.t.Helper()
	files, _ := filepath.Glob(filepath.Join(e.dir, "*.jsonl"))
	return e.f.PlanFailedResends(named, resent, dismissed, e.listed(), files, Prices{Input: 1, Output: 2, Currency: "USD"})
}

// A later part accepted by the server but failed there (a rejected key)
// leaves its document without it, and nothing reports it (issue 149). The
// session named by the failed retain is planned whole; applied, its
// document is deleted and the next flush sends every record again, the
// one that failed included. Once recorded as sent again, the same failure
// plans nothing.
func TestAFailedPartsSessionIsSentAgainWhole(t *testing.T) {
	e := newEnv(t)
	e.record("s1", "u1", "user", 0, "Billing keeps PostgreSQL 16.")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.hs.mu.Lock()
	docsBefore, contentBefore := maps.Clone(e.hs.docs), maps.Clone(e.hs.content)
	for k, v := range e.hs.docs {
		docsBefore[k] = maps.Clone(v)
	}
	e.hs.mu.Unlock()
	e.clock = clockAt(12, 30)
	e.record("s1", "u2", "user", 1, "The cart uses Redis.")
	expect(t, e.flush("s1", Options{Force: true}), Sent, 1, 2)
	// the server failed that append: it holds only the first part
	e.hs.mu.Lock()
	e.hs.docs, e.hs.content = docsBefore, contentBefore
	e.hs.mu.Unlock()
	failedAt := clockAt(12, 31)
	named := map[string]time.Time{"s1": failedAt, "other-pc-session": failedAt}
	p := e.planFailed(named, nil)
	if p.Named != 2 || p.NotHere != 1 || len(p.Resends) != 1 || len(p.Held) != 0 {
		t.Fatalf("plan %+v", p)
	}
	r := p.Resends[0]
	if r.Session != "s1" || r.Reason != ResendFailed || r.Records != 2 || len(r.Documents) != 1 || !strings.HasPrefix(r.Documents[0], "conversation:s1") || r.Estimate.InputTokens == 0 || p.Cost.InputTokens == 0 {
		t.Fatalf("resend %+v", r)
	}
	if len(e.hs.deleted) != 0 {
		t.Fatal("planning deleted something")
	}
	sent := len(e.hs.retains)
	if err := e.f.ApplyResend(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.hs.deleted, r.Documents) {
		t.Fatalf("deleted %v, want %v", e.hs.deleted, r.Documents)
	}
	e.clock = clockAt(13, 0)
	if res := e.flush("s1", Options{}); res.Status != Sent || res.Records != 2 {
		t.Fatalf("the re-send: %+v", res)
	}
	var text string
	for _, it := range e.hs.retains[sent:] {
		text += it.Content
	}
	if !strings.Contains(text, "PostgreSQL 16") || !strings.Contains(text, "Redis") {
		t.Errorf("not every record went again: %q", text)
	}
	if err := RecordFailedResend(e.f.Dirs.State, "s1", e.clock); err != nil {
		t.Fatal(err)
	}
	resent, err := FailedResends(e.f.Dirs.State)
	if err != nil || !resent["s1"].Equal(e.clock) {
		t.Fatalf("record %v %v", resent, err)
	}
	if again := e.planFailed(named, resent); len(again.Resends) != 0 || again.Done != 1 {
		t.Errorf("planned again after its re-send: %+v", again)
	}
	// a failure after that re-send plans it again
	if again := e.planFailed(map[string]time.Time{"s1": clockAt(14, 0)}, resent); len(again.Resends) != 1 {
		t.Errorf("a later failure is not planned: %+v", again)
	}
}

// A first part given up (its document absent: no document listed) is
// planned too, with nothing to delete.
func TestAGivenUpSessionWithNoDocumentIsPlanned(t *testing.T) {
	e := newEnv(t)
	e.record("s1", "u1", "user", 0, "Billing keeps PostgreSQL 16.")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.hs.mu.Lock()
	e.hs.docs, e.hs.content = map[string]map[string]string{}, map[string]string{}
	e.hs.mu.Unlock()
	p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 0)}, nil)
	if len(p.Resends) != 1 || len(p.Resends[0].Documents) != 0 || p.Resends[0].Records != 1 {
		t.Fatalf("plan %+v", p)
	}
}

// A session continued on another PC (a document whose last record this
// transcript lacks, or one this PC found split), quarantined, or whose
// directory is gone is left alone, saying why: deleting its documents
// could lose what this PC cannot send again.
func TestFailedResendsHoldWhatAReattributionHolds(t *testing.T) {
	cases := map[string]func(e *env){
		HeldElsewhere: func(e *env) {
			e.hs.mu.Lock()
			for _, m := range e.hs.docs {
				m["last_uuid"] = "u9-from-machine-b"
			}
			e.hs.mu.Unlock()
		},
		"split": func(e *env) {
			if err := RecordSplit(e.f.Dirs.State, "s1", "conversation:s1", e.clock); err != nil {
				e.t.Fatal(err)
			}
		},
		HeldQuarantined: func(e *env) {
			cur, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1")
			cur.Quarantined = true
			if err := SaveCursor(e.f.Dirs.CursorsDir(), "s1", cur); err != nil {
				e.t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.record("s1", "u1", "user", 0, "Billing keeps PostgreSQL 16.")
			expect(t, e.flush("s1", Options{}), Sent, 1, 1)
			setup(e)
			p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 0)}, nil)
			want := name
			if name == "split" {
				want = HeldElsewhere
			}
			if len(p.Resends) != 0 || len(p.Held) != 1 || p.Held[0].Reason != want {
				t.Errorf("plan %+v", p)
			}
		})
	}
}

// addWorktree gives repository repo a first commit and a linked worktree
// at wt.
func addWorktree(t *testing.T, repo, wt string) {
	t.Helper()
	for _, args := range [][]string{{"commit", "-q", "--allow-empty", "-m", "init"}, {"worktree", "add", "-q", wt}} {
		if out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.email=t@t", "-c", "user.name=t"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

// removeWorktrees deletes the worktrees wts, as their session's cleanup
// does, and starts a fresh resolver (a later process).
func (e *env) removeWorktrees(wts ...string) {
	e.t.Helper()
	for _, wt := range wts {
		if err := os.RemoveAll(wt); err != nil {
			e.t.Fatal(err)
		}
	}
	e.f.Resolver = project.New(filepath.Dir(filepath.Dir(e.cwd)), []string{".claude"})
	e.f.Attribution.Resolver = e.f.Resolver
}

// A session that worked a while in a git worktree removed since (issue
// 168): the worktree's turns are filed, as they were when they ran, under
// its repository, which this PC's record of the session's turns says, and
// the session is sent again whole, saying how many records were in a
// removed directory. Only a basename could name that directory now.
func TestAFailedSessionWithARemovedWorktreeIsSentAgainAsItWasFiled(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	billing := e.ownRepo("billing", "")
	wt := filepath.Join(billing, ".claude", "worktrees", "fix-export")
	addWorktree(t, billing, wt)
	e.recordIn(billing, "s1", "u1", "user", 0, "Plan the export.")
	e.recordIn(billing, "s1", "u2", "assistant", 1, "Planned.")
	e.recordIn(wt, "s1", "u3", "user", 2, "Fix the export in the worktree.")
	e.recordIn(wt, "s1", "u4", "assistant", 3, "Fixed the CSV quoting in the worktree.")
	e.recordIn(billing, "s1", "u5", "user", 4, "Merged it.")
	expect(t, e.flush("s1", Options{}), Sent, 5, 1)
	e.removeWorktrees(wt)

	p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
	if len(p.Held) != 0 || len(p.Resends) != 1 {
		t.Fatalf("plan %+v", p)
	}
	r := p.Resends[0]
	if r.Records != 5 || r.Gone != 2 || !reflect.DeepEqual(r.Projects, []string{"billing"}) {
		t.Fatalf("resend %+v", r)
	}
	sent := len(e.hs.retains)
	if err := e.f.ApplyResend(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	e.clock = clockAt(13, 0)
	if res := e.flush("s1", Options{}); res.Status != Sent || res.Records != 5 {
		t.Fatalf("the re-send: %+v", res)
	}
	var text string
	for _, it := range e.hs.retains[sent:] {
		if it.DocumentID != "conversation:s1" || !slices.Contains(it.Tags, "project:billing") {
			t.Errorf("sent again to %s %v, want conversation:s1 under billing", it.DocumentID, it.Tags)
		}
		text += it.Content
	}
	if !strings.Contains(text, "CSV quoting") {
		t.Errorf("the worktree's turns did not go again: %q", text)
	}
}

// A removed directory whose records cannot be filed as they were holds
// the whole session (its documents would be deleted, then its records
// sent under a guess), and the reason names each such directory and why;
// one that can be filed as before is not named.
func TestAFailedSessionIsHeldForARemovedDirectoryItCannotFile(t *testing.T) {
	type fixture struct {
		e        *env
		flushed  bool     // sent by the fixture itself
		gone     []string // removed after the flush
		named    []string // the directories the reason names
		unnamed  []string // and those it does not
		contains []string
	}
	cases := map[string]func(t *testing.T) fixture{
		// a worktree of another repository than the session's: its turns
		// went to beta; today they would follow alpha's
		"another repository": func(t *testing.T) fixture {
			e := newEnv(t)
			e.attributed()
			alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
			wt := filepath.Join(beta, ".claude", "worktrees", "fix")
			addWorktree(t, beta, wt)
			e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
			e.recordIn(wt, "s1", "u2", "user", 1, "beta in its worktree")
			e.recordIn(wt, "s1", "u3", "assistant", 2, "done in beta's worktree")
			return fixture{e: e, gone: []string{wt}, named: []string{wt}, contains: []string{"filed under beta", "alpha"}}
		},
		// no record on this PC of where its turns were filed
		"turns not recorded": func(t *testing.T) fixture {
			e := newEnv(t)
			e.attributed()
			billing := e.ownRepo("billing", "")
			wt := filepath.Join(billing, ".claude", "worktrees", "fix")
			addWorktree(t, billing, wt)
			e.recordIn(billing, "s1", "u1", "user", 0, "billing one")
			e.recordIn(wt, "s1", "u2", "user", 1, "billing in its worktree")
			return fixture{e: e, gone: []string{wt, e.f.Attribution.Dir}, named: []string{wt}, contains: []string{"no record"}}
		},
		// every directory of the session is gone: its first would be
		// named by its basename
		"every directory gone": func(t *testing.T) fixture {
			e := newEnv(t)
			e.attributed()
			billing := e.ownRepo("billing", "")
			wt := filepath.Join(billing, ".claude", "worktrees", "fix")
			addWorktree(t, billing, wt)
			e.recordIn(wt, "s1", "u1", "user", 0, "billing in its worktree")
			e.recordIn(wt, "s1", "u2", "assistant", 1, "done")
			return fixture{e: e, gone: []string{wt}, named: []string{wt}, contains: []string{"filed under billing", "under fix"}}
		},
		// its repository was kept out of memory: that turn was neither sent
		// nor recorded, and must not go out now that nothing says so
		"kept out when it ran": func(t *testing.T) fixture {
			e := newEnv(t)
			e.attributed()
			alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
			e.f.Exclude = []string{beta}
			wt := filepath.Join(filepath.Dir(beta), "beta-secret")
			addWorktree(t, beta, wt)
			e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
			e.recordIn(wt, "s1", "u2", "user", 1, "the secret beta work")
			e.recordIn(alpha, "s1", "u3", "user", 2, "alpha again")
			return fixture{e: e, gone: []string{wt}, named: []string{wt}, contains: []string{"no record"}}
		},
		// kept out of memory part-way (a retain = false file in the
		// worktree, gone with it): its later turn was never sent, though
		// an earlier one says where the worktree's records went
		"kept out part-way": func(t *testing.T) fixture {
			e := newEnv(t)
			e.attributed()
			alpha := e.ownRepo("alpha", "")
			wt := filepath.Join(alpha, ".claude", "worktrees", "fix")
			addWorktree(t, alpha, wt)
			e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
			e.recordIn(wt, "s1", "u2", "user", 1, "alpha in its worktree")
			if res := e.flush("s1", Options{}); res.Status != Sent {
				t.Fatalf("first send: %+v", res)
			}
			if err := os.WriteFile(filepath.Join(wt, ".backsight.toml"), []byte("retain = false\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			e.recordIn(wt, "s1", "u3", "user", 2, "the private part")
			e.recordIn(wt, "s1", "u4", "assistant", 3, "private answer")
			if res := e.flush("s1", Options{}); res.Status == Sent {
				t.Fatalf("the private part was sent: %+v", res)
			}
			return fixture{e: e, flushed: true, gone: []string{wt}, named: []string{wt}, contains: []string{"no record"}}
		},
		// a few records of a turn filed under alpha: what they were filed
		// under is not known
		"a minority of its turn": func(t *testing.T) fixture {
			e := newEnv(t)
			e.attributed()
			alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
			wt := filepath.Join(beta, ".claude", "worktrees", "fix")
			addWorktree(t, beta, wt)
			e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
			e.recordIn(alpha, "s1", "u2", "assistant", 1, "alpha two")
			e.recordIn(alpha, "s1", "u3", "assistant", 2, "alpha three")
			e.recordIn(wt, "s1", "u4", "assistant", 3, "a glance at beta")
			return fixture{e: e, gone: []string{wt}, named: []string{wt}, contains: []string{"no record"}}
		},
		// two worktrees removed: alpha's is filed as before, beta's is not
		"a mix": func(t *testing.T) fixture {
			e := newEnv(t)
			e.attributed()
			alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
			wtA := filepath.Join(alpha, ".claude", "worktrees", "a")
			wtB := filepath.Join(beta, ".claude", "worktrees", "b")
			addWorktree(t, alpha, wtA)
			addWorktree(t, beta, wtB)
			e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
			e.recordIn(wtA, "s1", "u2", "user", 1, "alpha in its worktree")
			e.recordIn(wtB, "s1", "u3", "user", 2, "beta in its worktree")
			return fixture{e: e, gone: []string{wtA, wtB}, named: []string{wtB}, unnamed: []string{wtA}, contains: []string{"filed under beta"}}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			fx := setup(t)
			e := fx.e
			if res := e.flush("s1", Options{}); !fx.flushed && res.Status != Sent {
				t.Fatalf("first send: %+v", res)
			}
			e.removeWorktrees(fx.gone...)
			p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
			if len(p.Resends) != 0 || len(p.Held) != 1 || p.Held[0].Session != "s1" {
				t.Fatalf("plan %+v", p)
			}
			why := p.Held[0].Reason
			if !strings.HasPrefix(why, HeldGone) {
				t.Errorf("reason %q does not say a directory is gone", why)
			}
			for _, d := range fx.named {
				if !strings.Contains(why, d) {
					t.Errorf("reason %q does not name %s", why, d)
				}
			}
			for _, d := range fx.unnamed {
				if strings.Contains(why, d) {
					t.Errorf("reason %q names %s, which is filed as before", why, d)
				}
			}
			for _, s := range fx.contains {
				if !strings.Contains(why, s) {
					t.Errorf("reason %q lacks %q", why, s)
				}
			}
			if len(e.hs.deleted) != 0 {
				t.Error("planning deleted something")
			}
		})
	}
}

// resendNamed plans session s1 with project named for the directories
// it would hold, applies the re-send, records the names as resend-failed
// does, and flushes it as a later process: what went out, by project.
func (e *env) resendNamed(project string) (FailedPlan, map[string]string) {
	e.t.Helper()
	e.f.NameGone = map[string]string{"s1": project}
	p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
	e.f.NameGone = nil
	if len(p.Resends) != 1 {
		return p, nil
	}
	if err := e.f.ApplyResendNamed(context.Background(), p.Resends[0]); err != nil {
		e.t.Fatal(err)
	}
	return p, e.flushAgain()
}

// flushAgain flushes s1 as the next tick does: what went out, by project.
func (e *env) flushAgain() map[string]string {
	e.t.Helper()
	e.clock = clockAt(13, 0)
	sent := len(e.hs.retains)
	if res := e.flush("s1", Options{}); res.Status != Sent {
		e.t.Fatalf("the re-send: %+v", res)
	}
	where := map[string]string{}
	for _, it := range e.hs.retains[sent:] {
		for _, tag := range it.Tags {
			if p, ok := strings.CutPrefix(tag, "project:"); ok {
				where[p] += it.Content
			}
		}
	}
	return where
}

// A session held for a removed directory its records cannot be filed
// from goes, once the user names that directory's project, whole (issue
// 403): planned with the name given (nothing recorded yet), then, the
// name recorded for that directory, sent again by a later process, the
// removed directory's records under the project named and the others
// under their own.
func TestAHeldSessionGoesUnderTheProjectNamed(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
	wt := filepath.Join(beta, ".claude", "worktrees", "fix")
	addWorktree(t, beta, wt)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	e.recordIn(wt, "s1", "u2", "user", 1, "beta in its worktree")
	e.recordIn(wt, "s1", "u3", "assistant", 2, "done in beta's worktree")
	if res := e.flush("s1", Options{}); res.Status != Sent {
		t.Fatalf("first send: %+v", res)
	}
	e.removeWorktrees(wt)
	if p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil); len(p.Held) != 1 || len(p.Resends) != 0 {
		t.Fatalf("without a name: %+v", p)
	}
	e.f.NameGone = map[string]string{"s1": "beta"}
	p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
	e.f.NameGone = nil
	if r := p.Resends; len(p.Held) != 0 || len(r) != 1 || r[0].Records != 3 || r[0].Gone != 2 ||
		!reflect.DeepEqual(r[0].Projects, []string{"alpha", "beta"}) || !reflect.DeepEqual(r[0].Named, map[string]string{wt: "beta"}) {
		t.Fatalf("with a name: %+v", p)
	}
	if got, err := GoneProjects(e.f.Dirs.State); err != nil || len(got) != 0 {
		t.Fatalf("planning recorded a name: %v %v", got, err)
	}
	_, where := e.resendNamed("beta")
	if !strings.Contains(where["beta"], "beta in its worktree") || !strings.Contains(where["beta"], "done in beta's worktree") || strings.Contains(where["beta"], "alpha one") ||
		!strings.Contains(where["alpha"], "alpha one") || strings.Contains(where["alpha"], "worktree") {
		t.Errorf("sent again as %q", where)
	}
}

// A project named never sends what may have been kept out of memory when
// it ran: of a removed directory, only the records this PC sent before go
// under it; a worktree of an excluded repository, or the part of one
// after a retain = false, sends nothing.
func TestAProjectNamedSendsNothingKeptOut(t *testing.T) {
	cases := map[string]func(e *env) (secret []string){
		"kept out when it ran": func(e *env) []string {
			e.keptOutWhenItRan()
			return []string{"secret beta"}
		},
		"kept out part-way": func(e *env) []string {
			alpha := e.ownRepo("alpha", "")
			wt := filepath.Join(alpha, ".claude", "worktrees", "fix")
			addWorktree(e.t, alpha, wt)
			e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
			e.recordIn(wt, "s1", "u2", "user", 1, "alpha in its worktree")
			if res := e.flush("s1", Options{}); res.Status != Sent {
				e.t.Fatalf("first send: %+v", res)
			}
			if err := os.WriteFile(filepath.Join(wt, ".backsight.toml"), []byte("retain = false\n"), 0o600); err != nil {
				e.t.Fatal(err)
			}
			e.recordIn(wt, "s1", "u3", "user", 2, "the private part")
			e.recordIn(wt, "s1", "u4", "assistant", 3, "private answer")
			_ = e.flush("s1", Options{})
			if err := os.RemoveAll(e.f.Attribution.Dir); err != nil { // no record of where its turns went
				e.t.Fatal(err)
			}
			e.removeWorktrees(wt)
			return []string{"private"}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.attributed()
			secret := setup(e)
			p, where := e.resendNamed("alpha")
			if len(p.Resends) != 1 || p.Resends[0].KeptOut == 0 {
				t.Errorf("plan %+v", p)
			}
			for proj, text := range where {
				for _, s := range secret {
					if strings.Contains(text, s) {
						t.Errorf("%q went out under %s: %q", s, proj, text)
					}
				}
			}
			if !strings.Contains(where["alpha"], "alpha one") {
				t.Errorf("the rest did not go: %q", where)
			}
		})
	}
}

// A project named goes to the directories the session would be held for
// only: a removed directory this PC's record files as before keeps its
// project.
func TestAProjectNamedLeavesWhatTheRecordFiles(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
	wtA := filepath.Join(alpha, ".claude", "worktrees", "a")
	wtB := filepath.Join(beta, ".claude", "worktrees", "b")
	addWorktree(t, alpha, wtA)
	addWorktree(t, beta, wtB)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	e.recordIn(wtA, "s1", "u2", "user", 1, "alpha in its worktree")
	e.recordIn(wtB, "s1", "u3", "user", 2, "beta in its worktree")
	if res := e.flush("s1", Options{}); res.Status != Sent {
		t.Fatalf("first send: %+v", res)
	}
	e.removeWorktrees(wtA, wtB)
	p, where := e.resendNamed("beta")
	if len(p.Resends) != 1 || !reflect.DeepEqual(p.Resends[0].Named, map[string]string{wtB: "beta"}) {
		t.Fatalf("plan %+v", p)
	}
	if !strings.Contains(where["alpha"], "alpha in its worktree") || strings.Contains(where["beta"], "alpha in its worktree") || !strings.Contains(where["beta"], "beta in its worktree") {
		t.Errorf("sent again as %q", where)
	}
}

// A session with nothing left to send (every record kept out of memory
// now) is listed as held, saying so, so the session doctor names can be
// found and dismissed.
func TestAFailedSessionWithNothingToSendIsListed(t *testing.T) {
	e := newEnv(t)
	e.record("s1", "u1", "user", 0, "Billing keeps PostgreSQL 16.")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.f.Exclude = []string{e.cwd}
	p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
	if len(p.Resends) != 0 || len(p.Held) != 1 || p.Held[0].Session != "s1" || p.Held[0].Reason != HeldNothing {
		t.Errorf("plan %+v", p)
	}
}

// A name given applies to the removed directories only: a session whose
// directories all exist is filed by today's rules.
func TestAProjectNamedLeavesExistingDirectoriesAlone(t *testing.T) {
	e := newEnv(t)
	e.record("s1", "u1", "user", 0, "Billing keeps PostgreSQL 16.")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.f.NameGone = map[string]string{"s1": "elsewhere"}
	p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
	if len(p.Resends) != 1 || p.Resends[0].Gone != 0 || len(p.Resends[0].Named) != 0 || !reflect.DeepEqual(p.Resends[0].Projects, []string{"billing"}) {
		t.Fatalf("plan %+v", p)
	}
}

// The record of names is per directory, merges, and is forgotten by
// session.
func TestGoneProjectsRecord(t *testing.T) {
	dir := t.TempDir()
	if err := SetGoneProjects(dir, "s1", map[string]string{"/w/a": "alpha"}); err != nil {
		t.Fatal(err)
	}
	if err := SetGoneProjects(dir, "s1", map[string]string{"/w/b": "beta"}); err != nil {
		t.Fatal(err)
	}
	if err := SetGoneProjects(dir, "s2", map[string]string{"/w/c": "gamma"}); err != nil {
		t.Fatal(err)
	}
	if m, err := GoneProjects(dir); err != nil || !reflect.DeepEqual(m["s1"], map[string]string{"/w/a": "alpha", "/w/b": "beta"}) {
		t.Fatalf("%v %v", m, err)
	}
	if err := ForgetGoneProjects(dir, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	if m, err := GoneProjects(dir); err != nil || len(m) != 1 || m["s2"]["/w/c"] != "gamma" {
		t.Errorf("%v %v", m, err)
	}
}

// A session dismissed since its failure is not planned, and counted as
// such; a failure after the dismissal names it again.
func TestADismissedSessionIsNotPlanned(t *testing.T) {
	e := newEnv(t)
	e.record("s1", "u1", "user", 0, "Billing keeps PostgreSQL 16.")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	if err := DismissFailed(e.f.Dirs.State, []string{"s1"}, clockAt(13, 0)); err != nil {
		t.Fatal(err)
	}
	dismissed, err := DismissedFailures(e.f.Dirs.State)
	if err != nil || !dismissed["s1"].Equal(clockAt(13, 0)) {
		t.Fatalf("record %v %v", dismissed, err)
	}
	if p := e.planFailedDismissed(map[string]time.Time{"s1": clockAt(12, 30)}, nil, dismissed); len(p.Resends) != 0 || len(p.Held) != 0 || p.Dismissed != 1 {
		t.Errorf("dismissed: %+v", p)
	}
	if p := e.planFailedDismissed(map[string]time.Time{"s1": clockAt(14, 0)}, nil, dismissed); len(p.Resends) != 1 || p.Dismissed != 0 {
		t.Errorf("a later failure: %+v", p)
	}
}

// The record of the sessions sent again keeps every entry: what is not
// recovered is counted with no window, so an entry dropped would name its
// session again.
func TestTheResendRecordKeepsOldEntries(t *testing.T) {
	dir := t.TempDir()
	if err := RecordFailedResend(dir, "old", clockAt(9, 0)); err != nil {
		t.Fatal(err)
	}
	if err := RecordFailedResend(dir, "new", clockAt(9, 0).AddDate(1, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if m, err := FailedResends(dir); err != nil || len(m) != 2 || !m["old"].Equal(clockAt(9, 0)) {
		t.Errorf("record %v %v", m, err)
	}
}

// The sessions named are those of the failed retains finished since the
// day given and of the parts given up since then, each with its latest
// failure; other operations, other documents and older failures are not.
func TestNamedFailures(t *testing.T) {
	at := func(h int) time.Time { return clockAt(h, 0) }
	ops := []hindsight.Operation{
		{Type: "retain", Status: "failed", DocumentID: "conversation:s1", UpdatedAt: at(10)},
		{Type: "retain", Status: "failed", DocumentID: "conversation:s1@beta#part2", UpdatedAt: at(12)},
		{Type: "retain", Status: "failed", DocumentID: "note:x", UpdatedAt: at(12)},
		{Type: "consolidation", Status: "failed", DocumentID: "conversation:s9", UpdatedAt: at(12)},
		{Type: "retain", Status: "failed", DocumentID: "conversation:s-old", UpdatedAt: at(1)},
	}
	given := []stats.Event{
		{Event: "replace_unconfirmed", Document: "conversation:s2", TS: at(11)},
		{Event: "prompt", Session: "s3", TS: at(11)},
	}
	named, retains, givenUp := NamedFailures(ops, given, at(2))
	want := map[string]time.Time{"s1": at(12), "s2": at(11)}
	if !reflect.DeepEqual(named, want) || retains != 3 || givenUp != 1 {
		t.Errorf("named %v, %d retains, %d given up", named, retains, givenUp)
	}
}

// What is not recovered: the sessions named that this PC sent (a cursor
// naming a transcript still here), neither sent again nor dismissed since
// their failure, the oldest failure first.
func TestUnrecoveredCountsThisPCsSessionsLeft(t *testing.T) {
	e := newEnv(t)
	for _, sid := range []string{"s1", "s2", "s3", "s4"} {
		e.record(sid, sid+"-u", "user", 0, "text of "+sid)
		expect(t, e.flush(sid, Options{}), Sent, 1, 1)
	}
	named := map[string]time.Time{"s1": clockAt(12, 31), "s2": clockAt(12, 30), "s3": clockAt(12, 30), "s4": clockAt(12, 30), "other-pc": clockAt(12, 30)}
	state := e.f.Dirs.State
	if err := RecordFailedResend(state, "s2", clockAt(13, 0)); err != nil { // sent again since
		t.Fatal(err)
	}
	if err := RecordFailedResend(state, "s3", clockAt(12, 0)); err != nil { // before its failure
		t.Fatal(err)
	}
	if err := DismissFailed(state, []string{"s4"}, clockAt(13, 0)); err != nil {
		t.Fatal(err)
	}
	ids := func() []string {
		t.Helper()
		got, err := Unrecovered(e.f.Dirs, named)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range got {
			out = append(out, f.Session+"@"+f.At.Format("15:04"))
		}
		return out
	}
	if got := ids(); !reflect.DeepEqual(got, []string{"s3@12:30", "s1@12:31"}) {
		t.Errorf("unrecovered %v", got)
	}
	if err := os.Remove(filepath.Join(e.dir, "s1.jsonl")); err != nil { // nothing left to send it from
		t.Fatal(err)
	}
	named["s4"] = clockAt(14, 0) // failed again after its dismissal
	if got := ids(); !reflect.DeepEqual(got, []string{"s3@12:30", "s4@14:00"}) {
		t.Errorf("unrecovered %v", got)
	}
}

// keptOutWhenItRan: s1 worked in alpha, then in a worktree of beta, a
// repository kept out of memory, removed since; only alpha's turns went.
func (e *env) keptOutWhenItRan() {
	e.t.Helper()
	alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
	e.f.Exclude = []string{beta}
	wt := filepath.Join(filepath.Dir(beta), "beta-secret")
	addWorktree(e.t, beta, wt)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	e.recordIn(wt, "s1", "u2", "user", 1, "the secret beta work")
	e.recordIn(alpha, "s1", "u3", "user", 2, "alpha again")
	if res := e.flush("s1", Options{}); res.Status != Sent {
		e.t.Fatalf("first send: %+v", res)
	}
	e.removeWorktrees(wt)
}

// A named re-send that fails after its first change (a delete the server
// refuses: keys, cursor and mark already gone) keeps its names, so the
// next flush, which resyncs the session, still keeps out what was never
// sent; one that fails having changed nothing (operations queued) leaves
// the record as it was.
func TestANamedResendFailingKeepsItsNamesOnceItChangedSomething(t *testing.T) {
	plan := func(e *env) Resend {
		e.t.Helper()
		e.f.NameGone = map[string]string{"s1": "alpha"}
		p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
		e.f.NameGone = nil
		if len(p.Resends) != 1 || len(p.Resends[0].Named) != 1 || len(p.Resends[0].Documents) == 0 {
			e.t.Fatalf("plan %+v", p)
		}
		return p.Resends[0]
	}
	t.Run("after a change", func(t *testing.T) {
		e := newEnv(t)
		e.attributed()
		e.keptOutWhenItRan()
		r := plan(e)
		e.hs.mu.Lock()
		e.hs.failDelete = map[string]bool{r.Documents[len(r.Documents)-1]: true}
		e.hs.mu.Unlock()
		err := e.f.ApplyResendNamed(context.Background(), r)
		if err == nil || ChangedNothing(err) {
			t.Fatalf("apply: %v", err)
		}
		if m, err := GoneProjects(e.f.Dirs.State); err != nil || !reflect.DeepEqual(m["s1"], r.Named) {
			t.Errorf("names after a failure part-way: %v %v", m, err)
		}
		e.hs.mu.Lock()
		e.hs.failDelete = nil
		e.hs.mu.Unlock()
		where := e.flushAgain()
		for proj, text := range where {
			if strings.Contains(text, "secret beta") {
				t.Errorf("the kept-out turn went out under %s: %q", proj, text)
			}
		}
	})
	t.Run("before any change", func(t *testing.T) {
		e := newEnv(t)
		e.attributed()
		e.keptOutWhenItRan()
		r := plan(e)
		earlier := map[string]string{"/w/earlier": "kept"}
		if err := SetGoneProjects(e.f.Dirs.State, "s1", earlier); err != nil {
			t.Fatal(err)
		}
		e.hs.mu.Lock()
		e.hs.queued = 1
		e.hs.mu.Unlock()
		err := e.f.ApplyResendNamed(context.Background(), r)
		if !errors.Is(err, ErrQueued) || !ChangedNothing(err) {
			t.Fatalf("apply: %v", err)
		}
		if m, err := GoneProjects(e.f.Dirs.State); err != nil || !reflect.DeepEqual(m["s1"], earlier) {
			t.Errorf("names after a failure that changed nothing: %v %v", m, err)
		}
		if len(e.hs.deleted) != 0 {
			t.Errorf("deleted %v", e.hs.deleted)
		}
	})
}
