package retain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// see is what a run does before its sends: it records the directories of
// the unsent records of session s1.
func (e *env) see() { e.f.SeeDirs(filepath.Join(e.dir, "s1.jsonl")) }

// seenCount is how many directories of session s1 a run recorded.
func (e *env) seenCount() int {
	m, _ := e.f.seenDirs("s1")
	return len(m)
}

// worktreeOf: repositories alpha and beta, and a linked worktree of beta
// outside its checkout.
func worktreeOf(t *testing.T) (e *env, alpha, beta, wt string) {
	e = newEnv(t)
	e.attributed()
	alpha, beta = e.ownRepo("alpha", ""), e.ownRepo("beta", "")
	wt = filepath.Join(filepath.Dir(beta), "beta-wt")
	addWorktree(t, beta, wt)
	return e, alpha, beta, wt
}

// pendingIn: session s1 worked in alpha, then in directory wt, where its
// turn WTWORK waits to be sent. sentFirst: alpha's turn was sent before, so
// the next flush is incremental; else it is the session's first.
func (e *env) pendingIn(alpha, wt string, sentFirst bool) {
	e.t.Helper()
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	if sentFirst {
		expect(e.t, e.flush("s1", Options{}), Sent, 1, 1)
	}
	e.recordIn(wt, "s1", "u2", "user", 1, "WTWORK one")
	e.recordIn(wt, "s1", "a2", "assistant", 2, "WTWORK answer")
	e.recordIn(alpha, "s1", "u3", "user", 3, "alpha later")
}

func incremental(t *testing.T, run func(t *testing.T, sentFirst bool)) {
	for _, sentFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("incremental %v", sentFirst), func(t *testing.T) { run(t, sentFirst) })
	}
}

// The never-sent turns of an excluded repository's worktree, outside its
// checkout and removed before they were sent, stay out of the next flush:
// without a word when a run saw the worktree, held and named when none did.
func TestARemovedExcludedWorktreesPendingTurnsStayOut(t *testing.T) {
	for _, seen := range []bool{true, false} {
		t.Run(fmt.Sprintf("seen %v", seen), func(t *testing.T) {
			incremental(t, func(t *testing.T, sentFirst bool) {
				e, alpha, beta, wt := worktreeOf(t)
				e.f.Exclude = []string{beta}
				e.pendingIn(alpha, wt, sentFirst)
				if seen {
					e.see()
				}
				e.removeWorktrees(wt)
				if r := e.flush("s1", Options{}); r.Status != Sent {
					t.Fatalf("%+v", r)
				}
				if e.sentText(0, "WTWORK") || !e.sentText(0, "alpha later") {
					t.Errorf("sent: %+v", e.hs.retains)
				}
				if e.heldNamed() == seen {
					t.Errorf("named as held: %v", e.heldNamed())
				}
			})
		})
	}
}

