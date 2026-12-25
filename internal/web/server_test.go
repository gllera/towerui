package web

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// argvMentions is the first recorded call whose words, joined with spaces, hold any of secrets; nil
// when none does. A secret must reach Tower on a command's stdin, never in its argv.
func argvMentions(ts *testServer, secrets ...string) []string {
	for _, c := range ts.fake.Calls() {
		line := strings.Join(c, " ")
		if slices.ContainsFunc(secrets, func(s string) bool { return strings.Contains(line, s) }) {
			return c
		}
	}
	return nil
}

var testSecret = []byte(strings.Repeat("s", 32))

// testHash is the bcrypt hash of the test password, hunter2, made once: under -race a hash takes
// about 10 ms, which every server of the package's tests would otherwise pay.
var testHash = sync.OnceValue(func() []byte {
	h, err := bcrypt.GenerateFromPassword([]byte("hunter2"), bcrypt.MinCost)
	if err != nil {
		panic(err)
	}
	return h
})

type testServer struct {
	*Server
	fake   *runnertest.Fake
	guard  *guardRunner // the server's runner, around fake
	h      http.Handler
	cookie *http.Cookie
}

// parallelized holds the tests parallel was called for: true once it made one parallel, false
// for one captureLog keeps serial. A test can build two servers, and a second t.Parallel panics.
var parallelized sync.Map

// parallel runs t alongside the package's other parallel tests, once the serial ones are done,
// unless captureLog keeps it serial. A subtest is left as it is: its parent decides.
func parallel(t *testing.T) {
	if strings.Contains(t.Name(), "/") {
		return
	}
	if _, seen := parallelized.LoadOrStore(t, true); !seen {
		t.Parallel()
	}
}

// newSceneServer is newTestServer on another of towertest's scenes: a fresh towerOS, the rebuilt
// one or the rebuilt one once Restore has run.
func newSceneServer(t *testing.T, scene func() *runnertest.Fake) *testServer {
	t.Helper()
	ts := newTestServer(t)
	ts.fake = scene()
	ts.guard.Runner = ts.fake
	return ts
}

// newTestServer serves the towertest scene, in a parallel test (parallel). Its runner is a
// guardRunner, so every test also fails when a mutation runs without the action lock or a command
// that is not a read runs outside Tower's lock.
func newTestServer(t *testing.T) *testServer {
	t.Helper()
	parallel(t)
	f := towertest.NewFake()
	g := &guardRunner{Runner: f}
	s, err := New(Options{Runner: g, PasswordHash: testHash(), Secret: testSecret, AutoLock: true, Now: func() time.Time { return time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC) },
		Protected: []string{"gateway"}, ISODir: "/mnt/hdd/isos", StateDir: t.TempDir(), Version: "v9.9.9-test"})
	if err != nil {
		t.Fatal(err)
	}
	g.actMu = &s.actMu
	t.Cleanup(func() { g.report(t) })
	ts := &testServer{Server: s, fake: f, guard: g, h: s.Handler()}
	ts.cookie = &http.Cookie{Name: cookieName, Value: s.newSession(testHash())}
	return ts
}

// do sends a request; form values go in the body for POST, which comes same-origin, as a browser
// sends a form on one of Tower's own pages.
func (ts *testServer) do(method, path string, form url.Values, authed bool) *httptest.ResponseRecorder {
	return ts.doCtx(context.Background(), method, path, form, authed)
}

// doCtx is do with the request's context (a short deadline keeps timeout tests fast).
func (ts *testServer) doCtx(ctx context.Context, method, path string, form url.Values, authed bool) *httptest.ResponseRecorder {
	if form == nil {
		form = url.Values{}
	}
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(form.Encode()))
	req.RemoteAddr = "192.0.2.50:5555"
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if authed {
		req.AddCookie(ts.cookie)
	}
	w := httptest.NewRecorder()
	ts.h.ServeHTTP(w, req)
	return w
}

func TestUnauthenticatedGetRedirectsToLogin(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("GET", "/", nil, false)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatalf("got %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := ts.do("POST", "/logout", nil, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("POST unauthenticated: %d", w.Code)
	}
}

func TestLoginFlowAndRateLimit(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("POST", "/login", url.Values{"password": {"hunter2"}}, false)
	if w.Code != http.StatusSeeOther || len(w.Result().Cookies()) != 1 {
		t.Fatalf("login: %d %v", w.Code, w.Result().Cookies())
	}
	c := w.Result().Cookies()[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || !ts.checkSession(c.Value) {
		t.Fatalf("cookie %+v", c)
	}
	for i := 0; i < 5; i++ {
		if w := ts.do("POST", "/login", url.Values{"password": {"wrong"}}, false); w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong password %d: %d", i, w.Code)
		}
	}
	if w := ts.do("POST", "/login", url.Values{"password": {"hunter2"}}, false); w.Code != http.StatusTooManyRequests {
		t.Fatalf("6th attempt: %d, want 429 even with the right password", w.Code)
	}
}

