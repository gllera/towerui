package web

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/tower"
)

// postRoutes is a row for every POST route but /logout, each with a minimal form that passes the
// checks made before the action lock (a typed confirmation, a passphrase). An action must be
// refused while another holds the lock; a read (a preview) must not be.
var postRoutes = []struct {
	path string
	form url.Values
	read bool
}{
	{"/tower/restart", url.Values{"confirm": {"tower"}}, false},
	{"/tower/poweroff", url.Values{"confirm": {"tower"}}, false},
	{"/vm/new/preview", newForm, true},
	{"/vm/new", newForm, false},
	{"/vm/Desktop%2011/copy/preview", url.Values{"name": {"win-next"}}, true},
	{"/vm/Desktop%2011/copy", url.Values{"name": {"win-next"}, "uuid": {testUUID}, "xml": {"<domain/>"}}, false},
	{"/vm/Desktop%2011/xml", url.Values{"xml": {"<domain/>"}}, false},
	{"/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, false},
	{"/vm/Desktop%2011/start", nil, false},
	{"/vm/puck/unlock-start", url.Values{"dataset": {puckDisk}, "passphrase": {"correct horse"}}, false},
	{"/vm/puck.v2/shutdown", nil, false},
	{"/vm/puck.v2/forceoff", url.Values{"confirm": {"puck.v2"}}, false},
	{"/vm/Desktop%2011/autostart", url.Values{"on": {"1"}}, false},
	{"/backup/restore", url.Values{"replica": {"hdd/backups/nvme"}, "name": {"restored"}}, false},
	{"/pool/hdd/scrub/start", nil, false},
	{"/pool/nvme/scrub/pause", nil, false},
	{"/pool/nvme/scrub/cancel", nil, false},
	{"/snapshot/create", url.Values{"dataset": {"nvme/vms/Desktop 11"}}, false},
	{"/snapshot/destroy", url.Values{"dataset": {"nvme/vms/Desktop 11"}, "snap": {"ui-20261010-1200"}, "confirm": {"ui-20261010-1200"}}, false},
	{"/snapshot/rollback", url.Values{"dataset": {"nvme/vms/Desktop 11"}, "snap": {"cutover"}, "confirm": {"Desktop 11"}}, false},
	{"/dataset/unlock", url.Values{"dataset": {puckDisk}, "passphrase": {"correct horse"}}, false},
	{"/dataset/lock", url.Values{"dataset": {puckDisk}}, false},
	{"/dataset/create", url.Values{"parent": {"hdd/tank"}, "name": {"new"}}, false},
	{"/dataset/delete", url.Values{"dataset": {"hdd/tank"}, "confirm": {"hdd/tank"}}, false},
	{"/shares/new", url.Values{"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "smb_on": {"1"}, "access": {"guest-rw"}}, false},
	{"/shares/edit", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "access": {"guest-rw"}}, false},
	{"/shares/unshare", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}}, false},
	{"/shares/smbpasswd", url.Values{"user": {"studio"}, "passphrase": {"correct horse"}, "passphrase2": {"correct horse"}}, false},
	{"/shares/smbpasswd/remove", url.Values{"user": {"studio"}}, false},
	{"/updates/back", url.Values{"id": {"toweros-20261001.1"}, "confirm": {"toweros-20261001.1"}}, false},
	{"/updates/install", url.Values{"id": {"toweros-20261012.1"}, "confirm": {"toweros-20261012.1"}}, false},
}

// While another action holds the lock, every action is refused as busy before it reads anything:
// Tower sees only the audit line of the refusal. A preview is only a read, and is answered.
func TestEveryActionIsRefusedWhileAnotherRuns(t *testing.T) {
	// The table covers every POST route but /logout, so a new route cannot go untested (a new
	// value under an existing {action} wildcard needs no row of its own).
	mux, posts := http.NewServeMux(), map[string]bool{}
	newTestServer(t).routes(func(pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, h)
		if strings.HasPrefix(pattern, "POST ") && pattern != "POST /logout" {
			posts[pattern] = false
		}
	})
	for _, r := range postRoutes {
		_, p := mux.Handler(httptest.NewRequest(http.MethodPost, r.path, nil))
		if _, ok := posts[p]; !ok {
			t.Errorf("row %s is no POST route but /logout (matches %q)", r.path, p)
		}
		posts[p] = true
	}
	for p, covered := range posts {
		if !covered {
			t.Errorf("%s has no row in postRoutes", p)
		}
	}

	for _, r := range postRoutes {
		t.Run(strings.TrimPrefix(r.path, "/"), func(t *testing.T) {
			ts := newTestServer(t)
			setISOs(ts) // newForm's ISO is listed, so the New VM preview is one
			ts.actMu.Lock()
			defer ts.actMu.Unlock()
			w := ts.do(http.MethodPost, r.path, maps.Clone(r.form), true)
			calls, busy := ts.fake.Calls(), strings.Contains(errShown(t, w), "another action is running")
			if r.read {
				if w.Code != http.StatusOK || busy {
					t.Fatalf("a preview refused while busy: %d %q", w.Code, errShown(t, w))
				}
				for _, c := range calls {
					if underTowerLock(c) || c[0] == "logger" {
						t.Errorf("a preview ran %q", c)
					}
				}
				return
			}
			if !busy {
				t.Fatalf("not refused as busy: %d %q", w.Code, errShown(t, w))
			}
			if len(calls) != 1 || len(calls[0]) != 4 || calls[0][0] != "logger" || !strings.HasSuffix(calls[0][3], "-> failed: "+tower.ErrBusy.Error()) {
				t.Fatalf("Tower saw more than the busy refusal's audit line: %q", calls)
			}
		})
	}
}

