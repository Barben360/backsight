package retain

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// neverSentHeld: session s1 worked in repository alpha (sent), in alpha's
// worktree wt, removed before its turn PENDINGWORK was sent, in directory
// vault, kept out then by its retain = false and allowed since, and in
// alpha again: the flush held wt's turn, kept vault's out and sent alpha's
// later turn.
func neverSentHeld(t *testing.T) *env {
	e := newEnv(t)
	e.attributed()
	alpha := e.ownRepo("alpha", "")
	vault := filepath.Join(filepath.Dir(alpha), "vault")
	if err := os.MkdirAll(vault, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConf(t, vault, "retain = false\n")
	wt := filepath.Join(filepath.Dir(alpha), "alpha-fix")
	addWorktree(t, alpha, wt)
	e.recordIn(alpha, "s1", "u1", "user", 1, "alpha one")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.recordIn(wt, "s1", "u2", "user", 2, "PENDINGWORK in the worktree")
	e.recordIn(vault, "s1", "u3", "user", 3, "VAULTWORK kept out")
	e.recordIn(alpha, "s1", "u4", "user", 4, "alpha later")
	e.removeWorktrees(wt)
	from := len(e.hs.retains)
	if r := e.flush("s1", Options{}); e.sentText(from, "PENDINGWORK") || e.sentText(from, "VAULTWORK") || !e.sentText(from, "alpha later") || !e.heldNamed() {
		t.Fatalf("the flush did not hold the turn alone: %+v", r)
	}
	// vault's records may go today: a resync of the session would send
	// them
	if err := os.Remove(filepath.Join(vault, ".backsight.toml")); err != nil {
		t.Fatal(err)
	}
	e.removeWorktrees()
	return e
}

// Releasing held turns this PC never sent deletes nothing on the server and
// sends those turns alone: not the turns sent before, nor one kept out when
// it ran that today's rules would let go. Once sent, nothing more goes.
func TestAReleaseOfTurnsNeverSentSendsThemAloneAndDeletesNothing(t *testing.T) {
	e := neverSentHeld(t)
	p := e.release()
	r := p.Resends[0]
	if !r.ReleaseOnly || len(r.Documents) != 0 || r.Records != 1 || r.Gone != 1 || !reflect.DeepEqual(r.Release, []string{"u2"}) || !reflect.DeepEqual(r.Projects, []string{"alpha"}) {
		t.Fatalf("the plan of a release of turns never sent: %+v", r)
	}
	if r.Estimate == (Estimate{}) || p.Cost != r.Estimate {
		t.Errorf("no cost for the turn released: %+v, in all %+v", r.Estimate, p.Cost)
	}
	if err := e.f.ApplyResendNamed(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	from := len(e.hs.retains)
	where := e.flushAgain()
	if len(e.hs.deleted) != 0 {
		t.Errorf("a release of turns never sent deleted %v", e.hs.deleted)
	}
	if !strings.Contains(where["alpha"], "PENDINGWORK") || len(e.hs.retains)-from != 1 {
		t.Errorf("the released turn did not go alone: %d part(s) %v", len(e.hs.retains)-from, where)
	}
	for _, text := range []string{"VAULTWORK", "alpha one", "alpha later"} {
		if e.sentText(from, text) {
			t.Errorf("the release sent %q", text)
		}
	}
	from = len(e.hs.retains)
	e.clock = e.clock.Add(time.Hour)
	if res := e.flush("s1", Options{}); len(e.hs.retains) != from {
		t.Errorf("sent again: %+v", res)
	}
	if c, ok, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1"); !ok || c.Release != nil {
		t.Errorf("the cursor still asks for the release's resync: %+v", c)
	}
	// This PC's record of its sends lost: the server's document holds the
	// released turn, which no resync sends again.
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
	from = len(e.hs.retains)
	e.clock = e.clock.Add(time.Hour)
	if res := e.flush("s1", Options{}); e.sentText(from, "PENDINGWORK") {
		t.Errorf("the released turn went again once the sent index was lost: %+v", res)
	}
}

// A session a failure names still goes whole, its documents deleted, the
// release included; one sent again whole since its failure, or dismissed
// since, is released alone.
func TestAReleaseOfAFailedSessionSendsItWhole(t *testing.T) {
	e := neverSentHeld(t)
	failed := clockAt(11, 0)
	e.f.Failed = map[string]time.Time{"s1": failed}
	if p := e.release(); p.Resends[0].ReleaseOnly || len(p.Resends[0].Documents) == 0 {
		t.Errorf("a failed session released alone: %+v", p.Resends[0])
	}
	for name, after := range map[string][2]map[string]time.Time{
		"sent again since": {{"s1": failed.Add(time.Minute)}, nil},
		"dismissed since":  {nil, {"s1": failed.Add(time.Minute)}},
	} {
		e.f.Release = map[string]bool{"s1": true}
		p := e.planFailedDismissed(map[string]time.Time{"s1": clockAt(12, 0)}, after[0], after[1])
		e.f.Release = nil
		if len(p.Resends) != 1 || !p.Resends[0].ReleaseOnly {
			t.Errorf("%s: %+v", name, p)
		}
	}
}

// A release under a directory releases the held turns of that directory
// and of those under it alone (not one whose name merely starts so); the
// others stay held. A session with none there is left alone, saying so.
func TestAReleaseUnderADirectoryReleasesItsTurnsAlone(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	alpha := e.ownRepo("alpha", "")
	fix, fix2 := filepath.Join(filepath.Dir(alpha), "fix"), filepath.Join(filepath.Dir(alpha), "fix2")
	addWorktree(t, alpha, fix)
	addWorktree(t, alpha, fix2)
	sub := filepath.Join(fix, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.recordIn(fix, "s1", "u2", "user", 1, "FIXWORK")
	e.recordIn(sub, "s1", "u3", "user", 2, "SUBWORK")
	e.recordIn(fix2, "s1", "u4", "user", 3, "FIX2WORK")
	e.removeWorktrees(fix, fix2)
	if r := e.flush("s1", Options{}); e.sentText(0, "WORK") || !e.heldNamed() {
		t.Fatalf("not held: %+v", r)
	}
	e.f.ReleaseUnder = []string{filepath.Join(filepath.Dir(alpha), "elsewhere")}
	e.f.Release = map[string]bool{"s1": true}
	p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 0)}, nil)
	if len(p.Resends) != 0 || len(p.Held) != 1 || p.Held[0].Reason != HeldNoneUnder {
		t.Errorf("a release under a directory none of its held turns ran in: %+v", p)
	}
	e.f.ReleaseUnder = []string{fix + string(filepath.Separator)}
	p = e.release()
	e.f.ReleaseUnder = nil
	if r := p.Resends[0]; !r.ReleaseOnly || r.Records != 2 || !reflect.DeepEqual(r.Release, []string{"u2", "u3"}) {
		t.Fatalf("the plan of a release under %s: %+v", fix, r)
	}
	if err := e.f.ApplyResendNamed(context.Background(), p.Resends[0]); err != nil {
		t.Fatal(err)
	}
	from := len(e.hs.retains)
	e.flushAgain()
	if !e.sentText(from, "FIXWORK") || !e.sentText(from, "SUBWORK") || e.sentText(from, "FIX2WORK") || len(e.hs.deleted) != 0 {
		t.Errorf("released under %s: deleted %v", fix, e.hs.deleted)
	}
	if !e.heldNamed() {
		t.Error("the turn still held does not name the session")
	}
}

