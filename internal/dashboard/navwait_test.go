package dashboard

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// wantWaitingBar checks that page carries the waiting bar as the script
// expects it, hidden so that a page without scripts never shows it: one
// empty div.navwait, a child of body, hidden and aria-hidden, and the
// script that reveals it.
func wantWaitingBar(t *testing.T, name, page string) {
	t.Helper()
	doc := parseHTML(t, page)
	bars := doc.find(".navwait")
	if len(bars) != 1 {
		t.Errorf("%s: %d waiting bars, want 1", name, len(bars))
		return
	}
	bar := bars[0]
	if bar.Name != "div" || bar.Parent == nil || bar.Parent.Name != "body" {
		t.Errorf("%s: the waiting bar is a %s under %v, want a div child of body", name, bar.Name, bar.Parent)
	}
	if !bar.has("hidden") || bar.attr("aria-hidden") != "true" {
		t.Errorf("%s: the waiting bar's attributes %v, want hidden and aria-hidden=true", name, bar.Attr)
	}
	if len(bar.Kids) != 0 || strings.TrimSpace(bar.text()) != "" {
		t.Errorf("%s: the waiting bar has content %q", name, bar.text())
	}
	scripts := doc.find("script")
	if len(scripts) != 1 || scripts[0].attr("src") != assetPath("copy.js") {
		t.Errorf("%s: scripts %v, want copy.js, which shows the bar", name, scripts)
	}
}

// Every page, the error pages included, carries the waiting bar.
func TestEveryPageCarriesTheWaitingBar(t *testing.T) {
	h := dataHarness(t)
	ck := h.login()
	paths, _ := pagePaths(t, h)
	for _, p := range paths {
		wantWaitingBar(t, p, body(t, h.do("GET", p, cookieHdr(ck)...)))
	}

	t.Run("the timeout page", func(t *testing.T) {
		t.Cleanup(SetRenderTimeout(20 * time.Millisecond))
		h := dataHarness(t)
		h.ix.set(func(f *fakeIndex) { f.block = make(chan struct{}) })
		r := h.do("GET", "/", cookieHdr(h.login())...)
		if r.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status %d, want 503", r.StatusCode)
		}
		wantWaitingBar(t, "timeout", body(t, r))
	})
}

// The script reveals the bar on a navigation (a link or a form) and hides
// it again on a page restored from the back-forward cache; the stylesheet
// never displays it on its own (the hidden attribute rules), stills it for
// a reader who asked for less motion and keeps it visible in forced colours.
func TestWaitingBarScriptAndStyle(t *testing.T) {
	b, err := assetFS.ReadFile("assets/copy.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{"'.navwait'", "addEventListener('click'", "addEventListener('submit'", "addEventListener('pageshow'", "removeAttribute('hidden')", "setAttribute('hidden'", "defaultPrevented"} {
		if !strings.Contains(js, want) {
			t.Errorf("copy.js lacks %q", want)
		}
	}

	rules := cssRules(dashboardCSS(t))
	var base, motion, forced bool
	for _, r := range rules {
		for _, s := range r.Sel {
			if !strings.HasPrefix(s, ".navwait") {
				continue
			}
			if r.declStarts("display", "") || r.declStarts("visibility", "") {
				t.Errorf("%q in %q sets display or visibility: the hidden attribute must decide (no script, no bar)", s, r.At)
			}
			switch {
			case r.At == "" && s == ".navwait" && r.declStarts("position", "fixed") && r.declStarts("pointer-events", "none"):
				base = true
			case r.At == "@media (prefers-reduced-motion: reduce)" && s == ".navwait::before" && r.declStarts("animation", "none"):
				motion = true
			case r.At == "@media (forced-colors: active)" && s == ".navwait::before" && r.declStarts("background", "CanvasText"):
				forced = true
			}
		}
	}
	if !base {
		t.Error("dashboard.css: no .navwait rule fixed at the top that lets clicks through")
	}
	if !motion {
		t.Error("dashboard.css: no reduced-motion rule stilling .navwait::before")
	}
	if !forced {
		t.Error("dashboard.css: no forced-colors rule keeping .navwait::before visible")
	}
	if !slices.ContainsFunc(rules, func(r cssRule) bool {
		return r.At == "" && slices.Contains(r.Sel, ".navwait::before") && r.declStarts("animation", "navwait-slide")
	}) {
		t.Error("dashboard.css: .navwait::before does not slide")
	}
}
