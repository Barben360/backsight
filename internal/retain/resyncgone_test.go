package retain

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/transcript"
)

// excludedWorktreeSession: repositories alpha and beta, beta kept out of
// memory (privacy.exclude_paths) and given a linked worktree beta-secret
// outside its checkout; session s1 works in alpha, then in that worktree.
// Nothing is flushed yet. Only while the worktree exists does it say it
// belongs to beta.
func excludedWorktreeSession(t *testing.T) (e *env, wt string) {
	e = newEnv(t)
	e.attributed()
	alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
	e.f.Exclude = []string{beta}
	wt = filepath.Join(filepath.Dir(beta), "beta-secret")
	addWorktree(t, beta, wt)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	e.recordIn(alpha, "s1", "a1", "assistant", 1, "alpha answer")
	e.recordIn(wt, "s1", "u2", "user", 2, "the secret beta work")
	e.recordIn(wt, "s1", "a2", "assistant", 3, "secret beta answer")
	return e, wt
}

// leaked fails when anything sent since from holds the excluded
// worktree's turns.
func (e *env) leaked(from int) {
	e.t.Helper()
	if e.sentText(from, "secret") {
		e.t.Error("an excluded worktree's turn went out")
	}
}

// heldNamed says whether session s1 is recorded as held for a removed
// directory.
func (e *env) heldNamed() bool {
	e.t.Helper()
	return e.namedHeld("s1")
}

// namedHeld says whether session sid is recorded as held.
func (e *env) namedHeld(sid string) bool {
	e.t.Helper()
	m, err := GoneHeld(e.f.Dirs.State)
	if err != nil {
		e.t.Fatal(err)
	}
	_, ok := m[sid]
	return ok
}

// A session whose cursor is lost is resynced from the transcript's start
// by today's rules. The turns of a worktree of an excluded repository,
// removed since, were kept out when they ran; today nothing says so (the
// worktree no longer names its repository), and they would follow the
// session's other project. On every path that loses the cursor they stay
// out, the session's other turns go again, and the session is named for
// doctor and retain resend-failed.
func TestAResyncKeepsARemovedExcludedWorktreesTurnsOut(t *testing.T) {
	cases := map[string]func(t *testing.T, e *env, wt string){
		// the server restored from a backup taken before the session went
		// out: the restore epoch's reconcile drops the cursor
		"a restore": func(t *testing.T, e *env, wt string) {
			snap := e.hs.backup()
			expect(t, e.flush("s1", Options{}), Sent, 2, 1)
			e.removeWorktrees(wt)
			e.restoredTo(snap, clockAt(11, 30), clockAt(12, 30))
		},
		// the server never stored the session's first segment: quarantined,
		// then released to send it again whole
		"a quarantine release": func(t *testing.T, e *env, wt string) {
			e.hs.hide = map[string]bool{"conversation:s1": true}
			expect(t, e.flush("s1", Options{}), Sent, 2, 1)
			e.loseCursors()
			e.removeWorktrees(wt)
			e.waitThenQuarantine(1)
			e.hs.hide, e.hs.seenOps = nil, nil
			delete(e.hs.docs, "conversation:s1")
			if _, err := ReleaseQuarantine(e.f.Dirs.CursorsDir(), "s1"); err != nil {
				t.Fatal(err)
			}
		},
	}
	// the sent index lost, the server still holding the session: its
	// documents alone show it was handled
	cases["the sent index lost"] = func(t *testing.T, e *env, wt string) {
		expect(t, e.flush("s1", Options{}), Sent, 2, 1)
		e.removeWorktrees(wt)
		for _, d := range []string{e.f.Dirs.CursorsDir(), e.f.Dirs.SentIndexDir()} {
			if err := os.RemoveAll(d); err != nil {
				t.Fatal(err)
			}
		}
		idx, err := LoadSentIndex(e.f.Dirs.SentIndexDir())
		if err != nil {
			t.Fatal(err)
		}
		e.f.Index = idx
	}
	for name, lose := range cases {
		lost := name == "the sent index lost"
		t.Run(name, func(t *testing.T) {
			e, wt := excludedWorktreeSession(t)
			lose(t, e, wt)
			// and as a session started before live retain, backfilled: only
			// what shows it was handled holds its records
			e.f.RetainSince = e.clock
			from := len(e.hs.retains)
			// the server holding the session whole, the resync sends nothing
			if r := e.flush("s1", Options{IgnoreSince: true}); r.Status != Sent && !lost {
				t.Fatalf("the resync: %+v", r)
			}
			e.leaked(from)
			if !e.sentText(from, "alpha one") && !lost {
				t.Error("the session's other turns did not go again")
			}
			// what this PC kept out when it ran stays out without a word
			if want := lost; e.heldNamed() != want {
				t.Errorf("named as held: %v, want %v", !want, want)
			}
			// later flushes keep them out too
			e.clock = e.clock.Add(time.Hour)
			e.recordIn(filepath.Join(filepath.Dir(wt), "alpha"), "s1", "u3", "user", 200, "alpha later")
			from = len(e.hs.retains)
			if r := e.flush("s1", Options{}); r.Status != Sent {
				t.Fatalf("the next flush: %+v", r)
			}
			e.leaked(from)
		})
	}
}

// A resync that waits (the session is still open) keeps the removed
// directory's records out in the cursor it saves: the flush that sends
// them, once settled, reads no transcript's start and has no other way to
// know.
func TestARemovedDirectorysRecordsStayOutAfterTheResyncWaits(t *testing.T) {
	e, wt := excludedWorktreeSession(t)
	snap := e.hs.backup()
	e.clock = clockAt(9, 10)
	expect(t, e.flush("s1", Options{Force: true}), Sent, 2, 1)
	e.removeWorktrees(wt)
	e.restoredTo(snap, clockAt(9, 5), clockAt(9, 20))
	e.recordIn(filepath.Join(filepath.Dir(wt), "alpha"), "s1", "u3", "user", 15, "alpha later")
	from := len(e.hs.retains)
	if r := e.flush("s1", Options{}); r.Status != Waiting || len(e.hs.retains) != from {
		t.Fatalf("the resync of an open session: %+v, %d sent", r, len(e.hs.retains)-from)
	}
	e.clock = clockAt(11, 0)
	if r := e.flush("s1", Options{}); r.Status != Sent {
		t.Fatalf("once settled: %+v", r)
	}
	e.leaked(from)
	if !e.sentText(from, "alpha one") || !e.sentText(from, "alpha later") {
		t.Error("the session's other turns did not go")
	}
}

