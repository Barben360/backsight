package retain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/project"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/transcript"
)

// Timing of settled retain (decision 0031).
const (
	SettleAfter   = 30 * time.Minute
	LongOpenAfter = 2 * time.Hour
	lockStaleness = 10 * time.Minute
)

// Statuses of one flush.
const (
	Sent        = "sent"
	Nothing     = "nothing"     // no new record
	Waiting     = "waiting"     // not settled yet
	OptedOut    = "opted_out"   // advanced without sending
	Retry       = "retry"       // server busy or unreachable: next tick
	Quarantined = "quarantined" // refused by the server or unknown position
	Locked      = "locked"      // another flusher holds the session
	Maintenance = "maintenance" // maintenance lock held
	Backfill    = "backfill"    // started before retain_since: backfill's job
	Held        = "held"        // quarantined earlier, waiting for retry-quarantine
)

// refusesDocument says the server rejected this document itself (bad
// request, too large, unprocessable): quarantine it. Every other failure
// (auth, redirect, missing bank, conflict, rate limit, server error,
// network) is about the server or setup: stop the run and retry later.
func refusesDocument(err error) bool {
	var apiErr *hindsight.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.Status {
	case 400, 413, 422:
		return true
	}
	return false
}

// Flusher sends settled sessions of one machine to one bank.
type Flusher struct {
	Client   *hindsight.Client
	Bank     string
	Dirs     paths.Dirs
	Resolver *project.Resolver
	Exclude  []string
	// Headless says the records of an entrypoint are never retained
	// (privacy.skip_entrypoints, decision 0071); nil keeps every record.
	Headless    func(entrypoint string) bool
	MachineID   string
	Version     string
	Now         func() time.Time
	RetainSince time.Time // zero: no boundary
	Index       *SentIndex
	// Append holds back small appends to a document the server already
	// has (decision 0083 C1); zero: every append goes out as before.
	Append AppendGate
	// Hold: the bank's restore epoch could not be reconciled, or another
	// server answers at the joined address (Reconcile): nothing is sent
	// until a later run reconciles (decisions 0044, 0073).
	Hold string
	// LLM is the complete native scope checked against active host consent
	// before every flush or reconcile.
	LLM config.LLM
	// Remote: this PC is a client, and LLM its host's.
	Remote bool
	// PreviewModel is the configured Mistral 5 model, when any. A reconcile
	// that found lost work proceeds only with this manual operation's exact
	// acknowledged PreviewScope; scheduled flushers have neither allowance.
	PreviewModel string
	AllowPreview bool
	PreviewScope *consent.Record
	// Folds: the folds recorded on the server (FoldsDocument), which a
	// re-attribution never undoes and a re-send never goes against. Never
	// where a flush sends.
	Folds []Fold
	// FoldKeptOut says why the project an alias folds project into is kept
	// out of memory on this PC ("": it is not): nothing of project is sent
	// (decision 0098). doubt: this PC cannot tell for sure, and what it
	// would send waits. Asked only of a name an alias changes; nil: never.
	FoldKeptOut func(project string) (why string, doubt bool)
	// ServerID: the id of the server this client joined (connect); ""
	// when it joined none, which checks no id.
	ServerID string
	// SendsGeneration: state.json's when the caller started to read its
	// config, before it (and the key) were read. Once
	// connect started the sends over for another server, this flusher's
	// client, bank and sent index are the old server's: it sends nothing
	// and saves no cursor, a next run does.
	SendsGeneration int
	// NoCursors: Survey reads no session cursor, counting for a server
	// this PC has sent nothing to yet (connect's plan, before its cursors
	// move aside).
	NoCursors bool
	// Outbox takes the subagent reports a reconcile rebuilds; zero: the
	// notes outbox of Dirs (NotesOutbox).
	Outbox Outbox
	// NoReports: components.write is off, so SubagentStop keeps no
	// report and a reconcile rebuilds none.
	NoReports bool
	// ReportMinChars: hooks.subagent_report_min_chars, the report gate a
	// rebuilt report passes as SubagentStop's does (KeepsSubagentReport);
	// 0 rebuilds every non-empty one.
	ReportMinChars int
	// ReportProject names a rebuilt report's project from its directory as
	// SubagentStop does; nil: Resolver.Project.
	ReportProject func(cwd string) string
	// Release: the sessions whose held records a re-send's plan sends
	// under today's rules (retain resend-failed --release-held); nil: none.
	Release map[string]bool
	// ReleaseUnder: with Release, only the held records of these
	// directories, or of directories under them, are released; empty: all.
	ReleaseUnder []string
	// Failed: by session, its latest failure on the server (a failed
	// retain, a part given up), which only a whole re-send mends: its
	// release deletes and sends it all again, as before.
	Failed map[string]time.Time
	// unreleased: no record is released (a plan's view of what is held).
	unreleased bool
	// moved: what connect moved aside, read once (allSends).
	moved []sends
	// NameGone names, by session, the project for the removed
	// directories a failed re-send's plan would hold (retain resend-failed
	// --project); nil: none.
	NameGone map[string]string
	// Attribution records each main turn's path-rule answer beside the
	// applied one, and decides rebuilt reports' projects as SubagentStop
	// does (decision 0072); a zero Dir records nothing.
	Attribution Attributor
	// Harness is the harness whose conversations FlushFile reads: its
	// parser reads them and its tag marks what is sent. nil: Claude
	// Code's.
	Harness Harness
	// Harnesses are the harnesses whose conversations the other readers
	// (backfill, a re-attribution, a resend, a reconcile) may be handed:
	// each conversation is read with the one that recognises its path
	// (harnessFor). nil: Harness, else Claude Code's.
	Harnesses []Harness
	// replaceReads counts the documents this run read to confirm a
	// replacing part (maxReplaceReads); queue is the bank's queue as this
	// run first read it (checkReplaces). A Flusher is one run.
	replaceReads int
	queue        *queuedRetains
	namesOut     map[string]nameOut // nameKeptOut's answers
}

// Options change the timing rules for explicit flushes.
type Options struct {
	Force       bool // send every pending record, settled or not
	IgnoreSince bool // the session was named explicitly
}

