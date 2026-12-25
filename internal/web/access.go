package web

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// AccessVerifier checks the Cf-Access-Jwt-Assertion header cloudflared forwards for an
// Access-protected hostname: RS256 signature by the team's keys, issuer, audience, expiry, email.
type AccessVerifier struct {
	Team, AUD string
	Emails    []string
	CertsURL  string
	Client    *http.Client
	Now       func() time.Time

	fetchMu sync.Mutex // one fetch of the certs at a time, outside mu
	mu      sync.Mutex // keys and next
	keys    map[string]*rsa.PublicKey
	next    time.Time // no fetch of the certs before this
}

func NewAccessVerifier(team, aud string, emails []string) *AccessVerifier {
	return &AccessVerifier{
		Team: team, AUD: aud, Emails: emails,
		CertsURL: "https://" + team + ".cloudflareaccess.com/cdn-cgi/access/certs",
		Client:   &http.Client{Timeout: 10 * time.Second},
		Now:      time.Now,
	}
}

type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*a = many
	return nil
}

func decodeSeg(seg string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func (v *AccessVerifier) Verify(ctx context.Context, token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("access: malformed token")
	}
	var hdr struct{ Alg, Kid string }
	if err := decodeSeg(parts[0], &hdr); err != nil {
		return "", fmt.Errorf("access: header: %w", err)
	}
	if hdr.Alg != "RS256" {
		return "", fmt.Errorf("access: alg %q", hdr.Alg)
	}
	key, err := v.key(ctx, hdr.Kid)
	if err != nil {
		return "", err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", fmt.Errorf("access: signature: %w", err)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig); err != nil {
		return "", errors.New("access: bad signature")
	}
	var c struct {
		Aud   audience `json:"aud"`
		Exp   int64    `json:"exp"`
		Iss   string   `json:"iss"`
		Email string   `json:"email"`
	}
	if err := decodeSeg(parts[1], &c); err != nil {
		return "", fmt.Errorf("access: claims: %w", err)
	}
	switch {
	case c.Iss != "https://"+v.Team+".cloudflareaccess.com":
		return "", fmt.Errorf("access: issuer %q", c.Iss)
	case !slices.Contains(c.Aud, v.AUD):
		return "", errors.New("access: wrong audience")
	case v.Now().Unix() >= c.Exp:
		return "", errors.New("access: token expired")
	}
	for _, e := range v.Emails {
		if strings.EqualFold(e, c.Email) {
			return c.Email, nil
		}
	}
	return "", fmt.Errorf("access: %s is not allowed", c.Email)
}

// key returns the signing key for kid, refetching the team's certs for one it does not know: a
// minute after a fetch that worked at the soonest, and refetchFailed after one that did not, which
// says nothing of kid. The fetch runs outside mu, so a request whose key is known never waits on
// it, and outlives the request that began it, as the next one needs the keys too.
func (v *AccessVerifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if k, _ := v.cached(kid); k != nil {
		return k, nil
	}
	v.fetchMu.Lock()
	defer v.fetchMu.Unlock()
	k, soon := v.cached(kid) // a fetch that ran meanwhile may have brought it
	switch {
	case k != nil:
		return k, nil
	case soon:
		return nil, fmt.Errorf("access: unknown key %q", kid)
	}
	keys, err := v.fetch(context.WithoutCancel(ctx)) // the client's timeout bounds it
	v.mu.Lock()
	v.next = v.Now().Add(refetchFailed)
	if err == nil {
		v.keys, v.next = keys, v.Now().Add(time.Minute)
	}
	v.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("access: unknown key %q", kid)
}

// refetchFailed is the wait after a fetch that failed: short, as until one works nobody signs in,
// but enough that tokens with made-up keys do not have towerui hammer Cloudflare.
const refetchFailed = 5 * time.Second

// cached is the known key for kid, or nil, and whether it is too soon for another fetch.
func (v *AccessVerifier) cached(kid string) (*rsa.PublicKey, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.keys[kid], v.Now().Before(v.next)
}

func (v *AccessVerifier) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.CertsURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := v.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("access: certs: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("access: certs: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Keys []struct{ Kid, Kty, N, E string } `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("access: certs: %w", err)
	}
	out := map[string]*rsa.PublicKey{}
	for _, k := range body.Keys {
		if k.Kty != "RSA" {
			continue
		}
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil {
			continue
		}
		out[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	return out, nil
}
