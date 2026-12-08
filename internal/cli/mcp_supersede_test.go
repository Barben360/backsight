package cli

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
)

// Supersession (issue 392, decision 0096 §5): a stored fact that replaces
// a memory its store answer showed retires it through memory_credit
// outdated, whose answer is the Updated line; the correction keeps the
// old value; memory_read shows the link both ways, across a restore.

const (
	oldRunners = `{"id":"` + creditA + `","text":"CI runs on three self-hosted runners.","type":"world","tags":["project:proj","kind:state"],` +
		`"occurred_start":"2026-11-02T12:00:00Z","mentioned_at":"2026-11-03T12:00:00Z","scores":{"reranker":0.93}}`
	newRunners = `{"id":"` + creditB + `","text":"CI runs on GitHub-hosted runners since 2026-11-20.","type":"world","tags":["project:proj","kind:decision"],"scores":{"reranker":0.95}}`
	runnersFix = "CI was on three self-hosted runners until 2026-11-20; now it runs on GitHub-hosted runners."
)

// storeShowing stores text of kind in session S while the server's
// closest memory is hit (a recall answer item), and journals the answer
// as the PostToolUse hook does; it returns the answer and the note's id.
func storeShowing(t *testing.T, cs *mcp.ClientSession, kind, text, hit string) (string, string) {
	t.Helper()
	recallAnswer = "[" + hit + "]"
	args := map[string]any{"kind": kind, "text": text}
	out, isErr := call(t, cs, "memory_store", args)
	note := noteIDRE.FindString(out)
	if isErr || note == "" {
		t.Fatalf("store: %v\n%s", isErr, out)
	}
	fire(t, "post-tool-use", map[string]any{"session_id": "S", "prompt_id": "p-1", "tool_name": "mcp__plugin_backsight_memory__memory_store",
		"tool_input": args, "tool_response": []map[string]string{{"type": "text", "text": out}}})
	return out, note
}

// correctionDoc is the document note on the fake server.
func correctionDoc(t *testing.T, note string) hindsight.Document {
	t.Helper()
	cfg, sec, _ := loadServerConfig()
	cl, _ := hindsight.New(cfg.Server.URL, sec.APIKey, 5*time.Second)
	d, err := cl.GetDocument(context.Background(), cfg.Server.Bank, note)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The acceptance of issue 392 as decision 0096 §5 restates it: after a
// store whose answer showed the memory the fact replaces, and the
// agent's memory_credit outdated on it, a search for the subject returns
// the new memory and not the old one. The store answer offers no Updated
// line of its own (it would retire nothing); the credit's answer is the
// Updated line, with its undo.
func TestUpdatedRetiresTheReplacedMemorySoSearchFindsOnlyTheNewOne(t *testing.T) {
	cs, home := creditSession(t)
	fakeCurates = true
	memories[creditA] = oldRunners
	out, storeNote := storeShowing(t, cs, "decision", "CI moved from self-hosted runners to GitHub-hosted runners on 2026-11-20.", oldRunners)
	if strings.Contains(out, "Updated (") || strings.Contains(out, "🔄") {
		t.Errorf("the store answer offers an Updated line that retires nothing:\n%s", out)
	}
	for _, want := range []string{"memory_credit", "verdict outdated", `"was <old value> until <date>; now <new value>"`, "evidence can be left out",
		"\n> 🧠💾 **Saved (proj · decision)** — <the fact, in a few words>\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("store answer lacks %q:\n%s", want, out)
		}
	}
	if shows := eventsOf(journalEvents(t, home), "shows"); len(shows) != 1 || shows[0].Note != storeNote || shows[0].NoteKind != "decision" {
		t.Fatalf("the store show does not name its note and kind: %+v", shows)
	}

	// the server has extracted the new fact: both are recalled until the old one is retired
	recallAnswer = "[" + oldRunners + "," + newRunners + "]"
	if out, _ := call(t, cs, "memory_search", map[string]any{"queries": []string{"CI runners"}}); !strings.Contains(out, creditA) {
		t.Fatalf("before the retirement the search finds the old memory:\n%s", out)
	}
	out, isErr := call(t, cs, "memory_credit", map[string]any{"ids": []string{"aaaaaaaa"}, "verdict": "outdated", "correction": runnersFix})
	if isErr || !retiredRE.MatchString(out) {
		t.Fatalf("outdated without evidence on the memory the store showed: %v\n%s", isErr, out)
	}
	if want := "\n> 🧠🔄 **Updated (proj · decision · replaces aaaaaaaa)** — <the fact, in a few words> · undo: `backsight forget --restore " + creditA + "`"; !strings.HasSuffix(out, want) {
		t.Errorf("the answer does not end with the Updated line %q:\n%s", want, out)
	}
	if strings.Contains(out, "Outdated, retired") {
		t.Errorf("an Outdated line besides the Updated one:\n%s", out)
	}
	search, _ := call(t, cs, "memory_search", map[string]any{"queries": []string{"CI runners"}})
	if !strings.Contains(search, creditB) || strings.Contains(search, creditA) || strings.Contains(search, "self-hosted") {
		t.Errorf("the search for the subject must return the new memory and not the old one:\n%s", search)
	}
	// the evidence is the stored fact; the correction keeps the old value and its date
	correction := correctionDoc(t, noteIDRE.FindString(out))
	if want := "replaced by a fact stored in this session (" + storeNote + ")"; correction.Metadata["evidence"] != want {
		t.Errorf("evidence %q, want %q", correction.Metadata["evidence"], want)
	}
	if want := runnersFix + ` Before: "CI runs on three self-hosted runners." (2026-11-02).`; correction.OriginalText != want {
		t.Errorf("correction\n got %q\nwant %q", correction.OriginalText, want)
	}
	if p := patches(); len(p) != 1 || !strings.Contains(p[0], "replaced by a fact stored in this session") || !strings.Contains(p[0], "(note:") {
		t.Errorf("patches %q", p)
	}
}

