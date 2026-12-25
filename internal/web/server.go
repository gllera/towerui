// Package web serves towerui's pages.
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gllera/towerui/internal/health"
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

//go:embed templates static
var assets embed.FS

// staticVersion is a short hash of the embedded static files. Their URLs carry it, so a new
// release never meets a stylesheet or font cached from the last one: Cloudflare caches static
// extensions at its edge and tells browsers to keep them for hours, and a page rendered with
// the previous release's stylesheet looks broken.
var staticVersion = func() string {
	h := sha256.New()
	// the tree is embedded, so the walk has nothing to fail on
	_ = fs.WalkDir(assets, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := assets.ReadFile(p)
		h.Write([]byte(p))
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

// assetPath is the versioned URL of an embedded static file: {{asset "style.css"}}.
func assetPath(name string) string { return "/static/" + staticVersion + "/" + name }

// serveStatic serves /static/<version>/<file> as immutable for a year and /static/<file>
// (kept for old links) with no caching. The home-screen PNG is drawn, not embedded.
func serveStatic(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, "/static/")
	if rest, ok := strings.CutPrefix(p, staticVersion+"/"); ok {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		p = rest
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if p == "icon-180.png" {
		serveIcon(w, r)
		return
	}
	static, _ := fs.Sub(assets, "static")
	r2 := r.Clone(r.Context())
	r2.URL.Path = "/" + p
	r2.URL.RawPath = ""
	http.FileServerFS(static).ServeHTTP(w, r2)
}

type Options struct {
	Runner       runner.Runner
	Access       *AccessVerifier  // nil: Access login disabled
	PasswordHash []byte           // nil: password login disabled, unless PasswordHashFile is set
	Secret       []byte           // HMAC key for session cookies, >= 32 bytes
	HealthReport string           // the host's tower-health.report; "" hides the panel
	AutoLock     bool             // the relock sweep runs (RunSweeps): the pages say so
	ShareRepair  bool             // the share-repair sweep runs (RunSweeps)
	Protected    []string         // VMs never deleted or redefined from the UI
	ISODir       string           // the ISO directory on Tower listed on the New VM form
	StateDir     string           // where deleted VMs' definitions are kept (deleted/<vm>-<stamp>.xml)
	Version      string           // the release, shown in the footer of signed-in pages
	SharePaths   tower.SharePaths // the rendered share files on Tower (zero: the defaults)
	TowerAddr    string           // Tower's address in the shares' connection strings ("" shows "tower")
	Now          func() time.Time

	// PasswordHashFile, when set, holds the password's bcrypt hash (towerui set-password writes
	// it), read at each sign-in and for each session, so a new password needs no restart and ends
	// the old one's sessions; PasswordHash is then unused.
	PasswordHashFile string
}

type Server struct {
	opt     Options
	pages   map[string]*template.Template
	limiter *limiter

	mu        sync.Mutex
	downSince time.Time

	actMu sync.Mutex // held by one mutation from before its fresh-state read until its handler returns (mutate)

	relock   relockState
	repair   repairState
	progress progress
}

// parsePage parses the page templates/<name>.html with the layout and the partials.
func parsePage(name string) (*template.Template, error) {
	return template.New("layout.html").Funcs(funcs).
		ParseFS(assets, "templates/layout.html", "templates/partials.html", "templates/"+name+".html")
}

func New(opt Options) (*Server, error) {
	if opt.Access == nil && opt.PasswordHash == nil && opt.PasswordHashFile == "" {
		return nil, errors.New("web: no login method enabled")
	}
	if len(opt.Secret) < 32 {
		return nil, errors.New("web: secret shorter than 32 bytes")
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	s := &Server{opt: opt, pages: map[string]*template.Template{}, limiter: newLimiter(5, 15*time.Minute), relock: newRelockState(),
		repair: repairState{lastFailed: map[string]string{}}}
	files, err := fs.Glob(assets, "templates/*.html")
	if err != nil {
		return nil, err
	}
	// Every template is a page but the layout and the partials every page is parsed with.
	for _, f := range files {
		name := strings.TrimSuffix(strings.TrimPrefix(f, "templates/"), ".html")
		if name == "layout" || name == "partials" {
			continue
		}
		t, err := parsePage(name)
		if err != nil {
			return nil, err
		}
		s.pages[name] = t
	}
	return s, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /static/", serveStatic)
	mux.HandleFunc("GET /manifest.webmanifest", serveManifest)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.loginPost)
	s.routes(func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.requireAuth(h)) })
	// A POST, the login form's too, must come from Tower's own pages: the cross-origin check
	// refuses one a browser marks as coming from elsewhere (its Sec-Fetch-Site, else an Origin
	// naming another host), another example.com site included, with a page saying so. It lets every
	// GET through, so no GET route may change anything.
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(s.crossOriginRefused))
	return securityHeaders(cop.Handler(mux))
}

