package tlscert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func paths(t *testing.T) (string, string) {
	d := t.TempDir()
	return filepath.Join(d, "tls.crt"), filepath.Join(d, "tls.key")
}

func leaf(t *testing.T, certFile string) *x509.Certificate {
	t.Helper()
	b, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := pem.Decode(b)
	if p == nil || p.Type != "CERTIFICATE" {
		t.Fatalf("not a PEM certificate: %q", b)
	}
	c, err := x509.ParseCertificate(p.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// With neither file, Ensure makes a self-signed server certificate for the hosts: ECDSA P-256, an
// end entity (a CA certificate serving a site is refused by Firefox), serverAuth, 825 days (the
// longest Apple's browsers accept), the key 0600. A browser that trusts it verifies each host.
func TestEnsureMakesACertificate(t *testing.T) {
	cf, kf := paths(t)
	cert, made, err := Ensure(cf, kf, []string{"192.0.2.10", "toweros"}, now)
	if err != nil || !made || len(cert.Certificate) != 1 {
		t.Fatalf("Ensure: %v made %v", err, made)
	}
	c := leaf(t, cf)
	if _, ok := c.PublicKey.(*ecdsa.PublicKey); !ok || c.IsCA || !c.BasicConstraintsValid ||
		len(c.ExtKeyUsage) != 1 || c.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth || c.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		t.Fatalf("certificate: key %T CA %v usage %v %v", c.PublicKey, c.IsCA, c.ExtKeyUsage, c.KeyUsage)
	}
	if c.NotAfter.Sub(c.NotBefore) > 825*24*time.Hour || c.NotAfter.Before(now.Add(824*24*time.Hour)) || c.NotBefore.After(now) {
		t.Fatalf("validity %v – %v", c.NotBefore, c.NotAfter)
	}
	if ki, err := os.Stat(kf); err != nil || ki.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", err, ki)
	}
	roots := x509.NewCertPool()
	roots.AddCert(c)
	for _, h := range []string{"192.0.2.10", "toweros"} {
		if _, err := c.Verify(x509.VerifyOptions{DNSName: h, Roots: roots, CurrentTime: now}); err != nil {
			t.Errorf("verify %s: %v", h, err)
		}
	}
	if _, err := c.Verify(x509.VerifyOptions{DNSName: "192.0.2.11", Roots: roots, CurrentTime: now}); err == nil {
		t.Error("another address must not verify")
	}
}

// A certificate it made is kept while it names every host and has more than 30 days left; it is
// made again when it ends within 30 days or lacks a host (the host's address changed).
func TestEnsureKeepsAndRenewsItsOwn(t *testing.T) {
	cf, kf := paths(t)
	hosts := []string{"192.0.2.10", "toweros"}
	first, _, err := Ensure(cf, kf, hosts, now)
	if err != nil {
		t.Fatal(err)
	}
	again, made, err := Ensure(cf, kf, hosts, now.Add(24*time.Hour))
	if err != nil || made || Fingerprint(again) != Fingerprint(first) {
		t.Fatalf("kept: %v made %v", err, made)
	}
	late, made, err := Ensure(cf, kf, hosts, now.Add(800*24*time.Hour))
	if err != nil || !made || Fingerprint(late) == Fingerprint(first) {
		t.Fatalf("renewed near its end: %v made %v", err, made)
	}
	moved, made, err := Ensure(cf, kf, []string{"192.0.2.20", "toweros"}, now.Add(800*24*time.Hour))
	if err != nil || !made || Fingerprint(moved) == Fingerprint(late) {
		t.Fatalf("made again for a new address: %v made %v", err, made)
	}
}

// A start that has room for the new key but not for its certificate leaves the pair as it was, none
// or the old one: a new key alone, or beside the old certificate, would be refused by every start
// after it, with room again.
func TestEnsureCutShortIsMadeAgain(t *testing.T) {
	hosts := []string{"192.0.2.10", "toweros"}
	for _, renew := range []bool{false, true} {
		cf, kf := paths(t)
		at, before := now, ""
		if renew {
			c, _, err := Ensure(cf, kf, hosts, now)
			if err != nil {
				t.Fatal(err)
			}
			at, before = now.Add(800*24*time.Hour), Fingerprint(c)
		}
		var was syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &was); err != nil {
			t.Fatal(err)
		}
		// a P-256 key is 241 bytes in PEM, its certificate over 500
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 300, Max: was.Max}); err != nil {
			t.Fatal(err)
		}
		_, _, err := Ensure(cf, kf, hosts, at)
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &was); err != nil {
			t.Fatal(err)
		}
		if err == nil {
			t.Fatalf("renew %v: a certificate cut at 300 bytes was taken", renew)
		}
		left, _ := os.ReadDir(filepath.Dir(kf))
		if renew {
			if c, err := Load(cf, kf); err != nil || Fingerprint(c) != before || len(left) != 2 {
				t.Errorf("a renewal cut short: %v, files %v, want the old pair alone", err, left)
			}
		} else if len(left) != 0 {
			t.Errorf("the failed write left %v", left)
		}
		if _, made, err := Ensure(cf, kf, hosts, at); err != nil || !made {
			t.Errorf("renew %v, with room again: %v, made %v", renew, err, made)
		}
	}
}

// A certificate towerui did not make is loaded as it is, even near its end: it is the operator's.
// One file without the other is refused, never completed.
func TestEnsureLeavesOthersAlone(t *testing.T) {
	cf, kf := paths(t)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "nas", Organization: []string{"Acme"}},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(10 * 24 * time.Hour), IPAddresses: []net.IP{net.ParseIP("192.0.2.99")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, _ := x509.MarshalPKCS8PrivateKey(key)
	if err := os.WriteFile(cf, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kf, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		t.Fatal(err)
	}
	got, made, err := Ensure(cf, kf, []string{"192.0.2.10"}, now)
	if err != nil || made || leaf(t, cf).SerialNumber.Int64() != 7 || len(got.Certificate) != 1 {
		t.Fatalf("an operator's certificate: %v made %v", err, made)
	}

	cf2, kf2 := paths(t)
	if err := os.WriteFile(cf2, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Ensure(cf2, kf2, []string{"192.0.2.10"}, now); err == nil {
		t.Fatal("a certificate without its key must be refused")
	}
	if _, err := os.Stat(kf2); err == nil {
		t.Fatal("the missing key must not be made")
	}
}

// Load reads a pair as it is, made by towerui or not.
func TestLoad(t *testing.T) {
	cf, kf := paths(t)
	made, _, err := Ensure(cf, kf, []string{"toweros"}, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Load(cf, kf)
	if err != nil || Fingerprint(got) != Fingerprint(made) {
		t.Fatalf("Load: %v", err)
	}
	if _, err := Load(cf, filepath.Join(t.TempDir(), "none")); err == nil {
		t.Fatal("a missing key must fail")
	}
}

// Fingerprint is the certificate's SHA-256 as a browser shows it: colon-separated upper-case hex.
func TestFingerprint(t *testing.T) {
	cf, kf := paths(t)
	c, _, err := Ensure(cf, kf, []string{"toweros"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if f := Fingerprint(c); len(f) != 32*3-1 || f[2] != ':' || f != upper(f) {
		t.Fatalf("fingerprint %q", f)
	}
}

func upper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}
