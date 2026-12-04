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
