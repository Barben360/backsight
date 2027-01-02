package retain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/consentgate"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/state"
)

// EpochDocument holds the bank's restore epoch, in its control bank:
// `restore` writes it, every client reads it before flushing (decision
// 0044).
const EpochDocument = "backsight:epoch"

// Epoch is the bank's restore epoch; 0 when it was never restored.
type Epoch struct {
	Epoch           int       `json:"epoch"`
	RestoredAt      time.Time `json:"restored_at"`
	BackupCreatedAt time.Time `json:"backup_created_at"`
	// History: the last epochs written, oldest first, this one included.
	History []EpochEntry `json:"history,omitempty"`
}

// EpochEntry is one restore of the epoch history.
type EpochEntry struct {
	Epoch           int       `json:"epoch"`
	BackupCreatedAt time.Time `json:"backup_created_at"`
}

// historyMax: how many restores the epoch document remembers. A client
// further behind than that compares every cursor sent since its own last
// reconcile (decision 0044, block 1 review).
const historyMax = 10

// EpochUnreadable is an epoch document the server holds but whose metadata
// does not parse: the server answered, the document is wrong.
type EpochUnreadable struct{ Reason string }

func (e *EpochUnreadable) Error() string { return EpochDocument + ": " + e.Reason }

// ReadEpoch reads the restore epoch of bank (the memory bank) from its
// control bank. No control bank or no document is epoch 0 (every bank
// before its first restore); any other failure, or metadata that does not
// parse (*EpochUnreadable), is an error: the caller must not act on a guess.
// A document written before the history existed has a history of itself.
func ReadEpoch(ctx context.Context, cl *hindsight.Client, bank string) (Epoch, error) {
	var ep Epoch
	doc, err := cl.GetDocument(ctx, ControlBank(bank), EpochDocument)
	var apiErr *hindsight.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.Kind == hindsight.NotFound:
		return ep, nil
	case err != nil:
		return ep, errors.New(errSummary(err))
	}
	return EpochFromMetadata(doc.Metadata)
}

// EpochFromMetadata reads the epoch document's metadata (what ReadEpoch
// gets through the API, or restore reads from the database when the API is
// down). Metadata that does not parse is *EpochUnreadable.
func EpochFromMetadata(meta map[string]string) (Epoch, error) {
	var ep Epoch
	var err error
	if ep.Epoch, err = strconv.Atoi(meta["epoch"]); err != nil || ep.Epoch < 0 {
		return ep, &EpochUnreadable{fmt.Sprintf("epoch %q is not a number", meta["epoch"])}
	}
	for key, t := range map[string]*time.Time{"restored_at": &ep.RestoredAt, "backup_created_at": &ep.BackupCreatedAt} {
		if *t, err = time.Parse(time.RFC3339, meta[key]); err != nil {
			return ep, &EpochUnreadable{fmt.Sprintf("%s %q is not an RFC 3339 time", key, meta[key])}
		}
	}
	raw, ok := meta["history"]
	if !ok {
		ep.History = []EpochEntry{{Epoch: ep.Epoch, BackupCreatedAt: ep.BackupCreatedAt}}
		return ep, nil
	}
	if err := json.Unmarshal([]byte(raw), &ep.History); err != nil {
		return ep, &EpochUnreadable{"history is not a JSON list of epochs: " + err.Error()}
	}
	for _, h := range ep.History {
		if h.Epoch < 0 || h.BackupCreatedAt.IsZero() {
			return ep, &EpochUnreadable{fmt.Sprintf("history entry %+v is incomplete", h)}
		}
	}
	slices.SortFunc(ep.History, func(a, b EpochEntry) int { return a.Epoch - b.Epoch })
	return ep, nil
}

// since is when the cursors to compare start, for a client on epoch from
// that last reconciled at reconciledAt: the earliest backup of the epochs
// above from (minus the clock skew), or, for a client older than the
// history (all historyMax entries above it, so older ones were cut), its
// own last reconcile.
func (ep Epoch) since(from int, reconciledAt time.Time) time.Time {
	hist := ep.History
	if len(hist) == 0 {
		hist = []EpochEntry{{Epoch: ep.Epoch, BackupCreatedAt: ep.BackupCreatedAt}}
	}
	if len(hist) >= historyMax && hist[0].Epoch > from {
		return reconciledAt
	}
	earliest := ep.BackupCreatedAt
	for _, h := range hist {
		if h.Epoch > from && h.BackupCreatedAt.Before(earliest) {
			earliest = h.BackupCreatedAt
		}
	}
	return earliest.Add(-epochSkew)
}

