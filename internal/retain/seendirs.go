package retain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/transcript"
)

// seenDir is what the rules said of a directory the last time a run saw
// it: its own project, as Resolver.OwnName gives it (an alias applies at
// send, as for a live directory), and why the path rules kept it out of
// memory ("" when they did not; never a fold's target kept out). Once the directory is removed, only this
// ties a worktree to its repository (attributeNamed). Upto is the end of
// the last record of it that run read, Last its uuid: a later record ran
// after the verdict (a retain = false file added since, the path reused by
// another repository's worktree), and is as one never seen; so is every
// record once Upto no longer ends that record (the transcript rewritten).
type seenDir struct {
	Project string `json:"project"`
	Strong  bool   `json:"strong,omitempty"`
	Out     string `json:"out,omitempty"`
	Upto    int64  `json:"upto"`
	Last    string `json:"last,omitempty"`
}

// covers says whether record r ran before the verdict v was taken; at
// gives the uuid of each record of the transcript read, by end offset.
func (v seenDir) covers(r transcript.Record, at map[int64]string) bool {
	u, ok := at[v.Upto]
	return r.End <= v.Upto && ok && u == v.Last
}

// endsOf indexes recs' uuids by end offset (seenDir.covers).
func endsOf(recs []transcript.Record) map[int64]string {
	at := make(map[int64]string, len(recs))
	for _, r := range recs {
		at[r.End] = r.UUID
	}
	return at
}

// seenDirsMax bounds a session's record: a directory past it is as one
// never seen.
const seenDirsMax = 256

// seenDirsFile is kept beside the session's recorded turns, not in its
// cursor: a lost or rebuilt cursor loses no verdict, connect leaves it in
// place, and it is pruned with them (PruneAttribution).
func (a Attributor) seenDirsFile(sid string) string { return filepath.Join(a.Dir, sid, "dirs.json") }

// seenDirs reads session sid's record; none when absent. ok is false when
// it cannot be read: then no removed directory is known, and a re-send of
// the session is refused (planFailedSession).
func (f *Flusher) seenDirs(sid string) (m map[string]seenDir, ok bool) {
	if f.Attribution.Dir == "" || !session.ValidID(sid) {
		return map[string]seenDir{}, true
	}
	m, err := loadMap[seenDir](f.Attribution.seenDirsFile(sid))
	if err != nil {
		return map[string]seenDir{}, false
	}
	return m, true
}

// seenFor is what is known of record r's removed directory: what a run
// saw of it, when that run covers r (seen; at as for covers), else, for a
// worktree inside an existing checkout (.claude/worktrees), that
// checkout's verdict today. ok is false when nothing is.
func (f *Flusher) seenFor(seen map[string]seenDir, r transcript.Record, at map[int64]string) (v seenDir, ok bool) {
	if v, ok := seen[r.CWD]; ok && v.covers(r, at) {
		return v, true
	}
	return f.checkoutOf(r.CWD)
}

// inCheckout: dir lay in an existing checkout's .claude/worktrees
// (checkoutOf).
func (f *Flusher) inCheckout(dir string) bool {
	_, ok := f.checkoutOf(dir)
	return ok
}

// checkoutOf is the verdict of the checkout a removed directory dir was a
// worktree of, when dir lay in its .claude/worktrees (where Claude Code
// puts them) and the checkout still exists, named by git or a
// .backsight.toml: dir is judged as that checkout is today. ok is false
// otherwise.
func (f *Flusher) checkoutOf(dir string) (v seenDir, ok bool) {
	i := strings.Index(filepath.ToSlash(dir), "/.claude/worktrees/")
	if i <= 0 || strings.Trim(filepath.ToSlash(dir)[i+len("/.claude/worktrees/"):], "/") == "" {
		return seenDir{}, false
	}
	c := dir[:i]
	if !isDir(c) {
		return seenDir{}, false
	}
	if v.Project, v.Strong = f.Resolver.OwnName(c); !v.Strong {
		return seenDir{}, false
	}
	// A .backsight.toml there that cannot be read keeps it out, as it
	// would a live worktree's records.
	_, v.Out = f.Resolver.OptedOut(c, f.Exclude)
	return v, true
}

// SeeDirs records what today's rules say of each directory that exists
// among the unsent records of the transcript at path. It asks the server
// nothing, so a directory is recorded although nothing can be sent yet.
// The last run that saw a directory wins: until it is removed, its records
// are judged by the rules of the day. A session with nothing left to send
// costs a stat and its cursor. One left to backfill is read whole, its
// records since retain_since only, and again only once written since the
// record (an exclusion lifted meanwhile is recorded by its next run).
// A record that cannot be read is left as it is.
func (f *Flusher) SeeDirs(path string) {
	h := f.harnessFor(path)
	path = currentOf(h, path)
	sid := h.SessionOf(path)
	if f.Attribution.Dir == "" || !session.ValidID(sid) || state.MaintenanceHeld(f.Dirs.MaintenanceLock()) {
		return
	}
	cur, ok, err := LoadCursor(f.Dirs.CursorsDir(), sid)
	if err != nil {
		return
	}
	size, err := h.Size(path)
	if err != nil || ok && cur.Offset == size {
		return
	}
	fi, err := os.Stat(path)
	if err != nil || (!ok || cur.Backfill) && fi.ModTime().Before(f.RetainSince) {
		return // last written before retain_since: backfill's
	}
	if was, err := os.Stat(f.Attribution.seenDirsFile(sid)); cur.Backfill && err == nil && fi.ModTime().Before(was.ModTime()) {
		return
	}
	from := cur.Offset
	if from > size {
		from = 0 // rewritten: the flush reads it again whole, and Last tells the verdicts that stand
	}
	unlock, err := f.lockSession(sid)
	if err != nil {
		return // another flush has it, and recorded its directories first
	}
	defer unlock()
	fh, err := h.Open(path, from)
	if err != nil {
		return
	}
	recs, _, err := h.ReadConversation(fh, from)
	_ = fh.Close()
	if err != nil {
		return
	}
	seen, readable := f.seenDirs(sid)
	if !readable {
		return
	}
	upto, last, order := map[string]int64{}, map[string]string{}, []string{}
	for _, r := range recs {
		if strings.TrimSpace(r.CWD) == "" || cur.Backfill && r.Timestamp.Before(f.RetainSince) {
			continue
		}
		if _, ok := upto[r.CWD]; !ok {
			order = append(order, r.CWD)
		}
		upto[r.CWD], last[r.CWD] = r.End, r.UUID
	}
	changed := cur.Backfill // its mtime says when it was read
	for _, dir := range order {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			continue
		}
		v := seenDir{Upto: upto[dir], Last: last[dir]}
		v.Project, v.Strong = f.Resolver.OwnName(dir)
		if out, why := f.Resolver.OptedOut(dir, f.Exclude); out {
			v.Out = why
			if why == f.Resolver.Broken(dir) { // the rules cannot be told: as if never seen
				if _, known := seen[dir]; known {
					delete(seen, dir)
					changed = true
				}
				continue
			}
		}
		if was, known := seen[dir]; was != v && (known || len(seen) < seenDirsMax) {
			seen[dir], changed = v, true
		}
	}
	if !changed {
		return
	}
	_ = os.MkdirAll(filepath.Dir(f.Attribution.seenDirsFile(sid)), 0o700)
	if raw, err := json.Marshal(seen); err == nil {
		_ = fsutil.WriteAtomic(f.Attribution.seenDirsFile(sid), raw, 0o600)
	}
}
