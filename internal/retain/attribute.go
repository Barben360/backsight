package retain

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/transcript"
)

// attr is what the project rule says of one record: its project, whether
// it is kept out of retain (and why), and namedOut, why the record that
// named its project was kept out ("" when it was retained).
// namedOutDir is that record's directory when its directory (not a pause)
// kept it out.
type attr struct {
	project     string
	out         bool
	why         string
	namedOut    string
	namedOutDir string
	// foldedOut: kept out because project is folded into one kept out of
	// memory (Flusher.FoldKeptOut). foldDoubt: this PC cannot tell whether
	// that one is: the record waits, nothing handles it for good.
	foldedOut, foldDoubt bool
	// passed: a release holds it, its rewound cursor past it
	// (Cursor.Release): never sent from here, and not released.
	// releasing: that release sends it.
	passed, releasing bool
}

// attribute names the project of each record of recs, keyed by its End
// offset (unique in a file), and says which records are kept out; prev is
// the record before recs[0] (the zero attr at the file's start). This is
// the one place the project rule lives (decision 0071, C2a):
//   - a record whose directory has a strong name (Resolver.Named: transverse
//     path, .backsight.toml project, git repository) takes it; so does a
//     session's first directory (no previous project) by its basename, and
//     a directory whose basename is the current project already, unless
//     that project was named from a directory kept out and this is another
//     directory (a plain ~/copies/secret after an excluded ~/work/secret);
//   - any other keeps the previous record's project, so a cd into
//     ~/.npm-global/... or /tmp does not start a project; a record with no
//     directory keeps it too (it is kept out anyway);
//   - a record is kept out when its pause or its directory says so (pauses,
//     OptedOut), and also when it keeps a project named by a record kept
//     out: privacy fails closed, so a plain directory after an excluded
//     repository (or one entered while paused) is neither sent nor labelled
//     with that repository's name, until a record names a project again.
//
// It reads the records, their directories' git repositories and
// .backsight.toml files and the session's pause state; never the cursor or
// the server, so a resync names the records as the incremental flushes
// did, as long as none of those changed. Headless entrypoints are judged by
// sendRuns: they keep a session out, not a project.
//
// Projects are named as their directories name them (Resolver.OwnName),
// not through projects.aliases: only what a segment is tagged with is
// (segment, decision 0098).
func (f *Flusher) attribute(sid string, recs []transcript.Record, prev attr) map[int64]attr {
	return f.attributeNamed(sid, recs, prev, nil)
}

// keptOutGone: why a record of a removed directory the user named a
// project for is kept out: nothing shows it was not kept out when it ran.
const keptOutGone = "a removed directory's record this PC never sent"

