package cli

import (
	"context"
	"crypto/rand"
	"io"
	"path/filepath"
	"testing"

	"github.com/Barben360/backsight/internal/config"
)

// The dashboard links to the Hindsight UI where one runs: on this PC for a
// local server on the Docker runtime (on 127.0.0.1, whatever the exposure:
// the UI is published there too), on the server's host for a remote one,
// nowhere on the native runtime or without a config.
func TestDashboardHindsightUI(t *testing.T) {
	d, home, err := machine()
	if err != nil {
		t.Fatal(err)
	}
	key := rand.Text() // a fresh fake key each run
	secrets := filepath.Join(t.TempDir(), "secrets.toml")
	if err := config.UpdateSecrets(secrets, func(s *config.Secrets) error { return s.Set("ui_key", key) }); err != nil {
		t.Fatal(err)
	}
	base := config.Default(d, home)
	base.Server.UIPort = 19999
	with := func(edit func(c *config.Config)) config.Config {
		c := base
		edit(&c)
		return c
	}
	for _, tc := range []struct {
		name       string
		cfg        config.Config
		configured bool
		url        string
		remote     bool
	}{
		{"local docker", base, true, "http://127.0.0.1:19999", false},
		{"local docker, private exposure", with(func(c *config.Config) { c.Network.Exposure, c.Network.BindIP = "private", "100.101.1.2" }), true, "http://127.0.0.1:19999", false},
		{"native runtime", with(func(c *config.Config) { c.Server.Runtime = "native" }), true, "", false},
		{"remote server", with(func(c *config.Config) { c.Server.Mode = "remote" }), true, "", true},
		{"no config", base, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := hindsightUI(tc.cfg, tc.configured, secrets)
			if ui.URL != tc.url || ui.Remote != tc.remote {
				t.Fatalf("url %q remote %v, want %q %v", ui.URL, ui.Remote, tc.url, tc.remote)
			}
			if tc.url == "" {
				if ui.Key != nil {
					t.Errorf("a key reader with no UI on this PC")
				}
				return
			}
			if ui.Key == nil {
				t.Fatal("no key reader")
			}
			if got, err := ui.Key(); err != nil || got != key {
				t.Errorf("key reader: equal %v, %v", got == key, err)
			}
		})
	}
	t.Run("missing secrets", func(t *testing.T) {
		ui := hindsightUI(base, true, filepath.Join(t.TempDir(), "none.toml"))
		if ui.Key == nil {
			t.Fatal("no key reader")
		}
		if got, err := ui.Key(); got != "" || err == nil {
			t.Errorf("key %q, err %v: want none and an error", got, err)
		}
	})
}

// dashboardConfig hands the dashboard the UI read from config.toml and
// secrets.toml.
func TestDashboardConfigHasTheHindsightUI(t *testing.T) {
	viewsFixture(t)
	d, home, _ := machine()
	key := rand.Text() // a fresh fake key each run
	if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error { return s.Set("ui_key", key) }); err != nil {
		t.Fatal(err)
	}
	cfg, err := dashboardConfig(context.Background(), d, home, 0, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want := hindsightUI(cfg.Source.Config, cfg.Source.Configured, d.SecretsFile())
	if ui := cfg.HindsightUI; ui.URL != want.URL || ui.Remote != want.Remote || ui.URL == "" || ui.Key == nil {
		t.Fatalf("ui %q remote %v, want %q %v", ui.URL, ui.Remote, want.URL, want.Remote)
	}
	if got, err := cfg.HindsightUI.Key(); err != nil || got != key {
		t.Errorf("key reader: equal %v, %v", got == key, err)
	}
}