// Result is what one flush did.
type Result struct {
	Session    string `json:"session"`
	Transcript string `json:"transcript"`
	Status     string `json:"status"`
	Detail     string `json:"detail,omitempty"`
	Records    int    `json:"records,omitempty"`
	Segment    int    `json:"segment,omitempty"`
	Chars      int    `json:"chars,omitempty"`
	Project    string `json:"project,omitempty"`
	// Documents are the documents this flush wrote a segment to, in order;
	// FailedDocument is the one whose send failed (retried or refused).
	Documents      []string `json:"documents,omitempty"`
	FailedDocument string   `json:"failed_document,omitempty"`
	// Unknown counts the records of types Claude Code is not known to write
	// (transcript.Known) that this flush moved the cursor past: each is
	// counted once, however often the file is read.
	Unknown map[string]int `json:"unknown,omitempty"`
	read    transcript.Stats
	// Stop tells the caller the server or setup is failing: later sessions
	// would fail the same way, so the run ends here.
	Stop bool `json:"-"`
	// NeedsFix: the server refused backsight itself (credentials, redirect,
	// missing bank); retrying cannot help until the user fixes it.
	NeedsFix bool `json:"-"`
	// FoldWait: why this flush left records of the session for later,
	// whatever it sent before them: this PC cannot tell whether the project
	// theirs is folded into is kept out of memory.
	FoldWait string `json:"-"`
	// Turns are the main turns this flush recorded (Flusher.Attribution).
	Turns []TurnEntry `json:"-"`
	// Unconfirmed: the replacing parts this flush gave up on unconfirmed,
	// PendingLimit after their send (checkReplaces).
	Unconfirmed []Unconfirmed `json:"unconfirmed,omitempty"`
}

// FlushFile sends what is settled and unsent in one transcript.
func (f *Flusher) FlushFile(ctx context.Context, path string, opt Options) (res Result) {
	// The conversation is read, and its segments tagged, by its own
	// harness (a backfill queue may hold several harnesses' sessions).
	defer func(h Harness) { f.Harness = h }(f.Harness)
	f.Harness = f.harnessFor(path)
	path = currentOf(f.Harness, path) // a queued or recorded path its harness moved since
	sid := f.harness().SessionOf(path)
	res = Result{Session: sid, Transcript: path}
	fail := func(status, detail string) Result { res.Status, res.Detail = status, detail; return res }

	if state.MaintenanceHeld(f.Dirs.MaintenanceLock()) {
		return fail(Maintenance, "maintenance in progress")
	}
	if err := f.restoreHold(); err != nil {
		res.Stop = true // every session waits for the restore to finish
		return fail(Retry, err.Error())
	}
	if f.Hold != "" {
		res.Stop = true // every session waits for the same reconcile
		return fail(Retry, f.Hold)
	}
	unlock, err := f.lockSession(sid)
	if err != nil {
		return fail(Locked, err.Error())
	}
	defer unlock()
	// Again under the session's lock: maintenance taken meanwhile (bank
	// rename) waits for the flushes holding one, never for this one.
	if state.MaintenanceHeld(f.Dirs.MaintenanceLock()) {
		return fail(Maintenance, "maintenance in progress")
	}
	// Under the session's lock too: connect waits for the flushes holding
	// one, and a later one sees its new generation.
	if err := f.StartedOver(); err != nil {
		res.Stop = true // every session of this run is in the same case
		return fail(Retry, err.Error())
	}
	// Under the session's lock, whatever the flush did: the path rule's
	// shadow answers are local and never wait for the server.
	defer func() { res.Turns = f.recordTurns(sid, path, opt.Force) }()
	res, done := f.checkReplaces(ctx, res, sid, path)
	if done {
		return res
	}
	return f.flushLocked(ctx, res, sid, path, opt, false)
}