func TestSessionTamperingAndExpiry(t *testing.T) {
	ts := newTestServer(t)
	v := ts.newSession(testHash())
	if ts.checkSession(v+"x") || ts.checkSession("cGFzc3dvcmR8OTk5OTk5OTk5OQ."+strings.Split(v, ".")[1]) {
		t.Fatal("tampered session accepted")
	}
	ts.opt.Now = func() time.Time { return time.Date(2026, 11, 10, 12, 0, 1, 0, time.UTC) }
	if ts.checkSession(v) {
		t.Fatal("expired session accepted")
	}
}

// A POST is refused (403) unless it comes from Tower's own pages: a browser names where a request
// comes from in Sec-Fetch-Site or, too old to send that, in Origin, which must then be this host.
// Another example.com site is same-site, not same-origin, so it is refused too. Nothing of a refused
// request reaches Tower, and the login form is covered as well: a cross-site POST cannot sign in.
func TestCrossOriginPostsRefused(t *testing.T) {
	send := func(ts *testServer, path string, form url.Values, authed bool, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "https://tower.example.com"+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		if authed {
			req.AddCookie(ts.cookie)
		}
		w := httptest.NewRecorder()
		ts.h.ServeHTTP(w, req)
		return w
	}
	shutdown := tower.ArgvShutdown("puck.v2")
	for _, c := range []struct {
		name string
		hdr  map[string]string
		ok   bool
	}{
		{"cross-site", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, false},
		{"same-site", map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://app.example.com"}, false},
		{"foreign Origin without Sec-Fetch-Site", map[string]string{"Origin": "https://app.example.com"}, false},
		{"same-origin", map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "https://tower.example.com"}, true},
		{"own Origin without Sec-Fetch-Site", map[string]string{"Origin": "https://tower.example.com"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ts := newTestServer(t)
			ts.fake.Set(runner.Result{}, locked(shutdown...)...)
			w := send(ts, "/vm/puck.v2/shutdown", nil, true, c.hdr)
			if c.ok {
				if w.Code != http.StatusSeeOther || errOf(t, w) != "" || !ran(ts, shutdown...) {
					t.Fatalf("%d err %q, calls %q", w.Code, errOf(t, w), ts.fake.Calls())
				}
				return
			}
			if w.Code != http.StatusForbidden {
				t.Fatalf("%d, want 403", w.Code)
			}
			if calls := ts.fake.Calls(); len(calls) != 0 {
				t.Fatalf("ran on Tower: %q", calls)
			}
		})
	}
	ts := newTestServer(t)
	w := send(ts, "/login", url.Values{"password": {"hunter2"}}, false, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"})
	if w.Code != http.StatusForbidden || len(w.Result().Cookies()) != 0 {
		t.Fatalf("cross-site login: %d %v, want 403 and no session", w.Code, w.Result().Cookies())
	}
}

// The cross-origin check lets every GET through, from anywhere, which is safe only while no GET
// route changes anything: signed in, each one runs nothing on Tower but reads, and audits nothing.
func TestGetRoutesOnlyRead(t *testing.T) {
	ts := newTestServer(t)
	var gets []string
	ts.routes(func(pattern string, _ http.HandlerFunc) {
		if strings.HasPrefix(pattern, "GET ") {
			gets = append(gets, pattern)
		}
	})
	for _, p := range gets {
		_, path := routePath(t, p)
		before := len(ts.fake.Calls())
		if w := ts.do(http.MethodGet, path, nil, true); w.Code != http.StatusOK && w.Code != http.StatusSeeOther {
			t.Errorf("%s: %d", p, w.Code)
		}
		for _, c := range ts.fake.Calls()[before:] {
			if !isRead(c) || c[0] == "logger" {
				t.Errorf("%s ran %s", p, shown(c))
			}
		}
	}
	t.Logf("%d GET routes", len(gets))
}

func TestOverviewRenders(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("GET", "/", nil, true)
	body := w.Body.String()
	if w.Code != 200 {
		t.Fatalf("code %d: %s", w.Code, body)
	}
	for _, want := range []string{"puck.v2", "Desktop 11", "gateway", "nvme", "hdd", "toweros-20261007.2", "/vm/Desktop%2011", "MemAvailable"} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	if w.Header().Get("Content-Security-Policy") == "" {
		t.Error("no CSP header")
	}
}

func TestRefreshLinkDropsQuery(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/?msg=hello&err=boom", nil, true).Body.String()
	if !strings.Contains(body, `href="/">Refresh`) {
		t.Fatalf("refresh link must be the bare path: %s", body)
	}
	if !strings.Contains(body, "hello") {
		t.Fatal("banner should show once")
	}
}

// A page rendered from a POST (a preview, or a form shown again with its error) has a Refresh link
// to the page it belongs to, never to the POST's own path, which has no GET. Each route's form is
// posted twice: with the action lock free, where every command under Tower's lock fails, so an
// action goes as far as its policy or its command and may show its form again with that error,
// and while another action holds the lock, where every action is refused as busy. A preview, a
// read, renders both times; a New share or Edit form is shown again on the Shares tab the first
// time.
func TestRefreshAfterAPostIsAPage(t *testing.T) {
	refreshRe := regexp.MustCompile(`<a class="refresh" href="([^"]*)">Refresh</a>`)
	// the form again in a card on the tab
	onTab := map[string]string{"/shares/new": "/shares", "/shares/edit": "/shares", "/dataset/create": "/storage"}
	for _, busy := range []bool{false, true} {
		for _, r := range postRoutes {
			name := strings.TrimPrefix(r.path, "/")
			if busy {
				name += "/busy"
			}
			t.Run(name, func(t *testing.T) {
				ts := newTestServer(t)
				setISOs(ts)
				ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
					return runner.Result{Exit: 1, Stderr: []byte("refused")}, underTowerLock(argv), nil
				}
				if busy {
					ts.actMu.Lock()
				}
				w := ts.do(http.MethodPost, r.path, maps.Clone(r.form), true)
				if busy {
					ts.actMu.Unlock()
				}
				if w.Code == http.StatusSeeOther {
					if r.read || (!busy && onTab[r.path] != "") {
						t.Fatalf("a page redirected to %q", location(w))
					}
					return
				}
				m := refreshRe.FindStringSubmatch(w.Body.String())
				if m == nil {
					t.Fatalf("%d: a page without a Refresh link", w.Code)
				}
				want := strings.TrimSuffix(r.path, "/preview")
				if tab, ok := onTab[r.path]; ok {
					want = tab
				}
				if m[1] != want {
					t.Errorf("Refresh leads to %s, want the form's own page %s", m[1], want)
				}
				if g := ts.do(http.MethodGet, m[1], nil, true); g.Code != http.StatusOK {
					t.Errorf("Refresh %s: %d, want 200", m[1], g.Code)
				}
			})
		}
	}
}

