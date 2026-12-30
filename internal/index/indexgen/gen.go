// Package indexgen writes synthetic state directories (telemetry, journal
// and ledger files, as the producers write them) for the tests and
// benchmarks of the metrics index, its views and the dashboard on a
// history of some size. Test support only: it
// takes a testing.TB and fails the test on any error. It must not import
// internal/index, whose own tests import it.
package indexgen

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/paths"
)

// Spec sizes a synthetic state directory: Months of files holding
// TelemetryPerYear and JournalPerYear lines a year, and a ledger of
// Memories ids. Collection adds the local collection's month files
// (internal/metricsfile's families) over the same months, as a daily
// jobs maintain writes them. OtherPCs, when above 0, adds the
// metrics/machines.json of that many other PCs (WriteMachines).
type Spec struct {
	Months           int
	TelemetryPerYear int
	JournalPerYear   int
	Memories         int
	Seed             uint64
	Collection       bool
	OtherPCs         int
	// Codex, when set, gives one session in codexEvery to Codex: its
	// telemetry and journal lines carry client codex (the others, as every
	// line before, Claude Code's). The random draws are the same either way,
	// so the history is otherwise unchanged.
	Codex bool
	// Vibe, when set, gives one session in four to Mistral Vibe, on the
	// numbers Codex's never are (2 mod 4 against 0 mod 4), so the two sets
	// are disjoint: its telemetry and journal lines carry client vibe. The
	// random draws are the same either way, so the history is otherwise
	// unchanged.
	Vibe bool
}

// codexEvery: with Spec.Codex, the sessions whose number is a multiple of
// it are Codex's.
const codexEvery = 4

// clientOf sets m's client from its session number n.
func (x *gen) clientOf(m map[string]any, n int) {
	if x.g.Codex && n%codexEvery == 0 {
		m["client"] = "codex"
	}
	if x.g.Vibe && n%codexEvery == 2 {
		m["client"] = "vibe"
	}
}

// Budget is the volume the index's benchmarks measure on: 13 months,
// above a year of the author's PC (the journal is about 4 % of the
// telemetry there; 30 k lines a year is more).
var Budget = Spec{Months: 13, TelemetryPerYear: 400_000, JournalPerYear: 30_000, Memories: 5_000, Seed: 1, Collection: true}

// Now is the fixed "now" of the generated state.
var Now = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

// End is when the generated lines end: 20 minutes before Now, so a
// 15-minute catch-up appends lines after them.
func End() time.Time { return Now.Add(-20 * time.Minute) }

// PromptReasons are the prompt reasons the lines carry: the index's closed
// set (internal/index holds the same list; its tests check the two agree).
var PromptReasons = []string{"machine", "too_short", "same_topic", "gap", "budget", "topic_shift", "breaker", "maintenance", "first", "pointer"}

// FailureKinds are the hook failure kinds the lines carry: the index's
// closed set (internal/index holds the same list; its tests check the two
// agree).
var FailureKinds = []string{"panic", "fatal", "timeout", "killed", "exit", "invalid_output", "input_too_large", "spawn"}

// telKindMix is the share, in percent, of each telemetry kind, as on the
// author's PC: the frequent kinds first.
var telKindMix = []struct {
	kind string
	pct  int
}{
	{"prompt", 30}, {"tool", 22}, {"tool_use", 14}, {"outcome", 8}, {"reply", 8},
	{"credit_check", 5}, {"retain", 4}, {"job", 4}, {"gate", 2}, {"briefing", 1}, {"credit", 1}, {"attribution", 1},
}

// MemID is the id of the i-th generated memory.
// (A UUID shape; the zero group is formatted so no literal reads as a
// record number.)
func MemID(i int) string { return fmt.Sprintf("0b4c%04x-%04d-4000-8000-%012d", i, 0, i) }

// gen writes the lines of one Spec.
type gen struct {
	rng *rand.Rand
	g   Spec
}

// sessionsPerDay is how many sessions a generated day holds, as on the
// author's PC (10 to 20): a day's journal lines then fall on few (session,
// turn) pairs, each with its shows, credit and stop together.
const sessionsPerDay = 15

// session is the id of the n-th session of ts's UTC day: a session lives
// within one day, as real ones do, so a (session, turn) pair never spans
// the year (the turns are numbered per session).
func session(ts time.Time, n int) string {
	return fmt.Sprintf("sess-%s-%03d", ts.UTC().Format("20060102"), n)
}

func (x *gen) mem() string { return MemID(x.rng.IntN(x.g.Memories)) }