// flushLocked is FlushFile under the session's lock. resyncFirst: rebuild
// the cursor from the server whatever it says, as when another PC moved a
// document since this cursor (movedElsewhere).
func (f *Flusher) flushLocked(ctx context.Context, res Result, sid, path string, opt Options, resyncFirst bool) Result {
	fail := func(status, detail string) Result { res.Status, res.Detail = status, detail; return res }
	cursorDir := f.Dirs.CursorsDir()
	cur, haveCursor, err := LoadCursor(cursorDir, sid)
	if err != nil {
		return fail(Retry, err.Error())
	}
	if cur.Quarantined {
		return fail(Held, "quarantined earlier: backsight retain retry-quarantine")
	}
	if haveCursor && cur.Backfill && !opt.IgnoreSince {
		return fail(Backfill, "started before live retain began; backfill sends it")
	}
	fi, err := os.Stat(path)
	if err != nil {
		return fail(Retry, err.Error())
	}
	tombs, err := f.tombstones()
	if err != nil {
		return fail(Retry, err.Error())
	}
	resync := resyncFirst || !haveCursor
	if haveCursor && !resync {
		size, err := f.harness().Size(path)
		if err != nil {
			return fail(Retry, err.Error())
		}
		if resync, err = f.cursorStale(cur, sid, path, size, tombs); err != nil {
			return fail(Retry, err.Error())
		}
	}
	// A release (Cursor.Release): rewound, the cursor is rebuilt from the
	// server.
	var release *ReleaseMark
	if haveCursor && cur.Release != nil {
		release = cur.Release
		resync = resync || release.Rewind
	} else if !haveCursor {
		// lost since a release (removed, retry-quarantine): the record of
		// its mark holds what it held. Unreadable, only a session released
		// waits for it.
		m, err := releaseMarks(f.Dirs.State)
		if r, ok := m[sid]; ok && err == nil {
			release = &r
		} else if err != nil {
			switch rel, rerr := ReleasedHeld(f.Dirs.State); {
			case rerr != nil:
				return fail(Retry, fmt.Sprintf("%s and %s cannot be read: %v; %v", releaseMarksFile(f.Dirs.State), releasedHeldFile(f.Dirs.State), err, rerr))
			case len(rel[sid]) > 0:
				return fail(Retry, releaseMarksFile(f.Dirs.State)+" cannot be read: "+err.Error())
			}
		}
	}
	from := cur.Offset
	if resync {
		from = 0
	}
	fh, err := f.harness().Open(path, from)
	if err != nil {
		return fail(Retry, err.Error())
	}
	recs, st, err := f.harness().ReadConversation(fh, from)
	_ = fh.Close()
	if err != nil {
		return fail(Retry, err.Error())
	}
	res.read = st
	now := f.Now()
	clampRecords(recs, fi.ModTime(), now)

	// Read before the cursor is rebuilt: the projects whose last sends
	// went to a purged id (lostToPurged).
	var lostTo map[string]time.Time
	if haveCursor {
		lostTo = lostToPurged(sid, cur, tombs)
	}
	if resync {
		// A cursor in the per-project layout keeps its home: the documents
		// already written are named after it. Only a session with no such
		// cursor names its home from the records.
		home := ""
		if haveCursor && cur.Segments != nil {
			home = cur.Home
		}
		// The replacing parts still to confirm are this PC's sends, which
		// the server's documents may have lost (checkReplaces).
		var replaces map[string]PendingReplace
		if haveCursor && state.SameBank(cur.Bank, f.Bank) {
			replaces = cur.Replaces
		}
		cur = Cursor{Transcript: path, Bank: f.Bank, Home: home, Segments: map[string]int{}, LastUUIDs: map[string]string{}, Replaces: replaces}
		if len(recs) == 0 {
			return fail(Nothing, "")
		}
	}
	if cur.Segments == nil {
		cur.Segments = map[string]int{}
	}
	if cur.LastUUIDs == nil {
		cur.LastUUIDs = map[string]string{}
	}
	attrs := f.attribute(sid, recs, attr{project: cur.Project, namedOut: cur.OptOut, namedOutDir: cur.OptOutDir})
	cur.Release = nil
	if release != nil {
		i := indexOf(recs, release.Last)
		if i >= 0 {
			cur.Release = &ReleaseMark{Records: release.Records, Last: release.Last, end: recs[i].End}
		} else {
			forgetReleaseMark(f.Dirs.State, sid) // past it, or the transcript lost it
		}
		// Up to the last record the rewound cursor had passed (none read
		// once this cursor is past it, or the transcript lost it), one not
		// sent from here (kept out when it ran, or another PC's) goes only
		// once released. One this PC sent, to this server or one connect
		// moved away from, or a restore lost, is the resync's to judge.
		free, sent := f.released(sid, recs), f.proofs(sid)
		for _, r := range recs[:i+1] {
			a := attrs[r.End]
			switch {
			case slices.Contains(release.Records, r.UUID):
				a.releasing = true
			case !free(r.UUID) && sent(r.UUID) != wasSent:
				a.passed = true
			}
			attrs[r.End] = a
		}
	}
	if resync {
		var done bool
		if recs, res, done = f.resync(ctx, res, &cur, sid, recs, attrs, opt, now, lostTo); done {
			return res
		}
	} else {
		cur.GoneOut = cur.keepGoneOut(recs, attrs)
		held := f.keepGoneOut(sid, recs, attrs, func() bool { return true }).held
		switch i := goneWaiting(recs, held, now); {
		case i == 0:
			return f.save(res, cur, Waiting, goneWaitDetail)
		case i > 0:
			recs = recs[:i] // those before it go
		}
		named := false
		for _, r := range recs {
			if held[r.End] {
				cur.GoneOut, named = append(cur.GoneOut, r.UUID), true
			}
		}
		if named {
			// Saved at once: named when it is first held, not at each run
			// until it would have been sent.
			if err := errors.Join(RecordGoneHeld(f.Dirs.State, sid, now), SaveCursor(cursorDir, sid, cur)); err != nil {
				return fail(Retry, "the record of the sessions held for a removed directory cannot be written: "+err.Error())
			}
		}
	}

	if len(recs) == 0 {
		cur.Offset = max(cur.Offset, st.Consumed)
		return f.save(res, cur, Nothing, "")
	}
	send := recs
	if !opt.Force {
		n := settledCount(recs, now)
		if n == 0 {
			return f.save(res, cur, Waiting, "last turn "+now.Sub(recs[len(recs)-1].Timestamp).Round(time.Minute).String()+" ago")
		}
		send = recs[:n]
		// A resync sends what it found missing, as before the gate.
		if !resync {
			if detail, held := f.appendHeld(cur, sid, send, attrs, tombs, now); held {
				return f.save(res, cur, Waiting, detail)
			}
		}
	}
	if !resync {
		// A valid cursor numbers the next segments, unless another PC moved
		// a document since (decision 0073): then the server numbers them.
		moved, err := f.movedElsewhere(ctx, cur, sid, send, attrs, tombs)
		switch {
		case err != nil:
			res.Stop, res.NeedsFix = true, needsFix(err)
			return fail(Retry, errSummary(err))
		case moved:
			return f.flushLocked(ctx, Result{Session: sid, Transcript: path, Unconfirmed: res.Unconfirmed}, sid, path, opt, true)
		}
	}
	return f.sendRuns(ctx, res, cur, sid, send, attrs, tombs, now, resync)
}

// cursorStale says this PC's cursor cur of sid's transcript at path (size
// bytes long) cannot number the next segments: the flush rebuilds it from
// the server (resync). The transcript before its offset changed or
// shrank, it is another bank's or backfill's, it predates per-project
// documents (no Segments: its Segment counts every project's runs, all
// sent to conversation:<sid>), or a purge deleted a document it appends
// to (its segments start again in the successor id, which the resync
// reads).
func (f *Flusher) cursorStale(cur Cursor, sid, path string, size int64, tombs []state.Tombstone) (bool, error) {
	if !state.SameBank(cur.Bank, f.Bank) || cur.Backfill || cur.Segments == nil || size < cur.Offset {
		return true, nil
	}
	fp, err := f.fingerprint(path, cur.Offset)
	if err != nil {
		return false, err
	}
	if cur.Fingerprint != fp {
		return true, nil
	}
	for p := range cur.Segments {
		if cur.docOf(sid, p) != LiveDocumentID(sid, cur.Home, p, tombs) {
			return true, nil
		}
	}
	return false, nil
}

