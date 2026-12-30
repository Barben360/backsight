package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/state"
)

// The ledger of Vibe's methods, the same pattern as Codex's (codex_test.go):
// each file of the adapter owns its methods, declared here in init() —
// block 2 owns every file so far; a later block moves its file's
// declaration to its own test file when it implements it. done lists the
// methods the block implemented (with their own tests below), stubs maps
// each stub to a probe saying whether it still answers "not implemented".
type vibePart struct {
	done  []string
	stubs map[string]func() bool
	over  bool
}

var vibeParts = map[string]vibePart{}

func vibeOwns(file string, p vibePart) {
	if _, dup := vibeParts[file]; dup {
		panic(file + " declared twice")
	}
	vibeParts[file] = p
}

func init() {
	vibeOwns("vibe.go", vibePart{done: []string{
		"ID", "Name", "Tag", "ToolPrefix", "ToolNames", "HookArgs", "MCPArgs", "MCPEnv"}})
	vibeOwns("vibe_install.go", vibePart{
		done: []string{"MinVersion", "ProfileVar", "Detect"},
		stubs: map[string]func() bool{
			"IsDefaultProfile": func() bool { return !Vibe{}.IsDefaultProfile("/home/u", "") },
			"Locate":           func() bool { return Vibe{}.Locate(Env{Home: "/home/u"}) == Location{} },
			"Install": func() bool {
				r, err := Vibe{}.Install(context.Background(), Env{}, Integration{}, true)
				return notImplemented(err) && len(r.Steps) == 0
			},
			"Uninstall": func() bool { return notImplemented(Vibe{}.Uninstall(context.Background(), Env{})) },
			"Installed": func() bool { _, err := Vibe{}.Installed(context.Background(), Env{}); return notImplemented(err) },
			"Drift":     func() bool { return Vibe{}.Drift(Env{}, Recorded{}, nil) == nil },
			"HookCommand": func() bool {
				_, err := Vibe{}.HookCommand("/shim", EventStop, false)
				return notImplemented(err)
			},
			"ShellHome": func() bool {
				_, err := Vibe{}.ShellHome("/home/u", "", func(string) string { return "" })
				return notImplemented(err)
			},
			"RecordHome":   func() bool { return notImplemented(Vibe{}.RecordHome(&state.State{}, "/x")) },
			"RecordedHome": func() bool { _, err := Vibe{}.RecordedHome(state.State{}); return notImplemented(err) },
		},
	})
	vibeOwns("vibe_hooks.go", vibePart{
		done: []string{"Events"},
		stubs: map[string]func() bool{
			"DecodeHook": func() bool {
				_, err := Vibe{}.DecodeHook(EventStop, []byte(`{"session_id":"s"}`))
				return notImplemented(err)
			},
			"EncodeHook":     func() bool { return Vibe{}.EncodeHook(HookOutput{Event: EventStop, Block: "b"}) == nil },
			"PairsBySession": func() bool { return !Vibe{}.PairsBySession("linux") },
			"PairsByPID":     func() bool { return !Vibe{}.PairsByPID() },
			"QuestionTool":   func() bool { return Vibe{}.QuestionTool() == "" },
		},
	})
	vibeOwns("vibe_mcp.go", vibePart{stubs: map[string]func() bool{
		"MCPCallSession": func() bool {
			return Vibe{}.MCPCallSession(map[string]any{"_backsight_session": "s"}, func(string) string { return "s" }) == ""
		},
	}})
	vibeOwns("vibe_conversations.go", vibePart{stubs: map[string]func() bool{
		"Conversations": func() bool { return Vibe{}.Conversations(Env{Home: "/home/u"}) == nil },
		"SessionOf":     func() bool { return Vibe{}.SessionOf("/x/unified/s") == "" },
		"Size":          func() bool { _, err := Vibe{}.Size("/x"); return notImplemented(err) },
		"Open":          func() bool { _, err := Vibe{}.Open("/x", 0); return notImplemented(err) },
		"ReadConversation": func() bool {
			_, _, err := Vibe{}.ReadConversation(strings.NewReader(""), 0)
			return notImplemented(err)
		},
	}})
	vibeOwns("vibe_texts.go", vibePart{stubs: map[string]func() bool{
		"Texts":  func() bool { return Vibe{}.Texts() == Texts{} },
		"Skills": func() bool { return Vibe{}.Skills("/shim") == nil },
	}})
}

// notImplemented is codex_test.go's, shared by every adapter's ledger.

