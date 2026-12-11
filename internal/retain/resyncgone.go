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
	"github.com/Barben360/backsight/internal/project"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/transcript"
)

// A resync of a session this PC already handled (a restore, a quarantine
// release, a re-send, connect's start-over, a lost or stale cursor) names
// every record again by today's rules (issue 448). Those of a directory
// removed since cannot be checked against them: a linked worktree of an
// excluded repository outside its main checkout, or a retain = false file
// removed with its directory, no longer says they were kept out when they
// ran. So such a record goes out only when:
//   - this PC sent it before (proofs), or
//   - this PC's record of the session's turns files the directory's
//     records as today's rules would (goneFiledAsBefore): a turn counts
//     only when it was retained whole and recorded while its directories
//     existed (recordTurns, filedTurns), or
//   - the user released it (retain resend-failed --release-held);
//
// and neither the project it goes under today nor the one its turn was
// filed under is kept out of memory on this PC today. One this PC kept out
// when it ran (proofs) stays out without a word, and no release sends it.
// Any other is held: kept out, and the session recorded (gone-held.json)
// for doctor to name until it is sent again, released or dismissed.
//
// The first send of a session this PC never handled (its first flush, a
// backfill of a session live retain only set aside, a fork) is judged as
// any flush is: no record says more than today's rules.

// goneHeldFile records, per session, when a resync last held back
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

// RecordGoneHeld records that a resync held session sid back at at.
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

// ExcludedProject says whether project p is the project of a directory
// privacy.exclude_paths lists (exclude), as res names it, and which entry.
func ExcludedProject(res *project.Resolver, exclude []string, p string) (bool, string) {
	for _, e := range exclude {
		dir := e
		switch {
		case e == "~":
			dir = res.Home()
		case strings.HasPrefix(e, "~/"):
			dir = filepath.Join(res.Home(), e[2:])
		}
		if res.Project(dir) == p {
			return true, "privacy.exclude_paths contains " + e
		}
	}
	return false, ""
}

// projectKeptOut is Flusher.ProjectKeptOut, else ExcludedProject.
func (f *Flusher) projectKeptOut(p string) (bool, string) {
	if f.ProjectKeptOut != nil {
		return f.ProjectKeptOut(p)
	}
	return ExcludedProject(f.Resolver, f.Exclude, p)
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
// handled key, or a record's), or a bare uuid there after the leading run of them a fork copies from its
// parent (the fork guard's); in an index whose bank is not known, any.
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

// released says which held records of session sid the user released:
// every one in this run's plan (Release), else those the record names
// (read once).
func (f *Flusher) released(sid string) func(uuid string) bool {
	if f.Release[sid] {
		return func(string) bool { return true }
	}
	var recorded map[string]bool
	return func(u string) bool {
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

// goneVerdict is what keepGoneOut did: the records it kept out, by End,
// those among them held for want of proof, and the projects kept out
// today that unproven records would go under, with why.
type goneVerdict struct {
	out, held map[int64]bool
	today     []string
}

// keepGoneOut keeps out, in attrs (the resync's, of recs from the
// transcript's start), the records of a removed directory that must not
// go out (see above). handled says whether this PC handled the session
// before; it is asked only when a directory is gone.
func (f *Flusher) keepGoneOut(sid string, recs []transcript.Record, attrs map[int64]attr, handled func() bool) goneVerdict {
	v := goneVerdict{out: map[int64]bool{}, held: map[int64]bool{}}
	gone := goneDirs(recs)
	if len(gone) == 0 || !handled() {
		return v
	}
	_, _, unfiled := f.goneFiledAsBefore(sid, recs, attrs, nil)
	did, free, filed := f.proofs(sid), f.released(sid), f.Attribution.filedTurns(sid)
	today := map[string]string{} // project → why it is kept out today, "" when not
	turn := ""                   // the project the record's turn was filed under, "" unknown
	for _, r := range recs {
		if attribution.IsPrompt(r) {
			turn = filed[r.UUID]
		}
		a := attrs[r.End]
		if !gone[r.CWD] || a.out || f.headless(r.Entrypoint) {
			continue
		}
		p, why := did(r.UUID), ""
		switch {
		case p == wasOut:
			why = keptOutBefore
		case p == unproven && !free(r.UUID) && slices.Contains(unfiled, r.CWD):
			why, v.held[r.End] = keptOutGone, true
		default:
			for _, name := range []string{a.project, turn} {
				if _, ok := today[name]; !ok && name != "" {
					if out, by := f.projectKeptOut(name); out {
						today[name] = "the project of a removed directory's record, " + name + ", is kept out of memory on this PC (" + by + ")"
					} else {
						today[name] = ""
					}
				}
				why = cmpOr(why, today[name])
			}
			if why != "" && p == unproven && !slices.Contains(v.today, why) {
				v.today = append(v.today, why)
			}
		}
		if why != "" {
			a.out, a.why = true, why
			attrs[r.End], v.out[r.End] = a, true
		}
	}
	return v
}

// keepGoneOut keeps out, in attrs, the records of recs (read from c's
// offset) that the resync which wrote c kept out for a removed directory
// (GoneOut), and returns those still ahead of the cursor.
func (c Cursor) keepGoneOut(recs []transcript.Record, attrs map[int64]attr) []string {
	if len(c.GoneOut) == 0 {
		return nil
	}
	var still []string
	for _, r := range recs {
		if slices.Contains(c.GoneOut, r.UUID) {
			a := attrs[r.End]
			a.out, a.why = true, keptOutGone
			attrs[r.End] = a
			still = append(still, r.UUID)
		}
	}
	return still
}
