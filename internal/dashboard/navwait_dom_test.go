//go:build !race

package dashboard

import (
	"os"
	"testing"
)

// The waiting bar in a browser (issue 374): a followed link or a sent form
// shows it; a link opened elsewhere (a modifier) or within the page (the
// skip link) does not; a page restored from the back-forward cache hides it
// again. Opt-in, as TestScriptBehaviourInChrome.
func TestWaitingBarInChrome(t *testing.T) {
	if os.Getenv("BACKSIGHT_CHROME_TESTS") != "1" {
		t.Skip("BACKSIGHT_CHROME_TESTS is not 1")
	}
	chrome := chromePath()
	if chrome == "" {
		t.Fatal("BACKSIGHT_CHROME_TESTS=1 but no Chrome or Chromium on PATH")
	}
	d := newDOMHarness(t)
	for _, c := range []struct{ scenario, want string }{
		{"waitlink", "before=none;after=block"},
		{"waitsubmit", "before=none;after=block"},
		{"waitmod", "before=none;after=none"},
		{"waitskip", "before=none;after=none"},
		{"waitback", "before=none;after=none;shown=block"},
	} {
		t.Run(c.scenario, func(t *testing.T) {
			if _, res := d.run(t, chrome, c.scenario); res != c.want {
				t.Errorf("data-result %q, want %q", res, c.want)
			}
		})
	}
}