// movedElsewhere reads, before an append, each document send would write
// to (the end of its chain of parts, decision 0090), and reports whether
// one is no longer where cur left it: another PC
// continued the session (a later segment, or the same number ending at
// another record), started a document this cursor never wrote to, or the
// segment is invalid. The resync then numbers this PC's segment after the
// server's and records the split. A document still where cur left it, or
// at an earlier segment of this PC's own or at the position its last
// split numbered from (an append of its own not applied yet), or not
// readable yet after this PC's sends, is unchanged:
// the append goes out as before. A read that fails is an error: nothing
// is sent. One read per document, only when there is something to send.
func (f *Flusher) movedElsewhere(ctx context.Context, cur Cursor, sid string, send []transcript.Record, attrs map[int64]attr, tombs []state.Tombstone) (bool, error) {
	seen := map[string]bool{}
	for _, r := range send {
		k := f.runKeyOf(sid, r, attrs)
		if k.wait {
			break // neither it nor what follows goes out now
		}
		if k.held || k.optOut || seen[k.project] {
			continue
		}
		seen[k.project] = true
		// From the part this cursor last sent: the chain before it is this
		// PC's own (decision 0090).
		doc, from := LiveDocumentID(sid, cur.Home, k.project, tombs), 0
		if cur.docOf(sid, k.project) == doc {
			from = cur.Segments[k.project]
		}
		d, err := f.readChain(ctx, doc, from)
		if err != nil {
			return false, err
		}
		if !f.unchangedSince(cur, sid, k.project, d) {
			return true, nil
		}
	}
	return false, nil
}

// unchangedSince says whether d, project p's document, is still where cur
// left it (movedElsewhere).
func (f *Flusher) unchangedSince(cur Cursor, sid, p string, d serverDoc) bool {
	mine, last := cur.Segments[p], cur.LastUUIDs[p]
	switch {
	case mine == 0:
		return !d.found // never written here: nor by another PC
	case !d.found:
		return true // this PC's first segment not readable yet (issue 101)
	}
	own := ownKey(f.Index, f.Bank, sid, d.lastUUID) != ""
	seg, err := strconv.Atoi(d.segment)
	switch {
	case err != nil || seg < 1 || seg > mine:
		return false
	case seg == mine:
		return d.lastUUID == last || (last == "" && own)
	}
	// An earlier segment: this PC's, or the other PC's one this PC's last
	// split numbered from; this PC's later segments are still pending.
	return own || cur.SplitBases[p] == SplitBase{Segment: seg, LastUUID: d.lastUUID}
}

