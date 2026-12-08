package dashboard

import (
	"html"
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
		for _, page := range []string{"/", "/quality", "/cost", "/bank", "/pipeline", "/projects", "/sessions", "/memories", "/days", "/system", "/releases", "/defs"} {
			path := page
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
}

// isProjectsLink says href goes to the Projects list or to one project's
// page: the project filter never goes there.
func isProjectsLink(href string) bool {
	path, _, _ := strings.Cut(href, "?")
	path, _, _ = strings.Cut(path, "#")
	return path == "/projects" || strings.HasPrefix(path, "/projects/")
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

// The project filter goes along too, but not on the link that clears it,
// nor to the Projects list (a chooser) or a project's page (it names one):
// those take the window alone.
func TestNavCarriesTheProject(t *testing.T) {
	h := dataHarness(t)
	doc := rawPage(t, h, cookieHdr(h.login()), "/quality?days=30&project="+url.QueryEscape("p 1&x"))
	projects := 0
	for _, href := range navHrefs(doc) {
		q := queryOf(t, href)
		if isProjectsLink(href) {
			projects++
			if q.Has("project") || q.Get("days") != "30" {
				t.Errorf("Projects link %q: project %q days %q, want the window alone", href, q.Get("project"), q.Get("days"))
			}
			continue
		}
		if q.Get("project") != "p 1&x" || q.Get("days") != "30" {
			t.Errorf("link %q: project %q days %q", href, q.Get("project"), q.Get("days"))
		}
	}
	if projects < 2 { // the bar's and the Menu's
		t.Errorf("%d nav links to the Projects list", projects)
	}
	for _, a := range doc.find("details.proj a") {
		q := queryOf(t, a.attr("href"))
		if strings.Contains(a.text(), "All projects") || isProjectsLink(a.attr("href")) {
			if q.Has("project") || q.Get("days") != "30" {
				t.Errorf("project menu link %q (%s): want the window without the project", a.attr("href"), a.text())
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

// A link to a project's page names its project: a page filtered on another
// one does not add its filter (/projects/a?project=b), and the Projects list
// it links to is never filtered; every other link inside the dashboard keeps
// the filter.
func TestProjectLinksTakeNoFilter(t *testing.T) {
	h := dataHarness(t)
	hdr := cookieHdr(h.login())
	_, ids := pagePaths(t, h)
	other := 0
	// Not /projects?project=…: its links to itself keep the address as asked.
	for _, page := range []string{"/", "/bank", "/sessions", "/memories", "/days", "/days/" + ids.day, "/sessions/" + url.PathEscape(ids.sess)} {
		path := page + "?days=30&project=" + url.QueryEscape(ids.proj)
		doc := rawPage(t, h, hdr, path)
		for _, a := range internalLinks(doc) {
			href := a.attr("href")
			q := queryOf(t, href)
			switch {
			case isTextRoute(href) || a.attr("data-project") == "all":
			case isProjectsLink(href):
				if q.Has("project") {
					t.Errorf("%s: link %q adds the filter to a projects link", path, href)
				}
				if strings.HasPrefix(href, "/projects/") {
					other++
				}
			case q.Get("project") != ids.proj:
				t.Errorf("%s: link %q (%s) drops the project", path, href, a.text())
			}
		}
	}
	if other == 0 {
		t.Error("no link to a project's page checked")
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
			onPage := 0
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
				onPage++
				if !q.Has("days") && !q.Has("since") {
					t.Errorf("%s: link %q (%s) drops the window", path, href, a.text())
				}
				if win.Has("tz") && q.Get("tz") != "Europe/Paris" {
					t.Errorf("%s: link %q (%s) drops the zone", path, href, a.text())
				}
			}
			nav := navHrefs(doc)
			for _, href := range nav {
				q := queryOf(t, href)
				for _, k := range windowKeys {
					if !slices.Equal(q[k], win[k]) {
						t.Errorf("%s: nav link %q has %s=%q, want %q", path, href, k, q[k], win[k])
					}
				}
			}
			// every page, the 404s included, has at least its frame's links
			if len(nav) < 20 || onPage < len(nav) {
				t.Errorf("%s: %d links checked, %d of them the frame's", path, onPage, len(nav))
			}
		}
	}
	if seen < minLinksChecked {
		t.Errorf("only %d links checked, want at least %d", seen, minLinksChecked)
	}
}

// minLinksChecked is the links TestEveryLinkKeepsTheWindow checks on its
// 36 pages with the test history (4119 on 2026-12-08), rounded well down so
// that ordinary template edits pass: under it, the sweep lost pages. A link
// left without the window fails the per-link checks, not this floor.
const minLinksChecked = 2000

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
		// the Projects list (a chooser) and a project's page take the window, not the project
		{`<a href="/projects">`, `<a href="/projects?days=30&amp;tz=Europe%2FParis">`},
		{`<a href="/projects?sort=sessions">`, `<a href="/projects?sort=sessions&amp;days=30&amp;tz=Europe%2FParis">`},
		{`<a class="trunc" href="/projects/proj-1">`, `<a class="trunc" href="/projects/proj-1?days=30&amp;tz=Europe%2FParis">`},
		{`<a href="/projects/a%2Fb#top">`, `<a href="/projects/a%2Fb?days=30&amp;tz=Europe%2FParis#top">`},
		{`<a href="/projectsx">`, `<a href="/projectsx?days=30&amp;tz=Europe%2FParis&amp;project=a%26b">`},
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

	// A custom window: a link that sets part of a window (since alone, until
	// alone) keeps its own and takes none of the page's bounds.
	custom := [][2]string{{"since", "2026-11-01"}, {"until", "2026-11-15"}, {"tz", "UTC"}}
	for _, c := range []struct{ in, want string }{
		{`<a href="/sessions?until=2026-11-02">`, `<a href="/sessions?until=2026-11-02&amp;tz=UTC">`},
		{`<a href="/sessions?since=2026-10-01">`, `<a href="/sessions?since=2026-10-01&amp;tz=UTC">`},
		{`<a href="/sessions">`, `<a href="/sessions?since=2026-11-01&amp;until=2026-11-15&amp;tz=UTC">`},
	} {
		if got := string(keepScope([]byte(c.in), custom)); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.in, got, c.want)
		}
	}

	// Values with quotes and angle brackets stay escaped inside the attribute.
	odd := [][2]string{{"tz", `x"<'y`}, {"project", `p"><script>'`}}
	got := string(keepScope([]byte(`<a href="/quality">`), odd))
	if want := `<a href="/quality?tz=x%22%3C%27y&amp;project=p%22%3E%3Cscript%3E%27">`; got != want {
		t.Errorf("odd values\n got %s\nwant %s", got, want)
	}
	if strings.ContainsAny(strings.TrimSuffix(strings.TrimPrefix(got, `<a href="`), `">`), `"<>'`) {
		t.Errorf("odd values break out of the attribute: %s", got)
	}
}

// The three rewrites as the pages chain them: each pair once, the window
// and project first, then machines, then client, before the fragment.
func TestScopeMachinesClientChain(t *testing.T) {
	sticky := [][2]string{{"days", "30"}, {"project", "p1"}}
	chain := func(in string) string {
		return string(keepClient(keepMachines(keepScope([]byte(in), sticky), "all"), "codex"))
	}
	for _, c := range []struct{ in, want string }{
		{`<a href="/quality">`, `<a href="/quality?days=30&amp;project=p1&amp;machines=all&amp;client=codex">`},
		{`<a href="/quality?machines=all&amp;client=codex">`, `<a href="/quality?machines=all&amp;client=codex&amp;days=30&amp;project=p1">`},
		{`<a href="/sessions?has=wrong&amp;client=codex#top">`, `<a href="/sessions?has=wrong&amp;client=codex&amp;days=30&amp;project=p1&amp;machines=all#top">`},
		{`<a href="/releases?days=90&amp;machines=all#release-1.2.0">`, `<a href="/releases?days=90&amp;machines=all&amp;project=p1&amp;client=codex#release-1.2.0">`},
		{`<a href="/projects/p2?project=p1">`, `<a href="/projects/p2?project=p1&amp;days=30&amp;machines=all&amp;client=codex">`},
	} {
		got := chain(c.in)
		if got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.in, got, c.want)
		}
		if again := chain(got); again != got {
			t.Errorf("not stable on a second pass: %s", again)
		}
		q := queryOf(t, html.UnescapeString(strings.TrimSuffix(strings.TrimPrefix(got, `<a href="`), `">`)))
		for k, v := range q {
			if len(v) != 1 {
				t.Errorf("%s: %s given %d times", got, k, len(v))
			}
		}
	}
}
