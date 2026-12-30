package harness

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/Barben360/backsight/internal/vibecfg"
)

// What doctor reads of Mistral Vibe beyond the installer's methods: block
// 8 (https://github.com/Barben360/backsight/issues/510), 0104 D2 (the
// plugin enablement) and D3's doctor-observable rows (the heartbeat). Read
// only, like every doctor probe. Codex's are codex_doctor.go's.

// PluginEnabled reports whether Mistral Vibe runs backsight's plugin in
// env's home: the user config.toml's disabled_plugins listing the plugin
// turns it off, enabled_plugins turns it on (within the user layer an off
// wins), and a plugin no list names keeps its manifest's defaultEnabled
// (vibe/core/plugins/_enablement.py on the stock wheel: the highest config
// layer that lists a plugin in either list decides it). The higher layers
// (project, managed) are not read: backsight's own edits live in the user
// layer, and a plugin turned off there shows up as the hooks not running.
// The manifest's default is read from the installed plugin, which Installed
// has verified is backsight's generated one; an unreadable manifest or
// config.toml is an error, and the caller claims nothing.
func (Vibe) PluginEnabled(env Env) (bool, error) {
	home := Vibe{}.Locate(env).Dir
	raw, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if errors.Is(err, fs.ErrNotExist) {
		raw, err = nil, nil
	}
	if err != nil {
		return false, err
	}
	if raw != nil {
		enabled, disabled, err := vibecfg.PluginLists(raw)
		if err != nil {
			return false, err
		}
		if slices.Contains(disabled, VibePlugin) {
			return false, nil
		}
		if slices.Contains(enabled, VibePlugin) {
			return true, nil
		}
	}
	// No list names the plugin: its manifest's defaultEnabled decides — the
	// ai.mistral.vibe extension's key, defaulting to on when the extension
	// is absent (vibe/core/plugins/_native.py on the stock wheel reads
	// extension.default_enabled, default True).
	manifest, err := os.ReadFile(filepath.Join(VibePluginDir(home), "plugin.json"))
	if err != nil {
		return false, err
	}
	var m struct {
		Extensions map[string]struct {
			DefaultEnabled *bool `json:"defaultEnabled"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		return false, err
	}
	ext, ok := m.Extensions["ai.mistral.vibe"]
	if !ok || ext.DefaultEnabled == nil {
		return true, nil
	}
	return *ext.DefaultEnabled, nil
}

// LatestSession is the newest root session of env's Mistral Vibe that
// started at or before until, and its start; ok false when there is none.
// The start is the unified store listing summary's entry.session.createdAt
// (epoch milliseconds; C15 §8), read per root session folder — Conversations
// already excludes a subagent's folder and a partial write. The scan is
// bounded like Codex's LatestRoot (latestScan folders, newest modified
// first: a home full of sessions must not make doctor slow). Codex's
// LatestRoot is the same judgment for its rollouts.
func (Vibe) LatestSession(env Env, until time.Time) (id string, started time.Time, ok bool) {
	type folder struct {
		path string
		at   time.Time
	}
	var folders []folder
	for _, path := range (Vibe{}).Conversations(env) {
		fi, err := os.Stat(path)
		if err != nil {
			continue
		}
		folders = append(folders, folder{path, fi.ModTime()})
	}
	slices.SortFunc(folders, func(a, b folder) int { return b.at.Compare(a.at) })
	for i, f := range folders {
		if i == latestScan {
			break
		}
		raw, err := os.ReadFile(filepath.Join(f.path, "listing-summary.json"))
		if err != nil {
			continue
		}
		var ls struct {
			Entry struct {
				Session struct {
					CreatedAt int64 `json:"createdAt"`
				} `json:"session"`
			} `json:"entry"`
		}
		if json.Unmarshal(raw, &ls) != nil || ls.Entry.Session.CreatedAt == 0 {
			continue
		}
		at := time.UnixMilli(ls.Entry.Session.CreatedAt)
		if at.After(until) {
			continue
		}
		if !ok || at.After(started) {
			id, started, ok = Vibe{}.SessionOf(f.path), at, true
		}
	}
	return id, started, ok
}
