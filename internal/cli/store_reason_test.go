package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/telemetry"
	"github.com/Barben360/backsight/internal/testtool"
)

// storeReasons is the reason of each refused store event of home, in
// order ("" for a refused one without a reason).
func storeReasons(t *testing.T, home string) []string {
	t.Helper()
	var out []string
	for _, e := range eventsNamed(t, home, "store") {
		if e["result"] != "refused" {
			if _, ok := e["reason"]; ok {
				t.Errorf("a %v store carries a reason: %v", e["result"], e)
			}
			continue
		}
		r, _ := e["reason"].(string)
		out = append(out, r)
	}
	return out
}

// Each refusal of backsight store records why, in a closed set, never the
// error's text.
func TestStoreRefusalsRecordTheirReason(t *testing.T) {
	ghp := "ghp_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8"
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, home string)
		args  []string
		code  int
		want  string
	}{
		{"unknown kind", nil, []string{"--kind", "idea", "--project", "billing", "A fine idea."}, output.Usage, telemetry.StoreReasonKind},
		{"empty text", nil, []string{"--kind", "decision", "--project", "billing", "   "}, output.Usage, telemetry.StoreReasonEmpty},
		{"bad project", nil, []string{"--kind", "decision", "--project", "bill\ning", "Keep 16."}, output.Usage, telemetry.StoreReasonProject},
		{"vendor token", nil, []string{"--kind", "decision", "--project", "billing", "The CI token is " + ghp + " for now."}, output.Usage, telemetry.StoreReasonSecret},
		{"recording off", func(t *testing.T, home string) { appendConfig(t, home, "[components]\nwrite = false") },
			[]string{"--kind", "decision", "--project", "billing", "Keep 16."}, output.Blocked, telemetry.StoreReasonWriteOff},
		{"excluded directory", func(t *testing.T, home string) {
			dir := filepath.Join(home, "secret")
			_ = os.MkdirAll(dir, 0o700)
			appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(dir)+"]")
			t.Chdir(dir)
		}, []string{"--kind", "decision", "--project", "billing", "Keep 16."}, output.Blocked, telemetry.StoreReasonExcluded},
		{"home without a project", func(t *testing.T, home string) { t.Chdir(home) },
			[]string{"--kind", "convention", "Answer in French."}, output.Usage, telemetry.StoreReasonNoProject},
		{"outbox full", func(t *testing.T, home string) {
			appendConfig(t, home, "[hooks]\noutbox_warn_mb = 1\noutbox_max_mb = 1\n")
			d := pathsOf(home)
			_ = os.MkdirAll(d.OutboxDir(), 0o700)
			_ = os.WriteFile(filepath.Join(d.OutboxDir(), "notes.jsonl"), []byte(strings.Repeat("x", 1<<20)), 0o600)
		}, []string{"--kind", "decision", "--project", "billing", "Keep 16."}, output.Blocked, telemetry.StoreReasonOutbox},
		{"server refused", func(*testing.T, string) { retainStatus.Store(400) },
			[]string{"--kind", "decision", "--project", "billing", "Keep 16."}, output.Blocked, telemetry.StoreReasonServer},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := devInstall(t, true)
			pointAt(t, home, fakeHindsight(t))
			if c.setup != nil {
				c.setup(t, home)
			}
			if code, out, errOut := run(t, append([]string{"store"}, c.args...)...); code != c.code {
				t.Fatalf("exit %d, want %d\n%s%s", code, c.code, out, errOut)
			}
			if got := storeReasons(t, home); !slices.Equal(got, []string{c.want}) {
				t.Errorf("reasons %q, want [%s]", got, c.want)
			}
			if tel := telemetryText(t, home); strings.Contains(tel, "ghp_") || strings.Contains(tel, "nothing stored") {
				t.Errorf("the event carries the text or the error:\n%s", tel)
			}
		})
	}
}

