// Package feedback records which memories were shown to Claude and which it
// used, in an append-only journal of ids, numbers and enums (never memory,
// prompt or reply text).
package feedback

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/harnessid"
)

// Schema is the journal line format this binary writes and reads.
const Schema = 1

// Item is one memory of a show, with its place in the list shown and the
// project it belongs to (empty when the path does not tell, and on lines
// written before the field). Boost is what the ledger added to its score,
// RankWithoutBoost its place in the same list without it (both empty when
// recall had no ledger, and on lines written before the fields).
// ScoreWithoutBoost is its score before the boost: the server's score
// with the current-project boost, what feedback replay orders a list by
// again; nil on lines written before the field (a score of 0 is written).
type Item struct {
	ID                string   `json:"id"`
	Rank              int      `json:"rank,omitempty"`
	Reranker          float64  `json:"reranker,omitempty"`
	Project           string   `json:"project,omitempty"`
	Boost             float64  `json:"boost,omitempty"`
	RankWithoutBoost  int      `json:"rank_without_boost,omitempty"`
	ScoreWithoutBoost *float64 `json:"score_without_boost,omitempty"`
	// RefreshedAt: a briefing page's last_refreshed_at, as the server
	// wrote it, telling one version of the page from the next.
	RefreshedAt string `json:"refreshed_at,omitempty"`
	// Of: on a sources show, the observation the fact was listed for, so
	// a verdict on the fact counts as one on the observation (issue 317).
	Of string `json:"of,omitempty"`
	// Source: where the memory came from (JoinSources): the source words
	// of a raw fact's own tags, or of an observation's facts, sorted and
	// joined by "+" (note+session: facts of a conversation and of a note);
	// empty when the recall did not tell (an observation whose facts it
	// did not ask for, or left some out), on paths that do not know, and
	// on lines written before the field (issue 348).
	Source string `json:"source,omitempty"`
	// Kinds: the memory's kinds (JoinKinds), the kind: tags of a raw
	// fact or of every source fact of an observation (decision 0096 §2);
	// empty when unknown (the recall did not list the facts, or left some
	// out, or the path does not know), and on lines written before the
	// field. An empty one is counted as unknown, never as a kind.
	Kinds string `json:"kinds,omitempty"`
}

// UnknownKind names the shows and retirements whose memory's kinds were
// not recorded; it is never a kind (ValidKinds refuses it, and "other",
// what the metrics index keeps for kinds of another shape).
const UnknownKind = "unknown"

// reservedKind reports a word that is never a kind: UnknownKind, and
// other, the metrics index's value for anything not of the shape.
func reservedKind(k string) bool { return k == UnknownKind || k == "other" }

// kindRE is one kind word: short, lowercase, as the bank's kind labels.
var kindRE = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)

// JoinKinds is the Kinds of a memory whose tags hold kinds: each valid
// one once, sorted, joined by "+"; anything else (free text, UnknownKind)
// is left out; "" for none.
func JoinKinds(kinds []string) string {
	var ok []string
	for _, k := range kinds {
		if kindRE.MatchString(k) && !reservedKind(k) {
			ok = append(ok, k)
		}
	}
	slices.Sort(ok)
	return strings.Join(slices.Compact(ok), "+")
}

// ValidKinds reports whether s is a Kinds JoinKinds writes (not empty).
func ValidKinds(s string) bool {
	if s == "" {
		return false
	}
	parts := strings.Split(s, "+")
	for i, p := range parts {
		if !kindRE.MatchString(p) || reservedKind(p) || (i > 0 && parts[i-1] >= p) {
			return false
		}
	}
	return true
}

// SourceWords are the words of a memory's Source, in their sorted order:
// a conversation's facts (session), a note, a subagent's report, an
// import, and other for a source tag the binary does not write.
var SourceWords = []string{"import", "note", "other", "session", "subagent"}