// removedWorktreeSession: repository alpha with a linked worktree
// alpha-fix (beside it); session s1 works in alpha, in the worktree, then
// in alpha again, and goes out whole; the worktree is then removed.
// snap is the empty server before that send.
func removedWorktreeSession(t *testing.T) (e *env, snap snapshot) {
	e = newEnv(t)
	e.attributed()
	alpha := e.ownRepo("alpha", "")
	wt := filepath.Join(filepath.Dir(alpha), "alpha-fix")
	addWorktree(t, alpha, wt)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	e.recordIn(wt, "s1", "u2", "user", 1, "fix the export in the worktree")
	e.recordIn(wt, "s1", "a2", "assistant", 2, "fixed the CSV quoting")
	e.recordIn(alpha, "s1", "u3", "user", 3, "merged it")
	snap = e.hs.backup()
	expect(t, e.flush("s1", Options{}), Sent, 4, 1)
	e.removeWorktrees(wt)
	return e, snap
}

// The turns of a removed worktree this PC sent before go again as before
// when a restore lost them: the restore's .dropped mark proves it, with
// no record of the turns left. Nothing is named.
func TestAResyncSendsARemovedWorktreesTurnsThisPCSent(t *testing.T) {
	e, snap := removedWorktreeSession(t)
	e.loseTurns()
	e.restoredTo(snap, clockAt(11, 30), clockAt(12, 30))
	from := len(e.hs.retains)
	if r := e.flush("s1", Options{}); r.Status != Sent || r.Records != 4 {
		t.Fatalf("the resync: %+v", r)
	}
	if !e.sentText(from, "CSV quoting") || !e.sentText(from, "fix the export") {
		t.Error("the worktree's turns did not go again")
	}
	if e.heldNamed() {
		t.Error("the session is named as held")
	}
}

// Proven sent, a removed worktree's turns stay out when the project
// today's rules file them under is kept out of memory today, with no
// record of the project their turns were filed under to say more.
func TestAResyncKeepsOutTurnsWhoseProjectTodayIsKeptOut(t *testing.T) {
	e, snap := removedWorktreeSession(t)
	e.loseTurns()
	e.restoredTo(snap, clockAt(11, 30), clockAt(12, 30))
	file := filepath.Join(e.dir, "s1.jsonl")
	recs, _, err := readConversation(e.f.harnessFor(file), file)
	if err != nil {
		t.Fatal(err)
	}
	today := e.f.attribute("s1", recs, attr{})[recs[1].End].project
	e.f.namesOut = map[string]nameOut{today: {out: true, own: true, why: "excluded"}}
	from := len(e.hs.retains)
	if r := e.flush("s1", Options{}); r.Status != Sent {
		t.Fatalf("the resync: %+v", r)
	}
	if e.sentText(from, "CSV quoting") || e.sentText(from, "fix the export") || e.heldNamed() {
		t.Errorf("project %s kept out today: sent %+v, named %v", today, e.hs.retains[from:], e.heldNamed())
	}
}

// A name is all that is left of a removed worktree's project. When what is
// kept out under it is another checkout's, which may be a namesake's, or
// cannot be told, turns this PC sent before are neither sent nor dropped
// for good: they wait, the session named for doctor, a re-send is refused
// with nothing deleted, and once the doubt is gone one sends them.
func TestAResyncHoldsARemovedWorktreeInDoubtOfItsName(t *testing.T) {
	namesake := func(t *testing.T, e *env, conf string) string {
		dir := filepath.Join(e.f.Resolver.Home(), "elsewhere", "alpha")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".backsight.toml"), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		e.launched("s9", mainLedger{Launch: dir, Project: "alpha"})
		return dir
	}
	for name, c := range map[string]struct {
		doubt, lift func(t *testing.T, e *env)
		free        bool
		held        string // a plain re-send's refusal, else HeldKeptOutToday
	}{
		"a namesake opted out": {
			doubt: func(t *testing.T, e *env) { namesake(t, e, "retain = false\n") },
			lift:  func(t *testing.T, e *env) { namesake(t, e, "") }},
		"a namesake under an excluded parent": {
			doubt: func(t *testing.T, e *env) { e.f.Exclude = []string{filepath.Dir(namesake(t, e, ""))} },
			lift:  func(_ *testing.T, e *env) { e.f.Exclude = nil }},
		"a namesake whose file cannot be read": {
			doubt: func(t *testing.T, e *env) { namesake(t, e, "retain = \n") },
			lift:  func(t *testing.T, e *env) { namesake(t, e, "") }},
		"no record to list": {
			doubt: func(t *testing.T, e *env) {
				dir := e.f.Attribution.Dir
				if err := cmp.Or(os.Rename(dir, dir+".aside"), os.WriteFile(dir, []byte("x"), 0o600)); err != nil {
					t.Fatal(err)
				}
			},
			lift: func(t *testing.T, e *env) {
				dir := e.f.Attribution.Dir
				if err := cmp.Or(os.Remove(dir), os.Rename(dir+".aside", dir)); err != nil {
					t.Fatal(err)
				}
			},
			held: HeldGone},
		"a namesake nothing keeps out": {
			doubt: func(t *testing.T, e *env) { namesake(t, e, "") }, free: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, snap := removedWorktreeSession(t)
			c.doubt(t, e)
			e.restoredTo(snap, clockAt(11, 30), clockAt(12, 30))
			from := len(e.hs.retains)
			r := e.flush("s1", Options{})
			if !e.sentText(from, "alpha one") {
				t.Fatalf("the session's other turns did not go: %+v", r)
			}
			if went := e.sentText(from, "CSV quoting"); went != c.free || e.heldNamed() == c.free {
				t.Fatalf("the worktree's turns sent: %v, the session named: %v", went, e.heldNamed())
			}
			if c.free {
				return
			}
			for _, release := range []map[string]bool{nil, {"s1": true}} {
				want := HeldKeptOutToday
				if release == nil {
					want = cmp.Or(c.held, want)
				}
				e.f.Release, e.f.namesOut = release, nil
				p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
				if len(p.Resends) != 0 || len(p.Held) != 1 || !strings.HasPrefix(p.Held[0].Reason, want) {
					t.Errorf("a re-send, released %v: %+v", release != nil, p)
				}
			}
			c.lift(t, e)
			e.f.Release, e.f.namesOut = nil, nil // a later process
			p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
			if len(p.Resends) != 1 {
				t.Fatalf("a re-send once lifted: %+v", p)
			}
			if err := e.f.ApplyResendNamed(context.Background(), p.Resends[0]); err != nil {
				t.Fatal(err)
			}
			if from = len(e.hs.retains); !strings.Contains(e.flushAgain()["alpha"], "CSV quoting") {
				t.Errorf("once lifted: %+v", e.hs.retains[from:])
			}
		})
	}
}

