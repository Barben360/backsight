package vibecfg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/Barben360/backsight/internal/claudecfg"
)

// decode rounds a document through a full TOML decode, the way Vibe reads
// its config.toml.
func decode(t *testing.T, doc []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := toml.Unmarshal(doc, &out); err != nil {
		t.Fatalf("not valid TOML: %v\n%s", err, doc)
	}
	return out
}

// toolsOf is the [tools] table of a decoded document.
func toolsOf(t *testing.T, doc []byte) map[string]any {
	t.Helper()
	tools, _ := decode(t, doc)["tools"].(map[string]any)
	return tools
}

// SetApprovalKeys writes the four keys, each permission = "always", and
// nothing else; a second run changes nothing; another tool's tables and
// the user's own keys stay byte for byte.
func TestSetApprovalKeys(t *testing.T) {
	start := []byte("active_model = \"x\"\n\n[tools.edit]\npermission = \"always\"\n\n[ui]\ntheme = \"dark\"\n")
	doc, changes, err := SetApprovalKeys(start)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 4 {
		t.Errorf("%d changes, want 4", len(changes))
	}
	tools := toolsOf(t, doc)
	for _, key := range ApprovalKeys {
		tab, _ := tools[key].(map[string]any)
		if tab["permission"] != "always" {
			t.Errorf("[tools.%s] = %v", key, tools[key])
		}
	}
	if tools["edit"].(map[string]any)["permission"] != "always" {
		t.Error("the user's [tools.edit] changed")
	}
	if !strings.Contains(string(doc), "[ui]\ntheme = \"dark\"") {
		t.Error("the user's [ui] table changed")
	}
	// Idempotent: a second run over the result changes nothing.
	again, changes, err := SetApprovalKeys(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 || string(again) != string(doc) {
		t.Errorf("a second run changed %d things", len(changes))
	}
	// A key the user set to another value is replaced (the keys are
	// required under the default policy, 0104 D5).
	custom := []byte("[tools.backsight_memory_search]\npermission = \"ask\"\n")
	out, _, err := SetApprovalKeys(custom)
	if err != nil {
		t.Fatal(err)
	}
	if toolsOf(t, out)["backsight_memory_search"].(map[string]any)["permission"] != "always" {
		t.Errorf("a user-set value was not replaced: %s", out)
	}
}

// RemoveApprovalKeys removes exactly the four tables, whole, and nothing
// else; undo puts them back byte for byte through the config editor.
func TestRemoveApprovalKeysAndUndo(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "config.toml")
	start := []byte("active_model = \"x\"\n\n[tools.edit]\npermission = \"always\"\n")
	withKeys, _, err := SetApprovalKeys(start)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, withKeys, 0o600); err != nil {
		t.Fatal(err)
	}
	r := claudecfg.Runner{PreImages: filepath.Join(dir, "pre"), Journal: filepath.Join(dir, "journal.jsonl"), Command: "uninstall", Now: time.Now}
	ts, _, err := r.Apply([]claudecfg.Edit{{Target: target, Apply: RemoveApprovalKeys}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(target)
	tools := toolsOf(t, raw)
	for _, key := range ApprovalKeys {
		if _, ok := tools[key]; ok {
			t.Errorf("[tools.%s] stays after removal", key)
		}
	}
	if _, ok := tools["edit"]; !ok {
		t.Error("the user's [tools.edit] was removed")
	}
	if !strings.Contains(string(raw), "active_model") {
		t.Error("the rest of the file changed")
	}
	// Undo restores the keys byte for byte.
	if _, _, err := r.Restore(ts, false); err != nil {
		t.Fatal(err)
	}
	back, _ := os.ReadFile(target)
	if string(back) != string(withKeys) {
		t.Errorf("undo did not restore the file:\n%s", back)
	}
	// Removing from a file without the keys changes nothing.
	out, changes, err := RemoveApprovalKeys(start)
	if err != nil || len(changes) != 0 || string(out) != string(start) {
		t.Errorf("removal without the keys: %v %d", err, len(changes))
	}
}

// ApprovalKeysMissing lists the keys absent or not reading "always".
func TestApprovalKeysMissing(t *testing.T) {
	if missing, err := ApprovalKeysMissing(nil); err != nil || len(missing) != 4 {
		t.Errorf("an empty file: %v %v", missing, err)
	}
	doc, _, err := SetApprovalKeys(nil)
	if err != nil {
		t.Fatal(err)
	}
	if missing, err := ApprovalKeysMissing(doc); err != nil || len(missing) != 0 {
		t.Errorf("all keys written: %v %v", missing, err)
	}
	partial := []byte("[tools.backsight_memory_search]\npermission = \"always\"\n\n[tools.backsight_memory_read]\npermission = \"ask\"\n")
	missing, err := ApprovalKeysMissing(partial)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 3 || missing[0] != "backsight_memory_read" {
		t.Errorf("partial: %v", missing)
	}
	if _, err := ApprovalKeysMissing([]byte("not = [valid")); err == nil {
		t.Error("an invalid file accepted")
	}
}

// PluginLists reads the two enablement lists, both present, one present,
// neither, and refuses what is not a list of names.
func TestPluginLists(t *testing.T) {
	doc := []byte("enabled_plugins = [\"backsight\", \"other\"]\ndisabled_plugins = [\"third\"]\n")
	enabled, disabled, err := PluginLists(doc)
	if err != nil || len(enabled) != 2 || enabled[0] != "backsight" || len(disabled) != 1 || disabled[0] != "third" {
		t.Errorf("both lists: %v %v %v", enabled, disabled, err)
	}
	enabled, disabled, err = PluginLists([]byte("disabled_plugins = [\"backsight\"]\n"))
	if err != nil || len(enabled) != 0 || len(disabled) != 1 {
		t.Errorf("one list: %v %v %v", enabled, disabled, err)
	}
	enabled, disabled, err = PluginLists(nil)
	if err != nil || len(enabled) != 0 || len(disabled) != 0 {
		t.Errorf("no lists: %v %v %v", enabled, disabled, err)
	}
	if _, _, err := PluginLists([]byte("enabled_plugins = \"backsight\"\n")); err == nil {
		t.Error("a string where a list belongs accepted")
	}
	if _, _, err := PluginLists([]byte("enabled_plugins = [1]\n")); err == nil {
		t.Error("a non-name entry accepted")
	}
	if _, _, err := PluginLists([]byte("not = [valid")); err == nil {
		t.Error("an invalid file accepted")
	}
}

// MCPServerNames lists the [[mcp_servers]] tables' names in file order,
// and refuses a file whose mcp_servers is not an array of tables.
func TestMCPServerNames(t *testing.T) {
	doc := []byte("[[mcp_servers]]\nname = \"files\"\ncommand = \"npx\"\n\n[[mcp_servers]]\nname = \"backsight\"\ncommand = \"npx\"\n")
	names, err := MCPServerNames(doc)
	if err != nil || len(names) != 2 || names[0] != "files" || names[1] != "backsight" {
		t.Errorf("two servers: %v %v", names, err)
	}
	if names, err := MCPServerNames(nil); err != nil || len(names) != 0 {
		t.Errorf("no servers: %v %v", names, err)
	}
	if _, err := MCPServerNames([]byte("[mcp_servers.files]\ncommand = \"npx\"\n")); err == nil {
		t.Error("a table where an array of tables belongs accepted")
	}
	if _, err := MCPServerNames([]byte("not = [valid")); err == nil {
		t.Error("an invalid file accepted")
	}
}

// NormalizeServerName is the wheel's rule: characters outside
// [a-zA-Z0-9_-] become underscores, the ends are stripped of _ and -, and
// the result is cut at 256 characters.
func TestNormalizeServerName(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"backsight", "backsight"},
		{"backsight!", "backsight"},
		{"my server", "my_server"},
		{"--backsight--", "backsight"},
		{"Backsight", "Backsight"}, // case is kept: the tool names are case-sensitive
		{"", ""},
		{"___", ""},
	} {
		if got := NormalizeServerName(c.in); got != c.want {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
	long := strings.Repeat("a", 300)
	if got := NormalizeServerName(long); len(got) != 256 {
		t.Errorf("a long name: %d characters, want 256", len(got))
	}
}
