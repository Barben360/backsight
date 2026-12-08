package dashboard

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// uiKeyCanary is the UI key the tests sign with: no response, header or log
// may show it. It is drawn at random for each run, so the source holds no
// key-shaped literal.
var uiKeyCanary = rand.Text()

// withUI gives the dashboard the Hindsight UI ui.
func withUI(ui HindsightUI) harnessOpt {
	return func(_ *harness, c *Config) { c.HindsightUI = ui }
}

// localUI is a UI on this PC, signed in with uiKeyCanary.
func localUI() HindsightUI {
	return HindsightUI{URL: "http://127.0.0.1:19999", Key: func() (string, error) { return uiKeyCanary, nil }}
}

// uiCookieOf is the control plane's cookie resp sets, nil when none.
func uiCookieOf(resp *http.Response) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == "hindsight_cp_access" {
			return c
		}
	}
	return nil
}

// wantAccess is the control plane's own check of an access cookie value
// (Hindsight 1.2.0's middleware), written apart from the dashboard's code:
// "<unix seconds>.<base64url, no padding, of HMAC-SHA256(key, seconds)>".
func wantAccess(t *testing.T, value, key string, at int64) {
	t.Helper()
	ts, sig, ok := strings.Cut(value, ".")
	if !ok {
		t.Fatalf("cookie value has no dot")
	}
	if n, err := strconv.ParseInt(ts, 10, 64); err != nil || n != at {
		t.Errorf("cookie time %q, want %d (the server's clock)", ts, at)
	}
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(ts))
	if want := base64.RawURLEncoding.EncodeToString(m.Sum(nil)); sig != want {
		t.Errorf("cookie signature does not verify with the UI key")
	}
}

// noKey fails when the key shows anywhere in resp but the Set-Cookie value
// (which holds a signature, never the key).
func noKey(t *testing.T, resp *http.Response) {
	t.Helper()
	if strings.Contains(body(t, resp), uiKeyCanary) {
		t.Errorf("the body shows the UI key")
	}
	if strings.Contains(fmt.Sprint(resp.Header), uiKeyCanary) {
		t.Errorf("a header shows the UI key")
	}
}

func TestHindsightUISignsInOnTheSameHost(t *testing.T) {
	var logs bytes.Buffer
	h := newDataHarness(t, withUI(localUI()), func(_ *harness, c *Config) { c.Log, c.Stderr = &logs, &logs })
	ck := cookieHdr(h.login())
	for _, host := range []string{"127.0.0.1", "localhost"} {
		t.Run(host, func(t *testing.T) {
			resp := h.do("GET", "/hindsight-ui", append(ck, "Host", host+":"+strconv.Itoa(h.port), "Sec-Fetch-Site", "same-origin")...)
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("status %d, want 303", resp.StatusCode)
			}
			// The browser's own host name: the cookie it just got applies there.
			if loc, want := resp.Header.Get("Location"), "http://"+host+":19999/"; loc != want {
				t.Errorf("Location %q, want %q", loc, want)
			}
			c := uiCookieOf(resp)
			if c == nil {
				t.Fatalf("no hindsight_cp_access cookie in %d Set-Cookie headers", len(resp.Header.Values("Set-Cookie")))
			}
			wantAccess(t, c.Value, uiKeyCanary, h.clock.now().Unix())
			if c.Path != "/" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Domain != "" || c.Secure {
				t.Errorf("cookie path %q httponly %v samesite %v domain %q secure %v: want /, HttpOnly, Lax, host-only, not Secure (the UI is http)",
					c.Path, c.HttpOnly, c.SameSite, c.Domain, c.Secure)
			}
			if c.MaxAge <= 0 || c.MaxAge > 86400 {
				t.Errorf("cookie Max-Age %d, want 1 to 86400 (the control plane's 24 h)", c.MaxAge)
			}
			noKey(t, resp)
		})
	}
	if strings.Contains(logs.String(), uiKeyCanary) {
		t.Errorf("the log or stderr shows the UI key")
	}
}

func TestHindsightUIPlainLinkElsewhere(t *testing.T) {
	for name, ui := range map[string]HindsightUI{
		// Another host: a cookie of this host would not reach it.
		"another host": {URL: "http://100.101.1.2:19999", Key: localUI().Key},
		"no key":       {URL: "http://127.0.0.1:19999", Key: func() (string, error) { return "", nil }},
		"key unreadable": {URL: "http://127.0.0.1:19999", Key: func() (string, error) {
			return "", errors.New("secrets.toml: " + uiKeyCanary)
		}},
		"no key reader": {URL: "http://127.0.0.1:19999"},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			h := newDataHarness(t, withUI(ui), func(_ *harness, c *Config) { c.Log, c.Stderr = &logs, &logs })
			resp := h.do("GET", "/hindsight-ui", cookieHdr(h.login())...)
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("status %d, want 303", resp.StatusCode)
			}
			if loc, want := resp.Header.Get("Location"), strings.TrimSuffix(ui.URL, "/")+"/"; loc != want {
				t.Errorf("Location %q, want %q", loc, want)
			}
			if uiCookieOf(resp) != nil {
				t.Errorf("a hindsight_cp_access cookie is set")
			}
			noKey(t, resp)
			if strings.Contains(logs.String(), uiKeyCanary) {
				t.Errorf("the log or stderr shows the key reader's error")
			}
		})
	}
}