// Reconciled is what Reconcile did.
type Reconciled struct {
	From int `json:"from"`
	To   int `json:"to"`
	// Resend: sessions the server holds less of than their cursor said;
	// the cursor is gone, so the next flush resumes them from the server.
	Resend []string `json:"resend,omitempty"`
	// Reports: the subagent reports of those sessions the server lacked,
	// rebuilt from their transcripts into the notes outbox.
	Reports []string `json:"reports,omitempty"`
	// Purged: the tombstoned documents the server still held, purged again
	// (a queued retain recreated one after the restore, or a purge's
	// tombstone reached the control bank after the restore read it).
	Purged []string `json:"purged_again,omitempty"`
}

// epochSkew widens "sent after the backup": the backup's time comes from
// the server's clock, the cursors' from this machine's. A cursor taken in
// by mistake costs one document read; one left out would stay lost.
const epochSkew = time.Hour

// Reconcile brings the cursors to the bank's restore epoch (decision 0044),
// after making this client's purge tombstones and the control bank's the
// same (syncTombstones). On a higher epoch, or another restore under the
// same or a lower one (anotherRestore), each session sent after the backup was taken, of
// which the server now holds less, loses its cursor and the sent-index
// entries of what the server lacks; then the epoch is recorded in state.
// Anything that stops it (an unreadable epoch, maintenance, a session
// being flushed) drops nothing more and sets Hold: the next run retries.
// First of all, the server must be the one this client joined
// (checkServer): another one holds every send, with nothing reconciled.
func (f *Flusher) Reconcile(ctx context.Context) (Reconciled, error) {
	if err := PendingRotationHold(f.Dirs); err != nil {
		f.Hold = err.Error()
		return Reconciled{}, err
	}
	if err := consentgate.Check(f.Dirs, f.LLM, f.Remote); err != nil {
		f.Hold = err.Error()
		return Reconciled{}, err
	}
	if err := f.checkServer(ctx); err != nil {
		f.Hold = err.Error()
		return Reconciled{}, err
	}
	rec, err := f.reconcile(ctx)
	f.Hold = ""
	if err != nil {
		f.Hold = "restore epoch not reconciled: " + err.Error()
	}
	return rec, err
}

// checkServer compares the server's id with the one this client joined
// (decision 0073) and records the outcome where doctor, the session banner
// and store read it: another id is recorded as the mismatch, the joined
// id clears it. An id that cannot be read records nothing: a mismatch
// recorded earlier still holds (the last server that answered was
// another), and without one the run goes on (its sends fail or not on
// their own).
func (f *Flusher) checkServer(ctx context.Context) error {
	err := CheckServer(ctx, f.Client, f.Bank, f.ServerID)
	var mm *ServerMismatch
	switch {
	case errors.As(err, &mm):
		at := f.Now().UTC()
		_ = state.Update(f.Dirs, "server id check", func(s *state.State) error {
			if rs := s.RemoteServer; rs != nil && rs.ID == f.ServerID && rs.Mismatch != mm.GotName() {
				rs.Mismatch, rs.MismatchAt = mm.GotName(), at
			}
			return nil
		})
		return err
	case err != nil:
		st, lerr := state.Load(f.Dirs.StateFile())
		if rs := st.RemoteServer; lerr == nil && rs != nil && rs.ID == f.ServerID && rs.Mismatch != "" {
			return &ServerMismatch{Want: f.ServerID, Got: rs.Mismatch}
		}
		return nil
	case f.ServerID == "":
		return nil
	}
	st, err := state.Load(f.Dirs.StateFile())
	if rs := st.RemoteServer; err != nil || rs == nil || rs.Mismatch == "" {
		return nil // nothing to clear: no write on every run
	}
	return state.Update(f.Dirs, "server id check", func(s *state.State) error {
		if rs := s.RemoteServer; rs != nil && rs.ID == f.ServerID {
			rs.Mismatch, rs.MismatchAt = "", time.Time{}
		}
		return nil
	})
}

