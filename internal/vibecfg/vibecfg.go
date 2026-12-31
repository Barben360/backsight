// Package vibecfg is the edit set for Mistral Vibe's config.toml (decision
// 0104, D5): the [tools.backsight_*] approval keys backsight writes so the
// memory tools run without a prompt under Vibe's default policy, and the
// reads doctor's checks make of the same file (the plugin enablement
// lists, the declared MCP servers).
//
// The byte-level TOML operations are codexcfg's (Set, RemoveTables, Get,
// Lookup) — the same sharing codexcfg itself does with claudecfg's config
// editor, the first tool's package hosting the mechanism (a codex edit's
// journal step still reads "claude-config"). The operations are the Apply
// of a claudecfg.Edit, so the config editor's rules hold (a pre-image
// first, the journal, a write only over the bytes read, undo); this
// package writes nothing itself. A neutral home for the byte-level editor
// is a candidate refactor when a fourth consumer arrives.
package vibecfg

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Barben360/backsight/internal/claudecfg"
	"github.com/Barben360/backsight/internal/codexcfg"
)

// ApprovalKeys are the [tools.*] keys 0104 D5 writes for Vibe's four
// memory tools: [tools.<key>] permission = "always", the key using the
// server name (backsight_memory_search), not the group name
// (mcp_backsight). Block 3 verified on the plugin path that the same keys
// gate a plugin-provided server as a config-file one (fixtures
// internal/testdata/vibe/3.2.9/plugin-path/, runs b3-keys-*): under
// accept-edits the call is denied without a key and allowed with it, and
// the alias-form key matches nothing.
var ApprovalKeys = []string{
	"backsight_memory_search",
	"backsight_memory_read",
	"backsight_memory_store",
	"backsight_memory_credit",
}

// isApprovalTable reports the [tools.<key>] table of one of backsight's
// approval keys.
func isApprovalTable(path []string) bool {
	return len(path) == 2 && path[0] == "tools" && slices.Contains(ApprovalKeys, path[1])
}

// SetApprovalKeys writes the four approval keys, each
// [tools.<key>] permission = "always". A key already reading "always" is
// left byte for byte; a key the user set to another value is replaced —
// the keys are required under the default policy, not a fallback (0104
// D5) — and the config editor's pre-image makes the replace undoable.
func SetApprovalKeys(doc []byte) ([]byte, []claudecfg.Change, error) {
	var changes []claudecfg.Change
	for _, key := range ApprovalKeys {
		out, ch, err := codexcfg.Set(doc, []string{"tools", key, "permission"}, `"always"`)
		if err != nil {
			return nil, nil, err
		}
		doc = out
		if ch.Changed() {
			changes = append(changes, ch)
		}
	}
	return doc, changes, nil
}

// RemoveApprovalKeys removes exactly the four [tools.<key>] tables, each
// whole, and nothing else: another tool's [tools.*] tables and the
// [tools] table itself stay. Like the Codex precedent (RemoveTrust), it
// matches table headers: a hand-written dotted key
// (tools.backsight_memory_search.permission = "always") is not a header
// and survives — Drift still reads it as present, so nothing false is
// claimed, only residue.
func RemoveApprovalKeys(doc []byte) ([]byte, []claudecfg.Change, error) {
	return codexcfg.RemoveTables(doc, isApprovalTable)
}

// ApprovalKeysMissing are the approval keys whose [tools.<key>] table is
// absent or does not read permission = "always" — Drift's check. The read
// is a full TOML decode (codexcfg.Lookup), so a check never fails on what
// only the narrow editor does not handle; an invalid file returns the
// error and the caller claims nothing.
func ApprovalKeysMissing(doc []byte) ([]string, error) {
	var out []string
	for _, key := range ApprovalKeys {
		v, ok, err := codexcfg.Lookup(doc, []string{"tools", key, "permission"})
		if err != nil {
			return nil, err
		}
		if !ok || v != "always" {
			out = append(out, key)
		}
	}
	return out, nil
}

// PluginLists are the user config.toml's enabled_plugins and
// disabled_plugins lists, the top-level arrays of plugin names Vibe's
// enablement reads (vibe/core/plugins/_enablement.py on the stock wheel:
// the highest config layer that lists a plugin in either decides it, and
// within one layer an off wins; a plugin no layer lists keeps its
// manifest's defaultEnabled). Read with a full TOML decode, as
// ApprovalKeysMissing does: an invalid file returns the error and the
// caller claims nothing.
func PluginLists(doc []byte) (enabled, disabled []string, err error) {
	for _, key := range []string{"enabled_plugins", "disabled_plugins"} {
		v, ok, err := codexcfg.Lookup(doc, []string{key})
		if err != nil {
			return nil, nil, err
		}
		var names []string
		if ok {
			list, ok := v.([]any)
			if !ok {
				return nil, nil, fmt.Errorf("config.toml: %s is not a list of names", key)
			}
			for _, e := range list {
				name, ok := e.(string)
				if !ok {
					return nil, nil, fmt.Errorf("config.toml: %s holds an entry that is not a name", key)
				}
				names = append(names, name)
			}
		}
		if key == "enabled_plugins" {
			enabled = names
		} else {
			disabled = names
		}
	}
	return enabled, disabled, nil
}

// MCPServerNames are the names of the MCP servers the user config.toml
// declares, in file order: Vibe's servers are [[mcp_servers]] tables, each
// with a name key (C15 §5; vibe/core/config/models.py on the stock wheel).
// Read with a full TOML decode; an invalid file returns the error and the
// caller claims nothing.
func MCPServerNames(doc []byte) ([]string, error) {
	v, ok, err := codexcfg.Lookup(doc, []string{"mcp_servers"})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("config.toml: mcp_servers is not an array of tables")
	}
	var out []string
	for _, e := range list {
		t, ok := e.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("config.toml: a mcp_servers entry is not a table")
		}
		name, _ := t["name"].(string)
		out = append(out, name)
	}
	return out, nil
}

// NormalizeServerName is Vibe's normalization of an MCP server's name
// (vibe/core/config/models.py's normalize_mcp_server_name on the stock
// wheel): every character outside [a-zA-Z0-9_-] becomes an underscore,
// leading and trailing underscores and dashes are stripped, and the result
// is cut at 256 characters. Vibe names a server's tools after the
// normalized name, so two declared names that normalize alike share their
// tool names — the name clash doctor warns about.
func NormalizeServerName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_-")
	if len(out) > 256 {
		out = out[:256]
	}
	return out
}