// attributeNamed is attribute, a removed directory the user named a
// project for (named: a plan's, ahead of the record; goneNames) filed
// under it: only the records of it this PC provably sent before (the sent
// index, or the .dropped mark of a re-send) go there, the others are kept
// out, as they may have been kept out of memory when they ran, unless the
// user released the session's held records.
//
// Any other removed directory's record is named, and kept out, as the
// directory was when a run last saw it (SeeDirs), if the record is not
// past that run, else as its checkout is today, for a worktree in one's
// .claude/worktrees (seenFor); and kept out too when today's rules exclude
// its path or that project (in doubt of the project's name, keepGoneOut
// holds it). One kept out then stays out although the exclusion was lifted
// since, as a record kept out when it ran does.
func (f *Flusher) attributeNamed(sid string, recs []transcript.Record, prev attr, named map[string]string) map[int64]attr {
	type dir struct {
		name   string
		strong bool
		out    bool
		why    string
		named  bool // removed, filed under the project the user named
	}
	pauses := f.pauses(sid)
	var name func(string) string // read only once a directory is missing
	var seen map[string]seenDir  // so is this
	did, released := f.proofs(sid), f.released(sid, recs)
	// A removed directory's records past the run that saw it are judged
	// apart.
	type key struct {
		cwd  string
		past bool
	}
	dirs, gone, at := map[key]dir{}, map[string]bool{}, endsOf(recs)
	out := make(map[int64]attr, len(recs))
	for _, r := range recs {
		k := key{cwd: r.CWD}
		g, ok := gone[r.CWD]
		if !ok {
			g = strings.TrimSpace(r.CWD) != "" && goneDir(r.CWD)
			gone[r.CWD] = g
		}
		if g {
			if name == nil {
				name = f.goneNames(sid, named)
				seen, _ = f.seenDirs(sid)
			}
			if v, ok := seen[r.CWD]; ok && !v.covers(r, at) {
				k.past = true
			}
		}
		d, ok := dirs[k]
		if !ok {
			d.out, d.why = f.Resolver.OptedOut(r.CWD, f.Exclude)
			if strings.TrimSpace(r.CWD) != "" {
				d.name, d.strong = f.Resolver.OwnName(r.CWD)
				if g {
					if v, ok := f.seenFor(seen, r, at); ok { // as when it was last seen, but for today's exclusions
						d.name, d.strong = v.Project, v.Strong
						if !d.out && v.Out != "" {
							d.out, d.why = true, v.Out
						} else if !d.out && v.Strong {
							if n := f.nameKeptOut(v.Project); n.own { // in doubt of the name, keepGoneOut holds it
								d.out, d.why = true, n.why
							}
						}
					}
					if p := name(r.CWD); p != "" {
						d.name, d.strong, d.named = p, true, true
					}
				}
			}
			dirs[k] = d
		}
		a := attr{project: prev.project, out: d.out, why: d.why, namedOut: prev.namedOut, namedOutDir: prev.namedOutDir}
		if paused, why := pauses(r); paused && !a.out {
			a.out, a.why = true, why
		}
		namesake := d.name == prev.project && (prev.namedOutDir == "" || prev.namedOutDir == r.CWD)
		if d.name != "" && (d.strong || prev.project == "" || namesake) {
			a.project, a.namedOut, a.namedOutDir = d.name, "", ""
			if a.out {
				a.namedOut = a.why
			}
			if d.out {
				a.namedOutDir = r.CWD
			}
		} else if a.namedOut != "" && !a.out {
			a.out, a.why = true, a.namedOut
		}
		out[r.End] = a
		prev = a
		if d.named && !a.out {
			switch p := did(r.UUID); {
			case p == wasOut:
				a.out, a.why = true, keptOutBefore
			case p == unproven && !released(r.UUID):
				a.out, a.why = true, keptOutGone
			}
			out[r.End] = a
		}
		if why, doubt := f.foldKeptOut(a.project); why != "" && !a.out {
			a.out, a.why, a.foldedOut, a.foldDoubt = true, why, true, doubt
			out[r.End] = a
		}
	}
	return out
}

// foldKeptOut says why what project p sends stays on this PC though p is
// not kept out itself: an alias folds it into a project that is, "" else;
// doubt: into one this PC cannot tell of.
func (f *Flusher) foldKeptOut(p string) (why string, doubt bool) {
	if f.FoldKeptOut == nil || f.Resolver.Canonical(p) == p {
		return "", false
	}
	return f.FoldKeptOut(p)
}

// foldWait says why the first of recs that waits on a fold's target does
// (attr.foldDoubt), "" when none does.
func (f *Flusher) foldWait(sid string, recs []transcript.Record, attrs map[int64]attr) string {
	for _, r := range recs {
		if k := f.runKeyOf(sid, r, attrs); k.wait {
			return k.reason
		}
	}
	return ""
}

// heldByFold says why a session is neither moved nor sent again when
// records of it are kept out only through a fold, whose target is
// excluded, maybe for a while: nothing is deleted for that.
func heldByFold(recs []transcript.Record, attrs map[int64]attr) string {
	for _, r := range recs {
		if a := attrs[r.End]; a.foldedOut {
			return "project " + a.project + " is folded into a project kept out of memory: " + a.why
		}
	}
	return ""
}

// homeOf is the session's home project: its first named record's, kept out
// or not (a home document named conversation:<sid> leaks no name).
func homeOf(recs []transcript.Record, attrs map[int64]attr) string {
	for _, r := range recs {
		if p := attrs[r.End].project; p != "" {
			return p
		}
	}
	return ""
}

// projectsOf lists home, then every other project of recs' retained records
// once, in order: the documents a resync reads (a kept-out project's name
// never reaches the server, not even in a read).
func projectsOf(home string, recs []transcript.Record, attrs map[int64]attr) []string {
	out := []string{home}
	seen := map[string]bool{home: true}
	for _, r := range recs {
		if a := attrs[r.End]; a.project != "" && !a.out && !seen[a.project] {
			seen[a.project] = true
			out = append(out, a.project)
		}
	}
	return out
}