// The same for turns no send proves, which this PC's record files as
// today's rules do: held in doubt, they are not taken later for turns kept
// out when they ran, which nothing sends again.
func TestTurnsHeldInDoubtAreNotTakenForKeptOut(t *testing.T) {
	e := removedWorktreeSessionNotSent(t, false)
	e.loseCursors()
	delete(e.hs.docs, "conversation:s1")
	if err := e.f.Index.Add(heldKey(e.f.Bank, "s1", "")); err != nil { // handled before
		t.Fatal(err)
	}
	e.f.namesOut = map[string]nameOut{"alpha": {out: true, why: "a namesake is excluded"}}
	from := len(e.hs.retains)
	e.clock = clockAt(12, 0)
	if r := e.flush("s1", Options{}); e.sentText(from, "CSV quoting") || !e.heldNamed() {
		t.Fatalf("in doubt: %+v, sent %+v, named %v", r, e.hs.retains[from:], e.heldNamed())
	}
	e.f.namesOut = nil
	p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 0)}, nil)
	if len(p.Resends) != 1 {
		t.Fatalf("a re-send once lifted: %+v", p)
	}
	if err := e.f.ApplyResendNamed(context.Background(), p.Resends[0]); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.flushAgain()["alpha"], "CSV quoting") {
		t.Errorf("once lifted: %+v", e.hs.retains[from:])
	}
}

// The transverse pool is not kept out by its name, whatever directory of
// it is excluded: its directories are judged by their path.
func TestTheTransversePoolIsNotKeptOutByName(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	pool, other := e.ownRepo("pool", ""), e.ownRepo("other", "")
	e.f.Exclude, e.f.Attribution.Transverse = []string{pool, other}, []string{"pool"}
	if e.f.nameKeptOut("pool").out || !e.f.nameKeptOut("other").out {
		t.Errorf("pool %+v, other %+v", e.f.nameKeptOut("pool"), e.f.nameKeptOut("other"))
	}
}

// A removed worktree's turns this PC sent before stay out when their
// repository is kept out of memory today: its turns were filed under it,
// though today's rules would file them under the session's other project.
func TestAResyncKeepsOutARemovedWorktreeOfARepositoryExcludedSince(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
	wt := filepath.Join(filepath.Dir(beta), "beta-fix")
	addWorktree(t, beta, wt)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	e.recordIn(wt, "s1", "u2", "user", 1, "beta work in its worktree")
	e.recordIn(wt, "s1", "a2", "assistant", 2, "beta answer")
	snap := e.hs.backup()
	expect(t, e.flush("s1", Options{}), Sent, 3, 1)
	e.removeWorktrees(wt)
	e.f.Exclude = []string{beta}
	e.restoredTo(snap, clockAt(11, 30), clockAt(12, 30))
	from := len(e.hs.retains)
	r := e.flush("s1", Options{})
	if r.Status != Sent {
		t.Fatalf("the resync: %+v", r)
	}
	if e.sentText(from, "beta") || !e.sentText(from, "alpha one") {
		t.Errorf("sent again: %+v", e.hs.retains[from:])
	}
	if e.heldNamed() {
		t.Error("a session kept out by today's settings is named as held")
	}
}

// The same, when the resync waits (a later turn is still open): the
// cursor it saves keeps the worktree's records out, so the flush that
// sends the rest once settled does not send them.
func TestAWaitingResyncKeepsOutARemovedWorktreeOfARepositoryExcludedSince(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
	wt := filepath.Join(filepath.Dir(beta), "beta-fix")
	addWorktree(t, beta, wt)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	e.recordIn(wt, "s1", "u2", "user", 1, "BETAWORK in its worktree")
	e.recordIn(wt, "s1", "a2", "assistant", 2, "BETAANSWER")
	snap := e.hs.backup()
	e.clock = clockAt(9, 10)
	expect(t, e.flush("s1", Options{Force: true}), Sent, 3, 1)
	e.removeWorktrees(wt)
	e.f.Exclude = []string{beta}
	e.restoredTo(snap, clockAt(9, 5), clockAt(9, 20))
	e.recordIn(alpha, "s1", "u3", "user", 15, "alpha later")
	from := len(e.hs.retains)
	if r := e.flush("s1", Options{}); r.Status != Waiting {
		t.Fatalf("the resync: %+v", r)
	}
	e.clock = clockAt(11, 0)
	if r := e.flush("s1", Options{}); r.Status != Sent {
		t.Fatalf("the settled flush: %+v", r)
	}
	if e.sentText(from, "BETA") || !e.sentText(from, "alpha later") {
		t.Errorf("sent: %+v", e.hs.retains[from:])
	}
	if e.heldNamed() {
		t.Error("a session kept out by today's settings is named as held")
	}
}

// Without a sent index to prove anything, a removed worktree's records go
// out when this PC's record of the session's turns filed them as today's
// rules would, recorded while the worktree existed; a turn recorded once
// it was gone proves nothing, and its records are held.
func TestARemovedWorktreesRecordsGoWhenTheirTurnsWereFiled(t *testing.T) {
	for name, goneFirst := range map[string]bool{"recorded while it existed": false, "recorded once gone": true} {
		t.Run(name, func(t *testing.T) {
			e := removedWorktreeSessionNotSent(t, goneFirst)
			file := filepath.Join(e.dir, "s1.jsonl")
			recs, _, err := readConversation(e.f.harnessFor(file), file)
			if err != nil {
				t.Fatal(err)
			}
			attrs := e.f.attribute("s1", recs, attr{})
			held := e.f.keepGoneOut("s1", recs, attrs, func() bool { return true }).held
			var out []string
			for _, r := range recs {
				if attrs[r.End].out {
					out = append(out, r.UUID)
				}
			}
			switch {
			case !goneFirst && (len(held) != 0 || len(out) != 0):
				t.Errorf("filed turns held: %v, out %v", held, out)
			case goneFirst && (len(held) != 2 || !reflect.DeepEqual(out, []string{"u2", "a2"})):
				t.Errorf("held %v, out %v; want the worktree's two records", held, out)
			}
		})
	}
}