// The memory server's refusals record their reason too, and its events
// name the call's session: a refusal and the call that stores the note
// again are tied by it.
func TestMCPStoreRefusalsRecordTheirReasonAndSession(t *testing.T) {
	mcpParentPID = 4848
	t.Cleanup(func() { mcpParentPID = 0 })
	cs := mcpSession(t)
	home := os.Getenv("HOME")
	_ = session.WriteLive(pathsOf(home).SessionsDir(), 4848, session.Live{SessionID: "s-home", Cwd: home, Project: ".claude"})
	if _, isErr := call(t, cs, "memory_store", map[string]any{"kind": "convention", "text": "Answer in French."}); !isErr {
		t.Fatal("a store in the home directory without a project was not refused")
	}
	if _, isErr := call(t, cs, "memory_store", map[string]any{"kind": "convention", "text": "Answer in French.", "project": "transverse"}); isErr {
		t.Fatal("the store naming its project was refused")
	}
	_ = sessions(home).Update("s-home", func(st *session.State) error { st.Paused = true; return nil })
	if _, isErr := call(t, cs, "memory_store", map[string]any{"kind": "decision", "text": "Keep 16.", "project": "billing"}); !isErr {
		t.Fatal("a paused session's store was not refused")
	}
	if got := storeReasons(t, home); !slices.Equal(got, []string{telemetry.StoreReasonNoProject, telemetry.StoreReasonPaused}) {
		t.Errorf("reasons %q", got)
	}
	evs := eventsNamed(t, home, "store")
	tools := eventsNamed(t, home, "tool")
	for _, e := range append(evs, tools...) {
		if e["session"] != "s-home" {
			t.Errorf("an MCP event without the call's session: %v", e)
		}
	}
	if len(evs) != 3 || len(tools) != 3 {
		t.Errorf("%d store and %d tool events, want 3 each", len(evs), len(tools))
	}
}

// A session started in the home directory is told before its first store
// that the store must name the project, with the exact argument; one in a
// project is not. Its first store naming a project then succeeds.
func TestAPoolSessionIsToldToNameTheProjectBeforeItsFirstStore(t *testing.T) {
	home := hookHome(t)
	start := func(sid, source, cwd string) string {
		return fire(t, "session-start", map[string]any{"session_id": sid, "source": source, "cwd": cwd}).Specific.Context
	}
	for _, source := range []string{"startup", "clear", "compact"} {
		if c := start("s-home-"+source, source, home); !strings.Contains(c, instructions.PoolStoreLine) {
			t.Errorf("%s in the home directory lacks the line:\n%s", source, c)
		}
		if c := start("s-billing-"+source, source, filepath.Join(home, "billing")); strings.Contains(c, "transverse pool") {
			t.Errorf("%s in a project got the line:\n%s", source, c)
		}
	}
	line := instructions.PoolStoreLine
	for _, want := range []string{`"project": "transverse"`, `"project": "<name>"`, "refused"} {
		if !strings.Contains(line, want) {
			t.Errorf("the line lacks %q: %s", want, line)
		}
	}

	mcpParentPID = 4949
	t.Cleanup(func() { mcpParentPID = 0 })
	cs := mcpConnect(t, home)
	_ = session.WriteLive(pathsOf(home).SessionsDir(), 4949, session.Live{SessionID: "s-home-startup", Cwd: home, Project: ".claude"})
	out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "decision", "text": "Billing keeps PostgreSQL 16.", "project": "billing"})
	if isErr || !strings.Contains(out, "project billing)") {
		t.Errorf("the first store naming its project: %v %s", isErr, out)
	}
	if got := storeReasons(t, home); len(got) != 0 {
		t.Errorf("refusals %q", got)
	}
}

// The refusal names the exact argument to add, in the caller's syntax.
func TestThePoolRefusalNamesTheExactArgument(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	t.Chdir(home)
	_, out, errOut := run(t, "store", "--kind", "convention", "Answer in French.")
	for _, want := range []string{"--project transverse", "--project <project>", "nothing stored"} {
		if !strings.Contains(out+errOut, want) {
			t.Errorf("CLI refusal lacks %q: %s%s", want, out, errOut)
		}
	}

	mcpParentPID = 5050
	t.Cleanup(func() { mcpParentPID = 0 })
	cs := mcpConnect(t, home)
	_ = session.WriteLive(pathsOf(home).SessionsDir(), 5050, session.Live{SessionID: "s-home", Cwd: home, Project: ".claude"})
	out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "convention", "text": "Answer in French."})
	for _, want := range []string{`"project": "transverse"`, `"project": "<project>"`, "nothing stored"} {
		if !isErr || !strings.Contains(out, want) {
			t.Errorf("MCP refusal lacks %q: %v %s", want, isErr, out)
		}
	}
	// a record that names no project: the note's directory decides, and
	// the refusal is still in the tool's syntax
	_ = session.WriteLive(pathsOf(home).SessionsDir(), 5050, session.Live{SessionID: "s-home", Cwd: home})
	out, isErr = call(t, cs, "memory_store", map[string]any{"kind": "convention", "text": "Answer in French."})
	if !isErr || !strings.Contains(out, `"project": "transverse"`) || strings.Contains(out, "--project") {
		t.Errorf("MCP refusal from the note's directory: %v %s", isErr, out)
	}
}