// Evidence may be left out only for the memories a memory_store answer
// showed in this session (decision 0096 §5, a relaxation of 0074's
// guard): a memory shown by a search, or another session's store, still
// needs it, and a call mixing both is refused whole, nothing stored.
func TestEvidenceMayBeLeftOutOnlyForAMemoryAStoreShowed(t *testing.T) {
	cs, home := creditSession(t)
	rawFact(creditA, creditB, creditC)
	showIn(t, home, "S", creditA)
	showItems(t, home, "other", feedback.PathStore, "proj", feedback.Item{ID: creditC, Rank: 1, Project: "proj"})
	showIn(t, home, "S", creditC) // shown in S by a search, stored over in another session
	_, _ = storeShowing(t, cs, "state", "Billing runs PostgreSQL 16 since 2026-10-20.", `{"id":"`+creditB+`","text":"Billing runs PostgreSQL 14.","type":"world","tags":["project:proj"],"scores":{"reranker":0.95}}`)
	before := retained.Load()
	for name, ids := range map[string][]string{"shown by a search": {"aaaaaaaa"}, "mixed": {"aaaaaaaa", "bbbbbbbb"}, "another session's store": {"cccccccc"}} {
		out, isErr := call(t, cs, "memory_credit", map[string]any{"ids": ids, "verdict": "outdated", "correction": "Billing runs PostgreSQL 16."})
		if !isErr || !strings.Contains(out, "evidence") {
			t.Errorf("%s: %v %s", name, isErr, out)
		}
	}
	if !nothingStored(t, home, before) || len(patches()) != 0 {
		t.Fatalf("a refused verdict stored or retired: %d sent, patches %q", retained.Load()-before, patches())
	}
	// wrong too: the verdicts are one mechanism
	if out, isErr := call(t, cs, "memory_credit", map[string]any{"ids": []string{"bbbbbbbb"}, "verdict": "wrong", "correction": "Billing runs PostgreSQL 16."}); isErr || !retiredRE.MatchString(out) {
		t.Errorf("the memory the store showed: %v %s", isErr, out)
	}
	// a blank evidence is no evidence; one given is kept as given
	args := verdict("outdated", "aaaaaaaa")
	args["evidence"] = "   "
	if out, isErr := call(t, cs, "memory_credit", args); !isErr || !strings.Contains(out, "evidence") {
		t.Errorf("blank evidence: %v %s", isErr, out)
	}
}

