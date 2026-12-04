package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// A POST the cross-origin check refuses gets a page, not the standard library's bare text: the
// layout with the refusal in its error banner, status 403. It reads nothing from Tower, signed in
// or not, so nothing at all runs there, and it offers no nav or Refresh link, as it does not know
// who sent it.
func TestCrossOriginRefusalIsAPage(t *testing.T) {
	const want = `<p class="banner err">This request came from another site or an old page, so nothing was done; reload the page and try again.</p>`
	for _, c := range []struct {
		path   string
		form   url.Values
		authed bool
	}{
		{"/vm/puck.v2/forceoff", url.Values{"confirm": {"puck.v2"}}, true},
		{"/shares/new", url.Values{"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "smb_on": {"1"}, "access": {"guest-rw"}}, true},
		{"/login", url.Values{"password": {"hunter2"}}, false},
	} {
		t.Run(strings.TrimPrefix(c.path, "/"), func(t *testing.T) {
			ts := newTestServer(t)
			req := httptest.NewRequest(http.MethodPost, "https://tower.example.com"+c.path, strings.NewReader(c.form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			req.Header.Set("Origin", "https://evil.example")
			if c.authed {
				req.AddCookie(ts.cookie)
			}
			w := httptest.NewRecorder()
			ts.h.ServeHTTP(w, req)
			body := w.Body.String()
			if w.Code != http.StatusForbidden {
				t.Fatalf("%d, want 403: %s", w.Code, body)
			}
			if ct := w.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
				t.Errorf("Content-Type %q, want the page's", ct)
			}
			if !strings.Contains(body, want) || !strings.Contains(body, "<title>Refused · Tower</title>") {
				t.Errorf("not the refusal page:\n%s", body)
			}
			if strings.Contains(body, `class="tabs"`) || strings.Contains(body, `class="refresh"`) || strings.Contains(body, "<footer>") {
				t.Errorf("the refusal page shows the signed-in nav:\n%s", body)
			}
			if w.Header().Get("Content-Security-Policy") == "" {
				t.Error("no CSP header")
			}
			if len(w.Result().Cookies()) != 0 {
				t.Errorf("cookies set: %v", w.Result().Cookies())
			}
			if calls := ts.fake.Calls(); len(calls) != 0 {
				t.Fatalf("ran on Tower: %q", calls)
			}
		})
	}
}