// removedWorktreeSessionNotSent: a session that worked in alpha, in its
// linked worktree, then in alpha again, recorded in this PC's record of
// the session's turns by a forced flush, its sent index then emptied; the
// worktree removed after that flush (or, goneFirst, before it).
func removedWorktreeSessionNotSent(t *testing.T, goneFirst bool) *env {
	e := newEnv(t)
	e.attributed()
	alpha := e.ownRepo("alpha", "")
	wt := filepath.Join(filepath.Dir(alpha), "alpha-fix")
	addWorktree(t, alpha, wt)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	e.recordIn(wt, "s1", "u2", "user", 1, "fix the export in the worktree")
	e.recordIn(wt, "s1", "a2", "assistant", 2, "fixed the CSV quoting")
	e.recordIn(alpha, "s1", "u3", "user", 3, "merged it")
	if goneFirst {
		e.removeWorktrees(wt)
	}
	e.flush("s1", Options{Force: true})
	if !goneFirst {
		e.removeWorktrees(wt)
	}
	if err := os.RemoveAll(e.f.Dirs.SentIndexDir()); err != nil {
		t.Fatal(err)
	}
	idx, err := LoadSentIndex(e.f.Dirs.SentIndexDir())
	if err != nil {
		t.Fatal(err)
	}
	e.f.Index = idx
	return e
}

// A live directory is judged as before: an excluded repository's turns in
// its checkout stay out at a resync, the others go (also those nothing
// but today's rules vouch for: a first send the server refused), and
// nothing is named.
func TestAResyncOfLiveDirectoriesIsUnchanged(t *testing.T) {
	cases := map[string]func(t *testing.T, e *env){
		"a restore": func(t *testing.T, e *env) {
			snap := e.hs.backup()
			expect(t, e.flush("s1", Options{}), Sent, 2, 2)
			e.restoredTo(snap, clockAt(11, 30), clockAt(12, 30))
		},
		"a quarantine release": func(t *testing.T, e *env) {
			e.hs.status = 422
			if r := e.flush("s1", Options{}); r.Status != Quarantined {
				t.Fatalf("%+v", r)
			}
			e.hs.status = 0
			if _, err := ReleaseQuarantine(e.f.Dirs.CursorsDir(), "s1"); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, lose := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.attributed()
			alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
			e.f.Exclude = []string{beta}
			e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
			e.recordIn(beta, "s1", "u2", "user", 1, "the secret beta work")
			e.recordIn(alpha, "s1", "u3", "user", 2, "alpha again")
			lose(t, e)
			from := len(e.hs.retains)
			if r := e.flush("s1", Options{}); r.Status != Sent || r.Records != 2 {
				t.Fatalf("the resync: %+v", r)
			}
			e.leaked(from)
			if !e.sentText(from, "alpha one") || !e.sentText(from, "alpha again") {
				t.Errorf("sent again: %+v", e.hs.retains[from:])
			}
			if e.heldNamed() {
				t.Error("a session of live directories is named as held")
			}
		})
	}
}

// A backfill of a session this PC never handled judges a removed directory
// by its path: no run could have seen it, and the cursor live retain left
// when it set the session aside says nothing was sent or kept out.
func TestABackfillIsNotHeldForARemovedDirectory(t *testing.T) {
	e := newEnv(t) // no record of the turns: nothing else would prove them
	e.f.RetainSince = clockAt(10, 0)
	alpha := e.ownRepo("alpha", "")
	wt := filepath.Join(filepath.Dir(alpha), "alpha-fix")
	addWorktree(t, alpha, wt)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	e.recordIn(wt, "s1", "u2", "user", 1, "fix the export in the worktree")
	e.clock = clockAt(11, 0)
	if r := e.flush("s1", Options{}); r.Status != Backfill {
		t.Fatalf("live retain: %+v", r)
	}
	e.removeWorktrees(wt)
	if r := e.flush("s1", Options{IgnoreSince: true}); r.Status != Sent || r.Records != 2 {
		t.Fatalf("the backfill: %+v", r)
	}
	if e.heldNamed() {
		t.Error("a backfill is named as held")
	}
}