// JoinSources is the Source of a memory whose facts have the source words
// given: each once, sorted, joined by "+"; "" for none.
func JoinSources(words []string) string {
	w := slices.Clone(words)
	slices.Sort(w)
	return strings.Join(slices.Compact(w), "+")
}

// ValidSource reports whether s is a Source JoinSources writes: words of
// SourceWords, each once, sorted, joined by "+" (not empty).
func ValidSource(s string) bool {
	if s == "" {
		return false
	}
	parts := strings.Split(s, "+")
	for i, p := range parts {
		if !slices.Contains(SourceWords, p) || (i > 0 && parts[i-1] >= p) {
			return false
		}
	}
	return true
}

// BriefingPagePrefix starts every briefing page's id (retain's
// BriefingModelPrefix): a page shown is credited like a memory, but it is
// no memory a verdict retires or a review lists.
const BriefingPagePrefix = "backsight-brief-"

// PageRef is how a briefing page is shown and named: Resolve takes it for
// the one page shown in the session, as a short id for a memory.
const PageRef = "page"

// IsBriefingPage reports whether id is a briefing page's.
func IsBriefingPage(id string) bool { return strings.HasPrefix(id, BriefingPagePrefix) }

// Settled is the outcome a settle gave one show: credit, confident_miss,
// shown or unknown. Key names the show (session, turn, call, id). An
// import event's items are Settled too, shown or credit, with the show's
// rank. Path is the show's path for a memory_store reply's (PathStore),
// which the ledger counts only credited; empty for every other path.
type Settled struct {
	Key     string    `json:"key"`
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome"`
	Rank    int       `json:"rank,omitempty"`
	Path    string    `json:"path,omitempty"`
}

// Event is one journal line. Kind is turn, shows, credit, stop, settle,
// forget, retire, hide, unhide, recall (KindRecall) or import
// (KindImport); each kind fills the fields it needs. Journals written
// before `memory stale` became a pure listing also hold "stale" lines
// (the ids it listed): read like any kind, never folded.
// Note is the correction note a retire or hide comes with (its id, never
// its text); on a store shows line, the note that store queued. Source is where an import event's shows were found
// (telemetry, transcripts).
type Event struct {
	Schema  int       `json:"schema"`
	Seq     int64     `json:"seq"`
	TS      time.Time `json:"ts"`
	Kind    string    `json:"kind"`
	Session string    `json:"session,omitempty"`
	Turn    string    `json:"turn,omitempty"`
	Agent   string    `json:"agent,omitempty"`
	Project string    `json:"project,omitempty"`
	Binary  string    `json:"binary_version,omitempty"`
	V       string    `json:"v,omitempty"`
	// Client: the coding tool (harnessid ids) the line comes from. Lines
	// written before the field have none and read as Claude Code (decodeLine).
	Client    string             `json:"client,omitempty"`
	N         int                `json:"n,omitempty"`
	Machine   bool               `json:"machine,omitempty"`
	Path      string             `json:"path,omitempty"`
	Call      string             `json:"call,omitempty"`
	Items     []Item             `json:"items,omitempty"`
	IDs       []string           `json:"ids,omitempty"`
	Verdict   string             `json:"verdict,omitempty"`
	Outcome   string             `json:"outcome,omitempty"`
	StopCheck string             `json:"stop_check,omitempty"`
	Flags     []string           `json:"flags,omitempty"`
	Settled   []Settled          `json:"settled,omitempty"`
	Params    map[string]float64 `json:"params,omitempty"`
	Note      string             `json:"note,omitempty"`
	Source    string             `json:"source,omitempty"`
	// MemoryProject: on a retire or hide, the project of the memory
	// retired (Project is the session's); empty on lines written before
	// the field.
	MemoryProject string `json:"memory_project,omitempty"`
	// Of: on a retire, the observation the agent reported, when the fact
	// was retired as one of its sources: the observation is the slot of
	// feedback.max_retirements (issue 317). Empty: the fact itself.
	Of string `json:"of,omitempty"`
	// Kinds: on a retire, hide or forget, the kinds of the memories it
	// names (JoinKinds), when the writer read them (decision 0096 §2:
	// the retirement record keeps the memory's kind); empty when unknown.
	Kinds string `json:"kinds,omitempty"`
	// NoteKind: on a store shows line, the kind of the note the store
	// queued (Note is its id), for the Updated line of a memory_credit
	// outdated on the memory it showed (decision 0096 §5).
	NoteKind string `json:"note_kind,omitempty"`
	// Moved and Skipped: on a shows line of a recall, the hits the date
	// tie-break moved among those it returned and the hits the kind rule
	// left out (decision 0096 §3, recall.date_tiebreak and
	// recall.prompt_skip_kinds); 0, left out, when the rule did nothing.
	Moved   int `json:"moved,omitempty"`
	Skipped int `json:"skipped,omitempty"`
	// Arm, InForce and Rules: on a briefing line (KindBriefing, decision
	// 0100 §2), the A/B arm the session drew ("" with the A/B off), and
	// for a page whether its In force survived the size cut (InForce*)
	// and how many of its rules it kept. Source is the briefing's source.
	Arm     string `json:"arm,omitempty"`
	InForce string `json:"in_force,omitempty"`
	Rules   int    `json:"rules,omitempty"`
	// Briefed: on a settle line, the sessions whose briefing outcome that
	// settle reported (decision 0100 §2), each reported once.
	Briefed []string `json:"briefed,omitempty"`
}

