package retain

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/attribution"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/stats"
	"github.com/Barben360/backsight/internal/transcript"
)

// Sessions sent while the server's extraction failed (issue 149). The
// server accepts a part before its extraction LLM reads it: with a key the
// provider rejects, the part fails there, leaving its document absent (a
// first part, given up 24 h later: replace_unconfirmed) or without that
// part (a later one, never reported). Such a session is sent again whole,
// as a re-attribution sends one (ApplyResend: its documents deleted, its
// records sent again under new operation ids): what failed and what did
// not, so no part is missing and none stored twice.

// ResendFailed is the reason of such a re-send.
const ResendFailed = "failed"

// ResendReleased is the reason of a release of held records never sent
// (Resend.ReleaseOnly): nothing is deleted, they alone go.
const ResendReleased = "released"

// FailedPages: the pages of failed operations read (100 each, the newest
// first) to name the sessions to send again; a longer list is cut.
const FailedPages = 100

// FailedPlan is what retain resend-failed would send again.
type FailedPlan struct {
	// Named: the sessions a failed retain or a given-up part names.
	Named int `json:"named"`
	// NotHere: those whose transcript is not on this PC (another PC's,
	// or gone): nothing to send them again from.
	NotHere int `json:"not_here"`
	// Done: those sent again since their last failure.
	Done int `json:"done"`
	// Dismissed: those the user dismissed since their last failure.
	Dismissed int           `json:"dismissed"`
	Held      []HeldSession `json:"held"`
	Resends   []Resend      `json:"resends"`
	Cost      Estimate      `json:"cost"`
}

// PlanFailedResends plans a whole re-send of each session named (session
// id → its latest failure, as the server or this PC dated it) whose
// transcript is on this PC, unless it was sent again (resent) or dismissed
// since, or its own state holds it: quarantined, queued for backfill, a
// first part still pending, or continued on another PC, as a
// re-attribution holds it; or a directory of its records gone whose
// records cannot be filed as they were (goneFiledAsBefore: a
// re-attribution holds any) and whose project the user did not name
// (NameGone, or the record of it). docs is the bank's listing: every
// conversation document of a session planned is deleted before its
// records go again. It writes nothing.
func (f *Flusher) PlanFailedResends(named, resent, dismissed map[string]time.Time, docs []hindsight.DocumentItem, transcripts []string, prices Prices) FailedPlan {
	plan := FailedPlan{Named: len(named), Held: []HeldSession{}, Resends: []Resend{}}
	paths := f.sessionPaths(transcripts)
	byDoc := map[string][]hindsight.DocumentItem{}
	for _, d := range docs {
		if sid, _, ok := conversationDoc(d.ID); ok {
			byDoc[sid] = append(byDoc[sid], d)
		}
	}
	splits, splitErr := SplitSessions(f.Dirs.State)
	for _, sid := range slices.Sorted(maps.Keys(named)) {
		path, ok := paths[sid]
		switch {
		case !ok:
			plan.NotHere++
			continue
		case resent[sid].After(named[sid]):
			plan.Done++
			continue
		case dismissed[sid].After(named[sid]):
			plan.Dismissed++
			continue
		case splitErr != nil:
			plan.Held = append(plan.Held, HeldSession{Session: sid, Reason: "this PC's " + SplitSessionsFile(f.Dirs.State) + " cannot be read (" + splitErr.Error() + ")"})
			continue
		case len(splits[sid].Documents) > 0:
			plan.Held = append(plan.Held, HeldSession{Session: sid, Reason: HeldElsewhere})
			continue
		}
		if why := f.sessionHeld(sid); why != "" {
			plan.Held = append(plan.Held, HeldSession{Session: sid, Reason: why})
			continue
		}
		// a failure since the last whole re-send or dismissal: only a whole
		// re-send mends it, a release included
		failed := f.Failed[sid]
		whole := !failed.IsZero() && !resent[sid].After(failed) && !dismissed[sid].After(failed)
		r, held := f.planFailedSession(sid, path, byDoc[sid], prices, whole)
		switch {
		case held != "":
			plan.Held = append(plan.Held, HeldSession{Session: sid, Reason: held})
		case r != nil:
			plan.Resends = append(plan.Resends, *r)
			plan.Cost = plan.Cost.Add(r.Estimate)
		}
	}
	return plan
}