// A release with no cursor of this bank to rewind (lost, or another
// bank's) sends the session again whole, as before.
func TestAReleaseWithNoCursorSendsTheSessionWhole(t *testing.T) {
	for _, lost := range []bool{true, false} {
		e := neverSentHeld(t)
		if lost {
			e.loseCursors()
		} else {
			c, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1")
			c.Bank = "another-bank"
			if err := SaveCursor(e.f.Dirs.CursorsDir(), "s1", c); err != nil {
				t.Fatal(err)
			}
		}
		e.f.Release = map[string]bool{"s1": true}
		p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 0)}, nil)
		if len(p.Resends) != 1 || p.Resends[0].ReleaseOnly || len(p.Resends[0].Documents) == 0 {
			t.Errorf("lost %v: released alone with no cursor of this bank: %+v", lost, p)
		}
	}
}

// A release whose cursor could not be rewound yet (the session was locked)
// changes nothing of what the flushes that follow do: the held turn its
// cursor keeps out stays out, and its fold's doubt does not stop the
// session's later turns.
func TestAHeldTurnTheCursorKeepsOutWaitsOnNoFold(t *testing.T) {
	e, alpha, beta, wt := worktreeOf(t)
	e.f.Append = AppendGate{MinChars: 30_000, MaxWait: 6 * time.Hour}
	e.recordIn(alpha, "s1", "u0", "user", 0, "alpha first")
	e.recordIn(beta, "s1", "u1", "user", 1, "beta first")
	if r := e.flush("s1", Options{}); r.Status != Sent {
		t.Fatalf("%+v", r)
	}
	e.recordIn(wt, "s1", "u2", "user", 2, "WTWORK one")
	e.recordIn(alpha, "s1", "u3", "user", 3, "alpha later")
	e.removeWorktrees(wt)
	// the append gate holds alpha's small append: the cursor stays before
	// the held turn, which it keeps out (GoneOut)
	if r := e.flush("s1", Options{}); r.Status != Waiting || !e.heldNamed() || e.sentText(0, "alpha later") {
		t.Fatalf("%+v", r)
	}
	if c, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1"); !reflect.DeepEqual(c.GoneOut, []string{"u2"}) {
		t.Fatalf("the cursor keeps out %v", c.GoneOut)
	}
	if err := RecordReleasedHeld(e.f.Dirs.State, "s1", []string{"u2"}); err != nil {
		t.Fatal(err)
	}
	e.f.Resolver.WithAliases(map[string]string{"beta": "vault"})
	e.f.FoldKeptOut = func(p string) (string, bool) { return "a namesake of vault is excluded", true }
	e.clock = e.clock.Add(7 * time.Hour) // past the append gate's wait
	if r := e.flush("s1", Options{}); r.FoldWait != "" || !e.sentText(0, "alpha later") || e.sentText(0, "WTWORK") {
		t.Errorf("%+v", r)
	}
}

