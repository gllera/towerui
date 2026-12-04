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