// forged sends a signed-in POST as another site's page could make it: the session rides along,
// and the browser says the request is cross-site. It is the one place that knows what the CSRF
// defence checks.
func (ts *testServer) forged(path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.AddCookie(ts.cookie)
	w := httptest.NewRecorder()
	ts.h.ServeHTTP(w, req)
	return w
}

// routePath is a pattern's path with its wildcards filled from the scene.
func routePath(t *testing.T, pattern string) (method, path string) {
	t.Helper()
	method, path, _ = strings.Cut(pattern, " ")
	path = strings.NewReplacer("{$}", "", "{name}", "puck.v2", "{pool}", "nvme", "{action}", "start").Replace(path)
	if strings.Contains(path, "{") {
		t.Fatalf("%s: no value for its wildcard", pattern)
	}
	return method, path
}

// Every signed-in route sends a request without a session to the login page (GET) or refuses it
// (401), and refuses a forged POST (403), with nothing run on Tower. Without a session, the handler
// serves only what a reference mux of those routes plus the static files, the manifest and the
// login page would: on every route's path, a path below it and one beside it, and a few others.
// A route registered straight on the mux is seen only on those paths.
func TestEveryRouteNeedsLoginAndCSRF(t *testing.T) {
	ts := newTestServer(t)
	var patterns []string
	ts.routes(func(pattern string, _ http.HandlerFunc) { patterns = append(patterns, pattern) })
	signedOut := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		ts.h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	for _, p := range patterns {
		method, path := routePath(t, p)
		w := signedOut(method, path)
		switch {
		case method == http.MethodGet && (w.Code != http.StatusSeeOther || location(w) != "/login"):
			t.Errorf("%s without a session: %d %q, want the login page", p, w.Code, location(w))
		case method != http.MethodGet && w.Code != http.StatusUnauthorized:
			t.Errorf("%s without a session: %d, want 401", p, w.Code)
		}
		if method == http.MethodPost {
			if w := ts.forged(path); w.Code != http.StatusForbidden {
				t.Errorf("%s forged: %d, want 403", p, w.Code)
			}
		}
	}

	ref := http.NewServeMux()
	mark := func(kind string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("X-Ref", kind) }
	}
	for _, p := range patterns {
		ref.Handle(p, mark("route"))
	}
	for _, p := range []string{"GET /static/", "GET /manifest.webmanifest", "GET /login", "POST /login"} {
		ref.Handle(p, mark("public"))
	}
	type probe struct{ method, path string }
	var probes []probe
	for _, path := range []string{"/static/style.css", assetPath("style.css"), "/manifest.webmanifest", "/login"} {
		probes = append(probes, probe{http.MethodGet, path})
	}
	paths := map[string]bool{}
	for _, path := range []string{"/nope", "/static", "/login/x", "/debug/pprof/", "/metrics", "/healthz", "/api/vms", "/.env"} {
		paths[path] = true
	}
	for _, p := range patterns { // each route's path, a path below it and one beside it
		_, path := routePath(t, p)
		paths[path], paths[strings.TrimSuffix(path, "/")+"/x"], paths[path[:strings.LastIndex(path, "/")]+"/x"] = true, true, true
	}
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
			probes = append(probes, probe{m, path})
		}
	}
	for _, pr := range probes {
		rw := httptest.NewRecorder()
		ref.ServeHTTP(rw, httptest.NewRequest(pr.method, pr.path, nil))
		want, why := rw.Code, "as no route"
		switch rw.Header().Get("X-Ref") {
		case "route":
			want, why = http.StatusUnauthorized, "as a signed-in route"
			if pr.method == http.MethodGet {
				want = http.StatusSeeOther
			}
		case "public":
			want, why = http.StatusOK, "served"
		}
		if w := signedOut(pr.method, pr.path); w.Code != want {
			t.Errorf("%s %s without a session: %d, want %d %s", pr.method, pr.path, w.Code, want, why)
		}
	}
	if calls := ts.fake.Calls(); len(calls) != 0 {
		t.Fatalf("ran on Tower: %q", calls)
	}
	t.Logf("%d routes, %d probes without a session", len(patterns), len(probes))
}