// A restore that stopped half way, after it marked the session's sends
// lost and before it removed the cursor a release rewound: the records it
// lost go again, the release's hold notwithstanding.
func TestAReleaseHoldsNoRecordARestoreLost(t *testing.T) {
	e := neverSentHeld(t)
	p := e.release()
	if err := e.f.ApplyResendNamed(context.Background(), p.Resends[0]); err != nil {
		t.Fatal(err)
	}
	e.hs.mu.Lock()
	for id := range e.hs.docs {
		if strings.HasPrefix(id, "conversation:s1") {
			delete(e.hs.docs, id)
			delete(e.hs.content, id)
		}
	}
	e.hs.mu.Unlock()
	lost := []string{"u1", "u4"}
	if err := e.f.addDropped("s1", dropped{Records: map[string]bool{"u1": true, "u4": true}, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	for _, u := range lost {
		if err := e.f.Index.Remove(sessionKey(e.f.Bank, "s1", u)); err != nil {
			t.Fatal(err)
		}
	}
	from := len(e.hs.retains)
	e.flushAgain()
	if !e.sentText(from, "alpha one") || !e.sentText(from, "alpha later") || !e.sentText(from, "PENDINGWORK") || e.sentText(from, "VAULTWORK") {
		t.Errorf("after a restore stopped half way: %v", e.hs.retains[from:])
	}
}

// applyRelease plans the release of s1's held records and applies it.
func (e *env) applyRelease() {
	e.t.Helper()
	if err := e.f.ApplyResendNamed(context.Background(), e.release().Resends[0]); err != nil {
		e.t.Fatal(err)
	}
}

// loseIndex removes this PC's sent index.
func (e *env) loseIndex() {
	e.t.Helper()
	if err := os.RemoveAll(e.f.Dirs.SentIndexDir()); err != nil {
		e.t.Fatal(err)
	}
	idx, err := LoadSentIndex(e.f.Dirs.SentIndexDir())
	if err != nil {
		e.t.Fatal(err)
	}
	e.f.Index = idx
}

// A release's flush the server stops leaves the records it held held: the
// flushes after it send the released turn, never the one kept out when it
// ran.
func TestAReleaseStoppedHalfWayStillHoldsWhatItHeld(t *testing.T) {
	e := neverSentHeld(t)
	e.applyRelease()
	from := len(e.hs.retains)
	e.hs.status = 503
	e.clock = e.clock.Add(time.Hour)
	if r := e.flush("s1", Options{}); r.Status != Retry {
		t.Fatalf("the stopped flush: %+v", r)
	}
	e.hs.status = 0
	for range 2 {
		e.clock = e.clock.Add(time.Hour)
		e.flush("s1", Options{})
	}
	if !e.sentText(from, "PENDINGWORK") || e.sentText(from, "VAULTWORK") || e.sentText(from, "alpha later") {
		t.Errorf("after a stopped release: %v", e.hs.retains[from:])
	}
	if c, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1"); c.Release != nil {
		t.Errorf("the cursor past the records the release held still holds them: %+v", c.Release)
	}
}

// Once released, the turn's part leaves its document's last record as it
// was: this PC's record of its sends and its cursor lost, a resync holds
// every record up to there, the released one and the one kept out when it
// ran included, and sends nothing again.
func TestAReleasedTurnLeavesItsDocumentsLastRecord(t *testing.T) {
	e := neverSentHeld(t)
	e.applyRelease()
	e.flushAgain()
	if c, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1"); c.LastUUIDs["alpha"] != "u4" {
		t.Errorf("the cursor names %q the last record of alpha's document, not u4 as the server does", c.LastUUIDs["alpha"])
	}
	e.loseIndex()
	e.loseCursors()
	from := len(e.hs.retains)
	e.clock = e.clock.Add(time.Hour)
	if r := e.flush("s1", Options{}); len(e.hs.retains) != from {
		t.Errorf("sent again after the release: %+v %v", r, e.hs.retains[from:])
	}
}