func TestHindsightUIRefusals(t *testing.T) {
	t.Run("not signed in", func(t *testing.T) {
		h := newDataHarness(t, withUI(localUI()))
		resp := h.do("GET", "/hindsight-ui")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("status %d, want 401", resp.StatusCode)
		}
		if uiCookieOf(resp) != nil || resp.Header.Get("Location") != "" {
			t.Errorf("signed in or redirected without a session")
		}
		noKey(t, resp)
	})
	t.Run("from another site", func(t *testing.T) {
		h := newDataHarness(t, withUI(localUI()))
		resp := h.do("GET", "/hindsight-ui", append(cookieHdr(h.login()), "Sec-Fetch-Site", "cross-site")...)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("status %d, want 403", resp.StatusCode)
		}
		if uiCookieOf(resp) != nil || resp.Header.Get("Location") != "" {
			t.Errorf("signed in or redirected from another site")
		}
	})
	for name, ui := range map[string]HindsightUI{
		"no UI on this PC":  {Key: localUI().Key},
		"the server's host": {Remote: true, Key: localUI().Key},
	} {
		t.Run(name, func(t *testing.T) {
			h := newDataHarness(t, withUI(ui))
			resp := h.do("GET", "/hindsight-ui", cookieHdr(h.login())...)
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("status %d, want 404", resp.StatusCode)
			}
			if uiCookieOf(resp) != nil || resp.Header.Get("Location") != "" {
				t.Errorf("signed in or redirected with no UI on this PC")
			}
			noKey(t, resp)
		})
	}
}

// uiLinks are the links of the System page to the UI route.
func uiLinks(n *node) []*node {
	var out []*node
	for _, a := range n.find("a") {
		if strings.HasPrefix(a.attr("href"), "/hindsight-ui") {
			out = append(out, a)
		}
	}
	return out
}

// uiLinkWant fails unless a is a link to the UI that opens a new tab.
func uiLinkWant(t *testing.T, where string, a *node, text string) {
	t.Helper()
	if a == nil {
		t.Errorf("%s: no link to the UI", where)
		return
	}
	if a.text() != text {
		t.Errorf("%s: link %q, want %q", where, a.text(), text)
	}
	if a.attr("target") != "_blank" || !slices.Contains(strings.Fields(a.attr("rel")), "noopener") {
		t.Errorf("%s: target %q rel %q, want a new tab with noopener", where, a.attr("target"), a.attr("rel"))
	}
}

func TestPagesLinkTheHindsightUI(t *testing.T) {
	for _, tc := range []struct {
		name string
		ui   HindsightUI
		link bool
		note string // a sentence of the memory server card; "" none about the UI
	}{
		{"on this PC", localUI(), true, ""},
		{"no UI (native runtime)", HindsightUI{}, false, ""},
		{"the server's host", HindsightUI{Remote: true}, false, "The Hindsight web UI runs on the memory server’s host, not on this PC."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDataHarness(t, withIndex(), withServer(), withDoctor(), withUI(tc.ui))
			ck := cookieHdr(h.login())
			for _, page := range []string{"/system", "/cost"} {
				resp := h.do("GET", page, ck...)
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("GET %s: %d", page, resp.StatusCode)
				}
				n := parseHTML(t, body(t, resp))
				noKey(t, resp)
				want := 0
				if tc.link {
					// The top bar and the phone Menu on every page; System's
					// memory server card too.
					top, menu := n.first("header nav.nav"), n.first("details.navmenu")
					if top == nil || menu == nil {
						t.Fatalf("%s: no top bar or Menu", page)
					}
					uiLinkWant(t, page+" top bar", first(uiLinks(top)), "Hindsight UI ↗")
					uiLinkWant(t, page+" Menu", first(uiLinks(menu)), "Hindsight UI ↗")
					want = 2
				}
				if page == "/system" {
					card := cardOf(t, n, "w-server-reach")
					if tc.link {
						uiLinkWant(t, "memory server card", first(uiLinks(card)), "Open the Hindsight UI ↗")
						want++
					}
					text := card.text()
					if tc.note != "" && !strings.Contains(text, tc.note) {
						t.Errorf("the memory server card lacks %q: %q", tc.note, text)
					}
					if !tc.link && tc.note == "" && strings.Contains(text, "Hindsight") {
						t.Errorf("the memory server card names a UI there is not: %q", text)
					}
				}
				if got := len(uiLinks(n)); got != want {
					t.Errorf("%s: %d links to the UI, want %d", page, got, want)
				}
			}
		})
	}
}

// first is the first of ns, nil when none.
func first(ns []*node) *node {
	if len(ns) == 0 {
		return nil
	}
	return ns[0]
}