// The record of the sessions held is written under its lock: one that
// cannot be read is an error, never rebuilt empty; and a session is
// forgotten once dismissed, released or sent again.
func TestGoneHeldRecordIsNeverRebuiltEmpty(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	for _, sid := range []string{"s1", "s2"} {
		if err := RecordGoneHeld(dir, sid, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := ForgetGoneHeld(dir, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	if m, _ := GoneHeld(dir); len(m) != 1 || m["s2"].IsZero() {
		t.Errorf("after forgetting s1: %v", m)
	}
	if err := os.WriteFile(goneHeldFile(dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RecordGoneHeld(dir, "s3", at); err == nil {
		t.Error("an unreadable record was rebuilt")
	}
	if raw, _ := os.ReadFile(goneHeldFile(dir)); string(raw) != "{not json" {
		t.Errorf("the unreadable record was overwritten: %q", raw)
	}
}

// The record of the sessions held reads absent as none, and keeps the
// latest time per session.
func TestGoneHeldRecord(t *testing.T) {
	dir := t.TempDir()
	if m, err := GoneHeld(dir); err != nil || len(m) != 0 {
		t.Fatalf("%v %v", m, err)
	}
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.FixedZone("x", 3600))
	for _, when := range []time.Time{at.Add(-time.Hour), at} {
		if err := RecordGoneHeld(dir, "s1", when); err != nil {
			t.Fatal(err)
		}
	}
	if m, err := GoneHeld(dir); err != nil || len(m) != 1 || !m["s1"].Equal(at) || m["s1"].Location() != time.UTC {
		t.Errorf("%v %v", m, err)
	}
}

// A restore rebuilds a lost subagent report from its transcript by
// today's rules: one written in a directory removed since goes only when
// this PC decided its project when it was queued or sent (the hook
// stores a decision only for a report it keeps) and that project is not
// kept out today. Without that decision it is not rebuilt.
func TestARestoreRebuildsNoReportOfARemovedDirectoryWithoutProof(t *testing.T) {
	for name, c := range map[string]struct {
		repo             string
		excluded, decide bool
		remove           bool
		queued           bool
	}{
		"an excluded repository's worktree, there":          {"beta", true, false, false, false},
		"an excluded repository's worktree, removed":        {"beta", true, false, true, false},
		"a worktree removed, its report decided":            {"alpha", false, true, true, true},
		"a worktree removed, its report never decided":      {"alpha", false, false, true, false},
		"a worktree removed, its repository excluded since": {"alpha", true, true, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := restoredEnv(t)
			e.attributed()
			repo := e.ownRepo(c.repo, "")
			wt := filepath.Join(filepath.Dir(repo), c.repo+"-wt")
			addWorktree(t, repo, wt)
			saved := e.cwd
			e.cwd = wt
			e.subagent("s2", "ag1", "Explore", "SECRETWORK findings: "+strings.Repeat("the numbers are in the deck ", 20))
			e.cwd = saved
			if c.decide {
				agent := filepath.Join(e.dir, "s2", "subagents", "agent-ag1.jsonl")
				if _, err := e.f.Attribution.Subagent("s2", "ag1", filepath.Join(e.dir, "s2.jsonl"), agent, c.repo, "SECRETWORK", clockAt(12, 50)); err != nil {
					t.Fatal(err)
				}
			}
			if c.excluded {
				e.f.Exclude = []string{repo}
			}
			if c.remove {
				e.removeWorktrees(wt)
			}
			if _, err := e.f.Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			notes, err := NotesOutbox(e.f.Dirs).read()
			if err != nil {
				t.Fatal(err)
			}
			queued := slices.ContainsFunc(notes, func(n Note) bool { return strings.Contains(n.Content, "SECRETWORK") })
			if queued != c.queued {
				t.Errorf("queued %v, want %v", queued, c.queued)
			}
			// never as a session to send again: it would not bring it back
			if e.namedHeld("s2") {
				t.Error("the session is named as holding turns back")
			}
		})
	}
}

// connectAside moves this PC's cursors and sent index aside as connect
// does for another server (ConnectDir/<time>), and empties the server.
// cursors false: the cursors are gone (only the index was kept). meta:
// meta.json names the bank, as connect writes it since the resync guard.
func (e *env) connectAside(cursors, meta bool) {
	e.t.Helper()
	keep := filepath.Join(e.f.Dirs.ConnectDir(), "20261210T090000Z")
	if err := os.MkdirAll(keep, 0o700); err != nil {
		e.t.Fatal(err)
	}
	for _, d := range []string{e.f.Dirs.CursorsDir(), e.f.Dirs.SentIndexDir()} {
		if err := os.Rename(d, filepath.Join(keep, filepath.Base(d))); err != nil {
			e.t.Fatal(err)
		}
	}
	if meta {
		if err := os.WriteFile(filepath.Join(keep, "meta.json"), []byte(`{"bank":"`+e.f.Bank+`"}`), 0o600); err != nil {
			e.t.Fatal(err)
		}
	}
	if !cursors {
		if err := os.RemoveAll(filepath.Join(keep, filepath.Base(e.f.Dirs.CursorsDir()))); err != nil {
			e.t.Fatal(err)
		}
	}
	idx, err := LoadSentIndex(e.f.Dirs.SentIndexDir())
	if err != nil {
		e.t.Fatal(err)
	}
	e.f.Index, e.f.moved, e.f.RetainSince = idx, nil, e.clock // live retain starts over
	e.hs.docs, e.hs.seenOps = map[string]map[string]string{}, nil
}

// connect starts this PC's sends over for another server: a session it
// sent to the earlier one is sent again whole, by today's rules, except
// a removed directory's records, which go only as the earlier server's
// sent index says. Kept out there (a bare uuid alone): out, without a
// word. Sent there (a session key): sent.
func TestAConnectKeepsARemovedDirectorysRecordsAsTheEarlierServerDid(t *testing.T) {
	t.Run("kept out there", func(t *testing.T) {
		e, wt := excludedWorktreeSession(t)
		expect(t, e.flush("s1", Options{}), Sent, 2, 1)
		e.removeWorktrees(wt)
		e.connectAside(false, true)
		from := len(e.hs.retains)
		if r := e.flush("s1", Options{IgnoreSince: true}); r.Status != Sent {
			t.Fatalf("%+v", r)
		}
		e.leaked(from)
		if !e.sentText(from, "alpha one") || e.heldNamed() {
			t.Errorf("the rest sent %v, named %v", e.sentText(from, "alpha one"), e.heldNamed())
		}
	})
	t.Run("sent there", func(t *testing.T) {
		e, _ := removedWorktreeSession(t)
		e.connectAside(false, true)
		from := len(e.hs.retains)
		if r := e.flush("s1", Options{IgnoreSince: true}); r.Status != Sent {
			t.Fatalf("%+v", r)
		}
		if !e.sentText(from, "CSV quoting") || e.heldNamed() {
			t.Errorf("sent %v, named %v", e.sentText(from, "CSV quoting"), e.heldNamed())
		}
	})
	t.Run("only its cursor kept", func(t *testing.T) {
		e, wt := excludedWorktreeSession(t)
		expect(t, e.flush("s1", Options{}), Sent, 2, 1)
		e.removeWorktrees(wt)
		e.connectAside(true, false)
		if err := os.RemoveAll(filepath.Join(e.f.Dirs.ConnectDir(), "20261210T090000Z", "sent-index")); err != nil {
			t.Fatal(err)
		}
		from := len(e.hs.retains)
		if r := e.flush("s1", Options{IgnoreSince: true}); r.Status != Sent {
			t.Fatalf("%+v", r)
		}
		e.leaked(from)
		if !e.heldNamed() {
			t.Error("a session handled for the earlier server, nothing to prove its records, is not named")
		}
	})
}

// pendingWorktreeHeld: repository alpha with a worktree alpha-fix; a turn
// in the worktree, never sent, is pending when the worktree is removed and
// the cursor lost: the resync holds it and names s1.
func pendingWorktreeHeld(t *testing.T) *env {
	e := newEnv(t)
	e.attributed()
	alpha := e.ownRepo("alpha", "")
	wt := filepath.Join(filepath.Dir(alpha), "alpha-fix")
	addWorktree(t, alpha, wt)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.recordIn(wt, "s1", "u2", "user", 1, "PENDINGWORK in the worktree")
	e.removeWorktrees(wt)
	e.loseCursors()
	from := len(e.hs.retains)
	if r := e.flush("s1", Options{}); e.sentText(from, "PENDINGWORK") || !e.heldNamed() {
		t.Fatalf("the resync did not hold the turn: %+v", r)
	}
	return e
}

// A held record goes only when the user releases it: --project files
// only what this PC sent before, which it never was; released, the
// session's re-send sends it under today's rules, and every later resync
// too.
func TestAHeldRecordGoesOnlyOnceReleased(t *testing.T) {
	e := pendingWorktreeHeld(t)
	if _, where := e.resendNamed("alpha"); strings.Contains(fmt.Sprint(where), "PENDINGWORK") {
		t.Fatalf("--project sent the held record: %v", where)
	}
	if p := e.release(); !reflect.DeepEqual(p.Resends[0].Release, []string{"u2"}) {
		t.Errorf("released %v, want the held record alone", p.Resends[0].Release)
	}
	if from := e.resendReleased(); !e.sentText(from, "PENDINGWORK") {
		t.Error("the released record did not go")
	}
}

// release plans the release of session s1's held records, as retain
// resend-failed --release-held does, and records the records it
// releases: the plan, one re-send.
func (e *env) release() FailedPlan {
	e.t.Helper()
	const sid = "s1"
	e.f.Release = map[string]bool{sid: true}
	p := e.planFailed(map[string]time.Time{sid: clockAt(12, 0)}, nil)
	e.f.Release = nil
	if len(p.Resends) != 1 || len(p.Held) != 0 {
		e.t.Fatalf("the plan of a release: %+v", p)
	}
	if err := RecordReleasedHeld(e.f.Dirs.State, sid, p.Resends[0].Release); err != nil {
		e.t.Fatal(err)
	}
	return p
}

// A release is refused while a held record's project is kept out of
// memory today: the plan holds the session, saying so.
func TestAReleaseIsRefusedForAProjectKeptOutToday(t *testing.T) {
	e := pendingWorktreeHeld(t)
	e.f.namesOut = map[string]nameOut{"alpha": {out: true, own: true, why: "excluded"}}
	e.f.Release = map[string]bool{"s1": true}
	p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 0)}, nil)
	e.f.Release = nil
	if len(p.Resends) != 0 || len(p.Held) != 1 || !strings.HasPrefix(p.Held[0].Reason, HeldKeptOutToday) {
		t.Errorf("%+v", p)
	}
}