// serverDoc is what the server holds of one of a session's documents.
type serverDoc struct {
	project, id string
	// part: the document read at the chain's end (id or one of its parts).
	part     string
	found    bool
	lastUUID string
	segment  string
	// legacy: the record up to which this document holds every project's
	// records (a build from before per-project documents wrote it).
	legacy string
	// named: the project its last segment was sent for (metadata), "" for
	// a legacy document.
	named string
}

// readDocuments reads the session's document of each project (its live
// one: a purged id is never read as the session's, LiveDocumentID); a
// missing one is not an error, any other failure is. known are documents
// already read, by id.
func (f *Flusher) readDocuments(ctx context.Context, sid, home string, projects []string, known map[string]serverDoc, tombs []state.Tombstone) ([]serverDoc, error) {
	out := make([]serverDoc, 0, len(projects))
	for _, p := range projects {
		id := LiveDocumentID(sid, home, p, tombs)
		d, ok := known[id]
		if !ok {
			var err error
			if d, err = f.readDocument(ctx, id); err != nil {
				return nil, err
			}
		}
		d.project = p
		out = append(out, d)
	}
	return out, nil
}

// readDocument reads the server's position of a session's document id:
// the last stored of id and its parts (ChainEnd); a missing one is not
// found, not an error.
func (f *Flusher) readDocument(ctx context.Context, id string) (serverDoc, error) {
	return f.readChain(ctx, id, 0)
}

// readChain is readDocument starting at the part of segment from (when
// above 1), the one this PC's cursor last sent: two or three reads
// instead of one per part.
func (f *Flusher) readChain(ctx context.Context, id string, from int) (serverDoc, error) {
	d := serverDoc{id: id}
	doc, at, found, err := ChainEnd(ctx, func(ctx context.Context, id string) (hindsight.Document, error) {
		return f.Client.GetDocument(ctx, f.Bank, id)
	}, id, from)
	if err != nil || !found {
		return d, err
	}
	m := doc.Metadata
	d.found, d.part, d.lastUUID, d.segment, d.legacy, d.named = true, at, m["last_uuid"], m["segment"], m["legacy_last_uuid"], m["project"]
	if _, layout := m["project"]; !layout {
		d.legacy = d.lastUUID // written before per-project documents
	}
	return d, nil
}

// DocumentReader reads one document of the bank (hindsight.Client's
// GetDocument): an *hindsight.APIError of kind NotFound when absent.
type DocumentReader func(ctx context.Context, id string) (hindsight.Document, error)

// chainGap: how many parts in a row may be missing inside a chain. Parts
// are documents of their own, which the server may store out of order:
// one missing is stepped over, two end the chain.
const chainGap = 1

// ChainEnd reads the last stored document of a session's document doc
// and its parts (PartID, decision 0090), with its id: doc, then the parts
// from the segment after doc's own (an appended document from an older
// build holds its first segments), a missing part stepped over (chainGap).
// from above 1 starts at that part instead, when it is stored, else at
// doc. found is false when doc is not stored (nor from's part): its
// segments are not readable yet, or never were. A document whose segment
// is not a number ends the chain there (the caller refuses it).
func ChainEnd(ctx context.Context, get DocumentReader, doc string, from int) (end hindsight.Document, id string, found bool, err error) {
	read := func(id string) (hindsight.Document, bool, error) {
		d, err := get(ctx, id)
		var apiErr *hindsight.APIError
		switch {
		case err == nil:
			return d, true, nil
		case errors.As(err, &apiErr) && apiErr.Kind == hindsight.NotFound:
			return d, false, nil
		}
		return d, false, err
	}
	seg := 0
	if from > 1 {
		d, ok, err := read(PartID(doc, from))
		if err != nil {
			return end, doc, false, err
		}
		if ok {
			end, id, found = d, PartID(doc, from), true
		}
	}
	if !found {
		d, ok, err := read(doc)
		if err != nil || !ok {
			return end, doc, false, err
		}
		end, id = d, doc
	}
	if seg, err = strconv.Atoi(end.Metadata["segment"]); err != nil || seg < 1 {
		return end, id, true, nil
	}
	for next, missed := seg+1, 0; missed <= chainGap; next++ {
		d, ok, err := read(PartID(doc, next))
		switch {
		case err != nil:
			return end, id, true, err
		case !ok:
			missed++
			continue
		}
		missed = 0
		end, id = d, PartID(doc, next)
		if s, err := strconv.Atoi(d.Metadata["segment"]); err != nil || s < 1 {
			return end, id, true, nil
		}
	}
	return end, id, true, nil
}