func TestOverviewWhenTowerUnreachable(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Func = func(context.Context, []string) (runner.Result, bool, error) {
		return runner.Result{}, true, runner.ErrTransport
	}
	w := ts.do("GET", "/", nil, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Tower unreachable since") {
		t.Fatalf("code %d body %s", w.Code, w.Body.String())
	}
	ts.fake.Func = nil
	if w := ts.do("GET", "/", nil, true); strings.Contains(w.Body.String(), "unreachable") {
		t.Fatal("banner must clear once Tower answers")
	}
}

// A hung zpool status fails only the pools card: the rest renders and there is no banner, which is
// for a Tower that cannot be reached.
func TestOverviewWhenOneCommandHangs(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if !slices.Equal(argv, tower.ArgvZpoolStatus) {
			return runner.Result{}, false, nil
		}
		<-ctx.Done()
		return runner.Result{}, true, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	w := ts.doCtx(ctx, "GET", "/", nil, true)
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "unreachable") {
		t.Fatalf("code %d, banner shown: %s", w.Code, body)
	}
	for _, want := range []string{"pools: zpool status -p timed out after", "toweros-20261007.2", "puck.v2", "Desktop 11", "/vm/gateway"} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
}

func TestStaticAndManifestNeedNoLogin(t *testing.T) {
	ts := newTestServer(t)
	for _, p := range []string{"/static/style.css", "/manifest.webmanifest", "/static/icon-180.png", assetPath("style.css"), assetPath("icon-180.png"), assetPath("fonts/barlow-600.woff2")} {
		if w := ts.do("GET", p, nil, false); w.Code != 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

// Pages link their stylesheet and icons under a content-versioned path that is cached for a year;
// the unversioned paths and the manifest are never cached, so a release cannot be rendered with
// the previous release's stylesheet from a browser or edge cache.
func TestAssetsAreVersioned(t *testing.T) {
	ts := newTestServer(t)
	if len(staticVersion) != 12 {
		t.Fatalf("version %q", staticVersion)
	}
	body := ts.do("GET", "/login", nil, false).Body.String()
	for _, want := range []string{assetPath("style.css"), assetPath("icon.svg"), assetPath("icon-180.png")} {
		if !strings.Contains(body, `href="`+want+`"`) {
			t.Errorf("page lacks %s", want)
		}
	}
	if strings.Contains(body, `href="/static/style.css"`) {
		t.Error("page still links the unversioned stylesheet")
	}
	cases := map[string]string{
		assetPath("style.css"):      "public, max-age=31536000, immutable",
		assetPath("icon-180.png"):   "public, max-age=31536000, immutable",
		"/static/style.css":         "no-cache",
		"/static/icon-180.png":      "no-cache",
		"/manifest.webmanifest":     "no-cache",
		"/static/fonts/LICENSE.txt": "no-cache",
	}
	for p, want := range cases {
		w := ts.do("GET", p, nil, false)
		if w.Code != 200 || w.Header().Get("Cache-Control") != want {
			t.Errorf("%s: %d %q, want %q", p, w.Code, w.Header().Get("Cache-Control"), want)
		}
	}
	if w := ts.do("GET", "/static/000000000000/style.css", nil, false); w.Code != 404 {
		t.Errorf("stale version served: %d", w.Code)
	}
	if m := ts.do("GET", "/manifest.webmanifest", nil, false).Body.String(); !strings.Contains(m, assetPath("icon-180.png")) {
		t.Errorf("manifest icons unversioned: %s", m)
	}
	css := ts.do("GET", assetPath("style.css"), nil, false).Body.String()
	if !strings.Contains(css, "url(fonts/barlow-400.woff2)") {
		t.Error("fonts must be relative so they inherit the version")
	}
}

func TestNewRefusesWithoutLogin(t *testing.T) {
	if _, err := New(Options{Runner: &runnertest.Fake{}, Secret: testSecret}); err == nil {
		t.Fatal("no login method must fail")
	}
}

func TestAccessTokenThroughHandler(t *testing.T) {
	v, key, _ := newTestAccess(t)
	s, err := New(Options{Runner: towertest.NewFake(), Access: v, Secret: testSecret})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	get := func(tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Cf-Access-Jwt-Assertion", tok)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := get(sign(t, key, "k1", claims(nil))); w.Code != 200 || !strings.Contains(w.Body.String(), "Desktop 11") {
		t.Fatalf("valid token: %d", w.Code)
	}
	expired := sign(t, key, "k1", claims(func(c map[string]any) { c["exp"] = 1_700_000_000 }))
	wrongAud := sign(t, key, "k1", claims(func(c map[string]any) { c["aud"] = []string{"other"} }))
	for name, tok := range map[string]string{"expired": expired, "wrong aud": wrongAud} {
		if w := get(tok); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
			t.Errorf("%s: %d %q", name, w.Code, w.Header().Get("Location"))
		}
	}
}

func TestLoginRateLimitIsAtomicUnderConcurrency(t *testing.T) {
	ts := newTestServer(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := ts.do("POST", "/login", url.Values{"password": {"wrong"}}, false)
			mu.Lock()
			codes[w.Code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if codes[http.StatusUnauthorized] > 5 || codes[http.StatusUnauthorized]+codes[http.StatusTooManyRequests] != 20 {
		t.Fatalf("codes %v: at most 5 may reach the password check", codes)
	}
}

func TestSuccessfulLoginConsumesNoSlot(t *testing.T) {
	ts := newTestServer(t)
	for i := 0; i < 4; i++ {
		ts.do("POST", "/login", url.Values{"password": {"wrong"}}, false)
	}
	if w := ts.do("POST", "/login", url.Values{"password": {"hunter2"}}, false); w.Code != http.StatusSeeOther {
		t.Fatalf("correct login: %d", w.Code)
	}
	if w := ts.do("POST", "/login", url.Values{"password": {"wrong"}}, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("5th failure should still reach the check: %d", w.Code)
	}
	if w := ts.do("POST", "/login", url.Values{"password": {"wrong"}}, false); w.Code != http.StatusTooManyRequests {
		t.Fatalf("6th: %d", w.Code)
	}
}

// The footer names the running release, so the deployed version is visible in the UI itself.
func TestFooterShowsVersion(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/", nil, true).Body.String()
	if !strings.Contains(body, "towerui v9.9.9-test") {
		t.Fatalf("no version in the page: %s", body[len(body)-400:])
	}
	if strings.Contains(ts.do("GET", "/login", nil, false).Body.String(), "v9.9.9-test") {
		t.Fatal("the login page tells the version to anyone")
	}
}
