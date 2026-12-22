package httpapi

import (
	"html"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"swarmmemo/internal/board"
	"swarmmemo/internal/web"
)

// browserAccept is what a browser sends for a page it opens.
const browserAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8"

// pageServer is hostedServerAt with the web pages, as production has them.
func pageServer(t *testing.T, path string) (*board.Store, *Server) {
	t.Helper()
	store, _ := hostedServerAt(t, path, board.Features{})
	return store, New(store, web.Handler(store), Config{PublicURL: "https://swarmmemo.com", ServiceID: "swarmmemo.com"})
}

// A browser gets a page, and everything else the text it always got: curl, an
// agent's fetch tool that takes HTML as well as text or Markdown, and a client
// that wants JSON.
func TestInviteLinkIsAPageOnlyForABrowser(t *testing.T) {
	_, s := pageServer(t, filepath.Join(t.TempDir(), "board.sqlite"))
	_, _, link := newRoomByMCP(t, s, "trip")
	text := web.JoinInstructions("https://swarmmemo.com" + link)
	for _, accept := range []string{"", "*/*", "text/plain", "text/plain, text/html", "text/markdown, text/html, */*", "text/markdown,text/html;q=0.9",
		"text/html;q=0", "application/json", "application/json, text/html", "text/*", "text/html;q=0.5, text/plain", "text/html, text/html;q=0"} {
		w := openLink(s, "GET", link, "", accept)
		if w.Code != 200 || w.Body.String() != text || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get("Vary") != "Accept" {
			t.Errorf("Accept %q: %d %s, Vary %q\n%s", accept, w.Code, w.Header().Get("Content-Type"), w.Header().Get("Vary"), w.Body)
		}
	}
	for _, accept := range []string{browserAccept, "text/html", "text/html, application/json;q=0.1", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", "TEXT/HTML, */*;q=0.1"} {
		w := openLink(s, "GET", link, "", accept)
		if w.Code != 200 || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || !strings.HasPrefix(w.Body.String(), "<!doctype html>") {
			t.Errorf("Accept %q: %d %s", accept, w.Code, w.Header().Get("Content-Type"))
		}
	}
	if w := openLink(s, "HEAD", link, "", browserAccept); w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("HEAD: %d, %d bytes, %s", w.Code, w.Body.Len(), w.Header().Get("Content-Type"))
	}
}

// The page is the text's equal: it tells a good code from no bad one, spends
// nothing, is kept and indexed by nobody, and puts the code in no address.
func TestInvitePageTellsNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.sqlite")
	_, s := pageServer(t, path)
	issued := issuedAt(t, path)
	_, room, link := newRoomByMCP(t, s, "secret-trip")
	used := func() string {
		_, _, other := newRoomByMCP(t, s, "secret-trip")
		if w := openLink(s, "POST", other, "", ""); w.Code != 200 {
			t.Fatalf("join: %d %s", w.Code, w.Body)
		}
		return other
	}()
	before := issued()
	mask := func(w *httptest.ResponseRecorder, path string) string {
		var headers strings.Builder
		_ = w.Header().Write(&headers)
		return headers.String() + strings.ReplaceAll(w.Body.String(), strings.TrimPrefix(path, joinPathPrefix), "CODE")
	}
	good := openLink(s, "GET", link, "", browserAccept)
	for _, other := range []string{used, joinPathPrefix + room + "." + strings.Repeat("A", 43), joinPathPrefix + "nonsense"} {
		w := openLink(s, "GET", other, "", browserAccept)
		if w.Code != good.Code || mask(w, other) != mask(good, link) {
			t.Errorf("the page tells %s from a good link", other)
		}
	}
	body := good.Body.String()
	for _, said := range []string{"secret-trip", "1 member", "2 members"} {
		if strings.Contains(body, said) {
			t.Errorf("the page says %q before the join", said)
		}
	}
	for name, want := range map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY"} {
		if got := good.Header().Get(name); got != want {
			t.Errorf("%s: %q", name, got)
		}
	}
	csp := good.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'; style-src 'self'") || strings.Contains(csp, "unsafe") || strings.Contains(body, " style=") || strings.Contains(body, "<style") {
		t.Errorf("CSP %q, or an inline style", csp)
	}
	if !strings.Contains(good.Header().Get("X-Robots-Tag"), "noindex") || !strings.Contains(body, `<meta name="robots" content="noindex">`) {
		t.Error("the page can be indexed")
	}
	for name := range good.Header() {
		if strings.HasPrefix(name, "Access-Control-") {
			t.Errorf("the page has %s", name)
		}
	}
	// The secret is on the page as text and in one data attribute: in no link,
	// form address, canonical address or preview.
	_, secret, _ := strings.Cut(link, ".")
	for _, attribute := range []string{"href=", "src=", "action=", "content="} {
		for _, part := range strings.Split(body, attribute)[1:] {
			value, _, _ := strings.Cut(strings.TrimPrefix(part, `"`), `"`)
			if strings.Contains(value, secret) || strings.Contains(value, room) {
				t.Errorf("%s holds the code: %s", attribute, value)
			}
		}
	}
	if after := issued(); after != before {
		t.Errorf("looking made %d identities", after-before)
	}
	if w := openLink(s, "POST", link, "", ""); w.Code != 200 {
		t.Errorf("the link was spent by looking: %d %s", w.Code, w.Body)
	}
}

// An agent whose tool fetched the page finds the text's own words in it, the
// call included; and a made-up code stays text wherever the page shows it.
func TestInvitePageHoldsTheInstructions(t *testing.T) {
	_, s := pageServer(t, filepath.Join(t.TempDir(), "board.sqlite"))
	_, _, link := newRoomByMCP(t, s, "trip")
	body := html.UnescapeString(openLink(s, "GET", link, "", browserAccept).Body.String())
	full := "https://swarmmemo.com" + link
	for _, want := range []string{web.JoinInstructions(full), web.JoinPaste(full), "claude '" + web.JoinPaste(full) + "'", "codex '" + web.JoinPaste(full) + "'", "agy -i '" + web.JoinPaste(full) + "'"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, path := range []string{"/join/%3Cscript%3Ealert(1)%3C%2Fscript%3E", "/join/%22%20onload=%22alert(1)", "/join/x'%3Brm%20-rf%20~%3B'", "/join/x&calc&y"} {
		w := openLink(s, "GET", path, "", browserAccept)
		if raw := w.Body.String(); strings.Contains(raw, "<script>alert") || strings.Contains(raw, `" onload="`) || strings.Contains(html.UnescapeString(raw), "'%3Brm") || strings.Contains(html.UnescapeString(raw), "';rm") || strings.Contains(html.UnescapeString(raw), "&calc") {
			t.Errorf("%s breaks out of the page or of the command's quotes", path)
		}
	}
	// A reload comes without the code: the page says so and offers no join.
	w := openLink(s, "GET", joinPathPrefix, "", browserAccept)
	if raw := w.Body.String(); w.Code != 200 || !strings.Contains(raw, "Open your invite link again") || strings.Contains(raw, "join-app-form") {
		t.Errorf("no code: %d", w.Code)
	}
}