// An observation the store showed is retired through the facts it is
// drawn from (decision 0074): the facts its Sources answer listed take
// the store's leave to omit the evidence.
func TestAnObservationAStoreShowedIsRetiredThroughItsSourcesWithoutEvidence(t *testing.T) {
	cs, _ := creditSession(t)
	observation(srcOne+"|proj|Billing runs PostgreSQL 14 on the primary.", srcTwo+"|proj|Replicas follow the primary.")
	_, _ = storeShowing(t, cs, "decision", "Billing moved to PostgreSQL 16 on 2026-10-20.", `{"id":"`+obsO+`","text":"Billing runs PostgreSQL 14 everywhere.","type":"observation","tags":["project:proj"],"scores":{"reranker":0.95}}`)
	out, isErr := call(t, cs, "memory_credit", map[string]any{"ids": []string{"0f0f0f0f"}, "verdict": "outdated", "correction": "Billing moved to PostgreSQL 16 on 2026-10-20."})
	if isErr || !strings.HasPrefix(out, creditSourcesPrefix) {
		t.Fatalf("first call: %v %s", isErr, out)
	}
	fire(t, "post-tool-use", map[string]any{"session_id": "S", "prompt_id": "p-1", "tool_name": "mcp__plugin_backsight_memory__memory_credit",
		"tool_input": map[string]any{"ids": []string{"0f0f0f0f"}, "verdict": "outdated"}, "tool_response": []map[string]string{{"type": "text", "text": out}}})
	out, isErr = call(t, cs, "memory_credit", map[string]any{"ids": []string{"51515151"}, "verdict": "outdated", "correction": "Billing moved to PostgreSQL 16 on 2026-10-20."})
	if isErr || !retiredRE.MatchString(out) || !strings.Contains(out, "**Updated (proj · decision · replaces 51515151)**") {
		t.Errorf("second call: %v %s", isErr, out)
	}
}

// A retirement of another project's memory follows
// feedback.cross_project_retire, the store's or not (decision 0096 §5):
// off, nothing is stored or retired; on (the default), the correction goes
// to that memory's project.
func TestUpdatedRetirementFollowsCrossProjectRetire(t *testing.T) {
	hit := `{"id":"` + creditA + `","text":"The shared runners run Ubuntu 22.04.","type":"world","tags":["project:infra"],"scores":{"reranker":0.95}}`
	fix := map[string]any{"ids": []string{"aaaaaaaa"}, "verdict": "outdated", "correction": "The shared runners ran Ubuntu 22.04 until 2026-11-20; now Ubuntu 24.04."}

	cs, home := creditSessionWith(t, "\n[feedback]\ncross_project_retire = false\n")
	rawFactIn("infra", creditA)
	_, _ = storeShowing(t, cs, "decision", "The shared runners moved to Ubuntu 24.04 on 2026-11-20.", hit)
	before := retained.Load()
	out, isErr := call(t, cs, "memory_credit", fix)
	if !isErr || !strings.Contains(out, "retiring another project's memory is off on this machine") || strings.Contains(out, "cross_project_retire") {
		t.Errorf("off: %v %s", isErr, out)
	}
	if !nothingStored(t, home, before) || len(patches()) != 0 {
		t.Errorf("off: %d stored, patches %q", retained.Load()-before, patches())
	}

	cs, _ = creditSession(t)
	rawFactIn("infra", creditA)
	_, _ = storeShowing(t, cs, "decision", "The shared runners moved to Ubuntu 24.04 on 2026-11-20.", hit)
	out, isErr = call(t, cs, "memory_credit", fix)
	if isErr || !strings.Contains(out, "**Updated (infra · decision · replaces aaaaaaaa)**") {
		t.Fatalf("on: %v %s", isErr, out)
	}
	if d := correctionDoc(t, noteIDRE.FindString(out)); !strings.Contains(strings.Join(d.Tags, ","), "project:infra") {
		t.Errorf("the correction is not in the memory's project: %v", d.Tags)
	}
}