// Any span that looks like a secret refuses the whole note (reason
// secret), from backsight store and from memory_store alike: nothing of it
// is queued, sent to the memory server or searched for similar memories.
// The inputs are the spans an earlier design stored masked, or that
// masking would have leaked: a long test name, code reading a key, a
// literal value under a secret-named key, a value repeated in the text, a
// token joined to more (/ + . = a newline), a vendor token.
func TestAStoreRefusesAnyTextThatLooksLikeASecret(t *testing.T) {
	cs := mcpSession(t)
	home := os.Getenv("HOME")
	pw := "Zx9kLmQ2" + "wPq8"
	part := "Gh7Jk9Mn1Pq3St5Vw7Yz9Bc1De3Fg5Hi7Lm9"
	aws := "Hq3vT9xLm2Pw8Rz5Ny7Kb4J" + "c6Dg1Fs0Ae9Bu3Vi"    // split: no secret scanner reads it whole
	hex40 := "3f9a1c7e5b2d8f0a4c6e" + "1b3d5f7a9c2e4b6d8f0a" // split as well
	ghp := "ghp_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8"
	id := "TestStoreRefusesASecretButKeepsAnIdentifier42Everywhere"
	cases := []struct{ text, leak string }{
		{id + " is flaky on Windows: it waits on a timer.", id},
		{"It fails on Windows: " + id + ". Fix it next.", id},
		{"It fails on Windows: " + id + ".", id},
		{id, id},
		{"See " + id + ".x for the test.", id},
		{`the config reads api_key = os.Getenv("OPENAI_API_KEY") at start.`, "OPENAI_API_KEY"},
		{`the script reads api_key = os.environ["OPENAI_API_KEY"] at start.`, "OPENAI_API_KEY"},
		{"The app reads apiKey: process.env.OPENAI_API_KEY at boot.", "OPENAI_API_KEY"},
		{"The app reads apiKey: process.env.OPENAI_API_KEY.", "OPENAI_API_KEY"},
		{`api_key = os.Getenv("OPENAI_API_KEY"); the test stubs os.Getenv("OPENAI_API_KEY") too.`, "stubs"},
		{`The app reads apiKey: process.env.OPENAI_API_KEY ?? "` + pw + `" at boot.`, pw},
		{"Use DB_PASSWORD=" + pw + " for prod.", pw},
		{"Set DB_PASSWORD=" + pw + " in .env; log in as admin with " + pw + ".", pw},
		{"Set password=hunter2x horse battery staple on the router.", "horse battery staple"},
		{`aws_secret = "` + aws + `" in the CI vars.`, aws},
		{"api_token = " + hex40 + " for the bot.", hex40},
		{"Set password=Zx9k$LmQ2,wPq8Tz9 for prod.", "wPq8Tz9"},
		{"Set password=Zx9k$LmQ2;wPq8Tz9 for prod.", "wPq8Tz9"},
		{"Set password=Zx9k$LmQ2}wPq8Tz9 for prod.", "wPq8Tz9"},
		{"Set password=Zx9k$LmQ2wPq8Tz9 for prod.", "LmQ2wPq8Tz9"},
		{"password = decrypt(Zx9kLmQ2" + part + ") in the script.", part},
		{"The key is AbCdEfx/" + part + " for the test.", "AbCdEfx"},
		{"The key is AbCdEfx+" + part + " for the test.", "AbCdEfx"},
		{"The key is AbCdEfx." + part + " for the test.", "AbCdEfx"},
		{"The key is " + part + "= for the test.", part},
		{"The key is " + id + "\nAbCdEfGh12345678IjKl+/ for the test.", "AbCdEfGh12345678IjKl"},
		{"The key is " + id + "\n    AbCdEfGh12345678IjKl+/ for the test.", "AbCdEfGh12345678IjKl"},
		{id + " needs the token " + ghp + " to run.", ghp},
	}
	outbox := func() string {
		b, _ := os.ReadFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl"))
		return string(b)
	}
	for _, c := range cases {
		recallQueries = nil
		before := retained.Load()
		code, _, all := storeJSON(t, "--kind", "convention", "--project", "billing", c.text)
		if code != output.Usage || !strings.Contains(all, "looks like a secret") {
			t.Errorf("store %q: exit %d\n%s", c.text, code, all)
		}
		out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "convention", "project": "billing", "text": c.text})
		if !isErr || !strings.Contains(out, "looks like a secret") {
			t.Errorf("memory_store %q: %v %s", c.text, isErr, out)
		}
		if retained.Load() != before || strings.Contains(outbox(), c.leak) || len(recallQueries) != 0 {
			t.Errorf("%q: %d sent, searched %q, outbox %q", c.text, retained.Load()-before, recallQueries, outbox())
		}
	}
	want := slices.Repeat([]string{telemetry.StoreReasonSecret}, 2*len(cases))
	if got := storeReasons(t, home); !slices.Equal(got, want) {
		t.Errorf("reasons %q, want %d × secret", got, 2*len(cases))
	}
	if tel := telemetryText(t, home); strings.Contains(tel, pw) || strings.Contains(tel, id) {
		t.Errorf("the events carry the text:\n%s", tel)
	}
}

