package dashboard

import (
	"net/url"
	"slices"
	"strings"
	"testing"
)

// windowKeys are the query keys that make the window.
var windowKeys = []string{"days", "since", "until", "tz"}

// queryOf is the decoded query of an href.
func queryOf(t *testing.T, href string) url.Values {
	t.Helper()
	u, err := url.Parse(href)
	if err != nil {
		t.Fatalf("href %q: %v", href, err)
	}
	return u.Query()
}

// navHrefs are the links of the frame that go from page to page: the brand,
// the top bar with its Browse and Developer menus, the Menu's page links and
// the footer's.
func navHrefs(n *node) []string {
	var out []string
	if a := n.first("header a.brand"); a != nil {
		out = append(out, a.attr("href"))
	}
	out = append(out, linksIn(n, "header nav.nav")...)
	for _, a := range n.find("details.navmenu div.menu-pop > a") {
		if !strings.Contains(a.attr("class"), "refresh") && a.text() != "Refresh" {
			out = append(out, a.attr("href"))
		}
	}
	for _, a := range n.find("footer a") {
		if strings.HasPrefix(a.attr("href"), "/") {
			out = append(out, a.attr("href"))
		}
	}
	return out
}

// The window picked on a page is on every link of the frame that opens
// another page, in the same form (days, or since, until and tz), in the
// developer menu too; asked without a window, or with the default one, the
// links carry none.
func TestNavCarriesTheWindow(t *testing.T) {
	h := dataHarness(t)
	now := h.clock.now()
	since, until := now.AddDate(0, 0, -20).Format("2006-01-02"), now.AddDate(0, 0, -5).Format("2006-01-02")
	dev := withPrefs(h.login(), "v1.system.1.0")
	for _, c := range []struct {
		query string
		want  url.Values // the window every nav link carries; empty: none
	}{
		{"", url.Values{}},
		{"days=7", url.Values{}},
		{"days=30", url.Values{"days": {"30"}}},
		{"days=1", url.Values{"days": {"1"}}},
		{"days=30&tz=Europe/Paris", url.Values{"days": {"30"}, "tz": {"Europe/Paris"}}},
		{"days=7&tz=Europe/Paris", url.Values{"tz": {"Europe/Paris"}}},
		{"since=" + since, url.Values{"since": {since}}},
		{"since=" + since + "&until=" + until + "&tz=Europe/Paris", url.Values{"since": {since}, "until": {until}, "tz": {"Europe/Paris"}}},
	} {
		path := "/cost"
		if c.query != "" {
			path += "?" + c.query
		}
		doc := rawPage(t, h, dev, path)
		hrefs := navHrefs(doc)
		// the brand, 11 pages in the bar, 11 in the Menu, Definitions in the footer
		if len(hrefs) < 24 {
			t.Fatalf("%s: only %d nav links: %q", path, len(hrefs), hrefs)
		}
		for _, href := range hrefs {
			q := queryOf(t, href)
			for _, k := range windowKeys {
				if got, want := q[k], c.want[k]; !slices.Equal(got, want) {
					t.Errorf("%s: link %q has %s=%q, want %q", path, href, k, got, want)
				}
			}
		}
	}
}

// A window the page refuses is not handed on: the frame of the 400 page
// links to the other pages without it.
func TestNavDropsARefusedWindow(t *testing.T) {
	h := dataHarness(t)
	hdr := cookieHdr(h.login())
	for _, q := range []string{
		"days=abc", "days=0", "days=400", "since=nope", "until=2026-01-01",
		"days=30&since=2026-11-01", "tz=Mars/Olympus", "days=30&tz=Mars/Olympus",
		"since=1999-01-01&until=1999-02-01", "days=30&days=90",
	} {
		r := h.do("GET", "/quality?"+q, hdr...)
		if r.StatusCode != 400 {
			t.Errorf("%s: %d, want 400", q, r.StatusCode)
			continue
		}
		doc := parseHTML(t, body(t, r))
		hrefs := navHrefs(doc)
		if len(hrefs) < 10 {
			t.Fatalf("%s: only %d nav links on the 400 page", q, len(hrefs))
		}
		for _, href := range hrefs {
			for _, k := range windowKeys {
				if queryOf(t, href).Has(k) {
					t.Errorf("%s: link %q carries %s", q, href, k)
				}
			}
		}
	}
}

// The project filter goes along too, but not on the link that clears it.
func TestNavCarriesTheProject(t *testing.T) {
	h := dataHarness(t)
	doc := rawPage(t, h, cookieHdr(h.login()), "/quality?days=30&project="+url.QueryEscape("p 1&x"))
	for _, href := range navHrefs(doc) {
		if q := queryOf(t, href); q.Get("project") != "p 1&x" || q.Get("days") != "30" {
			t.Errorf("link %q: project %q days %q", href, q.Get("project"), q.Get("days"))
		}
	}
	for _, a := range doc.find("details.proj a") {
		q := queryOf(t, a.attr("href"))
		if strings.Contains(a.text(), "All projects") {
			if q.Has("project") || q.Get("days") != "30" {
				t.Errorf("All projects link %q", a.attr("href"))
			}
			continue
		}
		if q.Get("project") != "p 1&x" || q.Get("days") != "30" {
			t.Errorf("project menu link %q (%s) drops the scope", a.attr("href"), a.text())
		}
	}
	doc = rawPage(t, h, cookieHdr(h.login()), "/quality")
	for _, href := range navHrefs(doc) {
		if queryOf(t, href).Has("project") {
			t.Errorf("unfiltered page: link %q has a project", href)
		}
	}
}