// CrossProject reports a retire or hide of a memory of another project
// than the session's.
func (e Event) CrossProject() bool {
	return (e.Kind == KindRetire || e.Kind == KindHide) && e.MemoryProject != "" && e.MemoryProject != e.Project
}

// Kinds of the events that retire a memory shown in a session (a raw fact
// invalidated, an observation hidden): each counts toward the session's
// feedback.max_retirements. Unhide undoes a retire or a hide.
const (
	KindRetire = "retire"
	KindHide   = "hide"
	KindUnhide = "unhide"
)

// KindRecall: what a memory_search returned, with each hit's boost and
// rank without it, and whether the boost changed the set or the order
// (FlagSetChanged, FlagOrderChanged). An audit: neither settled nor
// folded; the hook journals the same hits as shows. Path prompt with
// FlagBelowFloor: the best candidates a prompt recall's score floor cut,
// ids and scores only (issue 401); never shown, so never shows.
const (
	KindRecall       = "recall"
	FlagSetChanged   = "set_changed"
	FlagOrderChanged = "order_changed"
	FlagBelowFloor   = "below_floor"
)

// Common fields Append puts on every event that leaves them empty.
type Common struct {
	Session, Project, Binary, V string
	// Client is the coding tool the events come from (harnessid ids); empty
	// is Claude Code.
	Client string
}

// seq numbers the lines of this process: (session, seq) is unique even when
// several processes write the same journal.
var seq atomic.Int64

// Journal appends events to <dir>/journal-YYYY-MM.jsonl, the UTC month of
// each event's ts.
type Journal struct {
	dir    string
	common Common
	now    func() time.Time
}

func NewJournal(dir string, c Common) *Journal {
	return &Journal{dir: dir, common: c, now: time.Now}
}

func (j *Journal) file(t time.Time) string { return filepath.Join(j.dir, MonthFile(t)) }

// MonthFile is the base name of the journal file of t's UTC month.
func MonthFile(t time.Time) string { return "journal-" + t.UTC().Format("2006-01") + ".jsonl" }

