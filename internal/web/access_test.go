package web

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/towertest"
)

var b64 = base64.RawURLEncoding

func jwks(kid string, k *rsa.PublicKey) []byte {
	e := big.NewInt(int64(k.E)).Bytes()
	b, _ := json.Marshal(map[string]any{"keys": []map[string]string{{"kid": kid, "kty": "RSA", "alg": "RS256", "n": b64.EncodeToString(k.N.Bytes()), "e": b64.EncodeToString(e)}}})
	return b
}

func sign(t *testing.T, k *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": kid, "typ": "JWT"})
	c, _ := json.Marshal(claims)
	in := b64.EncodeToString(h) + "." + b64.EncodeToString(c)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return in + "." + b64.EncodeToString(sig)
}

func newTestAccess(t *testing.T) (*AccessVerifier, *rsa.PrivateKey, *atomic.Int32) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Write(jwks("k1", &key.PublicKey))
	}))
	t.Cleanup(srv.Close)
	v := NewAccessVerifier("example", "aud-1", []string{"Me@Example.com"})
	v.CertsURL = srv.URL
	v.Now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	return v, key, &hits
}

func claims(mod func(map[string]any)) map[string]any {
	c := map[string]any{"aud": []string{"aud-1"}, "exp": 1_800_000_600, "iss": "https://example.cloudflareaccess.com", "email": "me@example.com"}
	if mod != nil {
		mod(c)
	}
	return c
}

