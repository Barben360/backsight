package retain

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/attribution"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/transcript"
)

// A flush judges a record by its directory, when it sends it (issue 457),
// and a resync (a restore, a quarantine release, a re-send, connect's
// start-over, a lost or stale cursor) names every record again by today's
// rules (issue 448). The records of a directory removed since cannot be
// checked against them: a linked worktree of an excluded repository outside
// its main checkout, or a retain = false file removed with its directory,
// no longer says they are kept out. So such a record goes out only when:
//   - this PC sent it before (proofs), or
//   - a run saw the directory while it existed (SeeDirs) and it was not
//     kept out: attribute then files it as if it were still there, or
//   - this PC's record of the session's turns files the directory's
//     records as today's rules would (goneFiledAsBefore): a turn counts
//     only when it was retained whole and recorded while its directories
//     existed (recordTurns, filedTurns), or
//   - the user released it (retain resend-failed --release-held);
//
// and neither the project it goes under today nor the one its turn was
// filed under is kept out of memory on this PC today. When an exclude
// entry is that project's own directory, the record stays out; when only a
// checkout recorded under its name is kept out, it may be a namesake's, and
// the record is held. One this PC kept out when it ran (proofs) stays out
// without a word, and no release sends it.
// Any other is held: kept out, and the session recorded (gone-held.json)
// for doctor to name until it is sent again, released or dismissed.
//
// A backfill is the exception: in a session started before live retain,
// that this PC never handled, a directory nothing is known of is judged by
// its path alone, as no run could have seen it.

// goneHeldFile records, per session, when a flush last held back
// records of a removed directory that would have gone out (keepGoneOut).
func goneHeldFile(stateDir string) string { return filepath.Join(stateDir, "gone-held.json") }

// releasedHeldFile records, per session, the held records the user
// released (retain resend-failed --release-held), by uuid: one held later
// is not released by an earlier release.
func releasedHeldFile(stateDir string) string { return filepath.Join(stateDir, "released-held.json") }

// GoneHeld reads the sessions held (session → when); absent: none.
func GoneHeld(stateDir string) (map[string]time.Time, error) {
	return loadMap[time.Time](goneHeldFile(stateDir))
}

// ReleasedHeld reads the records released (session → uuids); absent: none.
func ReleasedHeld(stateDir string) (map[string][]string, error) {
	return loadMap[[]string](releasedHeldFile(stateDir))
}

// releaseMarksFile keeps, per session, the mark of a release not done yet
// (ReleaseMark), which outlives the session's cursor: a flush that finds
// none holds what the mark holds.
func releaseMarksFile(stateDir string) string { return filepath.Join(stateDir, "release-marks.json") }

// releaseMarks reads the marks of the releases not done yet (session →
// mark); absent: none.
func releaseMarks(stateDir string) (map[string]ReleaseMark, error) {
	return loadMap[ReleaseMark](releaseMarksFile(stateDir))
}

// setReleaseMark records m as session sid's release mark.
func setReleaseMark(stateDir, sid string, m ReleaseMark) error {
	return lockedUpdate(stateDir, releaseMarksFile(stateDir), func(all map[string]ReleaseMark) { all[sid] = m })
}

// forgetReleaseMark drops session sid's release mark: done, or replaced
// by a whole re-send. Best effort: a mark left behind is dropped by the
// next flush that is past it, or holds what it held.
func forgetReleaseMark(stateDir, sid string) {
	if m, err := releaseMarks(stateDir); err == nil {
		if _, ok := m[sid]; !ok {
			return
		}
	}
	_ = lockedUpdate(stateDir, releaseMarksFile(stateDir), func(all map[string]ReleaseMark) { delete(all, sid) })
}

// RecordGoneHeld records that a flush held session sid back at at.
func RecordGoneHeld(stateDir, sid string, at time.Time) error {
	return lockedUpdate(stateDir, goneHeldFile(stateDir), func(m map[string]time.Time) { m[sid] = at.UTC() })
}

// ForgetGoneHeld removes sessions sids from the record of the sessions
// held: sent again, released or dismissed.
func ForgetGoneHeld(stateDir string, sids []string) error {
	return lockedUpdate(stateDir, goneHeldFile(stateDir), func(m map[string]time.Time) {
		for _, sid := range sids {
			delete(m, sid)
		}
	})
}