// Every stub still answers "not implemented", and every method of Vibe is
// owned by exactly one file, either done or a stub: a method added and
// listed nowhere, listed twice, or a stub its block implemented without
// moving it, fails here.
func TestVibeStubsReportNotImplemented(t *testing.T) {
	owner := map[string]string{}
	for file, p := range vibeParts {
		for name, stub := range p.stubs {
			if !stub() {
				t.Errorf("%s: %s no longer answers not implemented: move it to the file's done, with its own tests", file, name)
			}
		}
		names := slices.Clone(p.done)
		for name := range p.stubs {
			names = append(names, name)
		}
		for _, name := range names {
			if other, dup := owner[name]; dup {
				t.Errorf("%s is listed by %s and %s", name, other, file)
			}
			owner[name] = file
		}
	}
	typ := reflect.TypeOf(Vibe{})
	var missing []string
	for i := range typ.NumMethod() {
		if _, ok := owner[typ.Method(i).Name]; !ok {
			missing = append(missing, typ.Method(i).Name)
		}
		delete(owner, typ.Method(i).Name)
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("Vibe methods listed by no file: %v", missing)
	}
	for name, file := range owner {
		t.Errorf("%s lists %s, which Vibe does not have", file, name)
	}
}

func TestVibePartsOverHaveNoStubs(t *testing.T) {
	for file, p := range vibeParts {
		if p.over && len(p.stubs) > 0 {
			t.Errorf("%s is over but keeps stubs", file)
		}
	}
}

// The error a stub returns is one line, saying what is not there yet.
func TestVibeStubErrorText(t *testing.T) {
	err := vibeNotYet("detection")
	if err.Error() != "vibe detection: not implemented yet" || !notImplemented(err) {
		t.Errorf("%q", err)
	}
}

// Vibe is known by its id but off: nothing iterates it, nothing defaults
// to it, and its id cannot be registered again (0104 D1: in known first,
// moving to adapters once blocks 3 and 6 land).
func TestVibeIsKnownButOff(t *testing.T) {
	a, ok := ByID(harnessid.Vibe)
	if !ok || reflect.TypeOf(a) != reflect.TypeOf(Vibe{}) || Of(harnessid.Vibe).ID() != harnessid.Vibe || TagOf(harnessid.Vibe) != "harness:vibe" {
		t.Fatalf("ByID(vibe) = %v %v", a, ok)
	}
	for _, b := range All() {
		if b.ID() == harnessid.Vibe {
			t.Error("Vibe is in All: the flush loop and every per-harness pass would run it")
		}
	}
	if Default().ID() != ClaudeCode || FromContext(context.Background()).ID() != ClaudeCode {
		t.Error("the default is not Claude Code's")
	}
	defer func() {
		if recover() == nil {
			t.Error("Vibe's id registered a second time")
		}
	}()
	Register(Vibe{})
}

func TestVibeIdentityAndTools(t *testing.T) {
	v := Vibe{}
	if v.ID() != "vibe" || v.Tag() != "harness:vibe" || v.Name() != "Mistral Vibe" || v.ToolPrefix() != "mcp_backsight." {
		t.Errorf("%q %q %q %q", v.ID(), v.Tag(), v.Name(), v.ToolPrefix())
	}
	want := []string{"mcp_backsight.memory_search", "mcp_backsight.memory_read", "mcp_backsight.memory_store", "mcp_backsight.memory_credit"}
	if got := v.ToolNames(); !slices.Equal(got, want) {
		t.Errorf("tools %v", got)
	}
	if v.MinVersion() != "3.2.9" {
		t.Error(v.MinVersion())
	}
	// The home is recorded, never read from a shell: no variable for the
	// shared lookup to read (0104 D1).
	if v.ProfileVar() != "" {
		t.Errorf("ProfileVar %q", v.ProfileVar())
	}
}

// The command lines are the contracts of vibe.go: the event is the hook
// command's last word, after the harness; the server names its harness and
// gets BACKSIGHT_HOME as a literal (0104 D2: no env_vars forwarding).
func TestVibeCommandLines(t *testing.T) {
	v := Vibe{}
	for _, e := range v.Events() {
		args := v.HookArgs(e.Event)
		if !strings.HasSuffix(strings.Join(args, " "), "hook --harness vibe "+e.Event) || args[len(args)-1] != e.Event || args[0] != "hook" {
			t.Errorf("%s: %v", e.Event, args)
		}
	}
	if got := v.MCPArgs(); !slices.Equal(got, []string{"mcp", "--harness", "vibe"}) {
		t.Errorf("mcp args %v", got)
	}
	if got := v.MCPEnv("/data/backsight"); !reflect.DeepEqual(got, map[string]string{"BACKSIGHT_HOME": "/data/backsight"}) {
		t.Errorf("mcp env %v", got)
	}
}

