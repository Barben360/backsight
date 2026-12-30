package harness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// vibe_doctor.go is block 8's (issue #510): the methods doctor's Vibe
// checks read beyond the installer's.
func init() {
	vibeOwns("vibe_doctor.go", vibePart{done: []string{"PluginEnabled", "LatestSession"}})
}

// vibeDoctorHome is a Vibe home with backsight's generated plugin
// installed (the real generator, so the manifest is the shipped one) and
// no config.toml. Windows is skipped: the generator refuses there (0104
// D2), so no wired machine exists to read.
func vibeDoctorHome(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet: nothing is installed to read")
	}
	home := t.TempDir()
	data := filepath.Join(home, "data")
	if _, err := (Vibe{}).Install(context.Background(), Env{Home: home}, vibeIntegration(data, "1.0.0"), false); err != nil {
		t.Fatal(err)
	}
	return home
}

// writeVibeConfig writes the home's config.toml.
func writeVibeConfig(t *testing.T, home, doc string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, ".vibe", "config.toml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
}

// PluginEnabled: no list names the plugin, so the manifest's
// defaultEnabled decides (on, as generated); the user layer's lists decide
// when they name it, an off winning within the layer; an unreadable file
// or manifest is an error, not a claim.
func TestVibePluginEnabled(t *testing.T) {
	home := vibeDoctorHome(t)
	env := Env{Home: home}
	v := Vibe{}
	if on, err := v.PluginEnabled(env); err != nil || !on {
		t.Errorf("as generated: on %v, err %v", on, err)
	}
	writeVibeConfig(t, home, "disabled_plugins = [\"backsight\"]\n")
	if on, err := v.PluginEnabled(env); err != nil || on {
		t.Errorf("disabled_plugins: on %v, err %v", on, err)
	}
	writeVibeConfig(t, home, "enabled_plugins = [\"backsight\"]\n")
	if on, err := v.PluginEnabled(env); err != nil || !on {
		t.Errorf("enabled_plugins: on %v, err %v", on, err)
	}
	writeVibeConfig(t, home, "enabled_plugins = [\"backsight\"]\ndisabled_plugins = [\"backsight\"]\n")
	if on, err := v.PluginEnabled(env); err != nil || on {
		t.Errorf("both lists, the off wins: on %v, err %v", on, err)
	}
	writeVibeConfig(t, home, "enabled_plugins = [\"other\"]\n")
	if on, err := v.PluginEnabled(env); err != nil || !on {
		t.Errorf("another plugin listed: on %v, err %v", on, err)
	}
	writeVibeConfig(t, home, "not = [valid\n")
	if _, err := v.PluginEnabled(env); err == nil {
		t.Error("an invalid config.toml accepted")
	}
	// The manifest's own default, read from the extension.
	writeVibeConfig(t, home, "")
	manifest := filepath.Join(VibePluginDir(filepath.Join(home, ".vibe")), "plugin.json")
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	ext := doc["extensions"].(map[string]any)["ai.mistral.vibe"].(map[string]any)
	if ext["defaultEnabled"] != true {
		t.Fatal("the generated manifest carries no defaultEnabled true to flip")
	}
	ext["defaultEnabled"] = false
	flipped, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, flipped, 0o644); err != nil {
		t.Fatal(err)
	}
	if on, err := v.PluginEnabled(env); err != nil || on {
		t.Errorf("the manifest's default off: on %v, err %v", on, err)
	}
	// No plugin installed and no list: nothing to read the default from.
	empty := Env{Home: t.TempDir()}
	if _, err := v.PluginEnabled(empty); err == nil {
		t.Error("no plugin and no list: the default was claimed from nothing")
	}
}

// vibeStore writes a root session folder of the unified store: the CURRENT
// pointer and a listing summary whose session started at createdAt (epoch
// milliseconds). parent, when set, makes it a subagent's folder.
func vibeStore(t *testing.T, home, id string, createdAt time.Time, parent string) {
	t.Helper()
	dir := filepath.Join(home, ".vibe", "logs", "session", "unified", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "CURRENT"), []byte("abc123\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	summary := `{"summary_version": 1, "entry": {"session_id": "` + id + `", "session": {"id": "` + id + `", "createdAt": ` +
		strconv.FormatInt(createdAt.UnixMilli(), 10) + `}, "metadata": {"parent_session_id": `
	if parent == "" {
		summary += `null`
	} else {
		summary += `"` + parent + `"`
	}
	summary += `}}}`
	if err := os.WriteFile(filepath.Join(dir, "listing-summary.json"), []byte(summary), 0o644); err != nil {
		t.Fatal(err)
	}
}

// LatestSession: the newest root session started at or before until, read
// from the listing summaries; a subagent's folder and a partial write are
// not sessions, and none is ok false.
func TestVibeLatestSession(t *testing.T) {
	home := t.TempDir()
	env := Env{Home: home}
	v := Vibe{}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	old := now.Add(-2 * time.Hour)
	recent := now.Add(-time.Hour)
	vibeStore(t, home, "11111111-1111-1111-1111-111111111111", old, "")
	vibeStore(t, home, "22222222-2222-2222-2222-222222222222", recent, "")
	vibeStore(t, home, "child-333333333333333333333333", now.Add(-30*time.Minute), "22222222-2222-2222-2222-222222222222")
	// A partial write: no CURRENT pointer.
	partial := filepath.Join(home, ".vibe", "logs", "session", "unified", "44444444-4444-4444-4444-444444444444")
	if err := os.MkdirAll(partial, 0o755); err != nil {
		t.Fatal(err)
	}

	id, started, ok := v.LatestSession(env, now)
	if !ok || id != "22222222-2222-2222-2222-222222222222" || !started.Equal(recent) {
		t.Errorf("latest: %q %v %v, want the recent root session", id, started, ok)
	}
	if _, _, ok := v.LatestSession(env, old.Add(-time.Minute)); ok {
		t.Error("until before every session: ok")
	}
	if id, started, ok := v.LatestSession(env, old.Add(time.Minute)); !ok || id != "11111111-1111-1111-1111-111111111111" || !started.Equal(old) {
		t.Errorf("until between the two: %q %v %v, want the older one", id, started, ok)
	}
	if _, _, ok := v.LatestSession(Env{Home: t.TempDir()}, now); ok {
		t.Error("an empty home: ok")
	}
}