// The links the pages carry the reader's window, project, PCs and coding
// tool on: the UI's links may get them too, and the route ignores them.
func TestHindsightUIIgnoresTheStickyParameters(t *testing.T) {
	h := newDataHarness(t, withIndex(), withServer(), withDoctor(), withUI(localUI()))
	ck := cookieHdr(h.login())
	const sticky = "?days=30&project=backsight&machines=all&client=codex&tz=UTC"
	resp := h.do("GET", "/system"+sticky, ck...)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /system%s: %d", sticky, resp.StatusCode)
	}
	hrefs := map[string]bool{uiPath + sticky: true}
	for _, a := range uiLinks(parseHTML(t, body(t, resp))) {
		hrefs[a.attr("href")] = true
	}
	if len(hrefs) < 2 {
		t.Fatalf("no link to the UI on the page")
	}
	for href := range hrefs {
		resp := h.do("GET", href, ck...)
		if resp.StatusCode != http.StatusSeeOther {
			t.Errorf("%s: status %d, want 303", href, resp.StatusCode)
			continue
		}
		if loc := resp.Header.Get("Location"); loc != "http://127.0.0.1:19999/" {
			t.Errorf("%s: Location %q, want the UI with no parameter of the dashboard's", href, loc)
		}
		if c := uiCookieOf(resp); c == nil {
			t.Errorf("%s: no hindsight_cp_access cookie", href)
		} else {
			wantAccess(t, c.Value, uiKeyCanary, h.clock.now().Unix())
		}
	}
}

// A value the control plane accepts, worked out apart from the dashboard
// (Node's createHmac('sha256', key).update(ts).digest('base64url'), as the
// control plane's own code signs; openssl gives the same) with a fake key.
func TestUIAccessGoldenVector(t *testing.T) {
	const want = "1765200000.63wPUf-KAHObLP0QfBNLdS4IF3wxbiyi_Zdv836eTWQ"
	if got := uiAccess("fake-ui-key-0123456789", time.Unix(1765200000, 0)); got != want {
		t.Errorf("uiAccess = %q, want %q", got, want)
	}
}

// A HEAD and a browser's prefetch get the redirect only: the key is not
// read, no cookie is set. A real click then signs in; the 303 that sets
// the cookie is never stored.
func TestHindsightUIMintsOnAClickOnly(t *testing.T) {
	var reads atomic.Int64
	ui := HindsightUI{URL: "http://127.0.0.1:19999", Key: func() (string, error) { reads.Add(1); return uiKeyCanary, nil }}
	h := newDataHarness(t, withUI(ui))
	ck := cookieHdr(h.login())
	for name, hdr := range map[string][]string{
		"HEAD":        nil,
		"Sec-Purpose": {"Sec-Purpose", "prefetch;prerender"},
		"Purpose":     {"Purpose", "prefetch"},
		"X-Moz":       {"X-Moz", "prefetch"},
		"X-Purpose":   {"X-Purpose", "preview"},
	} {
		method := "GET"
		if name == "HEAD" {
			method = "HEAD"
		}
		resp := h.do(method, uiPath, append(slices.Clone(ck), hdr...)...)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "http://127.0.0.1:19999/" {
			t.Errorf("%s: status %d Location %q, want 303 to the UI", name, resp.StatusCode, resp.Header.Get("Location"))
		}
		if uiCookieOf(resp) != nil {
			t.Errorf("%s: a hindsight_cp_access cookie is set", name)
		}
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("the key was read %d times before any click", n)
	}
	resp := h.do("GET", uiPath, ck...)
	if uiCookieOf(resp) == nil || reads.Load() != 1 {
		t.Fatalf("a click: cookie %v, key reads %d", uiCookieOf(resp) != nil, reads.Load())
	}
	if cc := resp.Header.Values("Cache-Control"); len(cc) != 1 || cc[0] != "no-store" {
		t.Errorf("Cache-Control %q on the 303 that sets the cookie, want no-store", cc)
	}
}

// A blank key is no key: the UI asks for one. Any other key is signed as
// it is, spaces kept: the server's .env carries it single-quoted, which
// Compose takes literally (render refuses a quote or a newline), so the
// control plane holds exactly the value of secrets.toml.
func TestHindsightUIBlankKey(t *testing.T) {
	for _, key := range []string{"", " ", "\t \n"} {
		h := newDataHarness(t, withUI(HindsightUI{URL: "http://127.0.0.1:19999", Key: func() (string, error) { return key, nil }}))
		if resp := h.do("GET", uiPath, cookieHdr(h.login())...); resp.StatusCode != http.StatusSeeOther || uiCookieOf(resp) != nil {
			t.Errorf("key %q: status %d, cookie %v: want 303 and none", key, resp.StatusCode, uiCookieOf(resp) != nil)
		}
	}
	const spaced = " key with spaces "
	h := newDataHarness(t, withUI(HindsightUI{URL: "http://127.0.0.1:19999", Key: func() (string, error) { return spaced, nil }}))
	c := uiCookieOf(h.do("GET", uiPath, cookieHdr(h.login())...))
	if c == nil {
		t.Fatal("no cookie for a key with spaces")
	}
	wantAccess(t, c.Value, spaced, h.clock.now().Unix())
}
