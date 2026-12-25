package web

import (
	"regexp"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// What of Tower's state could not be read is a banner per part, at the end of the overview,
// Storage and Shares, for the parts each reads: the overview reads no mounts and the Shares tab no
// pools, so the run of banners that ends each page is exactly its own. The VM pages read the state
// too but do not repeat them.
func TestStateErrorBanners(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	setWinXML(ts, t)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("no pool status")}, "zpool", "status", "-p")
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("no mounts")}, tower.ArgvMounts...)
	mounts := `<p class="banner err">mounts: cat /proc/mounts: exit 1: no mounts</p>`
	pools := `<p class="banner err">pools: zpool status -p: exit 1: no pool status</p>`
	lastBanners := regexp.MustCompile(`(?:<p class="banner err">[^<]*</p>)*\s*$`)
	for path, banners := range map[string]string{"/": pools, "/storage": mounts + pools, "/shares": mounts} {
		body := ts.do("GET", path, nil, true).Body.String()
		main, _, ok := strings.Cut(body, "</main>")
		if got := strings.TrimSpace(lastBanners.FindString(main)); !ok || got != banners {
			t.Errorf("%s: the banners ending the page are %q, want %q", path, got, banners)
		}
	}
	for _, path := range []string{"/updates", "/vm/new", "/vm/Desktop%2011/copy", "/vm/Desktop%2011/xml"} {
		if body := ts.do("GET", path, nil, true).Body.String(); strings.Contains(body, "no pool status") || strings.Contains(body, "no mounts") {
			t.Errorf("%s shows the state errors", path)
		}
	}
}

// A browser compiles a pattern attribute with the v flag, under which a bare "-" at the end of a
// class is an error, and then it ignores the attribute: a name the server refuses is sent, and the
// form is lost. Inside a class each "-" is a range or escaped.
func TestPatternsAreValidInABrowser(t *testing.T) {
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
		for _, m := range regexp.MustCompile(`pattern="([^"]*)"`).FindAllStringSubmatch(string(b), -1) {
			n++
			if regexp.MustCompile(`(?:^|[^\\])-\]`).MatchString(m[1]) {
				t.Errorf("%s: %s", f.Name(), m[1])
			}
		}
	}
	if n == 0 {
		t.Error("no template has a pattern")
	}
}

// The manifest is asked for with the browser's cookies: a browser leaves them out of that request
// unless told to, same origin or not, and Cloudflare Access then answers it with its own sign-in.
func TestManifestIsAskedForWithCookies(t *testing.T) {
	ts := newTestServer(t)
	const link = `<link rel="manifest" href="/manifest.webmanifest" crossorigin="use-credentials">`
	if body := ts.do("GET", "/", nil, true).Body.String(); !strings.Contains(body, link) {
		t.Errorf("the page lacks %s", link)
	}
}