// The line is left out where a store would be refused anyway: stores off
// (components.write), the directory excluded, the session paused.
func TestThePoolLineIsLeftOutWhereNothingCanBeStored(t *testing.T) {
	start := func(sid, source, cwd string) string {
		return fire(t, "session-start", map[string]any{"session_id": sid, "source": source, "cwd": cwd}).Specific.Context
	}
	t.Run("recording off", func(t *testing.T) {
		home := hookHome(t)
		appendConfig(t, home, "[components]\nwrite = false")
		if c := start("s1", "startup", home); strings.Contains(c, instructions.PoolStoreLine) {
			t.Errorf("stores off, the line came:\n%s", c)
		}
	})
	t.Run("directory excluded", func(t *testing.T) {
		home := hookHome(t)
		dir := filepath.Join(home, ".claude")
		_ = os.MkdirAll(dir, 0o700)
		if c := start("s0", "startup", dir); !strings.Contains(c, instructions.PoolStoreLine) {
			t.Fatalf("~/.claude belongs to the pool: no line\n%s", c)
		}
		appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(dir)+"]")
		if c := start("s1", "startup", dir); strings.Contains(c, instructions.PoolStoreLine) {
			t.Errorf("an excluded directory got the line:\n%s", c)
		}
	})
	t.Run("session paused", func(t *testing.T) {
		home := hookHome(t)
		_ = sessions(home).Update("s1", func(st *session.State) error { st.Paused = true; return nil })
		if c := start("s1", "compact", home); strings.Contains(c, instructions.PoolStoreLine) {
			t.Errorf("a paused session got the line:\n%s", c)
		}
		if c := start("s2", "compact", home); !strings.Contains(c, instructions.PoolStoreLine) {
			t.Errorf("another session lost the line:\n%s", c)
		}
	})
}

// Codex's session start gets the line too, in the same answer as Claude
// Code's; a Codex session in a project does not.
func TestACodexPoolSessionGetsTheLine(t *testing.T) {
	home := hookHome(t)
	childFromTestBinary(t, "")
	in := func(cwd string) string {
		b, _ := json.Marshal(map[string]any{"session_id": codexRoot, "cwd": cwd, "hook_event_name": "SessionStart", "source": "startup", "model": "fake-model"})
		return string(b)
	}
	for cwd, want := range map[string]bool{home: true, filepath.Join(home, "billing"): false} {
		code, out := runHookCmd(t, in(cwd), "--harness", "codex", "session-start")
		var h hookOut
		if code != 0 || json.Unmarshal([]byte(out), &h) != nil || !strings.HasPrefix(h.Specific.Context, instructions.Guide) {
			t.Fatalf("%s: exit %d, printed %q", cwd, code, out)
		}
		if got := strings.Contains(h.Specific.Context, instructions.PoolStoreLine); got != want {
			t.Errorf("%s: line %v, want %v\n%s", cwd, got, want, h.Specific.Context)
		}
	}
}