// The event map is 0104 D3's ruled table: every row runs one of backsight's
// events with its own timeout, each Vibe event name has a recorded payload
// (the block-1 fixtures), the memory rows match Vibe's tool names only, the
// failure row filters on tool_status, and the subagent rows guard on the
// parent session (Vibe has no SubagentStart/Stop events).
func TestVibeEventMap(t *testing.T) {
	ids := []string{EventSessionStart, EventUserPromptSubmit, EventPreToolUse, EventPostToolUse, EventPostToolUseFailure,
		EventSubagentStart, EventSubagentStop, EventStop, EventSessionEnd}
	events := Vibe{}.Events()
	if len(events) == 0 {
		t.Fatal("no events")
	}
	var sources, reasons []string
	for _, e := range events {
		if !slices.Contains(ids, e.Event) {
			t.Errorf("%s runs %q", e.Name, e.Event)
		}
		if e.Timeout <= 0 {
			t.Errorf("%s has no timeout", e.Name)
		}
		if got, _ := filepath.Glob(filepath.Join("..", "testdata", "vibe", "3.2.9", "hooks", e.Name+"*.json")); len(got) == 0 {
			t.Errorf("Vibe sent no %s in the recorded runs", e.Name)
		}
		switch e.Name {
		case "session_start":
			sources = append(sources, strings.Split(strings.TrimPrefix(e.Matcher, "re:"), "|")...)
		case "session_end":
			reasons = append(reasons, strings.Split(strings.TrimPrefix(e.Matcher, "re:"), "|")...)
		case "pre_tool", "post_tool":
			if e.Event == EventPreToolUse && e.Matcher != "main" && !strings.Contains(e.Matcher, "ask_user_question") && e.Matcher != vibeToolPrefix+"*" {
				t.Errorf("pre_tool matcher %q", e.Matcher)
			}
			if strings.HasPrefix(e.Matcher, vibeToolPrefix) && e.Matcher != vibeToolPrefix+"*" {
				t.Errorf("memory matcher %q", e.Matcher)
			}
		}
		if e.Event == EventPostToolUseFailure && e.ToolStatus != "failure" {
			t.Errorf("failure row without the tool_status filter: %+v", e)
		}
		if (e.Event == EventSubagentStart || e.Event == EventSubagentStop) && !e.ParentSession {
			t.Errorf("subagent row without the parent guard: %+v", e)
		}
	}
	slices.Sort(sources)
	if !slices.Equal(sources, []string{"clear", "fork", "resume", "startup"}) {
		t.Errorf("session_start sources %v", sources)
	}
	slices.Sort(reasons)
	if !slices.Equal(reasons, []string{"clear", "exit", "other"}) {
		t.Errorf("session_end reasons %v", reasons)
	}
	events[0].Name = "changed"
	if (Vibe{}).Events()[0].Name == "changed" {
		t.Error("Events hands out the table itself")
	}
}

// Detect is `vibe --version` (0104 D8, this block): the output's "vibe
// <x.y.z>" line gives the version; anything else is refused; a missing
// command is ErrMissing.
func TestVibeDetect(t *testing.T) {
	v := Vibe{}
	run := func(out string, err error) Env {
		return Env{Run: func(ctx context.Context, env []string, args ...string) ([]byte, error) {
			if len(args) != 1 || args[0] != "--version" {
				t.Errorf("args %v", args)
			}
			return []byte(out), err
		}}
	}
	ver, err := v.Detect(context.Background(), run("vibe 3.2.9\n", nil))
	if err != nil || ver != "3.2.9" {
		t.Errorf("Detect = %q, %v", ver, err)
	}
	// The vibe line need not be the first.
	ver, err = v.Detect(context.Background(), run("warning: keyring unavailable\nvibe 3.2.10\n", nil))
	if err != nil || ver != "3.2.10" {
		t.Errorf("Detect = %q, %v", ver, err)
	}
	if _, err = v.Detect(context.Background(), run("3.2.9\n", nil)); err == nil || !strings.Contains(err.Error(), "unexpected output") {
		t.Errorf("garbage output accepted: %v", err)
	}
	if _, err = v.Detect(context.Background(), Env{}); !errors.Is(err, ErrMissing) {
		t.Errorf("no runner: %v", err)
	}
	boom := errors.New("boom")
	if _, err = v.Detect(context.Background(), run("", boom)); !errors.Is(err, boom) {
		t.Errorf("runner error lost: %v", err)
	}
}

// The Vibe-only HookInput fields stay zero in the other harnesses'
// decoders (0104 D3/D4: their decoders leave them zero) — here Claude
// Code's, reading a recorded Vibe payload.
func TestVibeFieldsStayZeroInClaudeDecoder(t *testing.T) {
	raw, err := filepath.Glob(filepath.Join("..", "testdata", "vibe", "3.2.9", "hooks", "pre_tool.mcp.json"))
	if err != nil || len(raw) == 0 {
		t.Fatalf("fixture: %v", raw)
	}
	data, err := os.ReadFile(raw[0])
	if err != nil {
		t.Fatal(err)
	}
	in, err := Claude{}.DecodeHook(EventPreToolUse, data)
	if err != nil {
		t.Fatal(err)
	}
	if in.ParentSessionID != "" || in.AgentName != "" || in.ToolStatus != "" {
		t.Errorf("Vibe fields leaked into Claude Code's decode: %+v", in)
	}
}