// What a waiting resync kept out for a removed directory is not pending
// for the survey either: the append gate weighs the session's small
// append alone, not the large turns it keeps out, and holds it.
func TestTheSurveyKeepsARemovedDirectorysRecordsOut(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	alpha, beta := e.ownRepo("alpha", ""), e.ownRepo("beta", "")
	wt := filepath.Join(filepath.Dir(beta), "beta-fix")
	addWorktree(t, beta, wt)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	e.recordIn(alpha, "s1", "a1", "assistant", 1, "alpha answer")
	e.clock = clockAt(9, 5)
	expect(t, e.flush("s1", Options{Force: true}), Sent, 2, 1)
	snap := e.hs.backup()
	e.recordIn(wt, "s1", "u2", "user", 2, "BETAWORK "+strings.Repeat("in its worktree ", 2500))
	e.clock = clockAt(9, 10)
	expect(t, e.flush("s1", Options{Force: true}), Sent, 1, 1) // beta's document
	e.removeWorktrees(wt)
	e.f.Exclude = []string{beta}
	e.restoredTo(snap, clockAt(9, 7), clockAt(9, 20))
	e.recordIn(alpha, "s1", "u3", "user", 15, "alpha later")
	if r := e.flush("s1", Options{}); r.Status != Waiting {
		t.Fatalf("the resync: %+v", r)
	}
	// the gate knows when the document was last written to
	cur, ok, err := LoadCursor(e.f.Dirs.CursorsDir(), "s1")
	if err != nil || !ok || len(cur.GoneOut) == 0 {
		t.Fatalf("the cursor: %+v %v %v", cur, ok, err)
	}
	cur.SentAt = clockAt(10, 30)
	if err := SaveCursor(e.f.Dirs.CursorsDir(), "s1", cur); err != nil {
		t.Fatal(err)
	}
	e.f.Append = AppendGate{MinChars: 30_000, MaxWait: 6 * time.Hour}
	e.clock = clockAt(11, 0)
	ws := e.f.Waiting([]string{filepath.Join(e.dir, "s1.jsonl")})
	if len(ws) != 1 || ws[0].Reason != WaitAppend {
		t.Errorf("%+v", ws)
	}
}

// resendReleased applies the release of s1's held records (release) and
// flushes: the index in e.hs.retains its sends start at.
func (e *env) resendReleased() int {
	e.t.Helper()
	p := e.release()
	if err := e.f.ApplyResendNamed(context.Background(), p.Resends[0]); err != nil {
		e.t.Fatal(err)
	}
	from := len(e.hs.retains)
	e.flushAgain()
	return from
}

// loseTurns removes this PC's record of the sessions' turns: only its
// sends then prove anything.
func (e *env) loseTurns() {
	e.t.Helper()
	if err := os.RemoveAll(e.f.Attribution.Dir); err != nil {
		e.t.Fatal(err)
	}
}

// restoredTo restores the server to snap, taken at backup, at at, and has
// this PC reconcile with it.
func (e *env) restoredTo(snap snapshot, backup, at time.Time) {
	e.t.Helper()
	e.hs.restore(snap, 1, backup, at)
	e.clock = at
	if _, err := e.f.Reconcile(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

// loseCursors removes every cursor.
func (e *env) loseCursors() {
	e.t.Helper()
	if err := os.RemoveAll(e.f.Dirs.CursorsDir()); err != nil {
		e.t.Fatal(err)
	}
}

// What this PC kept out when it ran (a bare uuid in the index, nothing
// more) is never held for the user to release: a release finds nothing
// held, and one that sends the session again whole (a failure names it
// too) leaves it out, also once a resync that waited carried it in its
// cursor's gone_out.
func TestAReleaseNeverSendsWhatWasKeptOutWhenItRan(t *testing.T) {
	for _, waits := range []bool{false, true} {
		t.Run(fmt.Sprintf("the resync waits %v", waits), func(t *testing.T) {
			e, wt := excludedWorktreeSession(t)
			snap := e.hs.backup()
			if waits {
				e.clock = clockAt(9, 10)
			}
			expect(t, e.flush("s1", Options{Force: waits}), Sent, 2, 1)
			e.removeWorktrees(wt)
			if !waits {
				e.loseCursors()
			} else {
				// a restore to before the session
				e.restoredTo(snap, clockAt(9, 5), clockAt(9, 20))
				e.recordIn(filepath.Join(filepath.Dir(wt), "alpha"), "s1", "u3", "user", 15, "alpha later")
				if r := e.flush("s1", Options{}); r.Status != Waiting {
					t.Fatalf("the resync: %+v", r)
				}
				e.clock = clockAt(11, 0)
			}
			e.flush("s1", Options{})
			if e.heldNamed() {
				t.Error("named as held")
			}
			e.f.Release = map[string]bool{"s1": true}
			if p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 0)}, nil); len(p.Resends) != 0 || len(p.Held) != 1 || p.Held[0].Reason != HeldNoneHeld {
				t.Errorf("a release with nothing held: %+v", p)
			}
			e.f.Release = nil
			e.loseCursors()
			e.f.Failed = map[string]time.Time{"s1": clockAt(11, 0)}
			from := e.resendReleased()
			e.leaked(from)
			if !e.sentText(from, "alpha one") {
				t.Error("the session's other turns did not go again")
			}
		})
	}
}