func (f *Flusher) reconcile(ctx context.Context) (Reconciled, error) {
	var rec Reconciled
	if err := f.restoreHold(); err != nil {
		return rec, err
	}
	if state.MaintenanceHeld(f.Dirs.MaintenanceLock()) {
		return rec, errors.New("maintenance in progress")
	}
	if err := f.StartedOver(); err != nil {
		return rec, err
	}
	// The purge tombstones first, every run: another client's, or the
	// only copy after a reinstall, before anything is sent or dropped.
	if err := f.syncTombstones(ctx); err != nil {
		return rec, err
	}
	st, err := state.Load(f.Dirs.StateFile())
	if err != nil {
		return rec, err
	}
	rec.From = st.EpochOf(f.Bank)
	ep, err := ReadEpoch(ctx, f.Client, f.Bank)
	if err != nil {
		return rec, err
	}
	if rec.To = ep.Epoch; rec.To == rec.From && !anotherRestore(st, f.Bank, ep) {
		return rec, f.recordRestoredAt(st, ep)
	}
	l, _, err := state.Acquire(filepath.Join(f.Dirs.LocksDir(), "epoch.lock"), "restore epoch reconcile")
	if err != nil {
		return rec, err
	}
	defer func() { _ = l.Release() }()
	if st, err = state.Load(f.Dirs.StateFile()); err != nil {
		return rec, err
	}
	// Again under the lock: connect holds it while it starts the sends
	// over, so a reconcile past this point drops no cursor of the new
	// server's and records no epoch for it.
	if err := f.startedOverIn(st); err != nil {
		return rec, err
	}
	another := anotherRestore(st, f.Bank, ep)
	if rec.From = st.EpochOf(f.Bank); rec.To == rec.From && !another {
		return rec, nil // another process reconciled meanwhile
	}
	// A lower epoch, the same restore, is another server's history:
	// nothing to undo. Another restore, whatever its number, is this
	// server's (the server id is checked first) restored elsewhere.
	if rec.To > rec.From || another {
		// A restored queue lags the documents' metadata: a document read
		// now could say less than the server will hold, and resending
		// from it would send twice.
		n, err := f.Client.QueuedOperations(ctx, f.Bank)
		if err != nil {
			return rec, errors.New("cannot read the bank's queue: " + errSummary(err))
		}
		if n > 0 {
			return rec, fmt.Errorf("the bank has %d queued operation(s); retried once they are done", n)
		}
		// What a purge deleted and the server holds again goes first, as
		// forget --purge removes it (issue 285 review M1).
		tombs, err := f.tombstones()
		if err != nil {
			return rec, err
		}
		again, err := PurgeAgain(ctx, f.Client, f.Bank, tombs)
		rec.Purged = again.Documents
		if err != nil {
			// Held, the epoch unrecorded, and said where doctor reads it.
			hold := &state.PurgeHold{Bank: f.Bank, Documents: again.Left, Unchecked: again.Unread, Error: errSummary(err), At: f.Now().UTC()}
			_ = state.Update(f.Dirs, "restore epoch reconcile", func(s *state.State) error { s.PurgeHold = hold; return nil })
			return rec, fmt.Errorf("purging again %d purged document(s) the server still holds: %w", again.Left, err)
		}
		// Passed: its hold goes now, whatever the rest of the reconcile
		// does (issue 285 review LOW-A).
		if err := state.Update(f.Dirs, "restore epoch reconcile", func(s *state.State) error {
			if s.PurgeHold != nil && state.SameBank(s.PurgeHold.Bank, f.Bank) {
				s.PurgeHold = nil
			}
			return nil
		}); err != nil {
			return rec, err
		}
		reconciledAt := time.Time{}
		if st.RestoreEpoch != nil && state.SameBank(st.RestoreEpoch.Bank, f.Bank) {
			reconciledAt = st.RestoreEpoch.ReconciledAt
		}
		if rec.Resend, rec.Reports, err = f.dropLost(ctx, ep.since(rec.From, reconciledAt), st.Backfill != nil); err != nil {
			return rec, err
		}
	}
	return rec, state.Update(f.Dirs, "restore epoch reconcile", func(s *state.State) error {
		s.RestoreEpoch = &state.RestoreEpoch{Bank: f.Bank, Epoch: rec.To, ReconciledAt: f.Now().UTC(), RestoredAt: ep.RestoredAt.UTC()}
		// Another server state: the look for recreated purged documents
		// starts again from its newest document, and looks at all once.
		if g := s.PurgeGuard; g != nil && state.SameBank(g.Bank, f.Bank) {
			g.Newest, g.FullAt = time.Time{}, time.Time{}
		}
		if s.PurgeHold != nil && state.SameBank(s.PurgeHold.Bank, f.Bank) {
			s.PurgeHold = nil
		}
		return nil
	})
}