// Every wrong or outdated correction is completed with the old memory's
// text, cut at 160 characters, and its date: the event date, else the
// mention date marked as such, else none; a memory the server could not
// read adds nothing.
func TestCorrectionIsCompletedWithTheOldValue(t *testing.T) {
	long := strings.Repeat("x", 170)
	for name, c := range map[string]struct {
		m    hindsight.MemoryDetail
		want string
	}{
		"event date":    {hindsight.MemoryDetail{Text: "CI runs on\nself-hosted runners.", OccurredStart: "2026-11-02T12:00:00+00:00", MentionedAt: "2026-11-05T12:00:00Z"}, ` Before: "CI runs on self-hosted runners." (2026-11-02).`},
		"mention date":  {hindsight.MemoryDetail{Text: "CI runs on self-hosted runners.", MentionedAt: "2026-11-05T12:00:00.123456+00:00"}, ` Before: "CI runs on self-hosted runners." (mentioned 2026-11-05).`},
		"no date":       {hindsight.MemoryDetail{Text: "CI runs on self-hosted runners.", OccurredStart: "soon"}, ` Before: "CI runs on self-hosted runners.".`},
		"long text":     {hindsight.MemoryDetail{Text: long}, ` Before: "` + strings.Repeat("x", 159) + `…".`},
		"empty text":    {hindsight.MemoryDetail{MentionedAt: "2026-11-05T12:00:00Z"}, ""},
		"quotes inside": {hindsight.MemoryDetail{Text: `The bank is "claude-memory".`}, ` Before: "The bank is 'claude-memory'.".`},
	} {
		if got := beforeClause(c.m); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
	}
	// through the tool: one clause per memory read, in the order named
	cs, home := creditSession(t)
	showIn(t, home, "S", creditA, creditB)
	rawFact(creditA)
	memories[creditB] = `{"id":"` + creditB + `","text":"Replicas run PostgreSQL 14.","type":"world","tags":["project:proj"],"mentioned_at":"2026-10-01T12:00:00Z"}`
	out, isErr := call(t, cs, "memory_credit", verdict("outdated", "bbbbbbbb", "aaaaaaaa"))
	if isErr || !retiredRE.MatchString(out) {
		t.Fatalf("%v %s", isErr, out)
	}
	want := "Billing runs PostgreSQL 16 since 2026-10-20." + ` Before: "Replicas run PostgreSQL 14." (mentioned 2026-10-01).` + ` Before: "Billing runs PostgreSQL 14.".`
	if got := correctionDoc(t, noteIDRE.FindString(out)).OriginalText; got != want {
		t.Errorf("correction\n got %q\nwant %q", got, want)
	}
}