// On every page, the ones without a window picker included (a day, a
// session, a memory), every link inside the dashboard carries a window: the
// page's, or one it sets itself; the memory text page, which takes no
// parameter, is linked bare. So the window survives a round trip through a
// page that has no picker.
func TestEveryLinkKeepsTheWindow(t *testing.T) {
	h := dataHarness(t)
	hdr := cookieHdr(h.login())
	paths, _ := pagePaths(t, h)
	now := h.clock.now()
	since, until := now.AddDate(0, 0, -40).Format("2006-01-02"), now.AddDate(0, 0, -2).Format("2006-01-02")
	seen := 0
	for _, p := range paths {
		if strings.Contains(p, "days=") || strings.HasSuffix(p, "/text") {
			continue // a window of its own (refused), or a page without parameters
		}
		for _, win := range []url.Values{{"days": {"30"}}, {"since": {since}, "until": {until}, "tz": {"Europe/Paris"}}} {
			sep := "?"
			if strings.Contains(p, "?") {
				sep = "&"
			}
			path := p + sep + win.Encode()
			r := h.do("GET", path, hdr...)
			if r.StatusCode != 200 && r.StatusCode != 404 {
				t.Errorf("GET %s: %d", path, r.StatusCode)
				continue
			}
			doc := parseHTML(t, body(t, r))
			for _, a := range internalLinks(doc) {
				href := a.attr("href")
				q := queryOf(t, href)
				if isTextRoute(href) {
					if len(q) != 0 {
						t.Errorf("%s: text link %q has a query", path, href)
					}
					continue
				}
				seen++
				if !q.Has("days") && !q.Has("since") {
					t.Errorf("%s: link %q (%s) drops the window", path, href, a.text())
				}
				if win.Has("tz") && q.Get("tz") != "Europe/Paris" {
					t.Errorf("%s: link %q (%s) drops the zone", path, href, a.text())
				}
			}
			for _, href := range navHrefs(doc) {
				q := queryOf(t, href)
				for _, k := range windowKeys {
					if !slices.Equal(q[k], win[k]) {
						t.Errorf("%s: nav link %q has %s=%q, want %q", path, href, k, q[k], win[k])
					}
				}
			}
		}
	}
	if seen < 300 {
		t.Errorf("only %d links checked", seen)
	}
}

func TestKeepScopeRewritesLinks(t *testing.T) {
	sticky := [][2]string{{"days", "30"}, {"tz", "Europe/Paris"}, {"project", "a&b"}}
	for _, c := range []struct{ in, want string }{
		{`<a href="/quality">`, `<a href="/quality?days=30&amp;tz=Europe%2FParis&amp;project=a%26b">`},
		{`<a class="x" href="/sessions?has=wrong&amp;offset=20">`, `<a class="x" href="/sessions?has=wrong&amp;offset=20&amp;days=30&amp;tz=Europe%2FParis&amp;project=a%26b">`},
		{`<a href="/releases#release-1.2.0">`, `<a href="/releases?days=30&amp;tz=Europe%2FParis&amp;project=a%26b#release-1.2.0">`},
		// a link that sets its own window keeps it; the zone and project still go along
		{`<a href="/quality?days=1">`, `<a href="/quality?days=1&amp;tz=Europe%2FParis&amp;project=a%26b">`},
		{`<a href="/sessions?since=2026-11-01&amp;until=2026-11-02&amp;tz=UTC&amp;project=q">`, `<a href="/sessions?since=2026-11-01&amp;until=2026-11-02&amp;tz=UTC&amp;project=q">`},
		// the link that clears the project keeps the window only
		{`<a href="/quality" data-project="all">`, `<a href="/quality?days=30&amp;tz=Europe%2FParis" data-project="all">`},
		// left alone: outside the dashboard, preferences, assets, the text page, anchors
		{`<a href="//example.com/x">`, `<a href="//example.com/x">`},
		{`<a href="https://example.com/x">`, `<a href="https://example.com/x">`},
		{`<a href="/prefs?theme=dark&amp;back=%2F">`, `<a href="/prefs?theme=dark&amp;back=%2F">`},
		{`<a href="/assets/x.svg">`, `<a href="/assets/x.svg">`},
		{`<a href="/memories/abc/text">`, `<a href="/memories/abc/text">`},
		{`<a href="#main">`, `<a href="#main">`},
		{`<link rel="stylesheet" href="/assets/a.css">`, `<link rel="stylesheet" href="/assets/a.css">`},
	} {
		if got := string(keepScope([]byte(c.in), sticky)); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.in, got, c.want)
		}
	}
	in := `<a href="/quality">`
	if got := string(keepScope([]byte(in), nil)); got != in {
		t.Errorf("no scope: %s", got)
	}
}