// Append writes e as one line of its ts's month file, after setting its
// schema, its seq, its ts (now, unless set) and the common fields it
// leaves empty. Events the ledger folds as they come go through
// AppendFolded. Callers fail open on its error: a lost event never fails a
// hook or a recall.
func (j *Journal) Append(e Event) error {
	e.Schema, e.Seq = Schema, seq.Add(1)
	if e.TS.IsZero() {
		e.TS = j.now().UTC()
	}
	fill := func(field *string, v string) {
		if *field == "" {
			*field = v
		}
	}
	fill(&e.Session, j.common.Session)
	fill(&e.Project, j.common.Project)
	fill(&e.Binary, j.common.Binary)
	fill(&e.V, j.common.V)
	fill(&e.Client, harnessid.Or(j.common.Client))
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := fsutil.MkdirPrivate(j.dir); err != nil {
		return err
	}
	f, err := os.OpenFile(j.file(e.TS), os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	// A crash mid-write leaves a line without its newline: start a line of
	// our own, so only the torn one is lost. Racing another writer, this
	// can add an empty line, which readers ignore.
	if fi, err := f.Stat(); err == nil && fi.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, fi.Size()-1); err == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	// One write of the whole line: O_APPEND keeps lines from several
	// processes whole on local filesystems.
	_, werr := f.Write(append(line, '\n'))
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

// Position is where the current month's journal ends: ReadFrom(file, offset)
// later returns what was appended since.
func (j *Journal) Position() (file string, offset int64) {
	file = j.file(j.now())
	if fi, err := os.Stat(file); err == nil {
		offset = fi.Size()
	}
	return file, offset
}

// Read returns the events of every month file (monthNames) from from's
// month on, in file order. Lines that do not parse or carry another schema
// are skipped and counted, empty lines ignored; a missing dir is no
// events.
func Read(dir string, from time.Time) (events []Event, skipped int, err error) {
	files, err := monthNames(dir)
	if err != nil {
		return nil, 0, err
	}
	first := MonthFile(from)
	for _, name := range files {
		if name < first {
			continue
		}
		ev, sk, err := ReadFrom(filepath.Join(dir, name), 0)
		events, skipped = append(events, ev...), skipped+sk
		if err != nil {
			return events, skipped, err
		}
	}
	return events, skipped, nil
}

// MonthFiles returns the base names of the month journal files in dir
// (journal-YYYY-MM.jsonl, and nothing else), oldest month first; a missing
// dir is none.
func MonthFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && monthFileName.MatchString(e.Name()) {
			files = append(files, e.Name())
		}
	}
	slices.Sort(files) // journal-YYYY-MM sorts by month
	return files, nil
}

var monthFileName = regexp.MustCompile(`^journal-[0-9]{4}-[0-9]{2}\.jsonl$`)