// anotherRestore says whether the server's epoch ep is another restore
// than the one this client recorded for bank, whatever its number: a host
// restored on a fresh machine from an older archive counts from what that
// machine holds, and may write the number this client holds, or a lower
// one. Its restored_at tells. A record without one (written before it
// was kept) reconciled before ep's restore, within the clock skew, saw
// another: a reconcile taken for nothing costs reads, one missed loses
// what the client sent since. Epoch 0 (no restore) is never another.
func anotherRestore(st state.State, bank string, ep Epoch) bool {
	re := st.RestoreEpoch
	if ep.RestoredAt.IsZero() || re == nil || !state.SameBank(re.Bank, bank) {
		return false
	}
	if !re.RestoredAt.IsZero() {
		return !re.RestoredAt.Equal(ep.RestoredAt)
	}
	return re.ReconciledAt.Before(ep.RestoredAt.Add(epochSkew))
}

// recordRestoredAt adds ep's restored_at to a record of the same restore
// that lacks it; nothing to write otherwise.
func (f *Flusher) recordRestoredAt(st state.State, ep Epoch) error {
	if re := st.RestoreEpoch; ep.RestoredAt.IsZero() || re == nil || !state.SameBank(re.Bank, f.Bank) || re.Epoch != ep.Epoch || !re.RestoredAt.IsZero() {
		return nil
	}
	return state.Update(f.Dirs, "restore epoch reconcile", func(s *state.State) error {
		if re := s.RestoreEpoch; f.startedOverIn(*s) == nil && re != nil && state.SameBank(re.Bank, f.Bank) && re.Epoch == ep.Epoch && re.RestoredAt.IsZero() {
			re.RestoredAt = ep.RestoredAt.UTC()
		}
		return nil
	})
}

// restoreHold is the restore-in-progress marker, or update apply's, as an
// error: while one exists nothing is sent, whatever the maintenance lock
// says (its owner may be a restore or an update killed half way).
func (f *Flusher) restoreHold() error {
	if err := PendingRotationHold(f.Dirs); err != nil {
		return err
	}
	if err := consentgate.Check(f.Dirs, f.LLM, f.Remote); err != nil {
		return err
	}
	switch {
	case state.RestoreIncomplete(f.Dirs):
		return errors.New("a restore is in progress or did not finish (" + f.Dirs.RestoreMarker() + "): run backsight doctor")
	case state.UpdateIncomplete(f.Dirs):
		return errors.New("an update is in progress or did not finish (" + f.Dirs.UpdateMarker() + "): run backsight doctor")
	}
	return nil
}

// dropLost undoes, for each session of this bank sent after since, what
// the server no longer holds. queued: a backfill queue exists, which takes
// back the lost sessions that started before retain_since; without one,
// the user sent them by hand (`retain flush --session`) and the next live
// flush sends them again whole.
func (f *Flusher) dropLost(ctx context.Context, since time.Time, queued bool) (resend, reports []string, err error) {
	files, err := filepath.Glob(filepath.Join(f.Dirs.CursorsDir(), "*.json"))
	if err != nil {
		return nil, nil, err
	}
	for _, p := range files {
		sid := strings.TrimSuffix(filepath.Base(p), ".json")
		cur, ok, err := LoadCursor(f.Dirs.CursorsDir(), sid)
		if err != nil || !ok || !state.SameBank(cur.Bank, f.Bank) || !cur.SentAt.After(since) {
			continue // an unreadable cursor, or another bank's, resyncs anyway
		}
		lost, rebuilt, err := f.dropSession(ctx, sid, cur, queued, since)
		if err != nil {
			return nil, nil, fmt.Errorf("session %s: %w", sid, err)
		}
		if lost {
			resend = append(resend, sid)
		}
		reports = append(reports, rebuilt...)
	}
	return resend, reports, nil
}