// resync rebuilds the cursor from the server's documents (decision 0038):
// it returns the records left to send, from the first one the server lacks,
// or done with the flush's result. Positions are per document: a record is
// held when its own project's document holds it (its last_uuid is at or
// after it), or when conversation:<sid> still holds every project up to
// its legacy position. The records left that this session already sent are
// marked held in the sent index; sendRuns skips them, in this flush and in
// the next one should this one stop half way.
//
// lostTo are the projects whose last sends, as the cursor read before
// this resync says, went to a purged id (lostToPurged): this session's own
// records there written after the purge go again; the earlier ones stay
// held (lostAfter).
func (f *Flusher) resync(ctx context.Context, res Result, cur *Cursor, sid string, recs []transcript.Record, attrs map[int64]attr, opt Options, now time.Time, lostTo map[string]time.Time) ([]transcript.Record, Result, bool) {
	retry := func(detail string) ([]transcript.Record, Result, bool) {
		res.Status, res.Detail = Retry, detail
		return nil, res, true
	}
	// sent: already out, from this machine. The fork guard (a bare uuid
	// in the index) does not count for the records a restore lost of
	// this session's own sends (its .dropped mark), unless sent again.
	lostOwn := f.loadDropped(sid)
	cur.Generation = max(cur.Generation, lostOwn.Generation, f.generation(sid))
	own := func(u string) bool { return ownKey(f.Index, f.Bank, sid, u) != "" }
	// a record held for a removed directory, released by the user, is no
	// fork's copy: its bare uuid does not count (heldKey)
	free := f.released(sid, recs)
	sent := func(u string) bool {
		return f.Index.Has(u) && (!lostOwn.Records[u] || own(u)) && (!free(u) || !hasHeld(f.Index, f.Bank, sid, u))
	}
	tombs, err := f.tombstones()
	if err != nil {
		return retry(err.Error())
	}
	// Before any read, so that a record kept out names no project the
	// server is asked about; below, for a session to backfill that only the
	// server's documents show handled.
	gone := f.keepGoneOut(sid, recs, attrs, func() bool {
		return !recs[0].Timestamp.Before(f.RetainSince) || f.handledBefore(sid, recs)
	})
	// Records this session sent that wait on a fold's target: only their
	// document says whether they are to go again, and it is not read. The
	// cursor stays as it is, for a later resync to judge them.
	for _, r := range recs {
		if a := attrs[r.End]; a.foldDoubt && own(r.UUID) {
			res.Status, res.Detail, res.FoldWait = Waiting, a.why, a.why
			return nil, res, true
		}
	}
	known := map[string]serverDoc{}
	if cur.Home == "" {
		// No cursor to keep the home from: conversation:<sid> says which
		// project it was sent for, which the directories may no longer say
		// (a linked worktree removed since), or its tombstone does once
		// purged; else the records name it.
		base, err := f.readDocument(ctx, DocumentID(sid, "", ""))
		if err != nil {
			res.Stop, res.NeedsFix = true, needsFix(err)
			return retry(errSummary(err))
		}
		if cur.Home = base.named; cur.Home == "" && !base.found {
			cur.Home = homeOfPurged(sid, tombs)
		}
		if cur.Home == "" {
			cur.Home = homeOf(recs, attrs)
		}
		known[base.id] = base
	}
	cur.Document = LiveDocumentID(sid, cur.Home, cur.Home, tombs)
	docs, err := f.readDocuments(ctx, sid, cur.Home, projectsOf(cur.Home, recs, attrs), known, tombs)
	if err != nil {
		res.Stop, res.NeedsFix = true, needsFix(err)
		return retry(errSummary(err))
	}
	pos, bad := serverPosition(recs, docs, cur.Document)
	if bad != "" {
		return nil, f.quarantine(res, cur, bad), true
	}
	for _, d := range docs {
		if pos.split[d.project] {
			if err := RecordSplit(f.Dirs.State, sid, d.id, now); err != nil {
				return retry(err.Error())
			}
		}
	}
	// What a purge deleted counts as sent: held like what the server holds,
	// though no segment of it is left to append to.
	pos.purged = purgedOf(sid, recs, tombs)
	for p, seg := range pos.segments {
		cur.Segments[p], cur.LastUUIDs[p] = seg, pos.last[p]
		cur.setDoc(sid, p, LiveDocumentID(sid, cur.Home, p, tombs))
		if pos.split[p] {
			if cur.SplitBases == nil {
				cur.SplitBases = map[string]SplitBase{}
			}
			cur.SplitBases[p] = SplitBase{Segment: seg, LastUUID: pos.last[p]}
		}
	}
	cur.Legacy = pos.legacyUUID
	if pos.found {
		more := f.keepGoneOut(sid, recs, attrs, func() bool { return true })
		maps.Copy(gone.out, more.out)
		maps.Copy(gone.held, more.held)
	}
	// Released from quarantine after a first segment the server never
	// stored: that document is resent whole, from its segment 1.
	resend := f.pendingMark(sid) == resendMark
	start := -1 // the first record to send
	var mark, unmark, resent []string
	lostIn := func(r transcript.Record, p string) bool { in, _ := lostAfter(lostTo, p, r); return in }
	for i, r := range recs {
		a, key := attrs[r.End], sessionKey(f.Bank, sid, r.UUID)
		if k := ownKey(f.Index, f.Bank, sid, r.UUID); k != "" {
			key = k // an unmark removes the key the index holds, the former name's too
		}
		_, found := pos.at[a.project]
		held := false
		switch {
		case free(r.UUID) && (a.releasing || hasHeld(f.Index, f.Bank, sid, r.UUID)) && !own(r.UUID) && !lostOwn.Records[r.UUID] && !a.out:
			// Released by the user, held when it ran (its held key, or the
			// release's record of it) and never sent from here: a document
			// of its project that reaches past it does not hold it.
		case pos.holds(i, a.project):
			held = true
			// Sent from another machine, or the index was lost: marked as
			// this session's own. Not a record whose bare uuid is in the
			// index: a fork's copy of its parent's records, or a record
			// kept out, which a restore must never resend as this session's.
			if !own(r.UUID) && !a.out && !sent(r.UUID) {
				mark = append(mark, key)
			}
		case start < 0 && sent(r.UUID) && !own(r.UUID):
			held = true // a fork copies its parent's records (decision 0038)
		case a.out:
			// never sent: sendRuns keeps it out again
		case own(r.UUID) && lostIn(r, a.project):
			// Sent to the purged id, which is purged again (or will be).
			// Written after the purge: an older binary's turn, it goes again
			// to the live document. Written before: the purge was meant to
			// cover it (its retain was still queued), it stays held.
			if _, after := lostAfter(lostTo, a.project, r); after {
				unmark, resent = append(unmark, key), append(resent, r.UUID)
			} else {
				held = true
			}
		case own(r.UUID) && found:
			// Sent, but missing from the server's metadata (async retain
			// still running, or a crash before the cursor was saved):
			// never send it twice.
			held = true
		case own(r.UUID) && pos.split[a.project]:
			// Sent from this PC, before or after the other PC continued
			// the session (decision 0073): the server has it.
			held = true
		case own(r.UUID) && resend:
			unmark, resent = append(unmark, key), append(resent, r.UUID)
		case own(r.UUID):
			// This session's own record went out, but its document is not
			// readable yet (its first async retain is still running): a new
			// segment 1 would replace it (issue 101). After PendingLimit
			// the retain is taken as lost.
			if f.waitedTooLong(sid, now) {
				return nil, f.quarantine(res, cur, "the server never stored the first segment of "+LiveDocumentID(sid, cur.Home, a.project, tombs)+"; retain retry-quarantine resends the session"), true
			}
			return retry("the server has not stored this session's earlier segment yet; retried later")
		}
		if !held && start < 0 {
			start = i
		}
	}
	if err := f.Index.Add(mark...); err != nil {
		return retry(err.Error())
	}
	// The records resent lose their session key; the .dropped mark keeps
	// them this session's own to resend (as after a restore), should this
	// resend be refused or stopped: without it, their bare uuid alone would
	// read as a fork's copy, and they would never go out.
	if len(resent) > 0 {
		lost := dropped{Records: map[string]bool{}}
		for _, u := range resent {
			lost.Records[u] = true
		}
		if err := f.addDropped(sid, lost); err != nil {
			return retry(err.Error())
		}
	}
	if err := f.Index.Remove(unmark...); err != nil {
		return retry(err.Error())
	}
	if len(unmark) == 0 {
		// No document lacks a record this session sent: a pending first
		// segment landed, or a resend mark has nothing left to resend. A
		// stale mark would later resend a merely pending document as
		// segment 1 (replacing it), or quarantine it at once.
		_ = os.Remove(pendingPath(f.Dirs.CursorsDir(), sid))
	}
	if start < 0 {
		start = len(recs)
	}
	if start > 0 {
		last := recs[start-1]
		cur.advance(last, attrs[last.End])
	}
	recs = recs[start:]
	if !pos.found && !resend && len(recs) > 0 && !opt.IgnoreSince && !lostOwn.PastSince && !f.RetainSince.IsZero() && recs[0].Timestamp.Before(f.RetainSince) {
		cur.Backfill = true
		return nil, f.save(res, *cur, Backfill, "started before live retain began; backfill sends it"), true
	}
	if goneWaiting(recs, gone.held, now) >= 0 {
		res.Status, res.Detail = Waiting, goneWaitDetail
		return nil, res, true // nothing written: the next run reads it all again
	}
	// Records of a removed directory kept out that would have gone out:
	// the flushes that follow keep them out until the cursor is past them,
	// and those held for want of proof name the session (doctor, retain
	// resend-failed).
	named := false
	for _, r := range recs {
		if gone.out[r.End] {
			cur.GoneOut = append(cur.GoneOut, r.UUID)
		}
		named = named || gone.held[r.End]
	}
	if named {
		if err := RecordGoneHeld(f.Dirs.State, sid, now); err != nil {
			return retry("the record of the sessions held for a removed directory cannot be written: " + err.Error())
		}
	}
	return recs, res, false
}