// planFailedSession is the whole re-send of one session: every record its
// transcript holds that is not kept out, under today's projects. nil when
// it holds none. A release (Release) of a session that needs no whole
// re-send (whole false) sends its held records alone, deleting nothing,
// when its cursor can be rewound (releaseOnly).
func (f *Flusher) planFailedSession(sid, path string, docs []hindsight.DocumentItem, prices Prices, whole bool) (*Resend, string) {
	recs, _, err := readConversation(f.harnessFor(path), path)
	if err != nil {
		return nil, "its transcript cannot be read: " + err.Error()
	}
	attrs := f.attribute(sid, recs, attr{})
	gone, why, held := f.goneFiledAsBefore(sid, recs, attrs, nil)
	var release []string
	if f.Release[sid] {
		// Those held now (as a resync would hold them without any
		// release, an earlier one not sent yet included) under the
		// directories named go under today's rules, unless their project
		// is kept out today; one held later is not released.
		g := *f
		g.Release, g.unreleased = nil, true
		heldAttrs := g.attribute(sid, recs, attr{})
		g.keepGoneOut(sid, recs, heldAttrs, func() bool { return true })
		for _, r := range recs {
			if heldAttrs[r.End].why == keptOutGone && f.releasedDir(r.CWD) {
				release = append(release, r.UUID)
			}
		}
		switch {
		case len(release) == 0 && len(f.ReleaseUnder) > 0:
			return nil, HeldNoneUnder
		case len(release) == 0 && !whole:
			return nil, HeldNoneHeld
		}
		if v := f.keepGoneOut(sid, recs, attrs, func() bool { return true }); len(v.today) > 0 {
			return nil, HeldKeptOutToday + " (" + strings.Join(v.today, "; ") + ")"
		}
		why = ""
	}
	var named map[string]string
	if p := f.NameGone[sid]; why != "" && p != "" {
		// the user named a project: the directories held go under it, each
		// record of theirs only if this PC sent it before (attribute)
		named = map[string]string{}
		for _, d := range held {
			named[d] = p
		}
		attrs = f.attributeNamed(sid, recs, attr{}, named)
		gone, why, _ = f.goneFiledAsBefore(sid, recs, attrs, named)
	}
	if why == "" {
		why = heldByFold(recs, attrs)
	}
	if why != "" {
		return nil, why
	}
	// Before anything is deleted: the next flush would hold them again, or
	// keep out those counted so below.
	v := f.keepGoneOut(sid, recs, attrs, func() bool { return true })
	if len(v.today) > 0 {
		return nil, HeldKeptOutToday + " (" + strings.Join(v.today, "; ") + ")"
	}
	gone = max(gone-len(v.out), 0)
	if _, ok := f.seenDirs(sid); !ok && len(goneDirs(recs)) > 0 {
		// it alone may say a removed directory's records were kept out
		return nil, HeldGone + ": this PC's record of the directories its turns ran in cannot be read (" + f.Attribution.seenDirsFile(sid) + "): repair it, or stop naming the session with --dismiss. Deleting it would let a release send turns kept out when they ran"
	}
	for _, d := range docs {
		if l := d.Metadata["last_uuid"]; l != "" && indexOf(recs, l) < 0 {
			// written from a transcript this machine does not hold: never
			// deleted from here
			return nil, HeldElsewhere
		}
	}
	if f.Release[sid] && !whole {
		if cur, ok, _ := LoadCursor(f.Dirs.CursorsDir(), sid); ok && state.SameBank(cur.Bank, f.Bank) {
			return f.releaseOnly(sid, path, recs, attrs, release, prices)
		}
	}
	r := &Resend{Session: sid, Transcript: path, Reason: ResendFailed, Documents: []string{}, Projects: []string{}, Gone: gone, Named: named, Release: release}
	for _, d := range docs {
		r.Documents = append(r.Documents, d.ID)
	}
	var chars int64
	for _, rec := range recs {
		a := attrs[rec.End]
		if a.out || f.headless(rec.Entrypoint) {
			r.KeptOut++
			continue
		}
		r.Records++
		if why := f.addResent(r, a.project); why != "" {
			return nil, why
		}
		for _, t := range rec.Turns {
			chars += int64(len(t.Content))
		}
	}
	if r.Records == 0 {
		// listed, so the session doctor names can be dismissed
		return nil, HeldNothing
	}
	r.Estimate = EstimateSession(chars, prices)
	return r, ""
}