// chainHoleReads bounds ChainHoles' reads (one per part).
const chainHoleReads = 100

// ChainHoles lists the parts of doc's chain before segment upTo that the
// server does not hold: from the segment after doc's own (an appended
// document from an older build holds its first segments) to upTo - 1.
// ChainEnd steps over such a hole (parts may be stored out of order); a
// hole that stays, nothing queued, is a part whose retain failed or was
// lost. Nothing when doc is not stored or its segment is not a number.
// One read per part, at most chainHoleReads in all (the parts nearest
// upTo): verify --live's bound on a session of very many parts.
func ChainHoles(ctx context.Context, get DocumentReader, doc string, upTo int) ([]string, error) {
	d, err := get(ctx, doc)
	var apiErr *hindsight.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.Kind == hindsight.NotFound:
		return nil, nil
	case err != nil:
		return nil, err
	}
	seg, err := strconv.Atoi(d.Metadata["segment"])
	if err != nil || seg < 1 {
		return nil, nil
	}
	var holes []string
	for s := max(seg+1, upTo-chainHoleReads); s < upTo; s++ {
		_, err := get(ctx, PartID(doc, s))
		switch {
		case errors.As(err, &apiErr) && apiErr.Kind == hindsight.NotFound:
			holes = append(holes, PartID(doc, s))
		case err != nil:
			return nil, err
		}
	}
	return holes, nil
}

// position is what the server holds of a session, per document.
type position struct {
	at       map[string]int    // project → index in recs of its document's last_uuid
	segments map[string]int    // project → its document's last segment
	last     map[string]string // project → its document's last_uuid
	// legacy: the index up to which conversation:<sid> holds every
	// project's records, -1 when it does not; legacyUUID that record.
	legacy     int
	legacyUUID string
	found      bool // the server holds at least one of the documents
	// split: projects whose document's last_uuid this transcript lacks, a
	// session continued on two PCs (decision 0073): no at entry, so what
	// this PC's sent index lacks goes out as the next segment.
	split map[string]bool
	// purged: what tombstones say a purge deleted (forget --purge): held
	// as if the server still had it, never sent again.
	purged purge
}

// holds says whether the server holds record i of project p: p's document
// reaches it, or the legacy part of conversation:<sid> does, or a purge
// deleted it.
func (p position) holds(i int, project string) bool {
	at, ok := p.at[project]
	return (ok && i <= at) || i <= p.legacy || p.purged.holds(i, project)
}

// serverPosition reads docs against recs. bad, when not empty, is why the
// position cannot be trusted: the session is quarantined, since sending
// would duplicate or replace. That is an invalid segment number, or a
// legacy position (the record up to which conversation:<sid> holds every
// project's, the whole last_uuid of a document from before per-project
// documents) this transcript lacks. A per-project document whose last_uuid
// it lacks is split instead (decision 0073, "never lose"): continued on
// another PC after this copy, its segments go on from the server's.
func serverPosition(recs []transcript.Record, docs []serverDoc, homeDoc string) (position, string) {
	pos := position{at: map[string]int{}, segments: map[string]int{}, last: map[string]string{}, split: map[string]bool{}, legacy: -1, purged: purge{all: -1}}
	for _, d := range docs {
		if !d.found {
			continue
		}
		seg, err := strconv.Atoi(d.segment)
		if err != nil || seg < 1 {
			return pos, "the server's document " + d.id + " has no valid segment number; sending would replace it"
		}
		pos.segments[d.project], pos.last[d.project], pos.found = seg, d.lastUUID, true
		if i := indexOf(recs, d.lastUUID); i >= 0 {
			pos.at[d.project] = i
		} else {
			pos.split[d.project] = true
		}
		if d.id == homeDoc && d.legacy != "" {
			if pos.legacy = indexOf(recs, d.legacy); pos.legacy < 0 {
				return pos, "the server holds this session up to record " + d.legacy + ", which this transcript does not contain"
			}
			pos.legacyUUID = d.legacy
		}
	}
	return pos, ""
}