// advance moves the cursor past r, whose attribution a carries to the next
// record.
func (c *Cursor) advance(r transcript.Record, a attr) {
	c.Offset, c.LastUUID, c.LastTurnAt = r.End, r.UUID, r.Timestamp
	c.Project, c.OptOut, c.OptOutDir = a.project, a.namedOut, a.namedOutDir
}

// runKey groups consecutive records that go out together: same project
// (so same document) and same opt-out answer.
type runKey struct {
	held    bool // already on the server, sent by this session
	optOut  bool
	wait    bool // neither sent nor given up now (attr.foldDoubt)
	reason  string
	project string
}

// sendRuns sends records in runs of one project, each to its project's
// document, skipping held runs (sent already: the sent index's session key)
// and opted-out ones (attribute). It stops at the first failure, with the
// cursor after the last run done; the cursor is saved after every segment.
// It stops too, without failing the other sessions, before a run that waits
// on a fold's target. resynced: cur was just rebuilt from the server.
func (f *Flusher) sendRuns(ctx context.Context, res Result, cur Cursor, sid string, send []transcript.Record, attrs map[int64]attr, tombs []state.Tombstone, now time.Time, resynced bool) Result {
	key := func(r transcript.Record) runKey { return f.runKeyOf(sid, r, attrs) }
	status, detail := Nothing, ""
	for len(send) > 0 {
		k := key(send[0])
		n := 1
		for n < len(send) && key(send[n]) == k {
			n++
		}
		run := send[:n]
		send = send[n:]
		last := run[len(run)-1]
		switch {
		case k.held:
			cur.advance(last, attrs[last.End])
			continue
		case k.wait:
			res.FoldWait = k.reason
			if status == Sent {
				return f.save(res, cur, Sent, "partly sent; the rest waits: "+k.reason)
			}
			if resynced {
				// No cursor: only a resync tells a fork's copies from its
				// own records, and their parent may go out meanwhile.
				res.Status, res.Detail = Waiting, k.reason
				return res
			}
			return f.save(res, cur, Waiting, k.reason)
		case k.optOut:
			// Handled for good: a fork's copy of these records skips them
			// with the ones already sent (the fork guard's leading run),
			// instead of sending them or stopping its run there.
			// A record held for a removed directory gets its held key too,
			// but not one whose bare uuid already says it was kept out.
			handled := make([]string, 0, 2*len(run)+1)
			handled = append(handled, heldKey(f.Bank, sid, "")) // the session's
			for _, r := range run {
				if k.reason == keptOutGone && !f.Index.Has(r.UUID) {
					handled = append(handled, heldKey(f.Bank, sid, r.UUID))
				}
				handled = append(handled, r.UUID)
			}
			_ = f.Index.Add(handled...)
			cur.advance(last, attrs[last.End])
			if status != Sent {
				status, detail = OptedOut, k.reason
			}
			continue
		}
		// A run its document already reaches past (a release's, sent after
		// records of the project this PC sent before it): the document
		// keeps that furthest record as its last, up to which a resync
		// holds every record, this run's included.
		keep := ""
		if l := cur.LastUUIDs[k.project]; l != "" {
			if i := indexOf(send, l); i >= 0 && key(send[i]).held {
				keep = l
			}
		}
		for _, part := range chunk(run) {
			var done bool
			if res, cur, status, detail, done = f.sendPart(ctx, res, cur, sid, part, k.project, keep, status, detail, tombs, now); done {
				return res
			}
			f.checkpoint(res.Session, &cur)
		}
	}
	return f.save(res, cur, status, detail)
}

// runKeyOf is r's run: held (sent already by this session), opted out
// (with why), or sent to its project's document.
func (f *Flusher) runKeyOf(sid string, r transcript.Record, attrs map[int64]attr) runKey {
	a := attrs[r.End]
	switch {
	case ownKey(f.Index, f.Bank, sid, r.UUID) != "", a.passed:
		return runKey{held: true}
	case a.foldDoubt:
		return runKey{wait: true, reason: a.why}
	case a.out:
		return runKey{optOut: true, reason: a.why}
	case f.headless(r.Entrypoint):
		return runKey{optOut: true, reason: "headless session (entrypoint " + r.Entrypoint + "): privacy.skip_entrypoints"}
	}
	return runKey{project: a.project}
}

func (f *Flusher) headless(entrypoint string) bool {
	return f.Headless != nil && f.Headless(entrypoint)
}

// sendPart sends one segment to project's document (never one a purge
// deleted: LiveDocumentID); done reports that the flush ended (error).
// keep, when set, is a record after run its document already holds: the
// segment names it as the document's last, unless it starts a document.
func (f *Flusher) sendPart(ctx context.Context, res Result, cur Cursor, sid string, run []transcript.Record, project, keep, status, detail string, tombs []state.Tombstone, now time.Time) (Result, Cursor, string, string, bool) {
	last := run[len(run)-1]
	doc := LiveDocumentID(sid, cur.Home, project, tombs)
	segNo := cur.Segments[project] + 1
	if cur.Segments[project] > 0 && cur.docOf(sid, project) != doc {
		segNo = 1 // the segments counted were of a purged document
	}
	seg := f.segment(cur, sid, doc, run, segNo, project)
	lastUUID := last.UUID
	if keep != "" && segNo > 1 {
		lastUUID = keep
		seg.Item.Metadata["last_uuid"] = keep
	}
	sent := seg.Item.DocumentID // doc, or its part (decision 0090)
	if err := f.Client.Retain(ctx, f.Bank, []hindsight.RetainItem{seg.Item}, seg.OperationID); err != nil {
		res.FailedDocument = sent
		if refusesDocument(err) {
			return f.quarantine(res, &cur, errSummary(err)), cur, status, detail, true
		}
		res.Stop, res.NeedsFix = true, needsFix(err)
		if status == Sent {
			return f.save(res, cur, Sent, "partly sent; the rest is retried: "+errSummary(err)), cur, status, detail, true
		}
		return f.save(res, cur, Retry, errSummary(err)), cur, status, detail, true
	}
	uuids := make([]string, 0, 2*len(run))
	for _, r := range run {
		uuids = append(uuids, r.UUID, sessionKey(f.Bank, sid, r.UUID)) // fork guard, then "sent in this session"
	}
	if err := f.Index.Add(uuids...); err != nil {
		detail = "sent, but the fork-guard index was not updated: " + err.Error()
	}
	prev := cur.LastUUID // the record before run, when the cursor was at it
	cur.advance(last, attr{project: project})
	cur.SentAt = now
	if cur.SentAts == nil {
		cur.SentAts = map[string]time.Time{}
	}
	cur.SentAts[project] = now
	cur.Segments[project], cur.LastUUIDs[project] = segNo, lastUUID
	cur.setDoc(sid, project, doc)
	f.noteSent(&cur, project, doc, segNo, prev, run[0].UUID, last.UUID, now)
	cur.Records += len(run)
	res.Records += len(run)
	if !slices.Contains(res.Documents, sent) {
		res.Documents = append(res.Documents, sent)
	}
	res.Segment, res.Chars, res.Project = segNo, res.Chars+seg.Chars, f.Resolver.Canonical(project)
	return res, cur, Sent, detail, false
}

