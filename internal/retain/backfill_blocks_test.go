package retain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/transcript"
)

func raw(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func TestNotesFromRecords(t *testing.T) {
	ts := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	recs := []transcript.Record{{UUID: "a1", Timestamp: ts, Tools: []transcript.ToolUse{
		{ID: "t1", Name: "mcp__hindsight__hindsight_ingest_document", Input: map[string]json.RawMessage{
			"title": raw("Décision : sauvegarde de ~/.claude"), "content": raw("Le repo claude-config est privé."), "tags": raw([]string{"project:dotfiles"})}},
		{ID: "t2", Name: "mcp__plugin_backsight_memory__memory_store", Input: map[string]json.RawMessage{
			"kind": raw("pitfall"), "text": raw("Use key " + "sk-" + "ant-" + strings.Repeat("Ab3dE5gH9k", 3))}},
		{ID: "t3", Name: "Bash", Input: map[string]json.RawMessage{"command": raw("ls")}},
		{ID: "t4", Name: "mcp__user-memory__memory_store", Input: map[string]json.RawMessage{"kind": raw("idea"), "text": raw("Unknown kind falls back.")}},
	}}}
	all := func(transcript.Record) (string, bool) { return "workspace", true }
	notes := NotesFromRecords("b", "s1", recs, nil, all)
	if len(notes) != 3 {
		t.Fatalf("%d notes: %+v", len(notes), notes)
	}
	a, b, c := notes[0], notes[1], notes[2]
	if a.Kind != "decision" || a.Project != "dotfiles" || !strings.HasPrefix(a.Content, "Décision : sauvegarde") || !a.CreatedAt.Equal(ts) {
		t.Errorf("ingest note %+v", a)
	}
	if b.Kind != "pitfall" || b.Project != "workspace" || !strings.Contains(b.Content, "[redacted:anthropic_key]") {
		t.Errorf("memory_store note %+v", b)
	}
	if c.Kind != "lesson" {
		t.Errorf("unknown kind: %+v", c)
	}
	// a replayed note names its session, as a live one does
	for _, n := range notes {
		if n.Session != "s1" || n.Item("m1").Metadata["session"] != "s1" {
			t.Errorf("session of %+v", n)
		}
	}
	again := NotesFromRecords("b", "s1", recs, nil, all)
	if again[0].DocumentID != a.DocumentID || again[0].OperationID != a.OperationID {
		t.Error("ids must be deterministic so a rerun collapses")
	}
	if other := NotesFromRecords("b", "s2", recs, nil, all); other[0].DocumentID == a.DocumentID {
		t.Error("the session must be part of the id")
	}
	if none := NotesFromRecords("b", "s1", recs, nil, func(transcript.Record) (string, bool) { return "", false }); len(none) != 0 {
		t.Errorf("records in an opted-out directory must give no note: %+v", none)
	}
}

func TestKindFromTitle(t *testing.T) {
	for title, want := range map[string]string{"Décision : x": "decision", "Correction : y": "correction", "État : z": "state",
		"Piège: w": "pitfall", "Convention: v": "convention", "decision: lowercase": "decision", "Pitfall: en": "pitfall",
		"State of things": "state", "Random title": "lesson"} {
		if got := kindFromTitle(title); got != want {
			t.Errorf("%q: %s", title, got)
		}
	}
}

func TestPricesAndCost(t *testing.T) {
	p := PricesFor("deepseek-flash", 0, 0, 0, "USD")
	// DeepSeek's peak prices (the conservative ones): the cap must never under-count.
	if !p.Known() || p.Input != 0.30 || p.Cached != 0.006 || p.Output != 1.20 {
		t.Fatalf("%+v", p)
	}
	// The retired name is still accepted by DeepSeek and billed the same.
	if old := PricesFor("DeepSeek-V4-Flash", 0, 0, 0, "USD"); old != p {
		t.Errorf("legacy name: %+v", old)
	}
	// 1M fresh input + 1M cached + 0.5M output + 0.5M thoughts.
	if got := p.Cost(2_000_000, 1_000_000, 500_000, 500_000); got < 1.5059 || got > 1.5061 {
		t.Errorf("cost %v", got)
	}
	if q := PricesFor("deepseek-v4-flash", 1, 0, 2, "EUR"); q.Input != 1 || q.Cached != 1 || q.Currency != "EUR" {
		t.Errorf("config must override the table, cached falling back to input: %+v", q)
	}
	if got := p.Cost(100, 500, 0, 0); got != 500*p.Cached/1e6 {
		t.Errorf("cached above input must not go negative: %v", got)
	}
	for model, want := range map[string]Prices{
		"gpt-6-luna":         {Input: 0.10, Cached: 0.01, Output: 0.50, Write: 0.125}, // setup's openai default
		"GPT-6.1-Terra":      {Input: 1, Cached: 0.05, Output: 5, Write: 1.25},
		"gpt-6.1-sol":        {Input: 2, Cached: 0.10, Output: 10, Write: 2.5},
		"gpt-6-astra":        {Input: 10, Cached: 1, Output: 50, Write: 12.5},
		"claude-haiku-5-5":   {Input: 0.10, Cached: 0.01, Output: 0.50, Write: 0.125},
		"Claude-Haiku-4-5":   {Input: 1, Cached: 0.10, Output: 5, Write: 1.25},
		"claude-sonnet-5-5":  {Input: 2, Cached: 0.10, Output: 10, Write: 2.5},
		"claude-opus-5-5":    {Input: 4, Cached: 0.20, Output: 20, Write: 5},
		"claude-fable-5-1":   {Input: 10, Cached: 0.25, Output: 50, Write: 12.5},
		"mistral-5-flash":    {Input: 0.21, Cached: 0.025, Output: 0.60}, // setup's mistral default; no cache-write surcharge
		"mistral-5-0-flash":  {Input: 0.21, Cached: 0.025, Output: 0.60},
		"mistral-5-nano":     {Input: 0.105, Cached: 0.0125, Output: 0.30},
		"mistral-5-0-nano":   {Input: 0.105, Cached: 0.0125, Output: 0.30},
		"mistral-small-2603": {Input: 0.15, Cached: 0.015, Output: 0.60},
	} {
		want.Currency = "USD"
		if got := PricesFor(model, 0, 0, 0, "USD"); got != want {
			t.Errorf("%s: got %+v, want %+v", model, got, want)
		}
	}
	// 1M fresh input (at the 0.125 write price) + 1M cached + 1M output on setup's anthropic default.
	if got := PricesFor("claude-haiku-5-5", 0, 0, 0, "USD").Cost(2_000_000, 1_000_000, 1_000_000, 0); got < 0.6349 || got > 0.6351 {
		t.Errorf("haiku 5.5 cost %v", got)
	}
	// 1M fresh input at the 0.125 write price + 1M output on setup's openai default.
	if got := PricesFor("gpt-6-luna", 0, 0, 0, "USD").Cost(1_000_000, 0, 1_000_000, 0); got < 0.6249 || got > 0.6251 {
		t.Errorf("gpt-6-luna cost %v", got)
	}
	// 1M fresh + 1M cached input, 0.5M output and 0.5M thinking tokens: thinking is billed as output.
	if got := PricesFor("mistral-5-flash", 0, 0, 0, "USD").Cost(2_000_000, 1_000_000, 500_000, 500_000); got < 0.8349 || got > 0.8351 {
		t.Errorf("mistral-5-flash cost %v", got)
	}
	if PricesFor("mistral-5-flash-latest", 0, 0, 0, "USD").Known() {
		t.Error("an alias backsight does not list got a price")
	}
	if PricesFor("some-local-model", 0, 0, 0, "USD").Known() {
		t.Error("an unknown model has no price")
	}
}

func TestEstimateSession(t *testing.T) {
	p := PricesFor("deepseek-v4-flash", 0, 0, 0, "USD")
	e := EstimateSession(60000, p)
	// 2 chunks × 3300 + 60000/3.5 + 100 facts × 1600 = 6600 + 17142 + 160000
	if e.InputTokens != 183742 || e.OutputTokens != 27561 || e.Duration != 2*time.Minute+50*time.Second ||
		e.Cost < 0.0881 || e.Cost > 0.0883 {
		t.Errorf("%+v", e)
	}
	if small := EstimateSession(0, p); small.InputTokens != 3300 {
		t.Errorf("an empty session still costs one prompt: %+v", small)
	}
	if sum := e.Add(e); sum.InputTokens != 2*e.InputTokens || sum.Chars != 120000 {
		t.Errorf("%+v", sum)
	}
}

func TestEstimateChunkBoundary(t *testing.T) {
	p := Prices{}
	if a, b := EstimateSession(30000, p), EstimateSession(30001, p); b.InputTokens-a.InputTokens < 3300 {
		t.Errorf("30001 characters is a second chunk: %d vs %d", a.InputTokens, b.InputTokens)
	}
}

// A memory_store project input wins over the session's project; an ingest
// note without a project tag takes the session's (M1 review).
func TestNoteProjectPrecedence(t *testing.T) {
	ts := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	recs := []transcript.Record{{UUID: "a1", Timestamp: ts, Tools: []transcript.ToolUse{
		{ID: "t1", Name: "mcp__plugin_backsight_memory__memory_store", Input: map[string]json.RawMessage{
			"kind": raw("convention"), "text": raw("Tabs in Makefiles."), "project": raw("infra")}},
		{ID: "t2", Name: "mcp__hindsight__hindsight_ingest_document", Input: map[string]json.RawMessage{
			"title": raw("Leçon : x"), "content": raw("y"), "tags": raw([]string{"kind:lesson"})}},
	}}}
	notes := NotesFromRecords("b", "s1", recs, nil, func(transcript.Record) (string, bool) { return "billing", true })
	if len(notes) != 2 || notes[0].Project != "infra" || notes[1].Project != "billing" {
		t.Errorf("%+v", notes)
	}
}

// A replayed save naming the transverse pool goes to the canonical alias, as
// a live one does; a real project is untouched; a save without project in a
// pool directory keeps its record's project, folded to the canonical alias
// (issue 33).
func TestReplayedTransverseNotesGetTheAlias(t *testing.T) {
	ts := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	store := func(id string, in map[string]any) transcript.ToolUse {
		m := map[string]json.RawMessage{"kind": raw("convention"), "text": raw("Rule " + id)}
		for k, v := range in {
			m[k] = raw(v)
		}
		return transcript.ToolUse{ID: id, Name: "mcp__plugin_backsight_memory__memory_store", Input: m}
	}
	recs := []transcript.Record{{UUID: "a1", Timestamp: ts, Tools: []transcript.ToolUse{
		store("keyword", map[string]any{"project": "transverse"}),
		store("alias", map[string]any{"project": "home"}),
		store("real", map[string]any{"project": "billing"}),
		store("none", nil),
		{ID: "ingest", Name: "mcp__hindsight__hindsight_ingest_document", Input: map[string]json.RawMessage{
			"title": raw("Leçon : x"), "content": raw("y"), "tags": raw([]string{"project:transverse"})}},
	}}}
	aliases := []string{".claude", "home"}
	notes := NotesFromRecords("b", "s1", recs, aliases, func(transcript.Record) (string, bool) { return "home", true })
	got := []string{}
	for _, n := range notes {
		got = append(got, n.Project)
	}
	if want := []string{".claude", ".claude", "billing", ".claude", ".claude"}; !slices.Equal(got, want) {
		t.Errorf("projects %v, want %v", got, want)
	}
	if tags := notes[0].Item("m").Tags; !slices.Contains(tags, "project:.claude") || slices.Contains(tags, "project:transverse") {
		t.Errorf("tags %v", tags)
	}
	// Outside a pool directory, a save without project takes its record's.
	notes = NotesFromRecords("b", "s1", recs, aliases, func(transcript.Record) (string, bool) { return "billing", true })
	if notes[3].Project != "billing" {
		t.Errorf("%+v", notes[3])
	}
}

// savesIn is a session whose only record, in project billing's directory,
// makes the saves.
func (e *env) savesIn(saves ...transcript.ToolUse) []transcript.Record {
	return []transcript.Record{{UUID: "a1", CWD: e.cwd, Timestamp: time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC), End: 1,
		Turns: []transcript.Turn{{Role: "action", Content: "store"}}, Tools: saves}}
}

