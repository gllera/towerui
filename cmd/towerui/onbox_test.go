package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/gllera/towerui/internal/towertest"
)

// On a towerOS host (local mode) the state directory, the password's file and the health report
// reach the server from the config; the configured report is the panel's, not hidden.
func TestWebOptionsOnAHost(t *testing.T) {
	env, _ := testEnv(t)
	c := parseConfig(t, `mode = "local"
[state]
dir = "/var/lib/towerui"
[password]
enabled = true
hash_file = "/var/lib/towerui/password.hash"
[health]
report = "/run/towerui/tower-health.report"
`, env)
	opt := webOptions(c, towertest.NewFake(), "v")
	if opt.StateDir != "/var/lib/towerui" || opt.PasswordHashFile != "/var/lib/towerui/password.hash" || opt.PasswordHash != nil ||
		opt.HealthReport != "/run/towerui/tower-health.report" {
		t.Fatalf("state %q hash file %q hash %q health %q", opt.StateDir, opt.PasswordHashFile, opt.PasswordHash, opt.HealthReport)
	}
}

// Without TOWERUI_COOKIE_SECRET serve takes the state directory's secret, made the first time;
// with it, the environment's, and no file is made.
func TestFillSecret(t *testing.T) {
	dir := t.TempDir()
	conf := "[state]\ndir = \"" + dir + "\"\n[password]\nenabled = true\nhash = \"$2a$x\"\n"
	c := parseConfig(t, conf, func(k string) string { return map[string]string{"HOME": "/h"}[k] })
	if err := fillSecret(c); err != nil || len(c.Secret) != 32 {
		t.Fatalf("made: %v %x", err, c.Secret)
	}
	b, err := os.ReadFile(filepath.Join(dir, "cookie-secret"))
	if err != nil || strings.TrimSpace(string(b)) != hex.EncodeToString(c.Secret) {
		t.Fatalf("file: %v %q", err, b)
	}

	dir2 := t.TempDir()
	env, _ := testEnv(t)
	c = parseConfig(t, strings.Replace(conf, dir, dir2, 1), env)
	if err := fillSecret(c); err != nil || hex.EncodeToString(c.Secret) != testSecretHex {
		t.Fatalf("environment: %v %x", err, c.Secret)
	}
	if _, err := os.Stat(filepath.Join(dir2, "cookie-secret")); err == nil {
		t.Fatal("no file is made when the environment gives the secret")
	}
}

func ipnet(s string) net.Addr {
	ip := net.ParseIP(s)
	return &net.IPNet{IP: ip, Mask: net.CIDRMask(24, 8*len(ip))}
}

// The certificate names the listen address and the host's name; an unspecified listen address
// stands for every address of the host but loopback and link-local ones.
func TestCertHosts(t *testing.T) {
	addrs := []net.Addr{ipnet("127.0.0.1"), ipnet("192.0.2.10"), ipnet("::1"), ipnet("fe80::1"), ipnet("2001:db8::10")}
	for _, c := range []struct {
		listen, host string
		want         []string
	}{
		{"192.0.2.10:8443", "toweros", []string{"192.0.2.10", "toweros"}},
		{":8443", "toweros", []string{"192.0.2.10", "2001:db8::10", "toweros"}},
		{"0.0.0.0:8443", "toweros", []string{"192.0.2.10", "2001:db8::10", "toweros"}},
		{"[::]:8443", "", []string{"192.0.2.10", "2001:db8::10"}},
		{"127.0.0.1:8443", "toweros", []string{"127.0.0.1", "toweros"}},
	} {
		if got := certHosts(c.listen, c.host, addrs); !slices.Equal(got, c.want) {
			t.Errorf("certHosts(%q, %q) = %q, want %q", c.listen, c.host, got, c.want)
		}
	}
}

