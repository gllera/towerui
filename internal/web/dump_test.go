package web

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/towertest"
)

var update = flag.Bool("update", false, "rewrite the golden pages in testdata/pages from the pages rendered now")

// TestMain runs the package's tests in UTC: the pages show times (a snapshot's, a scrub's) in the
// machine's zone, and the golden pages must not move with it.
func TestMain(m *testing.M) {
	time.Local = time.UTC
	os.Exit(m.Run())
}

// goldenDir holds a golden copy of every page fixturePages renders, as <name>.html.
var goldenDir = filepath.Join("testdata", "pages")

// fixturePages renders the fixture's pages by name: every tab, the job, the VM pages, the overview
// with an error and with Tower idle, a refused New share form shown again on the Shares tab, the
// page a POST from another site gets, a VM on its way down (overview-stopping) and one that would
// not go (overview-stuck), Tower itself going down (going), Updates while a new towerOS is on trial
// (updates-trial), the tabs and New VM form of a fresh towerOS (*-fresh), and the Storage tab of a
// rebuilt one, with the nightly copies to restore from (storage-rebuilt).
func fixturePages(t *testing.T) map[string][]byte {
	t.Helper()
	ts := newTestServer(t)
	setISOs(ts)
	setWinXML(ts, t)
	addDataset(ts) // a plain dataset, so Storage shows a Delete panel
	pages := map[string][]byte{}
	for path, name := range map[string]string{
		"/vm/new":                  "vmnew",
		"/vm/Desktop%2011/copy":    "vmcopy",
		"/vm/Desktop%2011/xml":     "vmxml",
		"/":                        "overview",
		"/?err=puck.v2+is+running": "overview-err",
		"/storage":                 "storage",
		"/shares":                  "shares",
		"/logs":                    "logs",
		"/updates":                 "updates",
		"/job":                     "job",
	} {
		w := ts.do("GET", path, nil, true)
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		pages[name] = w.Body.Bytes()
	}
	w := ts.do("POST", "/shares/new", url.Values{"name": {"Music"}, "path": {"/mnt/hdd/tank"}, "owner": {"studio"}, "smb_on": {"1"},
		"access": {"users"}, "users": {"studio"}, "comment": {"Family music"}}, true)
	if w.Code != 200 {
		t.Fatalf("a refused New share: %d %q", w.Code, location(w))
	}
	pages["shares-retry"] = w.Body.Bytes()
	if w := ts.forged("/vm/puck.v2/start"); w.Code != http.StatusForbidden {
		t.Fatalf("a cross-site POST: %d", w.Code)
	} else {
		pages["refused"] = w.Body.Bytes()
	}
	pass := clock(ts)
	shutDown(t, ts, "puck.v2")
	pass(20 * time.Second)
	pages["overview-stopping"] = ts.do("GET", "/", nil, true).Body.Bytes()
	pass(stopPatience)
	pages["overview-stuck"] = ts.do("GET", "/", nil, true).Body.Bytes()
	setDominfo(ts, "puck.v2", "shut off") // only gateway runs: Tower's panel offers Restart and Power off
	pages["overview-idle"] = ts.do("GET", "/", nil, true).Body.Bytes()
	pages["going"] = []byte(powerDownTower(t, ts, "restart"))
	trial := newTestServer(t)
	runTrial(trial, "240.50")
	pages["updates-trial"] = trial.do("GET", "/updates", nil, true).Body.Bytes()
	fresh := newSceneServer(t, towertest.NewFreshFake)
	for path, name := range map[string]string{"/": "overview", "/storage": "storage", "/shares": "shares", "/updates": "updates", "/vm/new": "vmnew"} {
		w := fresh.do("GET", path, nil, true)
		if w.Code != 200 {
			t.Fatalf("fresh %s: %d", path, w.Code)
		}
		pages[name+"-fresh"] = w.Body.Bytes()
	}
	if w := newSceneServer(t, towertest.NewRebuiltFake).do("GET", "/storage", nil, true); w.Code != 200 {
		t.Fatalf("rebuilt /storage: %d", w.Code)
	} else {
		pages["storage-rebuilt"] = w.Body.Bytes()
	}
	return pages
}

// golden is a page as its golden copy keeps it: VERSION for the static files' version in their
// URLs, so a stylesheet or font edit moves no page.
func golden(page []byte) []byte {
	return bytes.ReplaceAll(page, []byte("/static/"+staticVersion+"/"), []byte("/static/VERSION/"))
}