// releaseOnly is the release of session sid's held records release, never
// sent: they alone go, under today's projects (attrs, the release's), and
// nothing is deleted.
func (f *Flusher) releaseOnly(sid, path string, recs []transcript.Record, attrs map[int64]attr, release []string, prices Prices) (*Resend, string) {
	r := &Resend{Session: sid, Transcript: path, Reason: ResendReleased, Documents: []string{}, Projects: []string{}, Release: release, ReleaseOnly: true}
	var chars int64
	for _, rec := range recs {
		if a := attrs[rec.End]; slices.Contains(release, rec.UUID) && !a.out && !f.headless(rec.Entrypoint) {
			r.Records++
			if why := f.addResent(r, a.project); why != "" {
				return nil, why
			}
			for _, t := range rec.Turns {
				chars += int64(len(t.Content))
			}
		}
	}
	if r.Records == 0 {
		return nil, HeldNothing
	}
	r.Gone = r.Records
	r.Estimate = EstimateSession(chars, prices)
	return r, ""
}

// releasedDir says whether a release (Release) covers directory dir's held
// records: it names no directory (ReleaseUnder), or dir is one it names or
// lies under one.
func (f *Flusher) releasedDir(dir string) bool {
	return len(f.ReleaseUnder) == 0 || slices.ContainsFunc(f.ReleaseUnder, func(root string) bool {
		d, root := filepath.Clean(dir), filepath.Clean(root)
		return inside(d, strings.TrimSuffix(root, string(filepath.Separator))) || root == string(filepath.Separator)
	})
}

