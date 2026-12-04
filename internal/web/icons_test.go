package web

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// svg is an icon as the page renders it, from the map the template draws it from.
func svg(name string) string {
	h, err := icon(name)
	if err != nil {
		panic(err)
	}
	return string(h)
}

// The icons as the pages render them. A dataset's heading opens with its kind, which also says
// whether and where it is mounted; a VM's disk and an encrypted dataset get an icon after the name.
var (
	folderSVG = svg("folder")
	screenSVG = svg("screen")
	lockSVG   = svg("lock")
	unlockSVG = svg("unlock")
	// The last scan's verdict: green clean, red errors or repairs, dim paused, canceled or never.
	scanOKSVG    = svg("scan-ok")
	scanBadSVG   = svg("scan-bad")
	scanPauseSVG = svg("scan-pause")
	scanIdleSVG  = svg("scan-idle")
	scanRunSVG   = svg("scan-run")

	// A pool's free space fragmented enough to slow writes (50% or more).
	warnSVG = svg("warn")

	// A VM row's icons: it starts with Tower, it holds passthrough devices; the button of its panel.
	moreSVG  = svg("more")
	powerSVG = svg("power")
	pciSVG   = svg("pci")

	volIcon = `<span class="kind info" tabindex="0" role="img" aria-label="volume (zvol)">` + svg("drive") + `<span class="tip"><span>volume (zvol)</span></span></span>`
	fsOff   = `<span class="kind info off" tabindex="0" role="img" aria-label="filesystem, not mounted">` + folderSVG + `<span class="tip"><span>filesystem, not mounted</span></span></span>`
)

// The scrub buttons a pool row had before its scan icon opened the scrub panel; the map has no
// such icons, and the tests assert they are gone.
const (
	playSVG  = `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="M8 5.5v13l10.5-6.5z"/></svg>`
	pauseSVG = `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="M8 5v14M16 5v14"/></svg>`
	stopSVG  = `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false"><rect x="6" y="6" width="12" height="12" rx="1.5"/></svg>`
)

// fsAt is a mounted filesystem's kind icon: it says where it is mounted.
func fsAt(where string) string {
	l := "filesystem, mounted at " + where
	return `<span class="kind info" tabindex="0" role="img" aria-label="` + l + `">` + folderSVG + `<span class="tip"><span>` + l + `</span></span></span>`
}

// vmIcon follows the name of a dataset a VM boots from.
func vmIcon(vm string) string {
	l := "The disk " + vm + " boots from"
	return `<span class="tagic info" tabindex="0" role="img" aria-label="` + l + `">` + screenSVG + `<span class="tip"><span>` + l + `</span></span></span>`
}

// An icon is drawn from the map: an SVG in the text colour, hidden from screen readers (its
// control or tip carries the words), around the map's shapes.
func TestIconFromMap(t *testing.T) {
	h, err := icon("lock")
	if err != nil {
		t.Fatal(err)
	}
	if want := `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false">` + iconPaths["lock"] + `</svg>`; string(h) != want {
		t.Errorf("icon(lock) = %s, want %s", h, want)
	}
}

// A name the map does not have fails the page with a template error, so a typo cannot ship as
// a blank icon.
func TestIconTypoFailsRender(t *testing.T) {
	ts := newTestServer(t)
	tmpl, err := parsePage("logs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmpl.Parse(`{{define "content"}}<p>{{icon "lcok"}}</p>{{end}}`); err != nil {
		t.Fatal(err)
	}
	ts.pages["logs"] = tmpl
	w := ts.do("GET", "/logs", nil, true)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "template error") || strings.Contains(w.Body.String(), "<svg") {
		t.Fatalf("an unknown icon: %d %q", w.Code, w.Body.String())
	}
}

// Every icon a template names by a literal is in the map (the names that come from Go, a scan's
// and a protocol's, are rendered by the pool and share tests).
func TestTemplateIconNames(t *testing.T) {
	call := regexp.MustCompile(`\{\{-?\s*icon\s+(?:"([^"]+)"|\(cond\s+\S+\s+"([^"]+)"\s+"([^"]+)"\))`)
	files, err := assets.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range files {
		b, err := assets.ReadFile("templates/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range call.FindAllStringSubmatch(string(b), -1) {
			for _, name := range m[1:] {
				if name == "" {
					continue
				}
				n++
				if _, ok := iconPaths[name]; !ok {
					t.Errorf("%s names icon %q, which the map does not have", f.Name(), name)
				}
			}
		}
	}
	if n < 15 {
		t.Errorf("found only %d icon names in the templates", n)
	}
}