// So do those of a directory whose .backsight.toml said retain = false,
// removed with it.
func TestARemovedRetainFalseDirectorysPendingTurnsStayOut(t *testing.T) {
	e, alpha, _, wt := worktreeOf(t)
	if err := os.WriteFile(filepath.Join(wt, ".backsight.toml"), []byte("retain = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.pendingIn(alpha, wt, true)
	e.see()
	e.removeWorktrees(wt)
	e.flush("s1", Options{})
	if e.sentText(0, "WTWORK") || e.heldNamed() {
		t.Errorf("sent %v, named %v", e.sentText(0, "WTWORK"), e.heldNamed())
	}
}

// The pending turns of a removed worktree a run saw, of a repository that
// is not kept out, are sent under that repository's project, and nothing
// is named.
func TestARemovedWorktreeSeenWhileItExistedIsSentAsItsRepository(t *testing.T) {
	incremental(t, func(t *testing.T, sentFirst bool) {
		e, alpha, _, wt := worktreeOf(t)
		e.pendingIn(alpha, wt, sentFirst)
		e.see()
		e.removeWorktrees(wt)
		from := len(e.hs.retains)
		if r := e.flush("s1", Options{}); r.Status != Sent {
			t.Fatalf("%+v", r)
		}
		if got := e.where(from, "WTWORK"); got != "beta" || e.heldNamed() {
			t.Errorf("sent under %q, named %v", got, e.heldNamed())
		}
	})
}

// where is the project the first send since from that holds text was
// tagged with, "" when none does.
func (e *env) where(from int, text string) string {
	for _, r := range e.hs.retains[from:] {
		if raw := fmt.Sprint(r); strings.Contains(raw, text) {
			for _, p := range []string{"alpha", "beta"} {
				if strings.Contains(raw, "project:"+p) {
					return p
				}
			}
			return "?"
		}
	}
	return ""
}

// An exclusion added once the worktree is gone keeps its turns out,
// although it was allowed when a run saw it.
func TestAnExclusionAddedAfterADirectoryWasSeenKeepsItsTurnsOut(t *testing.T) {
	incremental(t, func(t *testing.T, sentFirst bool) {
		for _, by := range []string{"repository", "path"} {
			e, alpha, beta, wt := worktreeOf(t)
			e.pendingIn(alpha, wt, sentFirst)
			e.see()
			e.removeWorktrees(wt)
			e.f.Exclude = []string{map[string]string{"repository": beta, "path": wt}[by]}
			e.flush("s1", Options{})
			if e.sentText(0, "WTWORK") || !e.sentText(0, "alpha later") || e.heldNamed() {
				t.Errorf("by %s: sent %+v, named %v", by, e.hs.retains, e.heldNamed())
			}
		}
	})
}

// A directory kept out when a run last saw it stays out once removed,
// although the exclusion was lifted since, and no release sends its turns
// (one of a session a failure names too: sent again whole). Lifted while
// it still exists, the next run sees it allowed.
func TestALiftedExclusionCountsOnlyWhileTheDirectoryExists(t *testing.T) {
	for _, gone := range []bool{true, false} {
		t.Run(fmt.Sprintf("lifted once gone %v", gone), func(t *testing.T) {
			e, alpha, beta, wt := worktreeOf(t)
			e.f.Exclude = []string{beta}
			e.pendingIn(alpha, wt, true)
			e.see()
			if gone {
				e.removeWorktrees(wt)
				e.f.Exclude = nil
			} else {
				e.f.Exclude = nil
				e.see()
				e.removeWorktrees(wt)
			}
			e.flush("s1", Options{})
			if e.sentText(0, "WTWORK") == gone {
				t.Errorf("sent %v", !gone)
			}
			e.f.Failed = map[string]time.Time{"s1": clockAt(11, 0)}
			if from := e.resendReleased(); e.sentText(from, "WTWORK") == gone {
				t.Errorf("released: sent %v", !gone)
			}
		})
	}
}

// What a run saw of a directory outlives the session's cursor.
func TestALostCursorLosesNoVerdict(t *testing.T) {
	for _, excluded := range []bool{true, false} {
		t.Run(fmt.Sprintf("excluded %v", excluded), func(t *testing.T) {
			e, alpha, beta, wt := worktreeOf(t)
			if excluded {
				e.f.Exclude = []string{beta}
			}
			e.pendingIn(alpha, wt, true)
			e.see()
			e.removeWorktrees(wt)
			e.loseCursors()
			e.flush("s1", Options{})
			if e.sentText(0, "WTWORK") == excluded || e.heldNamed() {
				t.Errorf("sent %v, named %v", e.sentText(0, "WTWORK"), e.heldNamed())
			}
		})
	}
}

// A session held is named when its turns are first held, not at each run
// until they would have been sent: dismissed, it stays so.
func TestAHeldPendingTurnIsNamedOnce(t *testing.T) {
	e, alpha, _, wt := worktreeOf(t)
	e.pendingIn(alpha, wt, true)
	e.recordIn(alpha, "s1", "u4", "user", 200, "alpha still open")
	e.removeWorktrees(wt)
	e.clock = clockAt(12, 21)
	e.f.Append = AppendGate{MinChars: 30_000, MaxWait: 6 * time.Hour}
	if r := e.flush("s1", Options{}); r.Status != Waiting || !e.heldNamed() {
		t.Fatalf("%+v, named %v", r, e.heldNamed())
	}
	if err := ForgetGoneHeld(e.f.Dirs.State, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	if r := e.flush("s1", Options{}); r.Status != Waiting || e.heldNamed() {
		t.Errorf("the next run: %+v, named %v", r, e.heldNamed())
	}
	e.f.Append = AppendGate{}
	e.clock = clockAt(15, 0)
	if r := e.flush("s1", Options{}); r.Status != Sent || e.sentText(0, "WTWORK") || e.heldNamed() {
		t.Errorf("once sent: %+v, named %v", r, e.heldNamed())
	}
	if from := e.resendReleased(); !e.sentText(from, "WTWORK") {
		t.Error("the released turn did not go")
	}
}

// A session to backfill, or with nothing left to send, is not read; a
// session's record is bounded, and a directory past it is held as one
// never seen.
func TestTheRecordOfDirectoriesIsBounded(t *testing.T) {
	e, alpha, _, wt := worktreeOf(t)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.see()
	if n := e.seenCount(); n != 0 {
		t.Errorf("nothing left to send: %d directories recorded", n)
	}
	for i := range seenDirsMax {
		dir := filepath.Join(alpha, fmt.Sprintf("d%d", i))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		e.recordIn(dir, "s1", fmt.Sprintf("d%d", i), "user", 1, "in a directory")
	}
	e.recordIn(wt, "s1", "u2", "user", 2, "WTWORK")
	e.see()
	if n := e.seenCount(); n != seenDirsMax {
		t.Errorf("%d directories recorded, want %d", n, seenDirsMax)
	}
	e.removeWorktrees(wt)
	e.flush("s1", Options{})
	if e.sentText(0, "WTWORK") || !e.heldNamed() {
		t.Errorf("past the bound: sent %v, named %v", e.sentText(0, "WTWORK"), e.heldNamed())
	}

	b, alpha, _, wt := worktreeOf(t)
	b.f.RetainSince = clockAt(10, 0)
	b.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	b.recordIn(wt, "s1", "u2", "user", 1, "in the worktree")
	if r := b.flush("s1", Options{}); r.Status != Backfill {
		t.Fatalf("%+v", r)
	}
	b.see()
	if n := b.seenCount(); n != 0 {
		t.Errorf("a session to backfill: %d directories recorded", n)
	}
}

// A fork first sent once connect started the sends over, before its
// parent's, sends none of the turns the parent kept out for the earlier
// server, even in a backfill.
func TestAForkFirstSentAfterConnectSendsNothingItsParentKeptOut(t *testing.T) {
	e, wt := excludedWorktreeSession(t)
	expect(t, e.flush("s1", Options{}), Sent, 2, 1)
	alpha := filepath.Join(filepath.Dir(wt), "alpha")
	e.recordIn(alpha, "s2", "u1", "user", 0, "alpha one")
	e.recordIn(wt, "s2", "u2", "user", 2, "the secret beta work")
	e.recordIn(wt, "s2", "a2", "assistant", 3, "secret beta answer")
	e.recordIn(alpha, "s2", "u7", "user", 4, "the fork goes on")
	e.removeWorktrees(wt)
	e.connectAside(true, true)
	from := len(e.hs.retains)
	if r := e.f.FlushFile(context.Background(), filepath.Join(e.dir, "s2.jsonl"), Options{IgnoreSince: true}); r.Status != Sent {
		t.Fatalf("%+v", r)
	}
	e.leaked(from)
	if !e.sentText(from, "the fork goes on") || e.namedHeld("s2") {
		t.Errorf("the fork's own turn sent %v, named %v", e.sentText(from, "the fork goes on"), e.namedHeld("s2"))
	}
}

// The explicit saves replayed by a backfill are judged by attribute alone:
// it keeps out a removed worktree whose repository was excluded since.
func TestASaveOfARemovedWorktreeExcludedSinceIsNotReplayed(t *testing.T) {
	e, alpha, beta, wt := worktreeOf(t)
	e.pendingIn(alpha, wt, false)
	e.see()
	e.removeWorktrees(wt)
	file := filepath.Join(e.dir, "s1.jsonl")
	recs, _, err := readConversation(e.f.harnessFor(file), file)
	if err != nil {
		t.Fatal(err)
	}
	for _, excluded := range []bool{false, true} {
		e.f.namesOut = nil // a later process
		if excluded {
			e.f.Exclude = []string{beta}
		}
		if a := e.f.attribute("s1", recs, attr{})[recs[1].End]; a.project != "beta" || a.out != excluded {
			t.Errorf("excluded %v: project %s, out %v", excluded, a.project, a.out)
		}
	}
}

// doubtful makes project name kept out on this PC in a way that does not
// say it is this project: a namesake's checkout, say.
func (e *env) doubtful(name string) {
	e.f.namesOut = map[string]nameOut{name: {out: true, why: "a namesake is excluded"}}
}

// A worktree allowed when a run saw it, then removed, whose project's name
// is in doubt: its pending turns are held and named, not dropped for good,
// and a re-send sends them once the doubt is gone.
func TestASeenWorktreeInDoubtOfItsNameIsHeld(t *testing.T) {
	incremental(t, func(t *testing.T, sentFirst bool) {
		e, alpha, _, wt := worktreeOf(t)
		e.pendingIn(alpha, wt, sentFirst)
		e.see()
		e.removeWorktrees(wt)
		e.doubtful("beta")
		e.flush("s1", Options{})
		if e.sentText(0, "WTWORK") || !e.sentText(0, "alpha later") || !e.heldNamed() {
			t.Fatalf("in doubt: sent %+v, named %v", e.hs.retains, e.heldNamed())
		}
		e.f.namesOut = nil
		p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
		if len(p.Resends) != 1 {
			t.Fatalf("a re-send once lifted: %+v", p)
		}
		if err := e.f.ApplyResendNamed(context.Background(), p.Resends[0]); err != nil {
			t.Fatal(err)
		}
		if got := e.flushAgain()["beta"]; !strings.Contains(got, "WTWORK") {
			t.Errorf("once lifted: %q", got)
		}
	})
}

// A .backsight.toml a run cannot read says neither that its directory is
// kept out nor that it is not, whatever an earlier run read there: once the
// directory is removed its pending turns are held, and a release sends them.
func TestADirectoryLastSeenWithABrokenFileIsHeld(t *testing.T) {
	for _, before := range []string{"", "retain = false\n"} {
		t.Run(fmt.Sprintf("first %q", before), func(t *testing.T) {
			e, alpha, _, wt := worktreeOf(t)
			e.pendingIn(alpha, wt, true)
			for _, conf := range []string{before, "retain = \n"} {
				if err := os.WriteFile(filepath.Join(wt, ".backsight.toml"), []byte(conf), 0o600); err != nil {
					t.Fatal(err)
				}
				e.see()
			}
			e.removeWorktrees(wt)
			e.flush("s1", Options{})
			if e.sentText(0, "WTWORK") || !e.heldNamed() {
				t.Fatalf("sent %v, named %v", e.sentText(0, "WTWORK"), e.heldNamed())
			}
			if from := e.resendReleased(); !e.sentText(from, "WTWORK") {
				t.Error("the released turns did not go")
			}
		})
	}
}

// Excluded, a directory is kept out whatever its .backsight.toml holds.
func TestAnExcludedDirectoryWithABrokenFileStaysOut(t *testing.T) {
	e, alpha, beta, wt := worktreeOf(t)
	e.f.Exclude = []string{beta}
	e.pendingIn(alpha, wt, true)
	if err := os.WriteFile(filepath.Join(wt, ".backsight.toml"), []byte("retain = \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.see()
	e.removeWorktrees(wt)
	e.flush("s1", Options{})
	if e.sentText(0, "WTWORK") || e.heldNamed() {
		t.Errorf("sent %v, named %v", e.sentText(0, "WTWORK"), e.heldNamed())
	}
}

// A note saved in a removed worktree is not replayed while its project's
// name is in doubt.
func TestANoteOfARemovedWorktreeInDoubtIsNotReplayed(t *testing.T) {
	e, alpha, _, wt := worktreeOf(t)
	e.pendingIn(alpha, wt, false)
	e.see()
	file := filepath.Join(e.dir, "s1.jsonl")
	recs, _, err := readConversation(e.f.harnessFor(file), file)
	if err != nil {
		t.Fatal(err)
	}
	recs[2].Tools = e.savesIn(storeCall("t1", "", "a lesson", ""))[0].Tools // the worktree's answer saved it
	e.removeWorktrees(wt)
	for _, doubt := range []bool{false, true} {
		if doubt {
			e.doubtful("beta")
		}
		if n := len(e.f.Notes("s1", recs)); (n == 0) != doubt {
			t.Errorf("doubt %v: %d notes replayed", doubt, n)
		}
	}
}

// The plan of a re-send counts as kept out, not as sent, the turns of a
// removed worktree whose project an entry excludes today.
func TestAPlanCountsARemovedWorktreeKeptOutToday(t *testing.T) {
	e, alpha, _, wt := worktreeOf(t)
	e.pendingIn(alpha, wt, false)
	expect(t, e.flush("s1", Options{}), Sent, 4, 2)
	e.removeWorktrees(wt)
	e.f.namesOut = map[string]nameOut{"beta": {out: true, own: true, why: "excluded"}}
	e.f.NameGone = map[string]string{"s1": "beta"}
	p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
	if len(p.Resends) != 1 {
		t.Fatalf("%+v", p)
	}
	if r := p.Resends[0]; r.Records != 2 || r.KeptOut != 2 || r.Gone != 0 || fmt.Sprint(r.Projects) != "[alpha]" {
		t.Errorf("%d records under %v, %d kept out, %d of a removed directory", r.Records, r.Projects, r.KeptOut, r.Gone)
	}
}

// A turn written in a directory after the run that saw it is judged as one
// never seen: held and named, not sent by that run's verdict, whether a
// retain = false file was added since or the path was reused by an
// excluded repository's worktree. The turns the run saw go as it said.
func TestATurnPastTheRunThatSawItsDirectoryIsHeld(t *testing.T) {
	for _, how := range []string{"retain = false added", "path reused"} {
		incremental(t, func(t *testing.T, sentFirst bool) {
			e, alpha, beta, wt := worktreeOf(t)
			if how == "path reused" {
				e.f.Exclude = []string{beta}
				wt = besideRepo(alpha, "scratch")
				addWorktree(t, alpha, wt)
			}
			e.pendingIn(alpha, wt, sentFirst)
			e.see()
			if how == "path reused" {
				e.removeWorktrees(wt)
				addWorktree(t, beta, wt)
			} else if err := os.WriteFile(filepath.Join(wt, ".backsight.toml"), []byte("retain = false\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			e.recordIn(wt, "s1", "u5", "user", 5, "LATERSECRET one")
			e.recordIn(alpha, "s1", "u6", "user", 6, "alpha after")
			e.removeWorktrees(wt)
			e.flush("s1", Options{})
			if e.sentText(0, "LATERSECRET") || !e.sentText(0, "WTWORK") || !e.sentText(0, "alpha after") || !e.heldNamed() {
				t.Errorf("%s: later sent %v, seen sent %v, named %v", how, e.sentText(0, "LATERSECRET"), e.sentText(0, "WTWORK"), e.heldNamed())
			}
		})
	}
}

// A directory missing at a run, back at the next, loses nothing: its turns
// and the session's after them wait for it, and go once it is back. Gone
// for GoneWait after they ran, they are held and named.
func TestADirectoryAwayAtOneRunIsWaitedFor(t *testing.T) {
	for _, back := range []bool{true, false} {
		t.Run(fmt.Sprintf("back %v", back), func(t *testing.T) {
			incremental(t, func(t *testing.T, sentFirst bool) {
				e, alpha, _, _ := worktreeOf(t)
				disk := besideRepo(alpha, "disk")
				if err := os.MkdirAll(disk, 0o700); err != nil {
					t.Fatal(err)
				}
				e.clock = clockAt(9, 40)
				e.pendingIn(alpha, disk, sentFirst)
				if err := os.Rename(disk, disk+".away"); err != nil {
					t.Fatal(err)
				}
				if r := e.flush("s1", Options{}); r.Status != Waiting || e.sentText(0, "WTWORK") || e.sentText(0, "alpha later") || e.heldNamed() {
					t.Fatalf("away: %+v, named %v", r, e.heldNamed())
				}
				if back {
					if err := os.Rename(disk+".away", disk); err != nil {
						t.Fatal(err)
					}
					e.clock = clockAt(9, 55)
				} else {
					e.clock = clockAt(11, 2) // two hours after it ran
				}
				if r := e.flush("s1", Options{}); r.Status != Sent || e.sentText(0, "WTWORK") != back || !e.sentText(0, "alpha later") || e.heldNamed() == back {
					t.Errorf("next run: %+v, WTWORK sent %v, named %v", r, e.sentText(0, "WTWORK"), e.heldNamed())
				}
			})
		})
	}
}

// A turn held ahead of the cursor (the session then waits for its turn to
// settle) goes once its directory is back.
func TestAHeldTurnAheadOfTheCursorGoesWhenItsDirectoryIsBack(t *testing.T) {
	e, alpha, _, _ := worktreeOf(t)
	disk := besideRepo(alpha, "disk")
	if err := os.MkdirAll(disk, 0o700); err != nil {
		t.Fatal(err)
	}
	e.pendingIn(alpha, disk, true)
	e.recordIn(alpha, "s1", "u4", "user", 200, "alpha still open")
	if err := os.Rename(disk, disk+".away"); err != nil {
		t.Fatal(err)
	}
	e.clock = clockAt(12, 21)
	e.f.Append = AppendGate{MinChars: 30_000, MaxWait: 6 * time.Hour}
	if r := e.flush("s1", Options{}); r.Status != Waiting || !e.heldNamed() {
		t.Fatalf("%+v, named %v", r, e.heldNamed())
	}
	if err := os.Rename(disk+".away", disk); err != nil {
		t.Fatal(err)
	}
	e.f.Append = AppendGate{}
	e.clock = clockAt(15, 0)
	if r := e.flush("s1", Options{}); r.Status != Sent || !e.sentText(0, "WTWORK") {
		t.Errorf("back: %+v, sent %v", r, e.sentText(0, "WTWORK"))
	}
}

// A held turn is named once, also when the run stops before it sends
// (here, its reads of the server cut short): the cursor that keeps it out
// is saved as soon as it is held.
func TestAHeldTurnIsNotNamedAgainAfterARunThatStopped(t *testing.T) {
	e, alpha, _, wt := worktreeOf(t)
	e.pendingIn(alpha, wt, true)
	e.removeWorktrees(wt)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r := e.f.FlushFile(ctx, filepath.Join(e.dir, "s1.jsonl"), Options{}); r.Status != Retry || !e.heldNamed() {
		t.Fatalf("%+v, named %v", r, e.heldNamed())
	}
	if err := ForgetGoneHeld(e.f.Dirs.State, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	if r := e.flush("s1", Options{}); r.Status != Sent || e.sentText(0, "WTWORK") || e.heldNamed() {
		t.Errorf("the next run: %+v, sent %v, named %v", r, e.sentText(0, "WTWORK"), e.heldNamed())
	}
}

// A session set aside for backfill has the directories of its turns since
// retain_since recorded: a backfill keeps out an excluded worktree's turns
// removed since, sends an allowed one's under its repository, and holds
// one no run saw; before retain_since, no run could have, and the path
// judges.
func TestTheDirectoriesOfASessionToBackfillAreSeen(t *testing.T) {
	e, alpha, beta, wt := worktreeOf(t)
	gamma := e.ownRepo("gamma", "")
	e.f.Exclude = []string{gamma}
	gw, unseen := besideRepo(gamma, "wt"), besideRepo(alpha, "quick")
	addWorktree(t, gamma, gw)
	addWorktree(t, alpha, unseen)
	early := besideRepo(beta, "early")
	addWorktree(t, beta, early)
	e.f.RetainSince = clockAt(9, 30)
	e.recordIn(early, "s1", "u0", "user", 0, "EARLYWORK")
	e.recordIn(alpha, "s1", "u1", "user", 1, "alpha one")
	if r := e.flush("s1", Options{}); r.Status != Backfill {
		t.Fatalf("%+v", r)
	}
	e.recordIn(wt, "s1", "u2", "user", 40, "BETAWORK")
	e.recordIn(gw, "s1", "u3", "user", 41, "GAMMASECRET")
	e.see()
	e.recordIn(alpha, "s1", "u3b", "user", 42, "alpha between") // inherits nothing from gamma
	e.recordIn(unseen, "s1", "u4", "user", 43, "QUICKWORK")
	e.recordIn(alpha, "s1", "u5", "user", 50, "alpha later")
	e.removeWorktrees(wt, gw, unseen, early)
	from := len(e.hs.retains)
	if r := e.flush("s1", Options{IgnoreSince: true}); r.Status != Sent {
		t.Fatalf("the backfill: %+v", r)
	}
	if e.sentText(from, "GAMMASECRET") || e.sentText(from, "QUICKWORK") || e.where(from, "BETAWORK") != "beta" || !e.sentText(from, "EARLYWORK") || !e.heldNamed() {
		t.Errorf("excluded sent %v, unseen sent %v, allowed under %q, before retain_since sent %v, named %v",
			e.sentText(from, "GAMMASECRET"), e.sentText(from, "QUICKWORK"), e.where(from, "BETAWORK"), e.sentText(from, "EARLYWORK"), e.heldNamed())
	}
}

// A record of directories that cannot be read is left as it is, nothing
// recorded over it: a removed directory's turns are held, and no re-send
// or release goes while it stays unreadable.
func TestAnUnreadableRecordOfDirectoriesIsLeftAndHolds(t *testing.T) {
	e, alpha, beta, wt := worktreeOf(t)
	e.f.Exclude = []string{beta}
	e.pendingIn(alpha, wt, true)
	e.see()
	e.removeWorktrees(wt)
	file := e.f.Attribution.seenDirsFile("s1")
	if err := os.WriteFile(file, []byte("{garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.f.Exclude = nil
	e.recordIn(alpha, "s1", "u9", "user", 9, "alpha more")
	e.see()
	if raw, _ := os.ReadFile(file); string(raw) != "{garbage" {
		t.Errorf("the record was rewritten: %q", raw)
	}
	e.flush("s1", Options{})
	if e.sentText(0, "WTWORK") || !e.heldNamed() {
		t.Fatalf("sent %v, named %v", e.sentText(0, "WTWORK"), e.heldNamed())
	}
	for _, release := range []map[string]bool{nil, {"s1": true}} {
		e.f.Release = release
		p := e.planFailed(map[string]time.Time{"s1": clockAt(12, 30)}, nil)
		wayOut := func(why string) bool { // and why deleting the file is none
			return strings.Contains(why, "cannot be read") && strings.Contains(why, "--dismiss") && strings.Contains(why, "Deleting it")
		}
		if len(p.Resends) != 0 || len(p.Held) != 1 || release != nil && !wayOut(p.Held[0].Reason) {
			t.Errorf("released %v: %+v", release != nil, p)
		}
	}
}

// A worktree in its checkout's .claude/worktrees, removed before any run
// saw it, is judged as that checkout is today: sent under its project,
// kept out with it (a .backsight.toml there that cannot be read keeps it
// out, as it does a live worktree's), held when the checkout is gone or
// its project's name in doubt.
func TestAWorktreeInsideItsCheckoutIsJudgedByIt(t *testing.T) {
	for name, c := range map[string]struct {
		today       func(e *env, alpha string)
		sent, named bool
	}{
		"allowed":          {func(*env, string) {}, true, false},
		"excluded":         {func(e *env, alpha string) { e.f.Exclude = []string{alpha} }, false, false},
		"name in doubt":    {func(e *env, _ string) { e.doubtful("alpha") }, false, true},
		"unreadable file":  {func(e *env, alpha string) { writeConf(e.t, alpha, "retain = \n") }, false, false},
		"checkout removed": {func(e *env, alpha string) { _ = os.RemoveAll(alpha) }, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			incremental(t, func(t *testing.T, sentFirst bool) {
				e, alpha, _, _ := worktreeOf(t)
				wt := filepath.Join(alpha, ".claude", "worktrees", "fix")
				addWorktree(t, alpha, wt)
				e.pendingIn(alpha, wt, sentFirst)
				e.removeWorktrees(wt)
				c.today(e, alpha)
				from := len(e.hs.retains)
				e.flush("s1", Options{})
				if got := e.where(from, "WTWORK"); (got == "alpha") != c.sent || (got != "" && got != "alpha") || e.heldNamed() != c.named {
					t.Errorf("sent under %q, named %v", got, e.heldNamed())
				}
			})
		})
	}
}

func writeConf(t *testing.T, dir, conf string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".backsight.toml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A transcript rewritten shorter leaves no verdict standing: a record now
// at an offset a run saw is another, held as never seen.
func TestARewrittenTranscriptLeavesNoVerdict(t *testing.T) {
	e, alpha, _, wt := worktreeOf(t)
	e.pendingIn(alpha, wt, true)
	e.recordIn(wt, "s1", "u4", "user", 4, "padding padding padding padding padding padding padding padding")
	e.see()
	if err := os.WriteFile(filepath.Join(e.dir, "s1.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeConf(t, wt, "retain = false\n")
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	e.recordIn(wt, "s1", "u9", "user", 9, "REWRITESECRET")
	e.recordIn(alpha, "s1", "u10", "user", 10, "alpha after")
	e.removeWorktrees(wt)
	e.clock = clockAt(15, 0)
	e.flush("s1", Options{})
	if e.sentText(0, "REWRITESECRET") || !e.heldNamed() {
		t.Errorf("sent %v, named %v", e.sentText(0, "REWRITESECRET"), e.heldNamed())
	}
}

// A turn stamped in the future (a clock ahead) waits no longer than one
// stamped when the transcript was last written: then it is held, and the
// session's later turns go.
func TestAFutureTurnWaitsNoLongerThanTheTranscriptsLastWrite(t *testing.T) {
	e, alpha, _, wt := worktreeOf(t)
	e.clock = clockAt(9, 40)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.recordIn(wt, "s1", "u2", "user", 60*24*30, "FUTURE turn") // 30 days ahead
	e.recordIn(alpha, "s1", "u3", "user", 2, "alpha after")
	file, written := filepath.Join(e.dir, "s1.jsonl"), clockAt(9, 5)
	if err := os.Chtimes(file, written, written); err != nil {
		t.Fatal(err)
	}
	e.removeWorktrees(wt)
	if r := e.flush("s1", Options{}); r.Status != Waiting || e.heldNamed() {
		t.Fatalf("within two hours of the last write: %+v, named %v", r, e.heldNamed())
	}
	e.clock = written.Add(GoneWait)
	if r := e.flush("s1", Options{}); r.Status != Sent || e.sentText(0, "FUTURE") || !e.sentText(0, "alpha after") || !e.heldNamed() {
		t.Errorf("two hours after: %+v, named %v", r, e.heldNamed())
	}
}

// While a turn waits for its directory, an incremental flush sends the
// session's turns before it, none after.
func TestTheTurnsBeforeAWaitingOneGoMeanwhile(t *testing.T) {
	e, alpha, _, _ := worktreeOf(t)
	disk := besideRepo(alpha, "disk")
	if err := os.MkdirAll(disk, 0o700); err != nil {
		t.Fatal(err)
	}
	e.clock = clockAt(9, 40)
	e.recordIn(alpha, "s1", "u1", "user", 0, "alpha one")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.recordIn(alpha, "s1", "u2", "user", 1, "BEFORE the disk")
	e.recordIn(disk, "s1", "u3", "user", 2, "DISKWORK")
	e.recordIn(alpha, "s1", "u4", "user", 3, "AFTER the disk")
	if err := os.Rename(disk, disk+".away"); err != nil {
		t.Fatal(err)
	}
	e.flush("s1", Options{})
	if !e.sentText(0, "BEFORE") || e.sentText(0, "DISKWORK") || e.sentText(0, "AFTER") || e.heldNamed() {
		t.Errorf("before sent %v, waiting sent %v, after sent %v, named %v", e.sentText(0, "BEFORE"), e.sentText(0, "DISKWORK"), e.sentText(0, "AFTER"), e.heldNamed())
	}
}

// A removed directory under .claude/worktrees of a directory neither git
// nor a .backsight.toml names is held, not judged by that directory.
func TestAWorktreeOfAnUnnamedDirectoryIsHeld(t *testing.T) {
	e, alpha, _, _ := worktreeOf(t)
	plain := besideRepo(alpha, "plain")
	wt := filepath.Join(plain, ".claude", "worktrees", "fix")
	if err := os.MkdirAll(wt, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	if v, ok := e.f.checkoutOf(wt); ok {
		t.Errorf("judged by an unnamed directory: %+v", v)
	}
	e.pendingIn(alpha, wt, true)
	e.flush("s1", Options{})
	if e.sentText(0, "WTWORK") || !e.heldNamed() {
		t.Errorf("sent %v, named %v", e.sentText(0, "WTWORK"), e.heldNamed())
	}
}

// A removed worktree of a project folded into another: a run recorded its
// own name, so its turns keep their document and are tagged with the
// target at send, as a live directory's are; a target excluded by its own
// entry gives them up, one in doubt makes them wait, and they go once it is
// cleared.
func TestARemovedWorktreeOfAFoldedProjectFollowsTheFold(t *testing.T) {
	for _, target := range []string{"free", "free in its checkout", "given up", "in doubt"} {
		t.Run(target, func(t *testing.T) {
			e, alpha, _, wt := worktreeOf(t)
			if target == "free in its checkout" {
				wt = filepath.Join(filepath.Dir(wt), "beta", ".claude", "worktrees", "fix")
				addWorktree(t, filepath.Join(filepath.Dir(wt), "..", ".."), wt)
			}
			e.f.Resolver.WithAliases(map[string]string{"beta": "vault"}) // folded before the run saw it
			e.pendingIn(alpha, wt, true)
			if target != "free in its checkout" {
				e.see()
			}
			e.removeWorktrees(wt)
			e.f.Resolver.WithAliases(map[string]string{"beta": "vault"}) // the later process reads it too
			switch target {
			case "given up":
				e.f.FoldKeptOut = func(p string) (string, bool) { return "vault is excluded", false }
			case "in doubt":
				e.f.FoldKeptOut = func(p string) (string, bool) { return "a namesake of vault is excluded", true }
			}
			r := e.flush("s1", Options{})
			doc, tag := "", ""
			for _, it := range e.hs.retains {
				if strings.Contains(it.Content, "WTWORK") {
					doc, tag = it.DocumentID, it.Tags[0]
				}
			}
			switch target {
			case "free", "free in its checkout":
				if doc != "conversation:s1@beta" || tag != "project:vault" || e.heldNamed() {
					t.Errorf("sent to %q tagged %q, named %v", doc, tag, e.heldNamed())
				}
			case "given up":
				if doc != "" || !e.sentText(0, "alpha later") || e.heldNamed() {
					t.Errorf("%+v: sent to %q, named %v", r, doc, e.heldNamed())
				}
			case "in doubt":
				if doc != "" || e.sentText(0, "alpha later") || e.heldNamed() || r.FoldWait == "" {
					t.Fatalf("%+v: sent to %q, named %v", r, doc, e.heldNamed())
				}
				e.f.FoldKeptOut = nil
				if r := e.flush("s1", Options{}); r.Status != Sent || !e.sentText(0, "WTWORK") || e.heldNamed() {
					t.Errorf("once cleared: %+v, named %v", r, e.heldNamed())
				}
			}
		})
	}
}

// Never seen, a removed directory's turns that inherit a folded project
// (beta's, sent before) are held as any unseen removed directory's, the
// fold's doubt notwithstanding: the session is named, and its later turns
// go.
func TestAnUnseenRemovedWorktreeOfAFoldInDoubtIsHeld(t *testing.T) {
	e, alpha, beta, wt := worktreeOf(t)
	e.recordIn(beta, "s1", "u0", "user", 0, "beta first")
	expect(t, e.flush("s1", Options{}), Sent, 1, 1)
	e.recordIn(wt, "s1", "u2", "user", 1, "WTWORK one")
	e.recordIn(alpha, "s1", "u3", "user", 3, "alpha later")
	e.removeWorktrees(wt)
	e.f.Resolver.WithAliases(map[string]string{"beta": "vault"})
	e.f.FoldKeptOut = func(p string) (string, bool) { return "a namesake of vault is excluded", true }
	if r := e.flush("s1", Options{}); e.sentText(0, "WTWORK") || !e.sentText(0, "alpha later") || !e.heldNamed() {
		t.Errorf("%+v: named %v", r, e.heldNamed())
	}
}