func (x *gen) telLine(ts time.Time) map[string]any {
	n := x.rng.IntN(100)
	kind := telKindMix[0].kind
	for _, k := range telKindMix {
		if n < k.pct {
			kind = k.kind
			break
		}
		n -= k.pct
	}
	sn := x.rng.IntN(sessionsPerDay)
	m := map[string]any{"event": kind, "ts": ts.Format(time.RFC3339Nano), "session": session(ts, sn), "project": fmt.Sprintf("proj-%d", x.rng.IntN(8)), "binary_version": "v0.1.17"}
	x.clientOf(m, sn)
	switch kind {
	case "prompt":
		m["decision"] = []string{"recall", "skip"}[x.rng.IntN(2)]
		m["reason"] = PromptReasons[x.rng.IntN(len(PromptReasons))]
		m["plen"], m["above"], m["injected"], m["ms"], m["top"] = x.rng.IntN(500), x.rng.IntN(8), x.rng.IntN(5), x.rng.IntN(900), x.rng.Float64()
		m["ids"] = []string{x.mem(), x.mem(), x.mem()}
		m["lang"] = "en"
		m["n"] = x.rng.IntN(40)
		m["scopes"] = map[string]any{"project": map[string]any{"ok": true, "ms": 40, "raw": 6}, "global": map[string]any{"ok": true, "ms": 55, "raw": 9}}
	case "tool":
		m["name"], m["ms"], m["hits"], m["ok"] = "memory_search", x.rng.IntN(900), x.rng.IntN(10), true
	case "tool_use":
		m["name"], m["ids"], m["subagent"], m["n"] = "Edit", x.rng.IntN(3), false, x.rng.IntN(40)
		m["memory_ids"] = []string{x.mem()}
	case "outcome":
		m["ids"], m["searched"], m["credited"], m["n"] = []string{x.mem(), x.mem()}, true, "exact", x.rng.IntN(40)
	case "reply":
		m["credit"], m["searched"], m["n"] = "free", false, x.rng.IntN(40)
	case "credit_check":
		m["outcome"], m["shown"] = "declared", x.rng.IntN(6)
	case "retain":
		// As on the author's PC: about 4.5 subagent notes logged queued
		// (each its own document) for each send of a conversation, which
		// now and then waits for a retry.
		sid := m["session"].(string)
		if x.rng.IntN(11) < 9 {
			m["document"], m["items"], m["status"] = fmt.Sprintf("subagent:%s:agent-%08x", sid, x.rng.Uint32()), 1, "queued"
			break
		}
		status := "ok"
		if x.rng.IntN(40) == 0 {
			status = "retry"
		}
		m["document"], m["items"], m["status"], m["ms"] = "conversation:"+sid, x.rng.IntN(9), status, x.rng.IntN(3000)
	case "job":
		m["name"], m["status"], m["ms"] = "tick", "done", x.rng.IntN(5000)
	case "gate":
		m["decision"], m["reason"], m["n"] = "allow", "searched", x.rng.IntN(40)
	case "briefing":
		m["ids"], m["chars"], m["source"] = []string{x.mem(), x.mem()}, 900, "observations"
	case "credit":
		m["verdict"], m["ids_n"], m["ok"] = "used", 2, true
	case "attribution":
		m["turn"], m["source"] = fmt.Sprintf("turn-%d", x.rng.IntN(40)), "cwd"
	}
	return m
}

func (x *gen) journalLine(ts time.Time, seq int) map[string]any {
	sn := x.rng.IntN(sessionsPerDay)
	m := map[string]any{"schema": 1, "seq": seq, "ts": ts.Format(time.RFC3339Nano),
		"session": session(ts, sn), "turn": fmt.Sprintf("turn-%d", x.rng.IntN(40)), "project": "proj-1"}
	x.clientOf(m, sn)
	switch n := x.rng.IntN(10); {
	case n < 6:
		m["kind"], m["path"] = "shows", "prompt"
		m["items"] = []map[string]any{{"id": x.mem(), "rank": 1, "reranker": x.rng.Float64()}, {"id": x.mem(), "rank": 2, "reranker": x.rng.Float64()}, {"id": x.mem(), "rank": 3, "reranker": x.rng.Float64()}}
	case n < 8:
		m["kind"], m["ids"], m["verdict"] = "credit", []string{x.mem()}, "used"
	case n < 9:
		m["kind"], m["n"] = "turn", x.rng.IntN(40)
	default:
		m["kind"], m["outcome"], m["stop_check"] = "stop", "declared", "ok"
	}
	return m
}

// monthSpan is the months of g, oldest first, as [start, end) pairs, the
// last one cut at end.
func monthSpan(g Spec, end time.Time) [][2]time.Time {
	first := time.Date(end.Year(), end.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -(g.Months - 1), 0)
	var out [][2]time.Time
	for i := 0; i < g.Months; i++ {
		s := first.AddDate(0, i, 0)
		e := s.AddDate(0, 1, 0)
		if e.After(end) {
			e = end
		}
		out = append(out, [2]time.Time{s, e})
	}
	return out
}