func storeCall(id, project, text, answered string) transcript.ToolUse {
	tu := transcript.ToolUse{ID: id, Name: "mcp__plugin_backsight_memory__memory_store", Input: map[string]json.RawMessage{"kind": raw("lesson"), "text": raw(text)}, Error: answered}
	if project != "" {
		tu.Input["project"] = raw(project)
	}
	return tu
}

func contents(notes []Note) string {
	var out []string
	for _, n := range notes {
		out = append(out, n.Content)
	}
	return strings.Join(out, ",")
}

// A replay names no project kept out of memory, as memory_store would not:
// by its checkout's retain = false, or by an excluded parent. The
// session's own project and the pool are exempt.
func TestReplayedSavesNamingAKeptOutProjectAreLeft(t *testing.T) {
	e := newEnv(t)
	e.f.Attribution.Transverse = []string{".claude"}
	home := e.f.Resolver.Home()
	mk := func(p, toml string) string {
		t.Helper()
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if toml != "" {
			if err := os.WriteFile(filepath.Join(p, ".backsight.toml"), []byte(toml), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	e.f.Exclude = []string{filepath.Join(home, "clients"), filepath.Join(home, ".claude")}
	rec := Attributor{Dir: e.f.Dirs.AttributionDir()}
	launch := func(sid, project, dir string) {
		t.Helper()
		path, _ := rec.mainPaths(sid)
		mk(filepath.Dir(path), "")
		if err := os.WriteFile(path, raw(mainLedger{Launch: dir, Project: project}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	launch("o1", "optedout", mk(filepath.Join(home, "src", "optedout"), "retain = false\n"))
	launch("o2", "acme", mk(filepath.Join(home, "clients", "acme"), ""))
	launch("o3", "open", mk(filepath.Join(home, "src", "open"), ""))
	launch("o4", "billing", mk(filepath.Join(home, "clients", "billing"), "")) // a namesake of the session's own
	ingest := transcript.ToolUse{ID: "t8", Name: "mcp__hindsight__hindsight_ingest_document", Input: map[string]json.RawMessage{
		"title": raw("Lesson"), "content": raw("ingested"), "tags": raw([]string{"project:acme"})}}
	got := contents(e.f.Notes("s1", e.savesIn(
		storeCall("t1", "", "own", ""), storeCall("t2", "billing", "own by name", ""), storeCall("t3", TransverseKeyword, "pool", ""),
		storeCall("t4", "open", "open", ""), storeCall("t5", "elsewhere", "another machine's", ""),
		storeCall("t6", "optedout", "opted out", ""), storeCall("t7", "acme", "under clients", ""), ingest)))
	if want := "own,own by name,pool,open,another machine's"; got != want {
		t.Errorf("replayed %q, want %q", got, want)
	}
}

// A save backsight refused is never replayed. One that failed for another
// reason, or that the reference plugin could not send, is still the user's
// to import: nothing refused it.
func TestRefusedSavesAreNotReplayed(t *testing.T) {
	e := newEnv(t)
	ingest := transcript.ToolUse{ID: "t9", Name: "mcp__hindsight__hindsight_ingest_document", Error: RefusedEmpty,
		Input: map[string]json.RawMessage{"title": raw("Lesson"), "content": raw("ingested")}}
	recs := e.savesIn(storeCall("t1", "", "kept", ""), storeCall("t2", "", "refused", RefusedEmpty),
		storeCall("t3", "", "closed", "MCP error -32000: Connection closed"), storeCall("t4", "", "late", "MCP error -32001: Request timed out"),
		storeCall("t5", "", "no tool", "Error: No such tool available: mcp__plugin_backsight_memory__memory_store"), ingest)
	if got := contents(e.f.Notes("s1", recs)); got != "kept,closed,late,no tool,Lesson\ningested" {
		t.Errorf("replayed %q", got)
	}
}

// What past transcripts hold: these wordings are read back for as long as
// transcripts are kept. A test red here says a refusal was reworded: add
// its former wording to olderRefusals, and the new one below.
func TestRefusalsAreRecognisedByTheirWords(t *testing.T) {
	for _, answer := range []string{
		`kind "idea": one of convention, correction, decision`,
		"empty text",
		"project: one line, at most 64 characters, no control characters",
		"the text holds a secret (github_pat, high_entropy): remove it, secrets never go to memory",
		"nothing stored: the text has something that looks like a secret (github_token on line 2). Take the value out, whatever it is.",
		"memory is paused for this session (paused by the user): nothing stored",
		"not stored: a session is paused and this server cannot tell which session it belongs to (no current hook record); resume it, or store from the shell with backsight store",
		"not stored: this call names no session, so its session's pause and directory cannot be checked; store from the shell with backsight store",
		"this directory is excluded from memory (/src/secret/.backsight.toml sets retain = false): nothing stored",
		"a directory of this turn is excluded from memory (privacy.exclude_paths contains /src/secret): nothing stored",
		"project secret is excluded from memory (privacy.exclude_paths contains /src): nothing stored",
		"project billing is folded into ledger, kept out of memory on this PC (privacy.exclude_paths contains /src): nothing stored",
		`nothing stored: this directory belongs to the transverse pool, whose notes reach every project, so the note must name its project. Store it again with "project": "transverse" for a user-wide rule, else with "project": "<project>", the exact name of the project the fact belongs to`,
		`this directory belongs to the transverse pool, whose notes reach every project: add "project": "transverse" for a user-wide rule, or name the project the fact belongs to; nothing stored`,
		"The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file).",
	} {
		if !Refused(answer) {
			t.Errorf("not recognised: %s", answer)
		}
	}
	for _, answer := range []string{
		"", "MCP error -32000: Connection closed",
		"stored (lesson, project shop) note:1\nMost similar memories:\n- empty text",
		"queued (lesson, project shop) note:1\nwarning: memory is paused for this session (x): nothing stored",
		"components.write is off in config.toml: another integration writes to this bank; nothing stored",
		"the outbox is full",
		"stored (lesson, project shop) note:1\nMost similar memories:\n- The user doesn't want to proceed with this tool use.",
	} {
		if Refused(answer) {
			t.Errorf("taken for a refusal: %s", answer)
		}
	}
}