// memory_read names what a retired memory was replaced by (the
// invalidation reason's note, and this PC's journal, which a restore
// leaves), and what a correction replaced (its document's replaces, or
// this PC's journal); a restored memory comes back to recall with its
// link still shown.
func TestMemoryReadShowsTheSupersessionLinkAcrossARestore(t *testing.T) {
	cs, _ := creditSession(t)
	fakeCurates = true
	memories[creditA] = oldRunners
	_, _ = storeShowing(t, cs, "decision", "CI moved to GitHub-hosted runners on 2026-11-20.", oldRunners)
	out, isErr := call(t, cs, "memory_credit", map[string]any{"ids": []string{"aaaaaaaa"}, "verdict": "outdated", "correction": runnersFix})
	correction := noteIDRE.FindString(out)
	if isErr || correction == "" {
		t.Fatalf("%v %s", isErr, out)
	}
	read, _ := call(t, cs, "memory_read", map[string]any{"id": creditA})
	if !strings.Contains(read, "replaced by: "+correction+" (outdated)") || !strings.Contains(read, "invalidated") {
		t.Errorf("a retired memory does not name what replaced it:\n%s", read)
	}

	// the correction's memory, once the server extracted it
	memories[creditC] = `{"id":"` + creditC + `","text":"CI moved off self-hosted runners on 2026-11-20.","type":"world","tags":["project:proj","kind:correction"],"document_id":"` + correction + `","metadata":{"replaces":"` + creditA + `"}}`
	if read, _ := call(t, cs, "memory_read", map[string]any{"id": creditC}); !strings.Contains(read, "replaces: "+creditA) {
		t.Errorf("a correction does not name what it replaced:\n%s", read)
	}
	// without the server's metadata, this PC's journal still knows
	memories[creditC] = `{"id":"` + creditC + `","text":"CI moved off self-hosted runners on 2026-11-20.","type":"world","tags":["project:proj"],"document_id":"` + correction + `"}`
	if read, _ := call(t, cs, "memory_read", map[string]any{"id": creditC}); !strings.Contains(read, "replaces: "+creditA) {
		t.Errorf("a correction without metadata does not name what it replaced:\n%s", read)
	}

	if code, out, errOut := run(t, "forget", "--restore", creditA); code != output.OK {
		t.Fatalf("restore: exit %d\n%s%s", code, out, errOut)
	}
	recallAnswer = "[" + oldRunners + "," + newRunners + "]"
	if search, _ := call(t, cs, "memory_search", map[string]any{"queries": []string{"CI runners"}}); !strings.Contains(search, creditA) {
		t.Errorf("the restored memory is not recalled again:\n%s", search)
	}
	read, _ = call(t, cs, "memory_read", map[string]any{"id": creditA})
	if !strings.Contains(read, "replaced by: "+correction+" (outdated, restored since)") || strings.Contains(read, "invalidated") {
		t.Errorf("the restored memory lost its link:\n%s", read)
	}
}

// A memory never superseded reads as before: no link line.
func TestMemoryReadOfAMemoryNeverReplacedHasNoLink(t *testing.T) {
	cs, _ := creditSession(t)
	rawFact(creditA)
	if read, _ := call(t, cs, "memory_read", map[string]any{"id": creditA}); strings.Contains(read, "replaced by") || strings.Contains(read, "replaces:") {
		t.Errorf("a link out of nothing:\n%s", read)
	}
}

// The text a correction is completed with goes through the secret scan
// of every stored text: an old memory holding a secret, even past the
// 160 characters the clause keeps, refuses the verdict with nothing
// stored or retired, and names the command that deletes it.
func TestCorrectionCompletedWithASecretIsRefused(t *testing.T) {
	secret := "DB_PASSWORD=" + "Zx9kLmQ2" + "wPq8"
	for name, text := range map[string]string{
		"in the clause": "Prod uses " + secret + " for billing.",
		"past the cut":  strings.Repeat("Billing runs PostgreSQL 14 on the primary. ", 5) + secret,
	} {
		cs, home := creditSession(t)
		showIn(t, home, "S", creditA)
		memories[creditA] = `{"id":"` + creditA + `","text":` + strconv.Quote(text) + `,"type":"world","tags":["project:proj"]}`
		before := retained.Load()
		out, isErr := call(t, cs, "memory_credit", verdict("outdated", "aaaaaaaa"))
		if !isErr || !strings.Contains(out, "secret") || !strings.Contains(out, "backsight forget "+creditA+" --purge") || strings.Contains(out, "Zx9kLmQ2") {
			t.Errorf("%s: %v %s", name, isErr, out)
		}
		if !nothingStored(t, home, before) || len(patches()) != 0 {
			t.Errorf("%s: %d stored, patches %q", name, retained.Load()-before, patches())
		}
	}
}