// segment builds segment segNo of project's document doc from run, its
// operation id salted by the cursor's generation. It is tagged with the
// project an alias folds project into; its document and its metadata keep
// project's own name, which a resync reads with or without the alias.
func (f *Flusher) segment(cur Cursor, sid, doc string, run []transcript.Record, segNo int, project string) Segment {
	seg := BuildSegmentOf(f.harness(), f.Bank, sid, doc, run, segNo, project, f.MachineID, f.Version)
	tag := "project:" + f.Resolver.Canonical(project)
	seg.Item.Tags[0], seg.Item.ObservationScopes = tag, [][]string{{tag}}
	if cur.Generation > 0 {
		seg.OperationID = uuid5(nsBacksight, seg.OperationID+"\n"+strconv.Itoa(cur.Generation))
	}
	if doc == cur.Document && cur.Legacy != "" {
		// carried forward: a later resync still knows that this document
		// holds every project's records up to there
		seg.Item.Metadata["legacy_last_uuid"] = cur.Legacy
	}
	return seg
}

// checkpoint saves the cursor between two segments: a crash later in the
// flush must not resend what went out, with other chunks and operation
// ids. A cursor that cannot be saved is removed: the next flush then
// resyncs from the server and the sent index instead of trusting it.
func (f *Flusher) checkpoint(sid string, cur *Cursor) {
	if fp, err := f.fingerprint(cur.Transcript, cur.Offset); err == nil {
		cur.Fingerprint = fp
	}
	cur.Segment = cur.Segments[cur.Home]
	if err := SaveCursor(f.Dirs.CursorsDir(), sid, *cur); err != nil {
		if p, perr := cursorPath(f.Dirs.CursorsDir(), sid); perr == nil {
			_ = os.Remove(p)
		}
	}
}

func (f *Flusher) save(res Result, cur Cursor, status, detail string) Result {
	res.Status, res.Detail = status, detail
	if u := res.read.UnknownBefore(cur.Offset); len(u) > 0 {
		res.Unknown = u
	}
	if status == Sent {
		_ = os.Remove(pendingPath(f.Dirs.CursorsDir(), res.Session)) // the document exists now
		f.pruneDropped(res.Session)
	}
	if fp, err := f.fingerprint(cur.Transcript, cur.Offset); err == nil {
		cur.Fingerprint = fp
	}
	if cur.Segments != nil {
		cur.Segment = cur.Segments[cur.Home] // what an older build appends to
	}
	done := false
	if m := cur.Release; m != nil && m.end > 0 && cur.Offset >= m.end {
		cur.Release, done = nil, true // past the release's last record: nothing left to hold
	}
	err := SaveCursor(f.Dirs.CursorsDir(), res.Session, cur)
	if err == nil && done {
		forgetReleaseMark(f.Dirs.State, res.Session)
	}
	if err != nil && status == Sent {
		// A stale cursor would resend; without one the next flush resyncs
		// from the server and the sent index.
		if p, perr := cursorPath(f.Dirs.CursorsDir(), res.Session); perr == nil {
			_ = os.Remove(p)
		}
		res.Detail = "sent, but the cursor was not saved: " + err.Error()
	}
	return res
}

// clampRecords gives each record, and its turns, its clampTime.
func clampRecords(recs []transcript.Record, mtime, now time.Time) {
	for i := range recs {
		recs[i].Timestamp = clampTime(recs[i].Timestamp, mtime, now)
		for j := range recs[i].Turns {
			recs[i].Turns[j].Timestamp = recs[i].Timestamp
		}
	}
}

// clampTime gives a missing or future time (a clock moved back) the file's
// modification time, itself never later than now.
func clampTime(t, mtime, now time.Time) time.Time {
	if mtime.After(now) {
		mtime = now
	}
	if t.IsZero() || t.After(now) {
		return mtime
	}
	return t
}

// Segment caps (a large backlog goes out as several appends).
var (
	maxSegmentRecords = 400
	maxSegmentChars   = 900_000
)

// chunk splits records into segments under the caps.
func chunk(recs []transcript.Record) [][]transcript.Record {
	var out [][]transcript.Record
	start, chars := 0, 0
	for i, r := range recs {
		n := 0
		for _, t := range r.Turns {
			n += len(t.Content)
		}
		if i > start && (i-start >= maxSegmentRecords || chars+n > maxSegmentChars) {
			out = append(out, recs[start:i])
			start, chars = i, 0
		}
		chars += n
	}
	return append(out, recs[start:])
}

func (f *Flusher) quarantine(res Result, cur *Cursor, why string) Result {
	cur.Quarantined = true
	entry, _ := json.Marshal(map[string]string{"ts": f.Now().UTC().Format(time.RFC3339), "session": res.Session, "reason": why})
	p := filepath.Join(f.Dirs.QuarantineDir(), res.Session+".jsonl")
	if err := fsutil.MkdirPrivate(filepath.Dir(p)); err == nil {
		if fh, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600); err == nil {
			_, _ = fh.Write(append(entry, '\n'))
			_ = fh.Close()
		}
	}
	return f.save(res, *cur, Quarantined, why)
}