// RecordReleasedHeld records that the user released records uuids of
// session sid.
func RecordReleasedHeld(stateDir, sid string, uuids []string) error {
	return lockedUpdate(stateDir, releasedHeldFile(stateDir), func(m map[string][]string) {
		for _, u := range uuids {
			if !slices.Contains(m[sid], u) {
				m[sid] = append(m[sid], u)
			}
		}
	})
}

// heldLockWait: how long lockedUpdate waits for another writer.
const heldLockWait = 2 * time.Second

// lockedUpdate applies change to the JSON object file at path under its
// lock (flushes and retain resend-failed write it): a file that cannot be
// read is an error, never rebuilt empty.
func lockedUpdate[V any](stateDir, path string, change func(map[string]V)) error {
	lock := filepath.Join(paths.Dirs{State: stateDir}.LocksDir(), filepath.Base(path)+".lock")
	deadline := time.Now().Add(heldLockWait)
	l, _, err := state.Acquire(lock, "retain")
	for held := (*state.HeldError)(nil); errors.As(err, &held) && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		l, _, err = state.Acquire(lock, "retain")
	}
	if err != nil {
		return err
	}
	defer func() { _ = l.Release() }()
	m, err := loadMap[V](path)
	if err != nil {
		return err
	}
	change(m)
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, raw, 0o600)
}

// heldKey indexes a record held for a removed directory (sendRuns): its
// bare uuid then says neither that it was kept out when it ran, nor, once
// released, that it is a fork's copy. With no uuid it is the session's
// handled key, written once it keeps any record out: a session kept out
// whole holds only bare uuids, as a fork's copies do.
func heldKey(bank, sid, uuid string) string { return sessionKey(bank, sid, uuid) + "\x00held" }

// hasHeld says whether idx holds uuid's held key, under bank or, as
// ownKey, the name bank had before bank rename moved it.
func hasHeld(idx *SentIndex, bank, sid, uuid string) bool {
	return idx.Has(heldKey(bank, sid, uuid)) || bank == config.DefaultBank && idx.Has(heldKey(config.LegacyBank, sid, uuid))
}

// sends is what this PC recorded of its sends to one server: the sent
// index, the banks its keys may name (none known: they prove nothing) and
// the directory of the cursors and .dropped marks.
type sends struct {
	index   *SentIndex
	banks   []string
	cursors string
}

func (s sends) own(sid, u string) bool {
	return slices.ContainsFunc(s.banks, func(b string) bool { return ownKey(s.index, b, sid, u) != "" })
}

func (s sends) held(sid, u string) bool {
	return slices.ContainsFunc(s.banks, func(b string) bool { return hasHeld(s.index, b, sid, u) })
}

// allSends is this PC's record of its sends to the server, then those
// connect moved aside (one directory per connect, read once per run).
func (f *Flusher) allSends() []sends {
	if f.moved == nil {
		f.moved = []sends{}
		ents, _ := os.ReadDir(f.Dirs.ConnectDir())
		for _, e := range ents {
			dir := filepath.Join(f.Dirs.ConnectDir(), e.Name())
			cursors := filepath.Join(dir, filepath.Base(f.Dirs.CursorsDir()))
			idx, err := LoadSentIndex(filepath.Join(dir, filepath.Base(f.Dirs.SentIndexDir())))
			if err != nil {
				idx = &SentIndex{}
			}
			f.moved = append(f.moved, sends{index: idx, banks: movedBanks(dir, cursors), cursors: cursors})
		}
	}
	idx := f.Index
	if idx == nil {
		idx = &SentIndex{}
	}
	return append([]sends{{index: idx, banks: []string{f.Bank}, cursors: f.Dirs.CursorsDir()}}, f.moved...)
}

// movedBanks are the banks the sends connect moved into dir went to: the
// one meta.json records, and those the moved cursors name (the bank may
// have changed before connect, or the folder be older than that record).
func movedBanks(dir, cursors string) []string {
	var meta struct {
		Bank string `json:"bank"`
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "meta.json")); err == nil {
		_ = json.Unmarshal(raw, &meta)
	}
	out := []string{meta.Bank}
	ents, _ := os.ReadDir(cursors)
	for _, e := range ents {
		if sid, isCursor := strings.CutSuffix(e.Name(), ".json"); isCursor {
			c, _, _ := LoadCursor(cursors, sid)
			out = append(out, c.Bank)
		}
	}
	slices.Sort(out)
	return slices.DeleteFunc(slices.Compact(out), func(b string) bool { return b == "" })
}

