package harness

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

// genVibeTree is vibeTree with the test's fatal. home is the BACKSIGHT_HOME
// value the install resolved ("" for the default home). The shim binary is
// nil: these tests pin the Unix form, whose wrapper is the script.
func genVibeTree(t *testing.T, shim, binary, home string, skills map[string][]byte) map[string][]byte {
	t.Helper()
	tree, err := vibeTree(shim, nil, binary, home, skills, false)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// hookEntry is one [[hooks]] entry of the generated hooks.toml, decoded.
type hookEntry struct {
	Name    string   `toml:"name"`
	Type    string   `toml:"type"`
	Command string   `toml:"command"`
	Match   string   `toml:"match"`
	Timeout *float64 `toml:"timeout"`
}

// decodeHooks parses the generated hooks.toml and refuses anything but the
// strict schema's fields (Vibe's StrictHookConfig forbids extras: name,
// type, command, match, timeout, strict, description).
func decodeHooks(t *testing.T, raw []byte) []hookEntry {
	t.Helper()
	var doc struct {
		Hooks []map[string]any `toml:"hooks"`
	}
	if err := toml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("the generated hooks.toml does not parse: %v", err)
	}
	allowed := map[string]bool{"name": true, "type": true, "command": true, "match": true, "timeout": true, "strict": true, "description": true}
	for i, m := range doc.Hooks {
		for k := range m {
			if !allowed[k] {
				t.Errorf("hooks[%d]: field %q the strict schema forbids", i, k)
			}
		}
	}
	var whole struct {
		Hooks []hookEntry `toml:"hooks"`
	}
	if err := toml.Unmarshal(raw, &whole); err != nil {
		t.Fatalf("the generated hooks.toml does not decode: %v", err)
	}
	return whole.Hooks
}

// The generated hooks.toml is the ruled event map, row by row: Vibe's
// event name and matcher (the exact ruled TOML string), the handler's
// command ending with hook --harness vibe <event> (0104's generator rule),
// a float timeout, unique names (Vibe skips a duplicate), and only the
// strict schema's fields.
func TestVibeHooksTOML(t *testing.T) {
	defer func(old string) { vibeGOOS = old }(vibeGOOS)
	vibeGOOS = "linux" // this test pins the generator's linux form; the Windows form has TestVibeTreeWindowsForm
	raw, err := vibeHooksTOML("/d/bin/current")
	if err != nil {
		t.Fatal(err)
	}
	entries := decodeHooks(t, raw)
	events := (Vibe{}).Events()
	if len(entries) != len(events) {
		t.Fatalf("%d entries, %d ruled rows", len(entries), len(events))
	}
	seen := map[string]bool{}
	for i, e := range entries {
		row := events[i]
		if e.Type != row.Name {
			t.Errorf("row %d: type %q, want %q", i, e.Type, row.Name)
		}
		if e.Match != row.Matcher {
			t.Errorf("row %d: match %q, want the ruled %q", i, e.Match, row.Matcher)
		}
		if !strings.HasSuffix(e.Command, " hook --harness vibe "+row.Event) {
			t.Errorf("row %d: command %q does not end with the event", i, e.Command)
		}
		if !strings.HasPrefix(e.Command, "'/d/bin/current' ") {
			t.Errorf("row %d: command %q does not run the shim", i, e.Command)
		}
		if e.Timeout == nil || *e.Timeout != float64(row.Timeout) {
			t.Errorf("row %d: timeout %v, want %d", i, e.Timeout, row.Timeout)
		}
		if e.Name == "" || seen[e.Name] {
			t.Errorf("row %d: name %q missing or duplicate", i, e.Name)
		}
		seen[e.Name] = true
	}
}

// vibeSelectsTool mirrors the wheel's call-time matcher (mistral-vibe
// 3.2.9, app_server/_hook_matcher.py, the local runtime's copy being the
// same dialect): an unscoped match ("*" or none) selects every call;
// "re:<regex>" is a case-insensitive FULL match; any other pattern is
// Python fnmatch with both sides lowercased — anchored, * crossing /,
// ? any one character, [...] classes. A call is selected when any of its
// candidate names matches: the qualified name, its leaf after the last
// dot, and the underscore-joined form (the recorded matcher run fires
// "re:memory_search|memory_read" on mcp_backsight.memory_search only
// through the leaf).
func vibeSelectsTool(match, qualifiedName string) bool {
	if match == "" || match == "*" {
		return true
	}
	names := []string{qualifiedName, strings.ReplaceAll(qualifiedName, ".", "_")}
	if i := strings.LastIndex(qualifiedName, "."); i >= 0 {
		names = append(names, qualifiedName[i+1:])
	}
	for _, name := range names {
		if vibeMatchOne(match, name) {
			return true
		}
	}
	return false
}