// dropSession compares what one session sent with the server's documents,
// under the session's lock. When a document no longer holds records this
// session sent to it, it records them as its own to resend (the .dropped
// mark), removes their "sent in this session" index
// entries, queues the session for backfill when it belongs there, rebuilds
// the subagent reports the server lacks (rebuildReports), and only then
// removes the cursor: a crash in between leaves the cursor, and the next
// run does it again. The bare uuids stay in the index: they are the
// fork guard, so a fork that copied these records still skips them, while
// this session's own resync sends them (it reads its .dropped mark).
func (f *Flusher) dropSession(ctx context.Context, sid string, cur Cursor, queued bool, since time.Time) (lost bool, reports []string, err error) {
	unlock, err := f.lockSession(sid)
	if err != nil {
		return false, nil, err
	}
	defer unlock()
	// The documents this cursor sent to: the home one and one per other
	// project. A cursor from before per-project documents (no Home, no
	// Segments) sent to conversation:<sid> alone, which DocumentID(sid, "",
	// "") names.
	projects := []string{cur.Home}
	for p := range cur.Segments {
		if p != cur.Home {
			projects = append(projects, p)
		}
	}
	slices.Sort(projects[1:])
	tombs, err := f.tombstones()
	if err != nil {
		return false, nil, err
	}
	docs, err := f.readDocuments(ctx, sid, cur.Home, projects, nil, tombs)
	if err != nil {
		return false, nil, errors.New(errSummary(err))
	}
	recs, _, err := readConversation(f.harnessFor(cur.Transcript), cur.Transcript)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil, nil // nothing left to resend from
	}
	if err != nil {
		return false, nil, err
	}
	// A record is lost when this session sent it (its session key) and its
	// project's document no longer holds it: positions are per document, as
	// the resync reads them. A position that cannot be trusted leaves the
	// index alone: the resync quarantines. A split document (decision
	// 0073) has no position in recs: this session's own records there are
	// taken as lost and go again, stored twice rather than lost.
	attrs := f.attribute(sid, recs, attr{})
	pos, bad := serverPosition(recs, docs, LiveDocumentID(sid, cur.Home, cur.Home, tombs))
	// A record a purge deleted is not lost: never resent (M5 review rules).
	pos.purged = purgedOf(sid, recs, tombs)
	mark := dropped{Records: map[string]bool{}}
	earlier := f.loadDropped(sid) // a run stopped half way already dropped these
	var keys []string
	lostAny := bad != ""
	for i, r := range recs {
		p := attrs[r.End].project
		if bad != "" || pos.holds(i, p) {
			continue
		}
		if _, sentTo := cur.Segments[p]; cur.Segments != nil && !sentTo {
			// Named now for a project this cursor never sent to: its
			// directory changed since (a linked worktree removed). The
			// position cannot tell; the resync does, from the server.
			continue
		}
		// Only this session's own sends: a fork's copied records stay
		// marked under the parent that sent them.
		if k := ownKey(f.Index, f.Bank, sid, r.UUID); k != "" {
			mark.Records[r.UUID] = true
			keys = append(keys, k)
			lostAny = true
		} else if earlier.Records[r.UUID] {
			lostAny = true
		}
	}
	if !lostAny {
		return false, nil, nil // the server holds every record this session sent
	}
	// Only now, when loss is known, does Preview approval matter: a no-loss
	// reconcile stays ungated. Hold before any dropped mark, index, queue,
	// report or cursor write; a manual command carries the exact scope.
	if config.IsMistral5Model(f.PreviewModel) && (!f.AllowPreview || f.PreviewScope == nil ||
		!f.PreviewScope.Acknowledged || f.PreviewScope.Model != f.PreviewModel) {
		return false, nil, fmt.Errorf("restore lost work on a Mistral Public Preview model; run backsight retain flush --session %s --allow-preview to approve the reconcile and resend", sid)
	}
	early := !pos.found && len(recs) > 0 && !f.RetainSince.IsZero() && recs[0].Timestamp.Before(f.RetainSince)
	mark.PastSince = early && !queued // resent by live retain, past retain_since
	if err := f.addDropped(sid, mark); err != nil {
		return false, nil, err
	}
	if err := f.Index.Remove(keys...); err != nil {
		return false, nil, err
	}
	if early && queued {
		if err := state.Update(f.Dirs, "restore epoch reconcile", func(s *state.State) error {
			if b := s.Backfill; b != nil && !slices.Contains(b.Sessions, cur.Transcript) {
				b.Sessions = append(b.Sessions, cur.Transcript)
				b.Total++
			}
			return nil
		}); err != nil {
			return false, nil, err
		}
	}
	// Its subagents' reports sent after the backup are lost with it.
	if reports, err = f.rebuildReports(ctx, sid, cur.Transcript, tombs, since); err != nil {
		return false, nil, err
	}
	p, _ := cursorPath(f.Dirs.CursorsDir(), sid)
	if err := os.Remove(p); err != nil {
		return false, nil, err
	}
	return true, reports, nil
}