// With [tls] serve's listener speaks TLS with the certificate it made in the state directory, whose
// fingerprint it returns, and a request over it carries r.TLS (so the session cookie is Secure);
// without [tls] it is plain TCP and the fingerprint is "".
func TestListen(t *testing.T) {
	env, _ := testEnv(t)
	dir := t.TempDir()
	c := parseConfig(t, "listen = \"127.0.0.1:0\"\n[state]\ndir = \""+dir+"\"\n[tls]\nself_signed = true\n[password]\nenabled = true\nhash = \"$2a$x\"\n", env)
	ln, fp, err := listen(c, time.Now(), "toweros", nil)
	if err != nil || fp == "" {
		t.Fatalf("listen: %v %q", err, fp)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			http.Error(w, "no TLS", http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, "ok")
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	var seen string
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, // the certificate is self-signed: checked by its fingerprint below
		VerifyConnection: func(cs tls.ConnectionState) error {
			seen = fingerprintOf(cs.PeerCertificates[0])
			return nil
		},
	}}}
	resp, err := client.Get("https://" + ln.Addr().String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "ok" || seen != fp {
		t.Fatalf("TLS: %d %q fingerprint %q want %q", resp.StatusCode, body, seen, fp)
	}
	for _, f := range []string{"tls.crt", "tls.key"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}

	plain := parseConfig(t, "listen = \"127.0.0.1:0\"\n[password]\nenabled = true\nhash = \"$2a$x\"\n", env)
	ln, fp, err = listen(plain, time.Now(), "toweros", nil)
	if err != nil || fp != "" {
		t.Fatalf("plain: %v %q", err, fp)
	}
	ln.Close()
}

func fingerprintOf(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

// set-password writes the bcrypt hash of one line of stdin to [password] hash_file, 0600, by
// rename, into a directory that must exist (on a towerOS host, the mounted dataset: towerui never
// makes it, which would put the hash on the RAM root). It refuses a config without hash_file.
func TestSetPassword(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	file := filepath.Join(state, "password.hash")
	cfg := filepath.Join(dir, "config.toml")
	write := func(text string) {
		if err := os.WriteFile(cfg, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("[password]\nenabled = true\nhash_file = \"" + file + "\"\n")
	var out bytes.Buffer
	if err := setPassword([]string{"-config", cfg}, strings.NewReader("s3cret\n"), &out, bcrypt.MinCost); err == nil {
		t.Fatal("a missing directory must fail")
	}
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := setPassword([]string{"-config", cfg}, strings.NewReader("s3cret\n"), &out, bcrypt.MinCost); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	fi, _ := os.Stat(file)
	if err != nil || fi.Mode().Perm() != 0o600 || bcrypt.CompareHashAndPassword(bytes.TrimSpace(b), []byte("s3cret")) != nil {
		t.Fatalf("hash file: %v %v %q", err, fi.Mode(), b)
	}
	if err := setPassword([]string{"-config", cfg}, strings.NewReader("\n"), &out, bcrypt.MinCost); err == nil {
		t.Fatal("an empty password must fail")
	}
	if b2, _ := os.ReadFile(file); !bytes.Equal(b, b2) {
		t.Fatal("a failed set-password must leave the hash as it was")
	}
	write("[password]\nenabled = true\nhash = \"$2a$x\"\n")
	if err := setPassword([]string{"-config", cfg}, strings.NewReader("s3cret\n"), &out, bcrypt.MinCost); err == nil || !strings.Contains(err.Error(), "hash_file") {
		t.Fatalf("no hash_file: %v", err)
	}
}

// Without --config, the user's config is read, or, when there is none, the system's (on a towerOS
// host /etc/towerui/config.toml, so set-password and check need no flag there); with neither, the
// user's, which the error then names.
func TestDefaultConfigPath(t *testing.T) {
	home, etc := t.TempDir(), t.TempDir()
	user, system := filepath.Join(home, ".config", "towerui", "config.toml"), filepath.Join(etc, "config.toml")
	if p := defaultConfigPath(home, system); p != user {
		t.Fatalf("neither: %q", p)
	}
	if err := os.WriteFile(system, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if p := defaultConfigPath(home, system); p != system {
		t.Fatalf("the system's only: %q", p)
	}
	if err := os.MkdirAll(filepath.Dir(user), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(user, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if p := defaultConfigPath(home, system); p != user {
		t.Fatalf("both: %q", p)
	}
}