// crossOriginRefused answers a POST the cross-origin check refused (403): the layout with the
// refusal in its error banner. It runs before the login is checked and reads nothing from Tower,
// so it names no user and shows no nav.
func (s *Server) crossOriginRefused(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "refused", http.StatusForbidden, page{Title: "Refused",
		Err: "This request came from another site or an old page, so nothing was done; reload the page and try again."})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self'; style-src 'self'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// page is what every template gets.
type page struct {
	Title, User    string
	Version        string // the running release, for the footer
	Msg, Err, Down string
	ErrLog         string // the VM whose QEMU log says more about Err (a start that failed), "" for none
	Self           string // a page rendered from a POST: the GET page it belongs to, where Refresh leads
	Path           string // Self, else the current path without the query
	Here           string // the Refresh link: the page with its query (a log's source), without msg and err
	Again          string // what a page that refreshes itself asks for: Here with its err, shown until the user moves on
	Section        string // the nav tab this page belongs to: overview, storage, shares, logs or updates
	Refresh        int    // the page refreshes itself every so many seconds (refresh.js); 0 = it does not
	Bare           bool   // it has no form or panel, so without scripts a meta refresh may reload it; elsewhere that would close a panel and empty a field
	Health         *healthView
	State          *tower.State
	Data           any
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, status int, p page) {
	q := r.URL.Query()
	if p.Msg == "" {
		p.Msg = q.Get("msg")
	}
	if p.Err == "" {
		p.Err = q.Get("err")
		if vm := q.Get("log"); p.Err != "" && tower.ValidVM(vm) == nil {
			p.ErrLog = vm
		}
	}
	p.Path, p.Here, p.Again = p.Self, p.Self, p.Self
	if p.Self == "" {
		p.Path = r.URL.Path
		q.Del("msg")
		p.Again = pathWith(p.Path, q)
		q.Del("err")
		q.Del("log")
		p.Here = pathWith(p.Path, q)
	}
	p.Section = section(p.Path)
	if u, ok := userFrom(r.Context()); ok {
		p.User, p.Version = u, s.opt.Version
	}
	if p.Down == "" && p.User != "" {
		p.Down = s.downBanner()
	}
	var buf bytes.Buffer
	if err := s.pages[name].ExecuteTemplate(&buf, "layout", p); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	buf.WriteTo(w)
}

// pathWith is path with the query q, bare when it is empty.
func pathWith(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

// state gathers all of Tower's state (10 s budget), as every action decides on, and tracks since
// when Tower is unreachable.
func (s *Server) state(ctx context.Context) (*tower.State, error) {
	return s.stateFor(ctx, tower.All)
}

// stateFor is state reading only the sections need names (tower.GatherWith): what a page renders,
// or a sweep looks at before it takes the action lock and reads everything.
func (s *Server) stateFor(ctx context.Context, need tower.Sections) (*tower.State, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	st, err := tower.GatherWith(ctx, s.opt.Runner, s.opt.SharePaths, need)
	if err != nil {
		log.Printf("gather: %v", err)
	}
	s.reached(err == nil)
	return st, err
}

// reached keeps the down banner's clock: a read that could not reach Tower starts it, unless it
// runs already, and one that did stops it.
func (s *Server) reached(ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case ok:
		s.downSince = time.Time{}
	case s.downSince.IsZero():
		s.downSince = s.opt.Now()
	}
}

func (s *Server) downBanner() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.downSince.IsZero() {
		return ""
	}
	return "Tower unreachable since " + s.downSince.Local().Format("Jan 2 15:04:05")
}

type healthView struct {
	OK      bool
	Reasons []string
	Age     string
}

func (s *Server) health() *healthView {
	if s.opt.HealthReport == "" {
		return nil
	}
	rep, err := health.Load(s.opt.HealthReport)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return &healthView{Reasons: []string{err.Error()}}
	}
	ok, reasons := rep.Verdict(s.opt.Now())
	return &healthView{OK: ok, Reasons: reasons, Age: s.opt.Now().Sub(rep.Now).Round(time.Second).String()}
}

// tab is one of the nav's sections: its page's path, its name (the Section of the pages under it,
// which the nav marks as the current one) and its label.
type tab struct{ Path, Name, Label string }

// tabs are the nav's sections, in order. The first one, the overview, also holds every page under
// none of the others: the VM pages (new, copy, XML) belong to the overview they are reached from.
var tabs = []tab{
	{"/", "overview", "Overview"},
	{"/storage", "storage", "Storage"},
	{"/shares", "shares", "Shares"},
	{"/logs", "logs", "Logs"},
	{"/updates", "updates", "Updates"},
}

// section maps a path to its nav tab's name.
func section(path string) string {
	for _, t := range tabs[1:] {
		if path == t.Path || strings.HasPrefix(path, t.Path+"/") { // a path, never a query (page.Path)
			return t.Name
		}
	}
	return tabs[0].Name
}