// goneFiledAsBefore checks the records of recs whose directory no longer
// exists (a removed worktree or clone), which a re-send deletes from the
// server and sends again under today's names (attrs, what the next flush
// gives them). Today's disk names such a directory by nothing better than
// its basename, so its records usually keep the previous record's project:
// right for a worktree of the repository the session was in, wrong for
// another's. So each directory's retained records must be filed today
// under the project they were filed under when they ran, as this PC
// recorded the session's turns (the attribution ledger):
//   - every turn holding one was recorded, so none of it was kept out of
//     memory then (a worktree of an excluded repository is not known to be
//     one any more);
//   - the turns where the directory holds most of the records agree on one
//     project, the directory's then (a directory named by its repository
//     files all its records under one project; a minority of a turn's
//     records says nothing of theirs);
//   - each of its records goes under that project today.
//
// A directory the user named a project for (named, a plan's, or the
// record's: goneName) passes: attribute filed its records there, those
// this PC sent before, and kept the others out. So does one a run saw
// while it existed (SeeDirs): attribute files it as it would have then.
//
// It returns how many retained records lie in a removed directory, or,
// when one directory fails, why the session is held, naming each that
// does, and those directories: deleting its documents first, the session
// cannot be sent without those records nor with them under a guess.
func (f *Flusher) goneFiledAsBefore(sid string, recs []transcript.Record, attrs map[int64]attr, named map[string]string) (int, string, []string) {
	type dir struct {
		recs   []int
		inTurn map[int]int // its records per turn (the turn's prompt index)
	}
	dirs := map[string]*dir{}
	var order []string
	seen := map[string]bool{}
	for _, r := range recs {
		if r.CWD == "" || seen[r.CWD] {
			continue
		}
		seen[r.CWD] = true
		if fi, err := os.Stat(r.CWD); err != nil || !fi.IsDir() {
			dirs[r.CWD] = &dir{inTurn: map[int]int{}}
			order = append(order, r.CWD)
		}
	}
	if len(order) == 0 {
		return 0, "", nil
	}
	name := f.goneNames(sid, named)
	known, _ := f.seenDirs(sid)
	filed := f.Attribution.filedTurns(sid)
	turn := make([]int, len(recs)) // the index of each record's prompt, -1 before the first
	size := map[int]int{}
	start := -1
	for i, r := range recs {
		if attribution.IsPrompt(r) {
			start = i
		}
		turn[i] = start
		size[start]++
		if d := dirs[r.CWD]; d != nil {
			d.recs = append(d.recs, i)
			d.inTurn[start]++
		}
	}
	filedAs := func(t int) (string, bool) {
		if t < 0 {
			return "", false
		}
		p, ok := filed[recs[t].UUID]
		return p, ok
	}
	var why, held []string
	n := 0
	for _, cwd := range order {
		d := dirs[cwd]
		if _, ok := known[cwd]; ok || name(cwd) != "" || f.inCheckout(cwd) {
			for _, i := range d.recs {
				if a := attrs[recs[i].End]; !a.out && !f.headless(recs[i].Entrypoint) {
					n++
				}
			}
			continue
		}
		var kept []int
		recorded := true
		for _, i := range d.recs {
			if a := attrs[recs[i].End]; a.out && !a.foldDoubt || f.headless(recs[i].Entrypoint) {
				continue // not sent again
			}
			kept = append(kept, i)
			if _, ok := filedAs(turn[i]); !ok {
				recorded = false
			}
		}
		if len(kept) == 0 {
			continue
		}
		was, several := "", false
		for t, c := range d.inTurn {
			if p, ok := filedAs(t); ok && 2*c > size[t] {
				several = several || (was != "" && was != p)
				was = cmpOr(was, p)
			}
		}
		switch {
		case !recorded || was == "":
			why, held = append(why, cwd+" (no record of the project its turns were filed under)"), append(held, cwd)
			continue
		case several:
			why, held = append(why, cwd+" (its turns were filed under several projects)"), append(held, cwd)
			continue
		}
		moved := ""
		for _, i := range kept {
			if p := attrs[recs[i].End].project; p != was {
				moved = p
				break
			}
		}
		if moved != "" {
			why, held = append(why, fmt.Sprintf("%s (its turns were filed under %s; today's rules would file them under %s)", cwd, was, moved)), append(held, cwd)
			continue
		}
		n += len(kept)
	}
	if len(why) > 0 {
		return 0, HeldGone + ": " + strings.Join(why, "; "), held
	}
	return n, "", nil
}

// SessionOfDocument is the session a conversation document belongs to.
func SessionOfDocument(id string) (string, bool) {
	sid, _, ok := conversationDoc(id)
	return sid, ok
}

// failedResendsFile records, per session, when retain resend-failed last
// sent it again: a failure older than that is repaired. Entries are kept
// for good: doctor counts the sessions not recovered with no window.
func failedResendsFile(stateDir string) string { return filepath.Join(stateDir, "resent-failed.json") }

// FailedResends reads that record; absent: none.
func FailedResends(stateDir string) (map[string]time.Time, error) {
	return loadMap[time.Time](failedResendsFile(stateDir))
}

// RecordFailedResend records that session sid was sent again at at.
func RecordFailedResend(stateDir, sid string, at time.Time) error {
	return updateMap(failedResendsFile(stateDir), func(m map[string]time.Time) { m[sid] = at.UTC() })
}

// dismissedFailedFile records, per session, when the user dismissed its
// failures (retain resend-failed --dismiss): a failure older than that is
// neither planned nor counted as not recovered; a later one is.
func dismissedFailedFile(stateDir string) string {
	return filepath.Join(stateDir, "dismissed-failed.json")
}

// DismissedFailures reads that record; absent: none.
func DismissedFailures(stateDir string) (map[string]time.Time, error) {
	return loadMap[time.Time](dismissedFailedFile(stateDir))
}

// DismissFailed records sessions sids as dismissed at at.
func DismissFailed(stateDir string, sids []string, at time.Time) error {
	return updateMap(dismissedFailedFile(stateDir), func(m map[string]time.Time) {
		for _, sid := range sids {
			m[sid] = at.UTC()
		}
	})
}

// goneProjectsFile records, per session, the project the user named for
// each removed directory its records could not be filed from (retain
// resend-failed --project): attribute files there the records of that
// directory this PC sent before, where today's disk names it by its
// basename at best.
func goneProjectsFile(stateDir string) string { return filepath.Join(stateDir, "gone-projects.json") }