// Generate fills stateDir with Months of telemetry and journal files, and
// the ledger.json of s.Memories memories. The last line is before End().
func Generate(t testing.TB, stateDir string, s Spec) {
	t.Helper()
	d := paths.Dirs{State: stateDir}
	x := &gen{rng: rand.New(rand.NewPCG(s.Seed, s.Seed)), g: s}
	end := End()
	for _, dir := range []string{d.TelemetryDir(), d.FeedbackDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	seq := 0
	for _, sp := range monthSpan(s, end) {
		nT, nJ := s.TelemetryPerYear/12, s.JournalPerYear/12
		for _, f := range []struct {
			path string
			n    int
			line func(ts time.Time) map[string]any
		}{
			{filepath.Join(d.TelemetryDir(), "events-"+sp[0].Format("2006-01")+".jsonl"), nT, x.telLine},
			{filepath.Join(d.FeedbackDir(), "journal-"+sp[0].Format("2006-01")+".jsonl"), nJ, func(ts time.Time) map[string]any { seq++; return x.journalLine(ts, seq) }},
		} {
			fh, err := os.Create(f.path)
			if err != nil {
				t.Fatal(err)
			}
			w := bufio.NewWriterSize(fh, 1<<20)
			enc := json.NewEncoder(w)
			step := sp[1].Sub(sp[0]) / time.Duration(f.n+1)
			for i := 0; i < f.n; i++ {
				if err := enc.Encode(f.line(sp[0].Add(step * time.Duration(i+1)))); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			if err := fh.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if s.Collection {
		writeCollection(t, d, s, end)
	}
	if s.OtherPCs > 0 {
		WriteMachines(t, d.MetricsDir(), s)
	}
	mems := map[string]any{}
	for i := 0; i < s.Memories; i++ {
		mems[MemID(i)] = map[string]any{"shown": 1 + i%20, "credits": float64(i%7) / 2, "credits_at": end.Format(time.RFC3339), "last_shown": end.Format(time.RFC3339)}
	}
	raw, err := json.Marshal(map[string]any{"schema": 1, "memories": mems})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.FeedbackDir(), "ledger.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// AppendRecent appends nTel telemetry and nJ journal lines timed within
// the last 15 minutes before Now, to the newest month files; round varies
// the lines of successive calls.
func AppendRecent(t testing.TB, stateDir string, s Spec, nTel, nJ, round int) {
	t.Helper()
	d := paths.Dirs{State: stateDir}
	x := &gen{rng: rand.New(rand.NewPCG(s.Seed+1+uint64(round), s.Seed)), g: s}
	month := Now.Format("2006-01")
	for _, f := range []struct {
		path string
		n    int
		line func(ts time.Time, i int) map[string]any
	}{
		{filepath.Join(d.TelemetryDir(), "events-"+month+".jsonl"), nTel, func(ts time.Time, _ int) map[string]any { return x.telLine(ts) }},
		{filepath.Join(d.FeedbackDir(), "journal-"+month+".jsonl"), nJ, func(ts time.Time, i int) map[string]any { return x.journalLine(ts, 1_000_000+round*1000+i) }},
	} {
		fh, err := os.OpenFile(f.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		enc := json.NewEncoder(fh)
		for i := 0; i < f.n; i++ {
			if err := enc.Encode(f.line(Now.Add(-15*time.Minute+time.Duration(i)*time.Second), i)); err != nil {
				t.Fatal(err)
			}
		}
		if err := fh.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// appendLines appends lines, one JSON object each, to path (created when
// missing).
func appendLines(t testing.TB, path string, lines []map[string]any) {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(fh)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			t.Fatal(err)
		}
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
}

// appendBig is the sequence number the journal lines of the helpers below
// start from: above every generated line's.
const appendBig = 2_000_000

// AppendLongSession appends one main-agent session of the given number of
// turns, the day before End(), a turn every 30 seconds, and returns its id.
// Each turn has its prompt (telemetry) and its turn, shows, credit and
// stop (journal), so the session page has a rail as long as turns. Its
// prompts carry v0.1.18, one above the generated lines' version, so its
// day holds release markers; the memories it shows get memory-docs lines
// naming it as their document.
func AppendLongSession(t testing.TB, stateDir string, turns int) string {
	t.Helper()
	d := paths.Dirs{State: stateDir}
	day := time.Date(End().Year(), End().Month(), End().Day(), 8, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	sid := session(day, 900)
	var tel, jr []map[string]any
	for i := 0; i < turns; i++ {
		ts := day.Add(time.Duration(i) * 30 * time.Second)
		turn := fmt.Sprintf("long-turn-%04d", i)
		stamp := ts.Format(time.RFC3339Nano)
		ids := []string{MemID(i % 500), MemID((i + 1) % 500), MemID((i + 2) % 500)}
		tel = append(tel, map[string]any{"event": "prompt", "ts": stamp, "session": sid, "project": "proj-1", "binary_version": "v0.1.18",
			"decision": "recall", "reason": "gap", "plen": 120, "above": 3, "injected": 3, "ms": 80, "top": 0.8, "ids": ids, "lang": "en", "n": i})
		seq := appendBig + i*4
		base := map[string]any{"schema": 1, "ts": stamp, "session": sid, "turn": turn, "project": "proj-1"}
		line := func(n int, kind string, extra map[string]any) {
			m := map[string]any{"seq": seq + n, "kind": kind}
			for k, v := range base {
				m[k] = v
			}
			for k, v := range extra {
				m[k] = v
			}
			jr = append(jr, m)
		}
		line(0, "turn", map[string]any{"n": i})
		line(1, "shows", map[string]any{"path": "prompt", "items": []map[string]any{
			{"id": ids[0], "rank": 1, "reranker": 0.9}, {"id": ids[1], "rank": 2, "reranker": 0.7}, {"id": ids[2], "rank": 3, "reranker": 0.5}}})
		line(2, "credit", map[string]any{"ids": ids[:1], "verdict": "used"})
		line(3, "stop", map[string]any{"outcome": "declared", "stop_check": "ok"})
	}
	appendLines(t, filepath.Join(d.TelemetryDir(), "events-"+day.Format("2006-01")+".jsonl"), tel)
	appendLines(t, filepath.Join(d.FeedbackDir(), "journal-"+day.Format("2006-01")+".jsonl"), jr)
	// The memories it shows come from its own document, so the Helped most
	// and Memory pages have a session to name.
	var docs []string
	for i := 0; i < min(turns+2, 500); i++ {
		docs = append(docs, MemID(i))
	}
	appendMemoryDocs(t, d, docs, sid, day, "world", 0)
	return sid
}

// longSessionID is the id AppendLongSession gives its session.
func longSessionID() string {
	return session(time.Date(End().Year(), End().Month(), End().Day(), 8, 0, 0, 0, time.UTC).AddDate(0, 0, -1), 900)
}

// appendMemoryDocs appends one memory-docs line a memory, as the daily
// listing writes them (later lines win): the memories made from the
// session sid on its day. Written after every generated line, in the
// month of End().
func appendMemoryDocs(t testing.TB, d paths.Dirs, memories []string, sid string, day time.Time, factType string, round int) {
	t.Helper()
	if err := os.MkdirAll(d.MetricsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	w := &collWriter{t: t, dir: d.MetricsDir(), files: map[string]*os.File{}, bufs: map[string]*bufio.Writer{}}
	defer w.close()
	base := End().Add(-time.Minute + time.Duration(round)*time.Second)
	for i, id := range memories {
		w.line(familyMemoryDocs, "memory", base.Add(time.Duration(i)*time.Millisecond), map[string]any{"memory": id, "outcome": "found",
			"created_day": day.Format(time.DateOnly), "doc_kind": "session", "document": "conversation:" + sid, "session": sid, "fact_type": factType})
	}
}

// AppendHotMemory appends the given number of shows of one memory (the
// first of the ledger), spread over the 85 days before End(), one session
// and turn each, and returns the memory's id. A memory-docs line makes the
// long session's document its origin.
func AppendHotMemory(t testing.TB, stateDir string, shows int) string {
	t.Helper()
	d := paths.Dirs{State: stateDir}
	id := MemID(0)
	step := 85 * 24 * time.Hour / time.Duration(max(shows, 1))
	byMonth := map[string][]map[string]any{}
	for i := 0; i < shows; i++ {
		ts := End().Add(-time.Duration(i) * step)
		m := map[string]any{"schema": 1, "seq": appendBig + 1_000_000 + i, "ts": ts.Format(time.RFC3339Nano),
			"session": session(ts, 800+i%5), "turn": fmt.Sprintf("hot-turn-%04d", i), "project": "proj-1",
			"kind": "shows", "path": "prompt", "items": []map[string]any{{"id": id, "rank": 1 + i%3, "reranker": 0.5}}}
		byMonth[ts.Format("2006-01")] = append(byMonth[ts.Format("2006-01")], m)
	}
	for month, lines := range byMonth {
		appendLines(t, filepath.Join(d.FeedbackDir(), "journal-"+month+".jsonl"), lines)
	}
	// Made from the long session's document, whether or not that session is
	// appended: the Memory page then names where it came from.
	appendMemoryDocs(t, d, []string{id}, longSessionID(), End().AddDate(0, 0, -1), "experience", 1)
	return id
}
