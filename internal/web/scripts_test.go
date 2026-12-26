package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// The two scripts are served as the stylesheet is (under the versioned path, immutable), as
// JavaScript (the pages are nosniff), and every page loads them deferred. The CSP is the one the
// pages had without them: no inline script, no other origin.
func TestScripts(t *testing.T) {
	ts := newTestServer(t)
	page := ts.do(http.MethodGet, "/", nil, true)
	body := page.Body.String()
	for _, name := range []string{"busy.js", "refresh.js"} {
		if tag := `<script src="` + assetPath(name) + `" defer></script>`; strings.Count(body, tag) != 1 {
			t.Errorf("the page does not load %s once, deferred", name)
		}
		w := ts.do(http.MethodGet, assetPath(name), nil, false)
		if ct := w.Header().Get("Content-Type"); w.Code != http.StatusOK || !strings.Contains(ct, "javascript") {
			t.Errorf("%s: %d %q, want 200 and a JavaScript type", name, w.Code, ct)
		}
		if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("%s: Cache-Control %q", name, cc)
		}
	}
	if n := strings.Count(body, "<script"); n != 2 {
		t.Errorf("the page has %d scripts, want the two", n)
	}
	if csp := page.Header().Get("Content-Security-Policy"); csp != "default-src 'self'; img-src 'self'; style-src 'self'; form-action 'self'; frame-ancestors 'none'" {
		t.Errorf("CSP %q", csp)
	}
}

// Refresh leads to the page as it is, a log and its line count included, without the message or
// error of the action that led there; on a page rendered from a POST it leads to the GET page.
func TestRefreshLinkKeepsTheQuery(t *testing.T) {
	ts := newTestServer(t)
	for path, want := range map[string]string{
		"/":                                "/",
		"/?msg=puck+started":               "/",
		"/?err=no":                         "/",
		"/logs?src=bless&n=50&msg=x&err=y": "/logs?n=50&amp;src=bless",
	} {
		if got := refreshLink(ts.do(http.MethodGet, path, nil, true).Body.String()); got != want {
			t.Errorf("%s: Refresh leads to %s, want %s", path, got, want)
		}
	}
	w := ts.do(http.MethodPost, "/shares/new", url.Values{"name": {"Music"}, "path": {"/mnt/hdd/tank"}, "owner": {"studio"}, "smb_on": {"1"},
		"access": {"users"}, "users": {"studio"}}, true)
	if got := refreshLink(w.Body.String()); w.Code != http.StatusOK || got != "/shares" {
		t.Errorf("a refused New share: %d, Refresh leads to %s", w.Code, got)
	}
}

// refreshes is how often body refreshes itself: the seconds on its main, which refresh.js reads. ok
// is false when a browser without scripts gets something else: the same by a meta refresh on a page
// that only shows something, and none on one with a form or a panel, which it would close or empty.
func refreshes(body string) (seconds string, ok bool) {
	attr := func(before string) string {
		_, rest, _ := strings.Cut(body, before)
		v, _, _ := strings.Cut(rest, `"`)
		v, _, _ = strings.Cut(v, ";")
		return v
	}
	if strings.Contains(body, `<main data-refresh="`) {
		seconds = attr(`<main data-refresh="`)
	}
	meta := ""
	if strings.Contains(body, `<noscript><meta http-equiv="refresh" content="`) {
		meta = attr(`<noscript><meta http-equiv="refresh" content="`)
	}
	_, main, _ := strings.Cut(body, "<main")
	main, _, _ = strings.Cut(main, "</main>")
	if strings.Contains(main, "<form") || strings.Contains(main, "popover") {
		return seconds, meta == ""
	}
	return seconds, seconds == meta
}

// A page that refreshes itself does it by the script, or by a meta refresh where scripts are off.
// Both ask for the page without the message that led there, so it is not shown again and again; an
// error stays until the user moves on.
func TestRefreshingPage(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Stdout: []byte("tower-update x\n--towerui--\nwriting\n--towerui--\n")}, tower.ArgvJobStatus...)
	body := ts.do(http.MethodGet, "/job?msg=started&err=careful", nil, true).Body.String()
	if s, ok := refreshes(body); s != "3" || !ok {
		t.Errorf("a running job's page refreshes every %q s (script and meta agree: %v)", s, ok)
	}
	for _, want := range []string{`data-url="/job?err=careful"`, `content="3; url=/job?err=careful"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	ts.fake.Set(runner.Result{Stdout: []byte("tower-update x\n--towerui--\ndone\n--towerui--\n0\n")}, tower.ArgvJobStatus...)
	if s, ok := refreshes(ts.do(http.MethodGet, "/job", nil, true).Body.String()); s != "" || !ok {
		t.Errorf("a finished job's page refreshes every %q s", s)
	}
}