// A release covers the records held when it was made: those of another
// removed worktree, held later, wait for their own.
func TestAReleaseCoversOnlyTheRecordsHeldThen(t *testing.T) {
	e := pendingWorktreeHeld(t)
	if from := e.resendReleased(); !e.sentText(from, "PENDINGWORK") {
		t.Fatal("the released record did not go")
	}
	if err := ForgetGoneHeld(e.f.Dirs.State, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	beta := e.ownRepo("beta", "")
	e.f.Exclude = []string{beta}
	wt := filepath.Join(filepath.Dir(beta), "beta-secret")
	addWorktree(t, beta, wt)
	e.recordIn(wt, "s1", "u9", "user", 100, "the secret beta work")
	e.removeWorktrees(wt)
	e.loseCursors()
	from := len(e.hs.retains)
	e.clock = clockAt(15, 0)
	e.flush("s1", Options{})
	e.leaked(from)
	if !e.heldNamed() {
		t.Error("the record held later does not name the session")
	}
}

// A released record that opens the session is in the fork guard's leading
// run (bare uuids without session key): it goes all the same.
func TestAReleasedRecordThatOpensTheSessionGoes(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	alpha := e.ownRepo("alpha", "")
	wt := filepath.Join(filepath.Dir(alpha), "alpha-fix")
	addWorktree(t, alpha, wt)
	e.recordIn(wt, "s1", "u1", "user", 0, "OPENINGWORK in the worktree")
	e.recordIn(alpha, "s1", "u2", "user", 1, "alpha then")
	e.removeWorktrees(wt)
	// an older build's cursor: the session was handled, and resyncs
	if err := SaveCursor(e.f.Dirs.CursorsDir(), "s1", Cursor{Transcript: filepath.Join(e.dir, "s1.jsonl"), Bank: e.f.Bank}); err != nil {
		t.Fatal(err)
	}
	if r := e.flush("s1", Options{}); e.sentText(0, "OPENINGWORK") || !e.heldNamed() {
		t.Fatalf("the resync did not hold the turn: %+v", r)
	}
	if from := e.resendReleased(); !e.sentText(from, "OPENINGWORK") {
		t.Error("the released record did not go")
	}
}

// connect to a server whose bank has another name: what the sent index
// moved aside says is read under the bank it was written for, as meta.json
// or the moved cursors name it. Neither there, its bare uuids prove
// nothing: the records are held and the session named.
func TestAConnectToAnotherBankReadsTheEarlierIndexUnderItsOwn(t *testing.T) {
	for name, c := range map[string]struct{ cursors, meta, known bool }{
		"meta.json names it":    {false, true, true},
		"the cursors name it":   {true, false, true},
		"nothing names it":      {false, false, false},
		"both, the cursors too": {true, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := removedWorktreeSession(t)
			e.loseTurns()
			e.connectAside(c.cursors, c.meta)
			e.f.Bank = "other-bank"
			from := len(e.hs.retains)
			e.flush("s1", Options{IgnoreSince: true})
			if sent := e.sentText(from, "CSV quoting"); sent != c.known || e.heldNamed() == c.known {
				t.Errorf("sent there: sent %v, named %v, the bank known %v", sent, e.heldNamed(), c.known)
			}

			e, wt := excludedWorktreeSession(t)
			expect(t, e.flush("s1", Options{}), Sent, 2, 1)
			e.removeWorktrees(wt)
			e.connectAside(c.cursors, c.meta)
			e.f.Bank = "other-bank"
			from = len(e.hs.retains)
			e.flush("s1", Options{IgnoreSince: true})
			e.leaked(from)
			if e.heldNamed() == c.known {
				t.Errorf("kept out there: named %v, the bank known %v", e.heldNamed(), c.known)
			}
		})
	}
}

