package dashboard

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// HindsightUI is the Hindsight web UI (its control plane) as this PC knows
// it. Zero: none, the System page does not link to one.
type HindsightUI struct {
	// URL is the UI's address on this PC: http://127.0.0.1:<server.ui_port>
	// for a local server on the Docker runtime; "": no UI on this PC.
	URL string
	// Remote: the memory server is another host; its UI, if it runs one, is
	// there, at an address this PC does not know.
	Remote bool
	// Key reads the UI's access key (secrets.toml's ui_key) at each use. The
	// dashboard signs the browser in with it and never shows it. nil, "" or
	// an error: the link leads to the UI, which asks for the key.
	Key func() (string, error)
}

// The UI's states as the System page shows them (Frame.HindsightUI).
const (
	uiHere   = "here"   // this PC runs the UI: the memory server card links to it
	uiRemote = "remote" // the memory server's host does: the card says so
)

// uiState is the Frame's word for ui.
func uiState(ui HindsightUI) string {
	switch {
	case ui.URL != "":
		return uiHere
	case ui.Remote:
		return uiRemote
	}
	return ""
}

// uiPath is the dashboard route that signs the browser in to the UI. The
// links to it open a new tab; the parameters the pages add to their links
// (window, project, PCs, coding tool) reach it too, and it ignores them.
const uiPath = "/hindsight-ui"

// uiLink is the top bar's link to the UI: uiPath when this PC runs one,
// "" when not.
func uiLink(state string) string {
	if state == uiHere {
		return uiPath
	}
	return ""
}

// The control plane's sign-in cookie (Hindsight 1.2.0, /api/auth/login):
// its name and how long its middleware accepts a value.
const (
	uiCookie    = "hindsight_cp_access"
	uiCookieTTL = 24 * time.Hour
)

// uiAccess is the cookie value the control plane accepts for key at t:
// "<unix seconds>.<base64url, no padding, of HMAC-SHA256(key, seconds)>".
// A value of another format is refused there: the UI shows its login page.
func uiAccess(key string, t time.Time) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(ts))
	return ts + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// loopbackName: a host name the dashboard answers to (the guard admits
// 127.0.0.1 and localhost only).
func loopbackName(host string) bool { return host == "127.0.0.1" || host == "localhost" }

// serveHindsightUI redirects to the UI (303). When the UI is on this PC's
// loopback, it goes to the host name the browser used for the dashboard,
// and with the UI key at hand the browser is signed in first: cookies are
// scoped by host, not port, so the control plane's cookie set here reaches
// it. Elsewhere, without the key, or for a HEAD or a prefetch, the UI asks
// for its key. No UI on this PC: 404.
func (s *Server) serveHindsightUI(w http.ResponseWriter, r *http.Request) {
	ui := s.cfg.HindsightUI
	u, err := url.Parse(ui.URL)
	if ui.URL == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		msg := "This PC runs no Hindsight web UI."
		if ui.Remote {
			msg = "The Hindsight web UI runs on the memory server’s host, not on this PC."
		}
		s.statePage(w, r, http.StatusNotFound, kindNotFound, "Hindsight UI", s.prefsOf(r), msg, 0)
		return
	}
	to := url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}
	if browser, _, err := net.SplitHostPort(r.Host); err == nil && loopbackName(u.Hostname()) && loopbackName(browser) {
		to.Host = browser
		if p := u.Port(); p != "" {
			to.Host = net.JoinHostPort(browser, p)
		}
		// Only a click signs in: a HEAD or a browser's prefetch gets the
		// redirect alone, without the key being read. The 303 is never
		// stored (securityHeaders: Cache-Control no-store).
		if click := r.Method == http.MethodGet && !prefetched(r.Header); click {
			if key := uiKey(ui.Key); key != "" {
				http.SetCookie(w, &http.Cookie{
					Name: uiCookie, Value: uiAccess(key, s.now()), Path: "/", MaxAge: int(uiCookieTTL / time.Second),
					HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: u.Scheme == "https",
				})
			}
		}
	}
	w.Header().Set("Location", to.String())
	w.WriteHeader(http.StatusSeeOther)
}

// uiKey is the UI key read, "" when there is none or it cannot be read.
// The error is dropped unread: it is not shown nor logged.
func uiKey(read func() (string, error)) string {
	if read == nil {
		return ""
	}
	key, err := read()
	if err != nil || strings.TrimSpace(key) == "" {
		return ""
	}
	// Signed as it is, spaces kept: the server's .env carries the key
	// single-quoted, which Compose takes literally (render refuses a quote
	// or a newline), so the control plane holds exactly this value.
	return key
}
