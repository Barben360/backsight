// Package vibecfg is the edit set for Mistral Vibe's config.toml (decision
// 0104, D5): the [tools.backsight_*] approval keys backsight writes so the
// memory tools run without a prompt under Vibe's default policy.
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
	"slices"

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
