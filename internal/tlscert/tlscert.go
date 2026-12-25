// Package tlscert keeps towerui's own TLS certificate: self-signed, for a towerOS host with
// nothing in front of towerui to serve HTTPS for it.
package tlscert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	org = "towerui" // the Organization of a certificate towerui made: the only kind it replaces
	// lifetime is the longest validity Apple's browsers accept for a server certificate.
	lifetime    = 825 * 24 * time.Hour
	renewBefore = 30 * 24 * time.Hour
)

// Load reads the PEM certificate and key as they are.
func Load(certFile, keyFile string) (tls.Certificate, error) {
	c, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("tls: %w", err)
	}
	return c, nil
}

// Ensure returns the pair in certFile and keyFile. It makes a new self-signed one for hosts (IP
// addresses or names) when neither file exists, or when the pair is towerui's own and ends within
// 30 days of now or does not name every host; made reports a new pair. One file without the other
// is an error, and a pair towerui did not make is loaded as it is, never replaced.
func Ensure(certFile, keyFile string, hosts []string, now time.Time) (tls.Certificate, bool, error) {
	_, cerr := os.Stat(certFile)
	_, kerr := os.Stat(keyFile)
	certGone, keyGone := errors.Is(cerr, fs.ErrNotExist), errors.Is(kerr, fs.ErrNotExist)
	switch {
	case certGone && keyGone:
		c, err := makePair(certFile, keyFile, hosts, now)
		return c, err == nil, err
	case certGone != keyGone:
		return tls.Certificate{}, false, fmt.Errorf("tls: %s and %s: one exists without the other; give both or neither", certFile, keyFile)
	case cerr != nil:
		return tls.Certificate{}, false, fmt.Errorf("tls: %w", cerr)
	case kerr != nil:
		return tls.Certificate{}, false, fmt.Errorf("tls: %w", kerr)
	}
	c, err := Load(certFile, keyFile)
	if err != nil {
		return c, false, err
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return tls.Certificate{}, false, fmt.Errorf("tls: %s: %w", certFile, err)
	}
	if ours(leaf) && (!now.Add(renewBefore).Before(leaf.NotAfter) || !namesAll(leaf, hosts)) {
		c, err := makePair(certFile, keyFile, hosts, now)
		return c, err == nil, err
	}
	return c, false, nil
}

// Fingerprint is the certificate's SHA-256 as browsers show it: upper-case hex, colon-separated.
func Fingerprint(c tls.Certificate) string {
	if len(c.Certificate) == 0 {
		return ""
	}
	sum := sha256.Sum256(c.Certificate[0])
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

func ours(c *x509.Certificate) bool {
	return slices.Contains(c.Subject.Organization, org) && c.Issuer.String() == c.Subject.String()
}

func namesAll(c *x509.Certificate, hosts []string) bool {
	return !slices.ContainsFunc(hosts, func(h string) bool { return c.VerifyHostname(h) != nil })
}

// makePair writes a new key and its certificate and returns them. Both are written whole beside
// their names before either is renamed: a write cut short by a full pool leaves the pair as it was,
// none or the old one, where a new key without its certificate would be refused by every later start.
func makePair(certFile, keyFile string, hosts []string, now time.Time) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	cn := "towerui"
	if len(hosts) > 0 {
		cn = hosts[0]
	}
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn, Organization: []string{org}},
		NotBefore:             now.Add(-time.Hour), // a host clock a little behind the browser's
		NotAfter:              now.Add(-time.Hour).Add(lifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, // an end entity: Firefox refuses a CA certificate serving a site
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tpl.IPAddresses = append(tpl.IPAddresses, ip)
		} else {
			tpl.DNSNames = append(tpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	kder, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	ktmp, err := writeBeside(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder}), 0o600)
	if err != nil {
		return tls.Certificate{}, err
	}
	defer func() { _ = os.Remove(ktmp) }() // a no-op once renamed
	ctmp, err := writeBeside(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	if err != nil {
		return tls.Certificate{}, err
	}
	defer func() { _ = os.Remove(ctmp) }()
	if err := os.Rename(ktmp, keyFile); err != nil {
		return tls.Certificate{}, fmt.Errorf("tls: %w", err)
	}
	if err := os.Rename(ctmp, certFile); err != nil {
		return tls.Certificate{}, fmt.Errorf("tls: %w", err)
	}
	return Load(certFile, keyFile)
}

// writeBeside writes b, with mode, to a temporary file in name's directory, for a rename over name.
func writeBeside(name string, b []byte, mode os.FileMode) (string, error) {
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("tls: %w", err)
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(name)+".*")
	if err != nil {
		return "", fmt.Errorf("tls: %w", err)
	}
	err = f.Chmod(mode)
	if err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("tls: %w", err)
	}
	return f.Name(), nil
}