func TestAccessVerifyOK(t *testing.T) {
	v, key, hits := newTestAccess(t)
	for i := 0; i < 2; i++ {
		email, err := v.Verify(context.Background(), sign(t, key, "k1", claims(nil)))
		if err != nil || email != "me@example.com" {
			t.Fatalf("got %q, %v", email, err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("certs fetched %d times, want 1 (cached)", hits.Load())
	}
	if _, err := v.Verify(context.Background(), sign(t, key, "k1", claims(func(c map[string]any) { c["aud"] = "aud-1" }))); err != nil {
		t.Fatalf("string aud: %v", err)
	}
}

func TestAccessVerifyRejects(t *testing.T) {
	v, key, _ := newTestAccess(t)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"wrong aud":   sign(t, key, "k1", claims(func(c map[string]any) { c["aud"] = []string{"other"} })),
		"expired":     sign(t, key, "k1", claims(func(c map[string]any) { c["exp"] = 1_799_999_999 })),
		"wrong iss":   sign(t, key, "k1", claims(func(c map[string]any) { c["iss"] = "https://evil.cloudflareaccess.com" })),
		"wrong email": sign(t, key, "k1", claims(func(c map[string]any) { c["email"] = "x@example.com" })),
		"bad sig":     sign(t, other, "k1", claims(nil)),
		"unknown kid": sign(t, key, "k2", claims(nil)),
		"garbage":     "a.b",
		"alg none":    b64.EncodeToString([]byte(`{"alg":"none","kid":"k1"}`)) + "." + b64.EncodeToString([]byte(`{}`)) + ".",
	}
	for name, tok := range cases {
		if _, err := v.Verify(context.Background(), tok); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if !strings.HasPrefix(NewAccessVerifier("example", "a", nil).CertsURL, "https://example.cloudflareaccess.com/") {
		t.Error("default certs URL")
	}
}

// The fetch of the certs outlives the request that began it: a phone that goes away while the first
// token after a start waits for the keys must not leave the next request without them.
func TestAccessKeysFetchOutlivesItsRequest(t *testing.T) {
	v, key, hits := newTestAccess(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tok := sign(t, key, "k1", claims(nil))
	for _, ctx := range []context.Context{ctx, context.Background()} {
		if _, err := v.Verify(ctx, tok); err != nil {
			t.Errorf("a valid token: %v", err)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("certs fetched %d times, want 1", hits.Load())
	}
}

// How often the certs are fetched, with a key they lack or that no fetch has brought yet: a minute
// after a fetch that worked, 5 seconds after one that failed, so a valid token is not refused for a
// minute over one lost answer, and a flood of tokens with made-up keys stays a trickle at Cloudflare.
func TestAccessKeysFetchAgain(t *testing.T) {
	v, key, hits := newTestAccess(t)
	up := v.CertsURL
	now := v.Now()
	v.Now = func() time.Time { return now }
	good, unknown := sign(t, key, "k1", claims(nil)), sign(t, key, "k2", claims(nil))
	var fails atomic.Int32
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fails.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(broken.Close)
	for _, c := range []struct {
		what   string
		url    string
		after  time.Duration
		token  string
		ok     bool
		fetch  int32 // fetches that worked, in all
		failed int32 // fetches that failed, in all
	}{
		{"the first fetch fails", broken.URL, 0, good, false, 0, 1},
		{"again at once", up, 0, good, false, 0, 1},
		{"4 s after the failure", up, 4 * time.Second, good, false, 0, 1},
		{"5 s after the failure", up, time.Second, good, true, 1, 1},
		{"a key the certs lack, 59 s after a fetch", up, 59 * time.Second, unknown, false, 1, 1},
		{"the known key meanwhile", up, 0, good, true, 1, 1},
		{"a minute after the fetch", up, time.Second, unknown, false, 2, 1},
		{"and again at once", up, 0, unknown, false, 2, 1},
		{"a later fetch fails", broken.URL, time.Minute, unknown, false, 2, 2},
		{"which loses no known key", up, 0, good, true, 2, 2},
	} {
		v.CertsURL, now = c.url, now.Add(c.after)
		if _, err := v.Verify(context.Background(), c.token); (err == nil) != c.ok || hits.Load() != c.fetch || fails.Load() != c.failed {
			t.Errorf("%s: %v, %d fetches worked and %d failed; want ok %v, %d and %d", c.what, err, hits.Load(), fails.Load(), c.ok, c.fetch, c.failed)
		}
	}
}

// Sign out ends the sign-in it finds. The password's session is towerui's own: its cookie goes and the
// sign-in page is next. An Access one is Cloudflare's, and its token would sign the user in again on
// that page, so the answer, naming no user, leads on to Cloudflare's logout: by a header, with a link
// under it, and never by a redirect, as Chrome holds those of a form to the CSP's form-action and
// Cloudflare's go to another site. A password's cookie the browser holds as well goes too.
func TestSignOut(t *testing.T) {
	v, key, _ := newTestAccess(t)
	s, err := New(Options{Runner: towertest.NewFake(), Access: v, PasswordHash: testHash(), Secret: testSecret, StateDir: t.TempDir(), Version: "v9.9.9-test"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	signOut := func(access bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/logout", nil)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.AddCookie(&http.Cookie{Name: cookieName, Value: s.newSession(testHash())})
		if access {
			r.Header.Set("Cf-Access-Jwt-Assertion", sign(t, key, "k1", claims(nil)))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if c := w.Result().Cookies(); len(c) != 1 || c[0].Name != cookieName || c[0].MaxAge >= 0 {
			t.Errorf("access %v: the password's cookie stays: %v", access, c)
		}
		return w
	}
	if w := signOut(false); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Errorf("a password's session: %d %q, want the sign-in page", w.Code, w.Header().Get("Location"))
	}
	const logout = "/cdn-cgi/access/logout"
	w := signOut(true)
	if body := w.Body.String(); w.Code != http.StatusOK || w.Header().Get("Refresh") != "0; url="+logout ||
		!strings.Contains(body, `<a href="`+logout+`">`) || strings.Contains(body, "me@example.com") || strings.Contains(body, `class="tabs"`) {
		t.Errorf("an Access sign-in: %d, Location %q, Refresh %q, want the page that leads to %s:\n%s", w.Code, w.Header().Get("Location"), w.Header().Get("Refresh"), logout, body)
	}
}
