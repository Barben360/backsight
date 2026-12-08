//go:build !race

package dashboard

import (
	"os"
	"testing"
)

// The waiting bar in a browser (issue 374): a followed link, a sent form or
// a keyboard shortcut shows it; a link opened elsewhere (a modifier, a
// target, a download, another site) or within the page ("#", the skip link)
// does not; leaving the page, Esc and the 35 s cap hide it, and a new click
// after the cap shows it again. Opt-in, as TestScriptBehaviourInChrome.
func TestWaitingBarInChrome(t *testing.T) {
	if os.Getenv("BACKSIGHT_CHROME_TESTS") != "1" {
		t.Skip("BACKSIGHT_CHROME_TESTS is not 1")
	}
	chrome := chromePath()
	if chrome == "" {
		t.Fatal("BACKSIGHT_CHROME_TESTS=1 but no Chrome or Chromium on PATH")
	}
	d := newDOMHarness(t)
	d.keys.Store(true) // the g q shortcut
	for _, c := range []struct{ scenario, want string }{
		{"waitlink", "before=none;after=block"},
		{"waitsubmit", "before=none;after=block"},
		{"waitkey", "before=none;after=block"},
		{"waitmod", "before=none;after=none"},
		{"waitskip", "before=none;after=none"},
		{"waithash", "before=none;after=none"},
		{"waitdownload", "before=none;after=none"},
		{"waitblank", "before=none;after=none"},
		{"waitcross", "before=none;after=none"},
		{"waitleave", "before=none;after=none;shown=block"},
		{"waitesc", "before=none;after=none;shown=block"},
		{"waitcap", "before=none;after=block;shown=visible;cap=35000;capped=hidden;again=visible"},
	} {
		t.Run(c.scenario, func(t *testing.T) {
			if _, res := d.run(t, chrome, c.scenario); res != c.want {
				t.Errorf("data-result %q, want %q", res, c.want)
			}
		})
	}
}
