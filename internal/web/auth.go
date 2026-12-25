package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	cookieName = "towerui_session"
	sessionTTL = 30 * 24 * time.Hour
	// passwordUser is the user of a password's session; one Access let in is their email.
	passwordUser = "password"
	// accessLogout is Cloudflare's sign-out, which its edge answers on every host behind Access.
	accessLogout = "/cdn-cgi/access/logout"
)

type ctxKey struct{}

func userFrom(ctx context.Context) (string, bool) {
	u, ok := ctx.Value(ctxKey{}).(string)
	return u, ok
}

// identify accepts a valid Cloudflare Access token, else a valid password session.
func (s *Server) identify(r *http.Request) (string, bool) {
	if s.opt.Access != nil {
		if tok := r.Header.Get("Cf-Access-Jwt-Assertion"); tok != "" {
			email, err := s.opt.Access.Verify(r.Context(), tok)
			if err == nil {
				return email, true
			}
			log.Printf("access token rejected: %v", err)
		}
	}
	if s.passwordOn() {
		if c, err := r.Cookie(cookieName); err == nil && s.checkSession(c.Value) {
			return passwordUser, true
		}
	}
	return "", false
}

func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := s.identify(r)
		if !ok {
			if r.Method == http.MethodGet {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
			} else {
				http.Error(w, "not signed in", http.StatusUnauthorized)
			}
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, user)))
	})
}

// sessionMAC signs a session's payload for the password of hash, so that a session ends when the
// password changes.
func (s *Server) sessionMAC(payload string, hash []byte) []byte {
	m := hmac.New(sha256.New, s.opt.Secret)
	m.Write([]byte("session|" + payload + "|"))
	m.Write(hash)
	return m.Sum(nil)
}

var enc = base64.RawURLEncoding

// newSession is a session signed in with the password of hash.
func (s *Server) newSession(hash []byte) string {
	payload := "password|" + strconv.FormatInt(s.opt.Now().Add(sessionTTL).Unix(), 10)
	return enc.EncodeToString([]byte(payload)) + "." + enc.EncodeToString(s.sessionMAC(payload, hash))
}

func (s *Server) checkSession(v string) bool {
	hash := s.passwordHash()
	if hash == nil {
		return false
	}
	p64, sig64, ok := strings.Cut(v, ".")
	if !ok {
		return false
	}
	payload, err1 := enc.DecodeString(p64)
	sig, err2 := enc.DecodeString(sig64)
	if err1 != nil || err2 != nil || !hmac.Equal(sig, s.sessionMAC(string(payload), hash)) {
		return false
	}
	kind, exp, ok := strings.Cut(string(payload), "|")
	t, err := strconv.ParseInt(exp, 10, 64)
	return ok && kind == "password" && err == nil && s.opt.Now().Unix() < t
}

// loginData is what the sign-in page shows: the password form, or, with Unset, how to set the
// password that is not set yet (its file holds no bcrypt hash).
type loginData struct{ Password, Unset bool }

// passwordOn reports whether password login is configured: a hash, or the file that holds one.
func (s *Server) passwordOn() bool { return s.opt.PasswordHash != nil || s.opt.PasswordHashFile != "" }

// passwordHash is the hash a sign-in and a session are checked against: the configured one, or the file's
// contents now; nil while the file is missing or holds no bcrypt hash.
func (s *Server) passwordHash() []byte {
	if s.opt.PasswordHashFile == "" {
		return s.opt.PasswordHash
	}
	b, err := os.ReadFile(s.opt.PasswordHashFile)
	if h := bytes.TrimSpace(b); err == nil && bytes.HasPrefix(h, []byte("$2")) {
		return h
	}
	return nil
}

func (s *Server) loginState() loginData {
	on := s.passwordOn()
	return loginData{Password: on, Unset: on && s.passwordHash() == nil}
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.identify(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.render(w, r, "login", http.StatusOK, page{Title: "Sign in", Data: s.loginState()})
}

func (s *Server) loginPost(w http.ResponseWriter, r *http.Request) {
	if !s.passwordOn() {
		http.NotFound(w, r)
		return
	}
	// No password set yet: nothing to guess, so the limiter does not count it.
	hash := s.passwordHash()
	if hash == nil {
		s.render(w, r, "login", http.StatusServiceUnavailable, page{Title: "Sign in", Data: loginData{Password: true, Unset: true}})
		return
	}
	ip, now := clientIP(r), s.opt.Now()
	data := loginData{Password: true}
	if !s.limiter.take(ip, now) {
		s.render(w, r, "login", http.StatusTooManyRequests, page{Title: "Sign in", Err: "Too many failed attempts; try again later.", Data: data})
		return
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(r.PostFormValue("password"))) != nil {
		log.Printf("login failed from %s", ip)
		s.render(w, r, "login", http.StatusUnauthorized, page{Title: "Sign in", Err: "Wrong password.", Data: data})
		return
	}
	s.limiter.release(ip)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: s.newSession(hash), Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r), MaxAge: int(sessionTTL.Seconds())})
	log.Printf("login from %s", ip)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// logout ends the password's session, and for a user Access let in leads on to Cloudflare's own
// sign-out: until that, their token signs them in again. It leads there from a page (a Refresh header,
// a link under it) and not by a redirect, as Cloudflare's goes on to another site, which Chrome
// refuses in the redirects of a form under the CSP's form-action.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	if user, _ := userFrom(r.Context()); user != passwordUser {
		w.Header().Set("Refresh", "0; url="+accessLogout)
		nobody := r.WithContext(context.WithValue(r.Context(), ctxKey{}, nil)) // the page names no user and has no nav
		s.render(w, nobody, "signout", http.StatusOK, page{Title: "Sign out", Data: accessLogout})
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// clientIP trusts Cf-Connecting-Ip only from loopback (cloudflared on this host).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if cf := r.Header.Get("Cf-Connecting-Ip"); cf != "" {
			return cf
		}
	}
	return host
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	fails  map[string][]time.Time
}

func newLimiter(max int, window time.Duration) *limiter {
	return &limiter{max: max, window: window, fails: map[string][]time.Time{}}
}

func (l *limiter) prune(ip string, now time.Time) []time.Time {
	var keep []time.Time
	for _, t := range l.fails[ip] {
		if now.Sub(t) < l.window {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(l.fails, ip)
	} else {
		l.fails[ip] = keep
	}
	return keep
}

// take reserves one attempt for ip in a single critical section: it refuses when
// max attempts are already recorded in the window, else records now.
func (l *limiter) take(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	keep := l.prune(ip, now)
	if len(keep) >= l.max {
		return false
	}
	l.fails[ip] = append(keep, now)
	return true
}

// release drops the most recent reservation (a successful login is not a failure).
func (l *limiter) release(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f := l.fails[ip]; len(f) > 1 {
		l.fails[ip] = f[:len(f)-1]
	} else {
		delete(l.fails, ip)
	}
}