// handledBefore says whether this PC handled session sid before, for this
// server or an earlier one: a cursor that did more than set it aside for
// backfill, a .dropped mark, a key of the session in a sent index (its
// handled key, or a record's), or a bare uuid there after the leading run
// of them a fork copies from its parent (the fork guard's); in an index
// whose bank is not known, any.
func (f *Flusher) handledBefore(sid string, recs []transcript.Record) bool {
	return slices.ContainsFunc(f.allSends(), func(s sends) bool {
		if c, ok, _ := LoadCursor(s.cursors, sid); ok && !c.Backfill || len(droppedIn(s.cursors, sid).Records) > 0 || s.held(sid, "") {
			return true
		}
		leading := len(s.banks) > 0
		for _, r := range recs {
			bare := s.index.Has(r.UUID)
			if s.own(sid, r.UUID) || s.held(sid, r.UUID) || bare && !leading {
				return true
			}
			leading = leading && bare
		}
		return false
	})
}

// proof is what this PC's records say it did with a record when it ran.
type proof int

const (
	unproven proof = iota
	wasSent        // its session key, or a .dropped mark (a restore's, a re-send's)
	wasOut         // its bare uuid alone: kept out (sendRuns), or a fork's copy, never sent either
)

// proofs says what this PC did with each record of session sid, for this
// server or an earlier one (read once asked): sent to one wins.
func (f *Flusher) proofs(sid string) func(uuid string) proof {
	var all []sends
	lost := map[string]bool{}
	return func(u string) proof {
		if all == nil {
			all = f.allSends()
			for _, s := range all {
				maps.Copy(lost, droppedIn(s.cursors, sid).Records)
			}
		}
		switch {
		case lost[u] || slices.ContainsFunc(all, func(s sends) bool { return s.own(sid, u) }):
			return wasSent
		case slices.ContainsFunc(all, func(s sends) bool { return len(s.banks) > 0 && s.index.Has(u) && !s.held(sid, u) }):
			return wasOut
		}
		return unproven
	}
}

// goneDir says whether directory dir no longer exists (removed, or a file
// in its place). One that cannot be looked at is not gone: OptedOut keeps
// its records out until it can be.
func goneDir(dir string) bool {
	fi, err := os.Stat(dir)
	return errors.Is(err, fs.ErrNotExist) || err == nil && !fi.IsDir()
}

// goneDirs lists the directories of recs that no longer exist.
func goneDirs(recs []transcript.Record) map[string]bool {
	gone, seen := map[string]bool{}, map[string]bool{}
	for _, r := range recs {
		if r.CWD != "" && !seen[r.CWD] {
			seen[r.CWD] = true
			if goneDir(r.CWD) {
				gone[r.CWD] = true
			}
		}
	}
	return gone
}

// released says which held records of session sid (recs, its transcript)
// the user released: those in this run's plan (Release, under
// ReleaseUnder), and those the record names (read once).
func (f *Flusher) released(sid string, recs []transcript.Record) func(uuid string) bool {
	if f.unreleased {
		return func(string) bool { return false }
	}
	chosen := map[string]bool{}
	if f.Release[sid] {
		for _, r := range recs {
			if f.releasedDir(r.CWD) {
				chosen[r.UUID] = true
			}
		}
	}
	var recorded map[string]bool
	return func(u string) bool {
		if chosen[u] {
			return true
		}
		if recorded == nil {
			recorded = map[string]bool{}
			m, _ := ReleasedHeld(f.Dirs.State)
			for _, x := range m[sid] {
				recorded[x] = true
			}
		}
		return recorded[u]
	}
}

// keptOutBefore: why a removed directory's record this PC kept out when
// it ran stays out, a release notwithstanding.
const keptOutBefore = "a removed directory's record this PC kept out when it ran"

// goneVerdict is what keepGoneOut did: the records it kept out, by End, and
// those among them held, for want of proof or in doubt of their project's
// name. today: why a re-send must not go now: an unproven record's project
// is kept out today, or any record's is in doubt.
type goneVerdict struct {
	out, held map[int64]bool
	today     []string
}