// The sent index lost between the release and its flush: the release's
// cursor still names the turn released, which goes; nothing else does.
func TestAReleaseOutlivesALostSentIndex(t *testing.T) {
	e := neverSentHeld(t)
	e.applyRelease()
	e.loseIndex()
	from := len(e.hs.retains)
	e.clock = e.clock.Add(time.Hour)
	e.flush("s1", Options{})
	if !e.sentText(from, "PENDINGWORK") || e.sentText(from, "VAULTWORK") || e.sentText(from, "alpha later") || e.sentText(from, "alpha one") {
		t.Errorf("after the index was lost: %v", e.hs.retains[from:])
	}
}

// A turn written after the release, before its flush, goes as any new
// turn does; so does the released one, after a rewrite of the transcript
// that moved every record (the records the release holds are known by
// their uuid, not their offset).
func TestAReleaseHoldsOnlyWhatItsCursorHadPassed(t *testing.T) {
	for _, rewrite := range []bool{false, true} {
		e := neverSentHeld(t)
		e.applyRelease()
		if rewrite {
			file := filepath.Join(e.dir, "s1.jsonl")
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(strings.Replace(string(raw), "alpha one", "a1", 1)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		e.recordIn(filepath.Join(filepath.Dir(e.cwd), "alpha"), "s1", "u5", "user", 5, "NEWWORK")
		from := len(e.hs.retains)
		for range 2 {
			e.clock = e.clock.Add(time.Hour)
			e.flush("s1", Options{})
		}
		if !e.sentText(from, "PENDINGWORK") || !e.sentText(from, "NEWWORK") || e.sentText(from, "VAULTWORK") || e.sentText(from, "alpha later") {
			t.Errorf("rewritten %v: %v", rewrite, e.hs.retains[from:])
		}
	}
}

// A second release while one stopped half way keeps the first one's hold
// up to the furthest record it reaches.
func TestASecondReleaseKeepsTheFirstOnesHold(t *testing.T) {
	e := neverSentHeld(t)
	e.applyRelease()
	from := len(e.hs.retains)
	e.hs.status = 503
	e.clock = e.clock.Add(time.Hour)
	if r := e.flush("s1", Options{}); r.Status != Retry {
		t.Fatalf("the stopped flush: %+v", r)
	}
	e.hs.status = 0
	e.applyRelease()
	e.clock = e.clock.Add(time.Hour)
	e.flush("s1", Options{})
	if !e.sentText(from, "PENDINGWORK") || e.sentText(from, "VAULTWORK") || e.sentText(from, "alpha later") {
		t.Errorf("after a second release: %v", e.hs.retains[from:])
	}
}

// A second release made after the first one's flush, which went past the
// first one's last record and dropped its mark: it holds up to the
// furthest record its cursor had passed, a turn kept out when it ran after
// the first one's last included. So it does with the first one's mark
// left on the cursor (a flush that stopped after its last part was
// checkpointed).
func TestASecondReleaseHoldsUpToItsOwnCursor(t *testing.T) {
	e := neverSentHeld(t)
	e.applyRelease()
	alpha, vault := filepath.Join(filepath.Dir(e.cwd), "alpha"), filepath.Join(filepath.Dir(e.cwd), "vault")
	writeConf(t, vault, "retain = false\n")
	wt2 := filepath.Join(filepath.Dir(e.cwd), "alpha-fix2")
	addWorktree(t, alpha, wt2)
	e.recordIn(wt2, "s1", "r2", "user", 5, "R2WORK held")
	e.recordIn(vault, "s1", "k2", "user", 6, "K2SECRET kept out")
	e.recordIn(alpha, "s1", "u7", "user", 7, "alpha seven")
	e.removeWorktrees(wt2)
	from := len(e.hs.retains)
	e.clock = e.clock.Add(time.Hour)
	e.flush("s1", Options{})
	if !e.sentText(from, "PENDINGWORK") || !e.sentText(from, "alpha seven") || e.sentText(from, "R2WORK") || e.sentText(from, "K2SECRET") {
		t.Fatalf("the first release's flush: %v", e.hs.retains[from:])
	}
	c, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1")
	if c.Release != nil {
		t.Errorf("the cursor past the release's last record keeps its mark: %+v", c.Release)
	}
	c.Release = &ReleaseMark{Records: []string{"u2"}, Last: "u4"}
	if err := SaveCursor(e.f.Dirs.CursorsDir(), "s1", c); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(vault, ".backsight.toml")); err != nil {
		t.Fatal(err)
	}
	e.removeWorktrees()
	e.applyRelease()
	from = len(e.hs.retains)
	e.clock = e.clock.Add(time.Hour)
	e.flush("s1", Options{})
	if !e.sentText(from, "R2WORK") || e.sentText(from, "K2SECRET") || e.sentText(from, "VAULTWORK") {
		t.Errorf("the second release's flush: %v", e.hs.retains[from:])
	}
}
