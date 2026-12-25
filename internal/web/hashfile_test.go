package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/gllera/towerui/internal/towertest"
)

// newHashFileServer is a server whose password hash is the file hashFile (towerui set-password's),
// read at each login.
func newHashFileServer(t *testing.T, hashFile string) *testServer {
	t.Helper()
	parallel(t)
	f := towertest.NewFake()
	g := &guardRunner{Runner: f}
	s, err := New(Options{Runner: g, PasswordHashFile: hashFile, Secret: testSecret, Now: func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) },
		StateDir: t.TempDir(), Version: "v9.9.9-test"})
	if err != nil {
		t.Fatal(err)
	}
	g.actMu = &s.actMu
	t.Cleanup(func() { g.report(t) })
	return &testServer{Server: s, fake: f, guard: g, h: s.Handler()}
}

func writeHash(t *testing.T, file, password string) {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(h, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Until a password is set the sign-in page says how to set one and shows no form, and a sign-in
// fails without counting against the limiter; once the file holds a hash its password signs in,
// and a new hash takes effect at the next sign-in, with no restart.
func TestPasswordHashFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "password.hash")
	ts := newHashFileServer(t, file)
	login := func(pw string) *http.Response {
		return ts.do("POST", "/login", url.Values{"password": {pw}}, false).Result()
	}

	body := ts.do("GET", "/login", nil, false).Body.String()
	if !strings.Contains(body, "No password is set") || !strings.Contains(body, "towerui set-password") || strings.Contains(body, `type="password"`) {
		t.Fatalf("no password yet: %s", body)
	}
	for range 7 { // more than the limiter's 5: an unset password is not a failed guess
		if r := login("anything"); r.StatusCode != http.StatusServiceUnavailable || len(r.Cookies()) != 0 {
			t.Fatalf("no password yet: %d %v", r.StatusCode, r.Cookies())
		}
	}
	if err := os.WriteFile(file, []byte("not a hash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := login("not a hash"); r.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a file that holds no bcrypt hash is no password: %d", r.StatusCode)
	}

	writeHash(t, file, "first")
	if body := ts.do("GET", "/login", nil, false).Body.String(); !strings.Contains(body, `type="password"`) {
		t.Fatalf("password set: %s", body)
	}
	if r := login("wrong"); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", r.StatusCode)
	}
	r := login("first")
	if r.StatusCode != http.StatusSeeOther || len(r.Cookies()) != 1 {
		t.Fatalf("right password: %d %v", r.StatusCode, r.Cookies())
	}
	ts.cookie = r.Cookies()[0]
	if w := ts.do("GET", "/", nil, true); w.Code != http.StatusOK {
		t.Fatalf("signed in: %d", w.Code)
	}

	writeHash(t, file, "second")
	if r := login("first"); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the old password after a change: %d", r.StatusCode)
	}
	if r := login("second"); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("the new password: %d", r.StatusCode)
	}
}

// A session holds for the password it was signed in with: once the password changes, in the config
// (hash, read at the start) or in the file (hash_file, read at each request), a cookie from before is
// signed out, as is every session while the file holds no hash.
func TestSessionEndsWithItsPassword(t *testing.T) {
	signedIn := func(ts *testServer) bool { return ts.do("GET", "/logs", nil, true).Code == http.StatusOK }
	signIn := func(ts *testServer, pw string) {
		t.Helper()
		r := ts.do("POST", "/login", url.Values{"password": {pw}}, false).Result()
		if len(r.Cookies()) != 1 {
			t.Fatalf("sign in: %d", r.StatusCode)
		}
		if ts.cookie = r.Cookies()[0]; !signedIn(ts) {
			t.Fatal("not signed in")
		}
	}

	file := filepath.Join(t.TempDir(), "password.hash")
	ts := newHashFileServer(t, file)
	writeHash(t, file, "first")
	signIn(ts, "first")
	writeHash(t, file, "second")
	if signedIn(ts) {
		t.Error("hash_file: a session outlives its password")
	}
	signIn(ts, "second")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if signedIn(ts) {
		t.Error("hash_file: a session holds with no password set")
	}

	ts = newTestServer(t)
	signIn(ts, "hunter2")
	h, err := bcrypt.GenerateFromPassword([]byte("second"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	ts.opt.PasswordHash = h // as a restart with the new hash in the config, the cookie secret the same
	if signedIn(ts) {
		t.Error("hash: a session outlives its password")
	}
}