func vibeMatchOne(match, name string) bool {
	if strings.HasPrefix(match, "re:") {
		re, err := regexp.Compile("(?i)^(?:" + match[len("re:"):] + ")$")
		if err != nil {
			return false // the wheel: a bad pattern matches nothing, never raises
		}
		return re.MatchString(name)
	}
	re, err := regexp.Compile(fnmatchTranslate(strings.ToLower(match)))
	return err == nil && re.MatchString(strings.ToLower(name))
}

// fnmatchTranslate ports Python's fnmatch.translate to an anchored Go
// regexp: * → .*, ? → ., [...] classes with [!...] negated, every other
// character literal.
func fnmatchTranslate(pattern string) string {
	var b strings.Builder
	b.WriteString("(?s:^")
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			j := i + 1
			if j < len(pattern) && pattern[j] == '!' {
				j++
			}
			if j < len(pattern) && pattern[j] == ']' {
				j++
			}
			for j < len(pattern) && pattern[j] != ']' {
				j++
			}
			if j >= len(pattern) {
				b.WriteString(`\[`) // an unterminated class is a literal [
				continue
			}
			inner := pattern[i+1 : j]
			neg := strings.HasPrefix(inner, "!")
			if neg {
				inner = inner[1:]
			}
			b.WriteString("[")
			if neg {
				b.WriteString("^")
			}
			for k := 0; k < len(inner); k++ {
				if ch := inner[k]; ch == '\\' || ch == '^' || ch == ']' {
					b.WriteString("\\")
				}
				b.WriteByte(inner[k])
			}
			b.WriteString("]")
			i = j
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$)")
	return b.String()
}