// monthNames is the base names in dir that a month file has
// (MonthFiles's pattern), oldest month first, whatever they are: a
// directory or another entry that cannot be read is listed, for its read
// to fail as it did. A stray name, journal-old.jsonl say, is not.
func monthNames(dir string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "journal-*.jsonl"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, p := range paths {
		if name := filepath.Base(p); monthFileName.MatchString(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names) // journal-YYYY-MM sorts by month
	return names, nil
}

// ReadComplete returns the events of file from byte offset up to and
// including its last newline, and end, the offset just after it (offset
// when no complete line follows): a last line without its newline is a
// write in progress, left for the next read from end. Complete lines that
// do not parse or carry another schema are skipped and counted, empty ones
// ignored; a missing file is no events and end = offset.
func ReadComplete(file string, offset int64) (events []Event, end int64, skipped int, err error) {
	f, err := fsutil.OpenShared(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, offset, 0, nil
	}
	if err != nil {
		return nil, offset, 0, err
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, 0, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, offset, 0, err
	}
	cut := bytes.LastIndexByte(data, '\n') + 1
	for _, line := range bytes.SplitAfter(data[:cut], []byte{'\n'}) {
		if e, ok, empty := decodeLine(line); !empty {
			if ok {
				events = append(events, e)
			} else {
				skipped++
			}
		}
	}
	return events, offset + int64(cut), skipped, nil
}

// ReadAll returns the events of every month file of dir (MonthFiles order)
// read from 0 through ReadComplete, and ends: each file's base name to
// where its complete lines end, the cursor to resume that file from.
func ReadAll(dir string) (events []Event, ends map[string]int64, skipped int, err error) {
	files, err := MonthFiles(dir)
	if err != nil {
		return nil, nil, 0, err
	}
	ends = make(map[string]int64, len(files))
	for _, name := range files {
		ev, end, sk, err := ReadComplete(filepath.Join(dir, name), 0)
		events, skipped = append(events, ev...), skipped+sk
		if err != nil {
			return events, ends, skipped, err
		}
		ends[name] = end
	}
	return events, ends, skipped, nil
}

// decodeLine decodes one journal line: empty when it holds only space, ok
// when it parses with this binary's schema.
func decodeLine(line []byte) (e Event, ok, empty bool) {
	if len(bytes.TrimSpace(line)) == 0 {
		return e, false, true
	}
	if decodedLine != nil {
		decodedLine()
	}
	if json.Unmarshal(line, &e) != nil || e.Schema != Schema {
		return Event{}, false, false
	}
	e.Client = harnessid.Or(e.Client)
	return e, true, false
}

// decodedLine, when set (tests), runs for each line ReadFrom and ReadComplete decode.
var decodedLine func()

// ReadFrom returns the events of file from byte offset on; a missing file is
// no events.
func ReadFrom(file string, offset int64) (events []Event, skipped int, err error) {
	f, err := os.Open(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, 0, err
	}
	r := bufio.NewReader(f)
	for {
		line, rerr := r.ReadBytes('\n')
		if e, ok, empty := decodeLine(line); !empty {
			if ok {
				events = append(events, e)
			} else {
				skipped++
			}
		}
		if errors.Is(rerr, io.EOF) {
			return events, skipped, nil
		}
		if rerr != nil {
			return events, skipped, rerr
		}
	}
}

// ReadSince returns the events of file from byte offset on, then those of
// the later month files (monthNames) beside it: a turn that began before a
// month's end goes on in the next file.
func ReadSince(file string, offset int64) (events []Event, skipped int, err error) {
	if file == "" {
		return nil, 0, errors.New("no journal position")
	}
	if events, skipped, err = ReadFrom(file, offset); err != nil {
		return events, skipped, err
	}
	dir := filepath.Dir(file)
	files, err := monthNames(dir)
	if err != nil {
		return events, skipped, err
	}
	for _, name := range files {
		if name <= filepath.Base(file) {
			continue
		}
		ev, sk, err := ReadFrom(filepath.Join(dir, name), 0)
		events, skipped = append(events, ev...), skipped+sk
		if err != nil {
			return events, skipped, err
		}
	}
	return events, skipped, nil
}

// foldedLockWait: how long AppendFolded waits for a settle to release the
// ledger lock (a settle reads and writes local files only). A variable so
// tests can shrink it.
var foldedLockWait = 2 * time.Second

// AppendFolded appends an event the ledger folds as it comes (forget,
// retire, hide, unhide, import) under the ledger lock, stamped at its ts
// (now, unless set) or just after ledger.json's watermark when that is
// later. The ledger database's fold needs neither: its cursors read
// every line once. Both are kept for ledger.json's readers: the fallback
// reader applies only what is newer than the watermark, so it sees the
// event at once, and an older binary's settle (a rollback), which reads
// the journal and moves the watermark under this lock, either reads the
// event or finds it stamped after it. When the lock stays held, the
// event is journaled all the same (the journal counts a session's
// retirements) and the lock's error returned, for the caller to log.
func (j *Journal) AppendFolded(e Event) error {
	release, lerr := lockLedgerWait(j.dir, foldedLockWait)
	if lerr == nil {
		defer release()
	}
	if e.TS.IsZero() {
		e.TS = j.now().UTC()
	}
	if l, err := LoadLedger(j.dir); err == nil && !e.TS.After(l.Watermark) {
		e.TS = l.Watermark.Add(time.Nanosecond)
	}
	if err := j.Append(e); err != nil {
		return err
	}
	return lerr
}
