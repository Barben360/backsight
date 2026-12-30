package harness

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

// genVibeTree is vibeTree with the test's fatal. home is the BACKSIGHT_HOME
// value the install resolved ("" for the default home).
func genVibeTree(t *testing.T, shim, binary, home string, skills map[string][]byte) map[string][]byte {
	t.Helper()
	tree, err := vibeTree(shim, binary, home, skills)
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
	raw, err := vibeHooksTOML("/d/bin/current")
	if err != nil {
		t.Fatal(err)
	}
	entries := decodeHooks(t, raw)
	events := Vibe{}.Events()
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

// The post-tool matcher is mcp_backsight.* and matches
// mcp_backsight.memory_search, not mcp__backsight__memory_search (0104's
// generator rule); the identity row's pre_tool handler on mcp_backsight.*
// is present (0104 M3).
func TestVibeHooksTOMLMatchers(t *testing.T) {
	raw, err := vibeHooksTOML("/d/bin/current")
	if err != nil {
		t.Fatal(err)
	}
	entries := decodeHooks(t, raw)
	var postTool, identity bool
	for _, e := range entries {
		if e.Type == "post_tool" && e.Match == "mcp_backsight.*" {
			postTool = true
			if ok, _ := path.Match(e.Match, "mcp_backsight.memory_search"); !ok {
				t.Errorf("the post-tool matcher does not match mcp_backsight.memory_search")
			}
			if ok, _ := path.Match(e.Match, "mcp__backsight__memory_search"); ok {
				t.Errorf("the post-tool matcher matches mcp__backsight__memory_search")
			}
		}
		if e.Type == "pre_tool" && e.Match == "mcp_backsight.*" && strings.HasSuffix(e.Command, " hook --harness vibe pre-tool-use") {
			identity = true
		}
	}
	if !postTool {
		t.Error("no post_tool row on mcp_backsight.*")
	}
	if !identity {
		t.Error("no pre_tool identity row on mcp_backsight.*")
	}
}

// The tree's other files: the manifest (name, version, the ai.mistral.vibe
// extension with defaultEnabled), mcp.json (the server named backsight,
// the wrapper as command, MCPArgs, BACKSIGHT_HOME a literal of the home
// root), the wrapper (exec the quoted shim with the args given).
func TestVibeTreeFiles(t *testing.T) {
	defer func(old string) { vibeGOOS = old }(vibeGOOS)
	vibeGOOS = "linux" // these tests pin the generator's linux form; the Windows refusal has TestVibeWindowsRefused
	tree := genVibeTree(t, "/d/bin/current", "1.0.0", "/d", map[string][]byte{"skills/pause/SKILL.md": []byte("one")})
	for _, p := range []string{"plugin.json", "mcp.json", vibeWrapper, "ai.mistral.vibe/hooks.toml", "skills/pause/SKILL.md"} {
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
	if !ok || srv.Type != "stdio" || srv.Command != "./"+vibeWrapper {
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
	if got := string(tree[vibeWrapper]); got != "#!/bin/sh\nexec '/d/bin/current' \"$@\"\n" {
		t.Errorf("wrapper %q", got)
	}
	// A shim with a space is quoted in the wrapper.
	if got := string(genVibeTree(t, "/d/my bin/current", "1.0.0", "/d", nil)[vibeWrapper]); !strings.Contains(got, "exec '/d/my bin/current'") {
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
	vibeGOOS = "linux" // these tests pin the generator's linux form; the Windows refusal has TestVibeWindowsRefused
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