// The generated rows' matchers behave as the wheel's matcher behaves: the
// helper above is first checked against the recorded matcher run
// (testdata/vibe/3.2.9/matcher/results.json, a real memory_search call via
// run_typescript), then every generated row is asserted to fire on the
// calls it exists for and not on the other tools' name forms (0104's
// generator rule). Go's path.Match is NOT the dialect: it refuses * across
// / and is case-sensitive, where the wheel's fnmatch crosses / and lowercases
// both sides — the discriminating cases below pin that difference.
func TestVibeHooksTOMLMatchers(t *testing.T) {
	defer func(old string) { vibeGOOS = old }(vibeGOOS)
	vibeGOOS = "linux" // this test pins the generator's linux form; the Windows form has TestVibeTreeWindowsForm
	// The helper reproduces the recorded run, call for call.
	raw, err := os.ReadFile("../testdata/vibe/3.2.9/matcher/results.json")
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Hooks []struct {
			Match string `json:"match"`
			Fired bool   `json:"fired"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	if len(recorded.Hooks) == 0 {
		t.Fatal("the recorded matcher run holds no hooks")
	}
	for _, h := range recorded.Hooks {
		if got := vibeSelectsTool(h.Match, "mcp_backsight.memory_search"); got != h.Fired {
			t.Errorf("recorded match %q: helper says fired=%v, the run recorded %v", h.Match, got, h.Fired)
		}
	}

	// The generated rows.
	raw, err = vibeHooksTOML("/d/bin/current")
	if err != nil {
		t.Fatal(err)
	}
	entries := decodeHooks(t, raw)
	var postTool, identity, question bool
	for _, e := range entries {
		switch {
		case e.Type == "post_tool" && e.Match == "mcp_backsight.*":
			postTool = true
		case e.Type == "pre_tool" && e.Match == "mcp_backsight.*" && strings.HasSuffix(e.Command, " hook --harness vibe pre-tool-use"):
			identity = true
		case e.Type == "pre_tool" && strings.HasPrefix(e.Match, "re:"):
			question = true
			if !vibeSelectsTool(e.Match, (Vibe{}).QuestionTool()) {
				t.Errorf("the question row's matcher %q does not fire on %s", e.Match, (Vibe{}).QuestionTool())
			}
		}
		if e.Match == "mcp_backsight.*" {
			for _, name := range (Vibe{}).ToolNames() {
				if !vibeSelectsTool(e.Match, name) {
					t.Errorf("the %s row's matcher does not fire on %s", e.Type, name)
				}
			}
			if vibeSelectsTool(e.Match, "mcp__backsight__memory_search") {
				t.Errorf("the %s row's matcher fires on Claude Code's name form", e.Type)
			}
		}
	}
	// Each ruled matcher on exactly its ruled rows — pinned against this
	// test's own literals, not against Events(): the TOML is generated from
	// Events(), so a row-by-row comparison there cannot catch a changed
	// matcher (three rows on the memory tools' glob: the identity row and
	// both post_tool rows).
	counts := map[string]int{}
	for _, e := range entries {
		counts[e.Match]++
	}
	for match, want := range map[string]int{
		"mcp_backsight.*":              3,
		"main":                         2, // recall and the end-of-turn check
		"*":                            2, // the subagent rows
		"re:startup|resume|clear|fork": 1,
		"re:exit|clear|other":          1,
	} {
		if counts[match] != want {
			t.Errorf("matcher %q on %d rows, want %d", match, counts[match], want)
		}
		delete(counts, match)
	}
	if len(counts) != 1 {
		t.Fatalf("unexpected matchers left: %v", counts)
	}
	for m := range counts {
		// The question row's matcher, pinned exactly: dropping one of its
		// alternation forms would still fire through another candidate
		// name, so the behavior assertions above cannot catch it.
		if m != `re:ui\.ask_user_question|ask_user_question|ui_ask_user_question` {
			t.Errorf("the question row's matcher %q, want the ruled literal", m)
		}
	}
	if !postTool {
		t.Error("no post_tool row on mcp_backsight.*")
	}
	if !identity {
		t.Error("no pre_tool identity row on mcp_backsight.*")
	}
	if !question {
		t.Error("no pre_tool question-gate row")
	}

	// The dialect differences path.Match would get wrong: * crosses / and
	// both sides are lowercased under the wheel's fnmatch.
	if !vibeSelectsTool("mcp_backsight.*", "mcp_backsight.a/b") {
		t.Error("fnmatch's * crosses /: mcp_backsight.* must fire on mcp_backsight.a/b")
	}
	if !vibeSelectsTool("mcp_backsight.*", "MCP_BACKSIGHT.MEMORY_SEARCH") {
		t.Error("the wheel lowercases both sides: mcp_backsight.* must fire on the upper-case name")
	}
}

// The tree's other files: the manifest (name, version, the ai.mistral.vibe
// extension with defaultEnabled), mcp.json (the server named backsight,
// the wrapper as command, MCPArgs, BACKSIGHT_HOME a literal of the home
// root), the wrapper (exec the quoted shim with the args given).
func TestVibeTreeFiles(t *testing.T) {
	defer func(old string) { vibeGOOS = old }(vibeGOOS)
	vibeGOOS = "linux" // these tests pin the generator's linux form; the Windows form has TestVibeTreeWindowsForm
	tree := genVibeTree(t, "/d/bin/current", "1.0.0", "/d", map[string][]byte{"skills/pause/SKILL.md": []byte("one")})
	for _, p := range []string{"plugin.json", "mcp.json", vibeWrapperName(), "ai.mistral.vibe/hooks.toml", "skills/pause/SKILL.md"} {
		if _, ok := tree[p]; !ok {
			t.Errorf("no %s in the tree", p)
		}
	}
	var manifest struct {
		Name       string `json:"name"`
		Version    string `json:"version"`
		Extensions map[string]struct {
			SchemaVersion  int  `json:"schemaVersion"`
			DefaultEnabled bool `json:"defaultEnabled"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal(tree["plugin.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Name != VibePlugin || manifest.Version != VibeVersion("1.0.0", "/d/bin/current") {
		t.Errorf("manifest %+v", manifest)
	}
	if ext, ok := manifest.Extensions["ai.mistral.vibe"]; !ok || ext.SchemaVersion != 1 || !ext.DefaultEnabled {
		t.Errorf("extension %+v", manifest.Extensions)
	}
	var mcp struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(tree["mcp.json"], &mcp); err != nil {
		t.Fatal(err)
	}
	srv, ok := mcp.MCPServers[VibeServer]
	if !ok || srv.Type != "stdio" || srv.Command != "./"+vibeWrapperName() {
		t.Errorf("mcp.json server %+v", mcp.MCPServers)
	}
	if strings.Join(srv.Args, " ") != "mcp --harness vibe" {
		t.Errorf("args %v", srv.Args)
	}
	// The env literal is the home ROOT the install resolved, never the
	// data directory: paths.Resolve rebuilds every directory from it, and
	// the data-directory form leaves the server looking for its config in
	// <data>/config (block 9's chain found it unstartable).
	if srv.Env["BACKSIGHT_HOME"] != "/d" {
		t.Errorf("env %v, want the home root /d", srv.Env)
	}
	// The default home writes no literal: the server resolves from the
	// HOME its host forwards.
	var mcpDefault struct {
		MCPServers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(genVibeTree(t, "/d/bin/current", "1.0.0", "", nil)["mcp.json"], &mcpDefault); err != nil {
		t.Fatal(err)
	}
	if env := mcpDefault.MCPServers[VibeServer].Env; len(env) != 0 {
		t.Errorf("default home env %v, want none", env)
	}
	if got := string(tree[vibeWrapperName()]); got != "#!/bin/sh\nexec '/d/bin/current' \"$@\"\n" {
		t.Errorf("wrapper %q", got)
	}
	// A shim with a space is quoted in the wrapper.
	if got := string(genVibeTree(t, "/d/my bin/current", "1.0.0", "/d", nil)[vibeWrapperName()]); !strings.Contains(got, "exec '/d/my bin/current'") {
		t.Errorf("wrapper with a spaced shim %q", got)
	}
}

// Two generations over the same inputs are byte-identical; a new binary
// moves only the manifest's version, a moved home only mcp.json,
// a moved shim the manifest, the wrapper and the hooks (mcp.json names the
// wrapper, not the shim), a changed skill only that skill. The skills
// here are stubs: in production they embed the shim too, so a moved shim
// moves them as well — the test pins the generator's attribution, not the
// production file count.
func TestVibeTreeChangesOnlyWithItsInputs(t *testing.T) {
	defer func(old string) { vibeGOOS = old }(vibeGOOS)
	vibeGOOS = "linux" // these tests pin the generator's linux form; the Windows form has TestVibeTreeWindowsForm
	skills := map[string][]byte{"skills/pause/SKILL.md": []byte("one")}
	base := genVibeTree(t, "/d/bin/current", "1.0.0", "/d", skills)
	if vibeChanged(base, genVibeTree(t, "/d/bin/current", "1.0.0", "/d", skills)) {
		t.Error("two identical generations differ")
	}
	diff := func(other map[string][]byte) []string {
		var out []string
		for p := range base {
			if string(base[p]) != string(other[p]) {
				out = append(out, p)
			}
		}
		for p := range other {
			if _, ok := base[p]; !ok {
				out = append(out, p+" (added)")
			}
		}
		return out
	}
	if d := diff(genVibeTree(t, "/d/bin/current", "1.1.0", "/d", skills)); len(d) != 1 || d[0] != "plugin.json" {
		t.Errorf("a new binary: %v", d)
	}
	if d := diff(genVibeTree(t, "/d/bin/current", "1.0.0", "/elsewhere", skills)); len(d) != 1 || d[0] != "mcp.json" {
		t.Errorf("a moved home: %v", d)
	}
	if d := diff(genVibeTree(t, "/elsewhere/bin/current", "1.0.0", "/d", skills)); len(d) != 3 {
		t.Errorf("a moved shim: %v", d)
	}
	if d := diff(genVibeTree(t, "/d/bin/current", "1.0.0", "/d", map[string][]byte{"skills/pause/SKILL.md": []byte("two")})); len(d) != 1 || d[0] != "skills/pause/SKILL.md" {
		t.Errorf("a changed skill: %v", d)
	}
}

// The Windows form (0104 D2, phase 3a): vibeTree generates instead of
// refusing. The wrapper is a copy of the shim binary, current.exe inside
// the plugin root (Vibe spawns the MCP stdio command with CreateProcess,
// which cannot start an sh script); mcp.json's command is "./current.exe";
// the hook commands keep the sh form with the shim in forward slashes,
// run through Git Bash. Without the shim binary the form refuses, rather
// than write an empty wrapper no check would flag.
func TestVibeTreeWindowsForm(t *testing.T) {
	defer func(old string) { vibeGOOS = old }(vibeGOOS)
	vibeGOOS = "windows"
	shim := `C:\Users\bstest\data\bin\current.exe`
	bin := []byte("MZ-fake-shim-binary")
	tree, err := vibeTree(shim, bin, "1.0.0", `C:\Users\bstest`, map[string][]byte{"skills/pause/SKILL.md": []byte("one")}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := tree["current.exe"]; !bytes.Equal(got, bin) {
		t.Errorf("current.exe %q, want a copy of the shim binary", got)
	}
	if _, ok := tree["backsight-shim"]; ok {
		t.Error("the Unix script wrapper is in the Windows tree")
	}
	for _, p := range []string{"plugin.json", "mcp.json", "ai.mistral.vibe/hooks.toml", "skills/pause/SKILL.md"} {
		if _, ok := tree[p]; !ok {
			t.Errorf("no %s in the tree", p)
		}
	}
	var mcp struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(tree["mcp.json"], &mcp); err != nil {
		t.Fatal(err)
	}
	srv := mcp.MCPServers[VibeServer]
	if srv.Command != "./current.exe" {
		t.Errorf("mcp.json command %q, want ./current.exe", srv.Command)
	}
	if srv.Env["BACKSIGHT_HOME"] != `C:\Users\bstest` {
		t.Errorf("env %v, want the home root", srv.Env)
	}
	entries := decodeHooks(t, tree["ai.mistral.vibe/hooks.toml"])
	events := (Vibe{}).Events()
	if len(entries) != len(events) {
		t.Fatalf("%d hook entries, %d ruled rows", len(entries), len(events))
	}
	for i, e := range entries {
		if !strings.HasPrefix(e.Command, "'C:/Users/bstest/data/bin/current.exe' ") ||
			!strings.HasSuffix(e.Command, " hook --harness vibe "+events[i].Event) {
			t.Errorf("row %d: command %q, want the forward-slash shim then the event", i, e.Command)
		}
	}
	// No shim binary: the form refuses, rather than write an empty wrapper.
	if _, err := vibeTree(shim, nil, "1.0.0", "", nil, false); err == nil || !strings.Contains(err.Error(), "copy of the shim") {
		t.Errorf("the Windows form without the shim binary: %v", err)
	}
	// A first-install plan tolerates the missing binary (its shim step has
	// not run yet): the tree generates, the wrapper entry present but empty.
	plan, err := vibeTree(shim, nil, "1.0.0", "", nil, true)
	if err != nil {
		t.Errorf("the Windows form in a plan without the shim binary: %v", err)
	} else if raw, ok := plan["current.exe"]; !ok || len(raw) != 0 {
		t.Errorf("plan wrapper entry %q present=%v, want present and empty", raw, ok)
	}
}

// vibeOurs knows backsight's generated plugin and nothing else.
func TestVibeOurs(t *testing.T) {
	dir := t.TempDir()
	if vibeOurs(dir) {
		t.Error("an empty directory reads as ours")
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"name":"backsight","author":{"name":"backsight"},"extensions":{"ai.mistral.vibe":{"schemaVersion":1}}}`)
	if !vibeOurs(dir) {
		t.Error("the generated manifest is not ours")
	}
	for _, s := range []string{
		`{"name":"other","author":{"name":"backsight"},"extensions":{"ai.mistral.vibe":{}}}`,
		`{"name":"backsight","author":{"name":"someone-else"},"extensions":{"ai.mistral.vibe":{}}}`,
		`{"name":"backsight","author":{"name":"backsight"}}`,
		`not json`,
	} {
		write(s)
		if vibeOurs(dir) {
			t.Errorf("foreign manifest reads as ours: %s", s)
		}
	}
}