// keepGoneOut keeps out, in attrs (the resync's, of recs from the
// transcript's start), the records of a removed directory that must not
// go out (see above). hold says whether one nothing is known of is held,
// or judged by its path (a backfill); it is asked only when a directory is
// gone. One that ran since retain_since is held whatever hold says.
func (f *Flusher) keepGoneOut(sid string, recs []transcript.Record, attrs map[int64]attr, hold func() bool) goneVerdict {
	v := goneVerdict{out: map[int64]bool{}, held: map[int64]bool{}}
	gone := goneDirs(recs)
	if len(gone) == 0 {
		return v
	}
	// A record that ran since retain_since could have been seen (SeeDirs):
	// it is never judged by its path alone.
	seen, _ := f.seenDirs(sid)
	holds := hold()
	_, _, unfiled := f.goneFiledAsBefore(sid, recs, attrs, nil)
	at := endsOf(recs)
	unknown := func(r transcript.Record) bool {
		if slices.Contains(unfiled, r.CWD) {
			return true
		}
		_, known := seen[r.CWD]
		_, judged := f.seenFor(seen, r, at)
		return known && !judged // past the run that saw it
	}
	did, free, filed := f.proofs(sid), f.released(sid, recs), f.Attribution.filedTurns(sid)
	turn := "" // the project the record's turn was filed under, "" unknown
	for _, r := range recs {
		if attribution.IsPrompt(r) {
			turn = filed[r.UUID]
		}
		a := attrs[r.End]
		if !gone[r.CWD] || a.out && !a.foldDoubt || f.headless(r.Entrypoint) {
			continue
		}
		p, why, doubt := did(r.UUID), "", ""
		switch {
		case p == wasOut:
			why = keptOutBefore
		case p == unproven && (holds || !r.Timestamp.Before(f.RetainSince)) && !free(r.UUID) && unknown(r):
			why, v.held[r.End] = keptOutGone, true
		default:
			for _, name := range []string{a.project, turn} {
				n := nameOut{}
				if name != "" {
					n = f.nameKeptOut(name)
				}
				reason := "the project of a removed directory's record, " + name + ", is kept out of memory on this PC (" + n.why + ")"
				switch {
				case !n.out:
					continue
				case n.own:
					why = cmpOr(why, reason)
				default:
					doubt = cmpOr(doubt, reason)
				}
			}
			if why != "" && p == unproven && !slices.Contains(v.today, why) {
				v.today = append(v.today, why)
			}
			if why == "" && doubt != "" {
				why, v.held[r.End] = keptOutGone, true
				if !slices.Contains(v.today, doubt) {
					v.today = append(v.today, doubt)
				}
			}
		}
		if why != "" {
			// held or kept out here, not waiting on a fold's target
			a.out, a.why, a.foldDoubt = true, why, false
			attrs[r.End], v.out[r.End] = a, true
		}
	}
	return v
}

// GoneWait is how long after it ran a record held for a directory missing
// at a run waits for it instead, with the session's records after it: an
// unmounted disk, a checkout moved and moved back. Past it, the record is
// held. A record first read later than that (the server or the PC down)
// is held at once.
const GoneWait = 2 * time.Hour

const goneWaitDetail = "a turn ran in a directory missing now: it waits for it to come back"

// goneWaiting is the index in recs of the first held record that ran less
// than GoneWait before now, -1 when none did.
func goneWaiting(recs []transcript.Record, held map[int64]bool, now time.Time) int {
	for i, r := range recs {
		if held[r.End] && now.Sub(r.Timestamp) < GoneWait {
			return i
		}
	}
	return -1
}

// keepGoneOut keeps out, in attrs, the records of recs (read from c's
// offset) that the flush which wrote c kept out for a removed directory
// (GoneOut), and returns those still ahead of the cursor. One whose
// directory exists again is judged as any live directory's is.
func (c Cursor) keepGoneOut(recs []transcript.Record, attrs map[int64]attr) []string {
	if len(c.GoneOut) == 0 {
		return nil
	}
	var still []string
	for _, r := range recs {
		if slices.Contains(c.GoneOut, r.UUID) && goneDir(r.CWD) {
			a := attrs[r.End]
			a.out, a.why, a.foldDoubt = true, keptOutGone, false
			attrs[r.End] = a
			still = append(still, r.UUID)
		}
	}
	return still
}