// Held for the earlier server is not kept out when it ran: after connect
// the record is held again, named, and the user can release it.
func TestARecordHeldForTheEarlierServerStaysReleasable(t *testing.T) {
	e := pendingWorktreeHeld(t)
	if err := ForgetGoneHeld(e.f.Dirs.State, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	e.connectAside(false, true)
	from := len(e.hs.retains)
	e.flush("s1", Options{IgnoreSince: true})
	if e.sentText(from, "PENDINGWORK") || !e.heldNamed() {
		t.Fatalf("sent %v, named %v", e.sentText(from, "PENDINGWORK"), e.heldNamed())
	}
	if from := e.resendReleased(); !e.sentText(from, "PENDINGWORK") {
		t.Error("the released record did not go")
	}
}

// A bare uuid of the sent index after the fork guard's leading run (a
// record kept out, never sent) shows the session handled; the leading run
// alone does not.
func TestHandledBeforeSkipsTheForkGuardsLeadingRun(t *testing.T) {
	recs := []transcript.Record{{UUID: "p1"}, {UUID: "p2"}, {UUID: "own1"}, {UUID: "own2"}}
	for name, c := range map[string]struct {
		bare []string
		want bool
	}{
		"none":            {nil, false},
		"the leading run": {[]string{"p1", "p2"}, false},
		"after the run":   {[]string{"p1", "own2"}, true},
		"after a gap":     {[]string{"own1"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			if err := e.f.Index.Add(c.bare...); err != nil {
				t.Fatal(err)
			}
			if got := e.f.handledBefore("s9", recs); got != c.want {
				t.Errorf("handled %v, want %v", got, c.want)
			}
		})
	}
}

// What this PC kept out when it ran is not sent by naming its removed
// directory's project, nor by a release made after that (of a session a
// failure names too: sent again whole).
func TestNamingAProjectMakesNothingKeptOutReleasable(t *testing.T) {
	e, wt := excludedWorktreeSession(t)
	expect(t, e.flush("s1", Options{}), Sent, 2, 1)
	e.removeWorktrees(wt)
	from := len(e.hs.retains)
	e.resendNamed("alpha")
	e.leaked(from)
	e.f.Failed = map[string]time.Time{"s1": clockAt(11, 0)}
	from = e.resendReleased()
	e.leaked(from)
	if !e.sentText(from, "alpha one") {
		t.Error("the session's other turns did not go again")
	}
}

// A directory that cannot be looked at (a name too long for the file
// system stands for any error but "does not exist") is not a removed one:
// its turn stays out by today's rules, is neither filed nor held, and a
// re-send, which deletes the session's documents first, sends the
// session's other turns again at once.
func TestADirectoryThatCannotBeLookedAtStopsNoResend(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	alpha := e.ownRepo("alpha", "")
	bad := filepath.Join(alpha, strings.Repeat("x", 300))
	// Windows says the same of the name, but that nothing exists under it:
	// not how it answers for a directory it denies.
	for _, p := range []string{bad, filepath.Join(bad, ".backsight.toml")} {
		if _, err := os.Stat(p); err == nil || os.IsNotExist(err) {
			t.Skip("this system looks at it")
		}
	}
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	if goneDir(bad) {
		t.Error("judged removed")
	}
	e.recordIn(bad, "s1", "u2", "user", 1, "somewhere odd")
	e.recordIn(alpha, "s1", "u3", "user", 2, "alpha two")
	if r := e.flush("s1", Options{}); r.Status != Sent {
		t.Fatalf("%+v", r)
	}
	if p := e.f.Attribution.filedTurns("s1")["u2"]; p != "" {
		t.Errorf("its turn is recorded as filed under %s", p)
	}
	p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
	if len(p.Resends) != 1 {
		t.Fatalf("%+v", p)
	}
	if err := e.f.ApplyResendNamed(context.Background(), p.Resends[0]); err != nil {
		t.Fatal(err)
	}
	from := len(e.hs.retains)
	e.clock = clockAt(13, 0)
	if r := e.flush("s1", Options{}); r.Status != Sent {
		t.Errorf("the re-send: %+v", r)
	}
	if !e.sentText(from, "alpha one") || !e.sentText(from, "alpha two") || e.sentText(0, "somewhere odd") || e.heldNamed() {
		t.Errorf("sent again: %+v, named %v", e.hs.retains[from:], e.heldNamed())
	}
}

// The bank changed before connect: the index moved aside holds keys of
// the bank meta.json names and of those the moved cursors name.
func TestAConnectReadsEveryBankOfTheEarlierIndex(t *testing.T) {
	e, _ := removedWorktreeSession(t)
	e.loseTurns()
	e.f.Bank = "second-bank"
	e.connectAside(true, true) // meta.json: second-bank; s1's cursor: the first
	e.f.Bank = "third-bank"
	from := len(e.hs.retains)
	e.flush("s1", Options{IgnoreSince: true})
	if !e.sentText(from, "CSV quoting") || e.heldNamed() {
		t.Errorf("sent %v, named %v", e.sentText(from, "CSV quoting"), e.heldNamed())
	}
}

// A restore, then connect before the next flush: the .dropped mark moves
// aside with the cursors, and still says which records were sent and that
// the session was handled.
func TestAConnectReadsTheDroppedMarkMovedAside(t *testing.T) {
	restoreThenConnect := func(e *env, snap snapshot) int {
		e.restoredTo(snap, clockAt(11, 30), clockAt(12, 30))
		e.connectAside(true, true)
		from := len(e.hs.retains)
		e.flush("s1", Options{IgnoreSince: true})
		return from
	}
	t.Run("kept out", func(t *testing.T) {
		e, wt := excludedWorktreeSession(t)
		snap := e.hs.backup()
		expect(t, e.flush("s1", Options{}), Sent, 2, 1)
		e.removeWorktrees(wt)
		from := restoreThenConnect(e, snap)
		e.leaked(from)
		if !e.sentText(from, "alpha one") {
			t.Error("the session's other turns did not go again")
		}
	})
	t.Run("sent", func(t *testing.T) {
		e, snap := removedWorktreeSession(t)
		e.loseTurns()
		if from := restoreThenConnect(e, snap); !e.sentText(from, "CSV quoting") || e.heldNamed() {
			t.Errorf("sent %v, named %v", e.sentText(from, "CSV quoting"), e.heldNamed())
		}
	})
}

// bank rename moved the server's bank from its earlier default name: a
// record held under that name is still one the user can release.
func TestARecordHeldBeforeTheBankRenameStaysReleasable(t *testing.T) {
	e := pendingWorktreeHeld(t)
	if e.f.Bank != config.LegacyBank {
		t.Fatalf("the fixture's bank is %s", e.f.Bank)
	}
	e.f.Bank = config.DefaultBank
	e.loseCursors()
	if from := e.resendReleased(); !e.sentText(from, "PENDINGWORK") {
		t.Error("the released record did not go")
	}
}

// A session whose every record was kept out holds only bare uuids in the
// sent index, as a fork's copies do: its handled key tells them apart once
// its cursor is lost, so a turn it never flushed is held, not judged as a
// first send. connect carries the key with the index moved aside, and bank
// rename leaves it under the bank's earlier name. A fork of that session
// is none of it: its own turn goes as a first send.
func TestALostCursorMakesNoForkOfASessionKeptOutWhole(t *testing.T) {
	for name, lose := range map[string]func(e *env){
		"here":             func(e *env) { e.loseCursors() },
		"moved aside":      func(e *env) { e.connectAside(false, true); e.f.Bank = "other-bank" },
		"the bank renamed": func(e *env) { e.loseCursors(); e.f.Bank = config.DefaultBank },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.attributed()
			beta := e.ownRepo("beta", "")
			e.f.Exclude = []string{beta}
			wt := filepath.Join(filepath.Dir(beta), "beta-secret")
			addWorktree(t, beta, wt)
			e.recordIn(wt, "s1", "u1", "user", 0, "the secret beta work")
			e.flush("s1", Options{})
			e.recordIn(wt, "s1", "u2", "user", 1, "more secret beta work")
			e.recordIn(wt, "s2", "u1", "user", 0, "the secret beta work")
			e.recordIn(e.ownRepo("alpha", ""), "s2", "u3", "user", 2, "FORKWORK in alpha")
			e.removeWorktrees(wt)
			lose(e)
			e.f.RetainSince = e.clock // a backfill: only the key holds its turn
			e.flush("s1", Options{IgnoreSince: true})
			e.leaked(0)
			if !e.heldNamed() {
				t.Error("the session is not named as held")
			}
			e.flush("s2", Options{IgnoreSince: true})
			e.leaked(0)
			if !e.sentText(0, "FORKWORK") || e.namedHeld("s2") {
				t.Errorf("the fork's own turn: sent %v, named %v", e.sentText(0, "FORKWORK"), e.namedHeld("s2"))
			}
		})
	}
}

// A restore that lost a session's sends leaves its .dropped mark: it alone
// shows the session handled, so a turn it never sent, in a worktree removed
// since, is held even in a backfill.
func TestADroppedMarkShowsTheSessionHandled(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	alpha := e.ownRepo("alpha", "")
	wt := filepath.Join(filepath.Dir(alpha), "alpha-fix")
	addWorktree(t, alpha, wt)
	snap := e.hs.backup()
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.recordIn(wt, "s1", "u2", "user", 1, "PENDINGWORK in the worktree")
	e.removeWorktrees(wt)
	e.restoredTo(snap, clockAt(11, 30), clockAt(12, 30))
	e.f.RetainSince = e.clock
	e.flush("s1", Options{IgnoreSince: true})
	if e.sentText(0, "PENDINGWORK") || !e.heldNamed() {
		t.Errorf("sent %v, named %v", e.sentText(0, "PENDINGWORK"), e.heldNamed())
	}
}