// dropped is <sid>.dropped: what a restore lost of this session's own
// sends. Its resync sends these records although their bare uuid is in the
// index (the fork guard, kept for the forks that copied them).
type dropped struct {
	Records map[string]bool `json:"records"`
	// PastSince: the session started before retain_since but no backfill
	// queue takes it back: live retain resends it.
	PastSince bool `json:"past_since,omitempty"`
	// Generation: a re-attribution's re-send (Cursor.Generation).
	Generation int `json:"generation,omitempty"`
}

func droppedPath(cursorDir, sid string) string { return filepath.Join(cursorDir, sid+".dropped") }

func (f *Flusher) loadDropped(sid string) dropped { return droppedIn(f.Dirs.CursorsDir(), sid) }

func droppedIn(cursorDir, sid string) dropped {
	d := dropped{Records: map[string]bool{}}
	raw, err := os.ReadFile(droppedPath(cursorDir, sid))
	if err == nil {
		_ = json.Unmarshal(raw, &d)
	}
	if d.Records == nil {
		d.Records = map[string]bool{}
	}
	return d
}

// addDropped merges m into the session's mark: a run stopped half way and
// done again keeps what the first one recorded.
func (f *Flusher) addDropped(sid string, m dropped) error {
	d := f.loadDropped(sid)
	for u := range m.Records {
		d.Records[u] = true
	}
	d.PastSince = d.PastSince || m.PastSince
	d.Generation = max(d.Generation, m.Generation)
	if len(d.Records) == 0 && !d.PastSince && d.Generation == 0 {
		return nil
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if err := fsutil.MkdirPrivate(f.Dirs.CursorsDir()); err != nil {
		return err
	}
	return fsutil.WriteAtomic(droppedPath(f.Dirs.CursorsDir(), sid), raw, 0o600)
}

// pruneDropped forgets the records sent again in this session; the mark
// goes once none is left.
func (f *Flusher) pruneDropped(sid string) {
	p := droppedPath(f.Dirs.CursorsDir(), sid)
	if _, err := os.Stat(p); err != nil {
		return
	}
	d := f.loadDropped(sid)
	for u := range d.Records {
		if ownKey(f.Index, f.Bank, sid, u) != "" {
			delete(d.Records, u)
		}
	}
	if len(d.Records) == 0 {
		_ = os.Remove(p) // the cursor keeps the generation
		return
	}
	d.PastSince = false // the document exists now
	if raw, err := json.Marshal(d); err == nil {
		_ = fsutil.WriteAtomic(p, raw, 0o600)
	}
}

// controlConfig keeps Hindsight's work on a control bank to the least
// 1.1.0 allows (checked 2026-10-25): chunks are stored as they are, with no
// LLM call, and no observation is consolidated; one unit per write remains.
var controlConfig = map[string]any{"retain_extraction_mode": "chunks", "enable_observations": false}

// WriteEpoch stores e as the restore epoch of bank (the memory bank) in its
// control bank, synchronously: readers see it as soon as it returns
// (restore writes it once the restored server passed its checks). The
// history keeps the last historyMax restores: the one on the server now
// (after a restore, the archive's), e.History (the server's before the
// restore, which the caller read) and e itself. The control bank is set up
// first, every time: a retain into a missing bank creates it with the
// default settings, an LLM extraction.
func WriteEpoch(ctx context.Context, cl *hindsight.Client, bank string, e Epoch) error {
	return WriteEpochAs(ctx, cl, bank, e, false)
}

// WriteEpochAs is WriteEpoch; adopt: a control bank it creates is adopted
// (AdoptedControlMarker), for a bank backsight cannot prove its own.
func WriteEpochAs(ctx context.Context, cl *hindsight.Client, bank string, e Epoch, adopt bool) error {
	cur, err := ReadEpoch(ctx, cl, bank)
	var unreadable *EpochUnreadable
	switch {
	case errors.As(err, &unreadable):
		cur = Epoch{} // a broken document is replaced, its history with it
	case err != nil:
		return err
	}
	byEpoch := map[int]EpochEntry{}
	for _, h := range append(append(slices.Clone(cur.History), e.History...), EpochEntry{Epoch: e.Epoch, BackupCreatedAt: e.BackupCreatedAt}) {
		if h.Epoch > 0 && !h.BackupCreatedAt.IsZero() {
			byEpoch[h.Epoch] = EpochEntry{Epoch: h.Epoch, BackupCreatedAt: h.BackupCreatedAt.UTC().Truncate(time.Second)}
		}
	}
	hist := make([]EpochEntry, 0, len(byEpoch))
	for _, h := range byEpoch {
		hist = append(hist, h)
	}
	slices.SortFunc(hist, func(a, b EpochEntry) int { return a.Epoch - b.Epoch })
	if len(hist) > historyMax {
		hist = hist[len(hist)-historyMax:]
	}
	rawHist, err := json.Marshal(hist)
	if err != nil {
		return err
	}
	cb := ControlBank(bank)
	if err := quietControl(ctx, cl, bank, adopt); err != nil {
		return err
	}
	at, from := e.RestoredAt.UTC().Format(time.RFC3339), e.BackupCreatedAt.UTC().Format(time.RFC3339)
	return cl.RetainNow(ctx, cb, []hindsight.RetainItem{{
		Content:    fmt.Sprintf("restore epoch %d (restored at %s from a backup of %s)", e.Epoch, at, from),
		DocumentID: EpochDocument,
		Tags:       []string{},
		Metadata:   map[string]string{"epoch": strconv.Itoa(e.Epoch), "restored_at": at, "backup_created_at": from, "history": string(rawHist)},
	}})
}

// QuietBank creates bank, or refreshes its profile, with controlConfig:
// what it stores costs no LLM call. The control bank and the docs bank
// (decision 0069) are both set up through it, before anything is retained.
// A bank without m is left as it is (OwnedBank: *ForeignBank); the bank's
// documents before the setup are returned.
func QuietBank(ctx context.Context, cl *hindsight.Client, bank string, m Marker, mission string) ([]hindsight.DocumentItem, error) {
	docs, _, err := OwnedBank(ctx, cl, bank, m)
	if err != nil {
		return nil, err
	}
	if err := cl.CreateBank(ctx, bank, m.Name, mission); err != nil {
		return nil, err
	}
	return docs, cl.PatchBankConfig(ctx, bank, controlConfig)
}

// controlMission is the control bank's mission, the same from every write.
func controlMission(bank string) string {
	return "backsight's control records for bank " + bank + " (the restore epoch, the purge tombstones); no memory."
}

// ControlBank is the bank holding bank's control records (the restore
// epoch, the purge tombstones), apart from the memories: whatever Hindsight makes of them never
// reaches recall, doctor's counts or bank apply, which read bank alone.
func ControlBank(bank string) string { return bank + "-control" }