// Every refusal memory_store answers is one a backfill recognises, and will
// not replay. A failure that refuses nothing is not.
func TestMemoryStoresRefusalsAreRecognised(t *testing.T) {
	note := func(kind, project, text string) map[string]any {
		return map[string]any{"kind": kind, "project": project, "text": text}
	}
	exclude := func(t *testing.T, dir string) {
		appendConfig(t, os.Getenv("HOME"), "[privacy]\nexclude_paths = ["+testtool.TOMLStr(dir)+"]")
	}
	pause := func(sid string) func(*testing.T, string) {
		return func(_ *testing.T, home string) {
			_ = sessions(home).Update(sid, func(st *session.State) error { st.SetPaused(true, time.Now()); return nil })
		}
	}
	live := func(cwd, project string) func(*testing.T, string) {
		return func(_ *testing.T, home string) {
			_ = session.WriteLive(pathsOf(home).SessionsDir(), 4848, session.Live{SessionID: "S", Cwd: filepath.Join(home, cwd), Project: project, At: time.Now()})
		}
	}
	for name, c := range map[string]struct {
		setUp func(t *testing.T, home string)
		args  map[string]any
		want  string // the telemetry reason
		not   bool   // a failure, no refusal of the note
	}{
		"kind":      {nil, note("idea", "billing", "Keep 16."), telemetry.StoreReasonKind, false},
		"empty":     {nil, note("lesson", "billing", "  "), telemetry.StoreReasonEmpty, false},
		"project":   {nil, note("lesson", "bill\ning", "Keep 16."), telemetry.StoreReasonProject, false},
		"secret":    {nil, note("lesson", "billing", "The CI token is ghp_"+"a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8."), telemetry.StoreReasonSecret, false},
		"paused":    {pause("S"), note("lesson", "billing", "Keep 16."), telemetry.StoreReasonPaused, false},
		"directory": {func(t *testing.T, home string) { exclude(t, filepath.Join(home, "proj")) }, note("lesson", "", "Keep 16."), telemetry.StoreReasonExcluded, false},
		"by name": {func(t *testing.T, home string) { exclude(t, putDir(t, filepath.Join(home, "src", "billing"), "")) },
			note("lesson", "billing", "Keep 16."), telemetry.StoreReasonExcluded, false},
		"no project": {live("", "transverse"), note("lesson", "", "Keep 16."), telemetry.StoreReasonNoProject, false},
		"a pause it cannot place": {func(t *testing.T, home string) { mcpParentPID = 4949; pause("other")(t, home) },
			note("lesson", "billing", "Keep 16."), telemetry.StoreReasonPauseOpen, false},
		"outbox": {func(t *testing.T, home string) {
			appendConfig(t, home, "[hooks]\noutbox_warn_mb = 1\noutbox_max_mb = 1\n")
			_ = os.MkdirAll(pathsOf(home).OutboxDir(), 0o700)
			_ = os.WriteFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl"), []byte(strings.Repeat("x", 1<<20)), 0o600)
		}, note("lesson", "billing", "Keep 16."), telemetry.StoreReasonOutbox, true},
	} {
		t.Run(name, func(t *testing.T) {
			_, home := creditSession(t)
			if c.setUp != nil {
				c.setUp(t, home)
			}
			out, isErr := call(t, mcpConnect(t, home), "memory_store", c.args)
			if !isErr || retain.Refused(out) == c.not {
				t.Errorf("error %v, recognised %v: %s", isErr, retain.Refused(out), out)
			}
			if got := storeReasons(t, home); !slices.Equal(got, []string{c.want}) {
				t.Errorf("reasons %q, want %s", got, c.want)
			}
		})
	}
}