// pauses tells, per record, whether a pause keeps it out. A record is
// judged by its own session's pause as well as the file's: a fork or a
// resumed session copies its parent's records, which keep the parent's
// session id, and a stretch the parent paused must stay out of the copy.
func (f *Flusher) pauses(fileSID string) func(transcript.Record) (bool, string) {
	type state struct {
		whole bool
		why   string
		spans []session.Span
	}
	cache := map[string]state{}
	get := func(sid string) state {
		if st, ok := cache[sid]; ok {
			return st
		}
		paused, why, spans := f.pauseState(sid)
		st := state{wholePause(paused, spans), why, spans}
		cache[sid] = st
		return st
	}
	return func(r transcript.Record) (bool, string) {
		sids := []string{fileSID}
		if r.SessionID != "" && r.SessionID != fileSID && session.ValidID(r.SessionID) {
			sids = append(sids, r.SessionID)
		}
		for _, sid := range sids {
			st := get(sid)
			switch {
			case st.whole:
				return true, st.why
			case session.InSpans(st.spans, r.Timestamp):
				return true, "typed while the session was paused"
			}
		}
		return false, ""
	}
}

// wholePause: a paused session with no open stretch (a state written before
// stretches existed, or unreadable) keeps every record out. With an open
// stretch, only the records typed after the pause are out: the turns before
// it are sent as usual.
func wholePause(paused bool, spans []session.Span) bool {
	return paused && (len(spans) == 0 || !spans[len(spans)-1].To.IsZero())
}

// pauseState is the pause flag and the paused stretches of the session:
// records typed during a stretch stay out even after a resume.
func (f *Flusher) pauseState(sid string) (bool, string, []session.Span) {
	var s struct {
		Paused bool           `json:"paused"`
		Spans  []session.Span `json:"paused_spans"`
	}
	raw, err := os.ReadFile(filepath.Join(f.Dirs.SessionsDir(), sid+".json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, "", nil
	case err != nil || json.Unmarshal(raw, &s) != nil:
		return true, "session state unreadable: treated as paused", nil
	}
	return s.Paused, "session paused", s.Spans
}

// PendingLimit: how long a flush waits for a first segment the server has
// not stored yet before quarantining the session.
const PendingLimit = 24 * time.Hour

// resendMark in <sid>.pending: the session was released from quarantine
// and is resent whole.
const resendMark = "resend"

func pendingPath(cursorDir, sid string) string { return filepath.Join(cursorDir, sid+".pending") }

func (f *Flusher) pendingMark(sid string) string {
	raw, _ := os.ReadFile(pendingPath(f.Dirs.CursorsDir(), sid))
	return strings.TrimSpace(string(raw))
}

// waitedTooLong records when the flush first found sid's first segment
// pending and says whether that is longer ago than PendingLimit.
func (f *Flusher) waitedTooLong(sid string, now time.Time) bool {
	if mark := f.pendingMark(sid); mark != "" {
		since, err := time.Parse(time.RFC3339, mark)
		return err == nil && now.Sub(since) >= PendingLimit
	}
	_ = fsutil.WriteAtomic(pendingPath(f.Dirs.CursorsDir(), sid), []byte(now.UTC().Format(time.RFC3339)), 0o600)
	return false
}

// ErrStartedOver: this PC's sends started over for another server
// (connect) since the flusher was built.
var ErrStartedOver = errors.New("this PC's sends started over for another server (connect) since this run began: the next run sends")

// StartedOver says this PC's sends started over for another server
// (connect) since the flusher was built (ErrStartedOver).
func (f *Flusher) StartedOver() error {
	st, err := state.Load(f.Dirs.StateFile())
	if err != nil {
		return err
	}
	return f.startedOverIn(st)
}

// startedOverIn is StartedOver on a state already loaded.
func (f *Flusher) startedOverIn(st state.State) error {
	if st.SendsGeneration != f.SendsGeneration {
		return ErrStartedOver
	}
	return nil
}

// lockSession takes the per-session lock, taking over one whose owner died
// or that is older than lockStaleness (decision 0050).
// SendsRunning lists the sessions a flush holds the lock of: a maintenance
// that changes the cursors (bank rename) waits for them, since a flush
// checks the maintenance lock before it takes its session's.
func SendsRunning(d paths.Dirs) []string {
	files, _ := filepath.Glob(filepath.Join(d.LocksDir(), "session-*.lock"))
	var out []string
	for _, f := range files {
		if h := state.Inspect(f); h != nil && !h.Stale {
			out = append(out, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "session-"), ".lock"))
		}
	}
	return out
}

func (f *Flusher) lockSession(sid string) (func(), error) {
	p := filepath.Join(f.Dirs.LocksDir(), "session-"+sid+".lock")
	l, err := state.TryAcquire(p, "retain flush")
	var held *state.HeldError
	if errors.As(err, &held) {
		if !held.Stale && f.Now().Sub(held.Owner.Since) > lockStaleness && !held.Owner.Since.IsZero() {
			held.Stale = true
		}
		if held.Stale && state.BreakStale(held) == nil {
			l, err = state.TryAcquire(p, "retain flush")
		}
	}
	if err != nil {
		return nil, err
	}
	return func() { _ = l.Release() }, nil
}

func indexOf(recs []transcript.Record, uuid string) int {
	for i, r := range recs {
		if r.UUID == uuid {
			return i
		}
	}
	return -1
}

// errSummary describes a server error without its body: a refusal can echo
// the submitted transcript text.
// needsFix: errors only the user can clear (decision 0050's stop cases that
// are not transient).
func needsFix(err error) bool {
	var apiErr *hindsight.APIError
	return errors.As(err, &apiErr) && (apiErr.Kind == hindsight.Unauthorized || apiErr.Kind == hindsight.Redirected || apiErr.Kind == hindsight.NotFound)
}

func errSummary(err error) string {
	var apiErr *hindsight.APIError
	if errors.As(err, &apiErr) {
		return fmt.Sprintf("%s %s: HTTP %d (%s)", apiErr.Method, apiErr.Path, apiErr.Status, apiErr.Kind)
	}
	return err.Error()
}

// harness is the adapter of the conversations this flusher reads.
func (f *Flusher) harness() Harness {
	if f.Harness == nil {
		return claudeCode{}
	}
	return f.Harness
}

// fingerprint is Fingerprint over the content stream of this flusher's
// harness (a compressed conversation's decompressed bytes).
func (f *Flusher) fingerprint(path string, consumed int64) (string, error) {
	return fingerprintOf(f.harness(), path, consumed)
}