// GoneProjects reads that record (session → directory → project); absent:
// none.
func GoneProjects(stateDir string) (map[string]map[string]string, error) {
	return loadMap[map[string]string](goneProjectsFile(stateDir))
}

// SetGoneProjects records dirs (directory → project) for session sid, on
// top of what it holds.
func SetGoneProjects(stateDir, sid string, dirs map[string]string) error {
	return updateMap(goneProjectsFile(stateDir), func(m map[string]map[string]string) {
		if m[sid] == nil {
			m[sid] = map[string]string{}
		}
		maps.Copy(m[sid], dirs)
	})
}

// ForgetGoneProjects removes what the record holds for sessions sids.
func ForgetGoneProjects(stateDir string, sids []string) error {
	return updateMap(goneProjectsFile(stateDir), func(m map[string]map[string]string) {
		for _, sid := range sids {
			delete(m, sid)
		}
	})
}

// goneNames is the project named for each removed directory of session
// sid: named's (a plan's), else the record's, read once on first ask;
// "" for none.
func (f *Flusher) goneNames(sid string, named map[string]string) func(dir string) string {
	var rec map[string]string
	read := false
	return func(dir string) string {
		if p := named[dir]; p != "" {
			return p
		}
		if !read {
			m, _ := GoneProjects(f.Dirs.State)
			rec, read = m[sid], true
		}
		return rec[dir]
	}
}

// loadMap reads a JSON object file; absent: empty.
func loadMap[V any](path string) (map[string]V, error) {
	out := map[string]V{}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}

// updateMap applies change to the JSON object file at path (one that
// cannot be read is rebuilt) and writes it back.
func updateMap[V any](path string, change func(map[string]V)) error {
	m, err := loadMap[V](path)
	if err != nil {
		m = map[string]V{}
	}
	change(m)
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, raw, 0o600)
}

// NamedFailures names the sessions a failed send names, each with its
// latest failure: the conversation documents of the failed retains among
// ops finished since since, and those of the parts this PC gave up
// unconfirmed (replace_unconfirmed events) since then. retains and givenUp
// count what was read.
func NamedFailures(ops []hindsight.Operation, events []stats.Event, since time.Time) (named map[string]time.Time, retains, givenUp int) {
	named = map[string]time.Time{}
	note := func(doc string, at time.Time) {
		if sid, ok := SessionOfDocument(doc); ok && at.After(named[sid]) {
			named[sid] = at
		}
	}
	for _, op := range ops {
		if !strings.Contains(op.Type, "retain") || op.FinishedAt().Before(since) {
			continue
		}
		retains++
		note(op.DocumentID, op.FinishedAt())
	}
	for _, e := range events {
		if e.Event == "replace_unconfirmed" && !e.TS.Before(since) {
			givenUp++
			note(e.Document, e.TS)
		}
	}
	return named, retains, givenUp
}

// Failure is a session not recovered, and its latest failure.
type Failure struct {
	Session string
	At      time.Time
}

// Unrecovered lists, the oldest failure first, the sessions of named
// (session → its latest failure) that this PC sent and can still send
// again (its cursor names a transcript still here), neither sent again
// nor dismissed since that failure: what retain resend-failed has left to
// do, held sessions included. A session sent again has no cursor until
// the next flush: the record of it counts first.
func Unrecovered(d paths.Dirs, named map[string]time.Time) ([]Failure, error) {
	resent, err := FailedResends(d.State)
	if err != nil {
		return nil, err
	}
	dismissed, err := DismissedFailures(d.State)
	if err != nil {
		return nil, err
	}
	var out []Failure
	for sid, at := range named {
		if resent[sid].After(at) || dismissed[sid].After(at) {
			continue
		}
		cur, ok, _ := LoadCursor(d.CursorsDir(), sid)
		if !ok || cur.Transcript == "" {
			continue
		}
		if _, err := os.Stat(cur.Transcript); err != nil {
			continue
		}
		out = append(out, Failure{Session: sid, At: at})
	}
	slices.SortFunc(out, func(a, b Failure) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.Session, b.Session)
	})
	return out, nil
}