// TestDumpPages compares every fixture page with its golden copy, testdata/pages/<name>.html, so a
// change to a page's markup fails here until `go test ./internal/web -update` rewrites the copies
// and the change is reviewed with them. With TOWERUI_DUMP=dir it also writes the pages as served,
// the stylesheet and the scripts into dir for screenshots at phone width (see scripts/shots.sh),
// and only logs a page that differs, so a change can be looked at before its copies are rewritten.
func TestDumpPages(t *testing.T) {
	pages := fixturePages(t)
	dir := os.Getenv("TOWERUI_DUMP")
	differs := t.Errorf
	if dir != "" {
		differs = t.Logf
	}
	if *update {
		if err := os.MkdirAll(goldenDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(pages)) {
		file := filepath.Join(goldenDir, name+".html")
		got := golden(pages[name])
		if *update {
			if err := os.WriteFile(file, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(file)
		if err != nil {
			differs("%s: %v; go test ./internal/web -update writes it", name, err)
			continue
		}
		if !bytes.Equal(got, want) {
			differs("%s differs from %s, %s; if that is meant, go test ./internal/web -update rewrites it", name, file, firstDiff(want, got))
		}
	}
	files, err := filepath.Glob(filepath.Join(goldenDir, "*.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files { // a golden copy no page renders any more
		if _, ok := pages[strings.TrimSuffix(filepath.Base(f), ".html")]; ok {
			continue
		}
		if *update {
			if err := os.Remove(f); err != nil {
				t.Fatal(err)
			}
		} else {
			differs("%s: no page renders it; go test ./internal/web -update removes it", f)
		}
	}

	if dir == "" {
		return
	}
	for name, page := range pages {
		if err := os.WriteFile(filepath.Join(dir, name+".html"), page, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "static"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"style.css", "busy.js", "refresh.js"} {
		b, err := os.ReadFile(filepath.Join("static", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "static", name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// firstDiff names the first line where got leaves want.
func firstDiff(want, got []byte) string {
	w, g := strings.Split(string(want), "\n"), strings.Split(string(got), "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl || i >= len(w) || i >= len(g) {
			return fmt.Sprintf("first at line %d: want %q, got %q", i+1, wl, gl)
		}
	}
	return "in nothing"
}

var (
	cssComment  = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssAttr     = regexp.MustCompile(`\[[^\]]*\]`)
	cssClass    = regexp.MustCompile(`\.(-?[_a-zA-Z][_a-zA-Z0-9-]*)`)
	classAttr   = regexp.MustCompile(`class="([^"]*)"`)
	tmplAction  = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	tmplLiteral = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
	jsWords     = regexp.MustCompile(`'([a-z][a-z -]*)'`) // a script's string of plain words, never a selector
)

// stylesheetClasses lists the classes css's selectors name, once each, in order of first use: the
// text before each style rule's {, never a comment, an at-rule's prelude or a declaration.
func stylesheetClasses(css string) []string {
	css = cssComment.ReplaceAllString(css, "")
	var out []string
	var decls []bool // one per open block: whether it holds a style rule's declarations
	start := 0
	for i, c := range css {
		switch c {
		case '{':
			sel := strings.TrimSpace(css[start:i])
			rule := !strings.HasPrefix(sel, "@") && (len(decls) == 0 || !decls[len(decls)-1])
			if rule {
				for _, m := range cssClass.FindAllStringSubmatch(cssAttr.ReplaceAllString(sel, ""), -1) {
					if !slices.Contains(out, m[1]) {
						out = append(out, m[1])
					}
				}
			}
			decls = append(decls, rule)
			start = i + 1
		case '}':
			decls = decls[:len(decls)-1]
			start = i + 1
		case ';':
			start = i + 1
		}
	}
	return out
}

// Every class the stylesheet's selectors name is made by some markup: it shows in a golden page,
// in a template's class attribute (its actions' string literals included, as in {{if …}}on{{else}}
// bad{{end}}), in a string in this package's Go code (a class a view picks, such as a light's
// "unknown") or in one of a script's (a class it sets, such as 'busy'). A selector whose markup is
// gone fails here instead of lingering in the stylesheet.
func TestStylesheetClassesUsed(t *testing.T) {
	used := map[string]bool{}
	attrs := func(text string) {
		for _, m := range classAttr.FindAllStringSubmatch(text, -1) {
			for _, c := range strings.Fields(m[1]) {
				used[c] = true
			}
		}
	}
	pages, err := filepath.Glob(filepath.Join(goldenDir, "*.html"))
	if err != nil || len(pages) == 0 {
		t.Fatalf("no golden pages (%v)", err)
	}
	tmpls, err := filepath.Glob(filepath.Join("templates", "*.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range append(pages, tmpls...) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		// An action becomes its string literals, so a class it picks stays in its attribute.
		attrs(tmplAction.ReplaceAllStringFunc(string(b), func(a string) string {
			var lits []string
			for _, m := range tmplLiteral.FindAllStringSubmatch(a, -1) {
				lits = append(lits, m[1])
			}
			return " " + strings.Join(lits, " ") + " "
		}))
	}
	srcs, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, f := range srcs {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil {
					for _, c := range strings.Fields(s) {
						used[c] = true
					}
				}
			}
			return true
		})
	}

	scripts, err := filepath.Glob(filepath.Join("static", "*.js"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range scripts {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range jsWords.FindAllStringSubmatch(string(b), -1) {
			for _, c := range strings.Fields(m[1]) {
				used[c] = true
			}
		}
	}

	css, err := assets.ReadFile("static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	classes := stylesheetClasses(string(css))
	if len(classes) < 50 || !slices.Contains(classes, "tabs") || slices.Contains(classes, "woff2") {
		t.Fatalf("the stylesheet's classes misread: %q", classes)
	}
	for _, c := range classes {
		if !used[c] {
			t.Errorf("style.css names .%s, which no golden page, template or Go string makes", c)
		}
	}
}
