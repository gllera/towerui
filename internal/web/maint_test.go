package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

func location(w interface{ Header() http.Header }) string { return w.Header().Get("Location") }

// audited reports whether line was sent to Tower's syslog with logger -t towerui.
func audited(ts *testServer, line string) bool {
	return runs(ts, []string{"logger", "-t", "towerui", line}) > 0
}

func TestStoragePage(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("GET", "/storage", nil, true)
	body := w.Body.String()
	for _, want := range []string{"nvme/vms/puck.v2", `@cutover</span><span class="tag">protected</span>`, "Backups (read-only)", "hdd/backups/nvme", ">Snapshot<"} {
		if !strings.Contains(body, want) {
			t.Errorf("storage lacks %q", want)
		}
	}
	if strings.Count(body, `action="/snapshot/destroy"`) != 1 {
		t.Errorf("only Desktop 11's ui- snapshot is destroyable; got %d forms", strings.Count(body, `action="/snapshot/destroy"`))
	}
}

// The last scan sits next to the scrub button as fields, not a folded raw line: idle hdd shows
// when its scrub finished, how long it took and its errors; the scrubbing nvme shows none.
func TestLastScanBesideScrubButton(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	hdd := body[strings.Index(body, `id="pool-hdd"`):]
	hdd = hdd[:strings.Index(hdd, "</section>")]
	// The row ends with the scan icon, which is the scrub control: it opens a panel with the
	// status and the action in words, so nothing on the row reads as starting or stopping the
	// pool itself.
	for _, w := range []string{
		`<button class="scan ok" popovertarget="scrub-hdd" title="Scrub hdd" aria-label="Scrub hdd: Last scrub 2026-10-06 09:36, took 7h 32m, 0 errors">` + scanOKSVG + `</button>`,
		`<div class="modal narrow" id="scrub-hdd" popover>`,
		`<div class="head"><h3>Scrub hdd</h3><button class="link" popovertarget="scrub-hdd" popovertargetaction="hide">Close</button></div>`,
		`<p class="scanlines"><span>Last scrub 2026-10-06 09:36</span><span>took 7h 32m</span><span>0 errors</span></p>`,
		`<form method="post" action="/pool/hdd/scrub/start"><input type="hidden" name="back" value="/storage"><button>Start scrub</button></form>`,
	} {
		if !strings.Contains(hdd, w) {
			t.Errorf("hdd lacks %q: %s", w, hdd)
		}
	}
	for _, gone := range []string{`class="acts"`, playSVG, pauseSVG, stopSVG, `title="Start scrub"`} {
		if strings.Contains(body, gone) {
			t.Errorf("storage still has the bare scrub icons (%q)", gone)
		}
	}
	after := hdd
	// One icon, green for a clean scrub, and its day; the rest is in its tip, each fact once (not
	// zpool's line too, which says the same).
	// The status is said once, in the panel: the button has no tip repeating it.
	if strings.Contains(hdd, `<span class="tip"><span>Last scrub`) {
		t.Errorf("hdd's row repeats the panel's status in a tip: %s", hdd)
	}
	for _, w := range []string{`<p class="scanlines"><span>Last scrub 2026-10-06 09:36</span><span>took 7h 32m</span><span>0 errors</span></p>`} {
		if !strings.Contains(after, w) {
			t.Errorf("hdd lacks %q after its button: %s", w, after)
		}
	}
	if strings.Contains(hdd, "scrub repaired 0B in") {
		t.Errorf("hdd's tip repeats zpool's line: %s", hdd)
	}
	if strings.Contains(body, "Last scan</summary>") || strings.Contains(hdd, `class="bad"`) {
		t.Errorf("hdd: no fold and nothing marked bad: %s", hdd)
	}
	nvme := body[strings.Index(body, `id="pool-nvme"`):]
	nvme = nvme[:strings.Index(nvme, "</section>")]
	if want := `<button class="scan idle" popovertarget="scrub-nvme" title="Scrub nvme" aria-label="Scrub nvme: Scrub running since 2026-10-10 10:00, 33% done, 00:40:46 to go">` + scanRunSVG; !strings.Contains(nvme, want) || strings.Contains(nvme, "Scan details") {
		t.Errorf("scrubbing nvme: the running badge, and no Scan details fold: %s", nvme)
	}
	if !strings.Contains(nvme, `<button>Pause scrub</button>`) || !strings.Contains(nvme, `<button>Cancel scrub</button>`) || strings.Contains(nvme, `>Start scrub<`) {
		t.Errorf("scrubbing nvme: its panel offers Pause and Cancel in words: %s", nvme)
	}
	// Errors or repairs turn the icon red and are marked in the tip; a canceled scrub and a
	// never-scrubbed pool get the dim icon and say so.
	for line, wants := range map[string][]string{
		"scrub repaired 1.5M in 00:00:12 with 2 errors on Sat Oct 10 10:00:00 2026":        {`<button class="scan bad" popovertarget="scrub-hdd" title="Scrub hdd" aria-label="Scrub hdd: Last scrub 2026-10-10 10:00, took 12s, 2 errors, repaired 1.5M">` + scanBadSVG, "<span>took 12s</span>", `<span class="bad">2 errors</span>`, `<span class="bad">repaired 1.5M</span>`},
		"scrub repaired 64K in 00:00:12 with 0 errors on Sat Oct 10 10:00:00 2026":         {`<button class="scan bad" `, `<span>0 errors</span><span class="bad">repaired 64K</span>`},
		"scrub repaired 0B in 1 days 02:56:42 with 799 errors on Sat Oct 10 10:00:00 2026": {`<button class="scan bad" `, "<span>took 1d 2h</span>", `<span class="bad">799 errors</span>`},
		// what a resilver wrote is a disk brought up to date, not damage repaired
		"resilvered 601M in 00:00:01 with 0 errors on Sat Oct 10 10:00:00 2026": {`<button class="scan ok" `, `<span>0 errors</span><span>resilvered 601M</span>`},
		"resilvered 601M in 00:00:01 with 3 errors on Sat Oct 10 10:00:00 2026": {`<button class="scan bad" `, `<span class="bad">3 errors</span><span>resilvered 601M</span>`},
		"scrub canceled on Sat Oct 10 10:00:00 2026":                            {`<button class="scan idle" popovertarget="scrub-hdd" title="Scrub hdd" aria-label="Scrub hdd: Last scrub canceled 2026-10-10 10:00">` + scanIdleSVG + `</button>`, `<p class="scanlines"><span>Last scrub canceled 2026-10-10 10:00</span></p>`},
		"none requested": {`<button class="scan idle" popovertarget="scrub-hdd" title="Scrub hdd" aria-label="Scrub hdd: Never scrubbed">` + scanIdleSVG + `</button>`, `<p class="scanlines"><span>Never scrubbed</span></p>`},
	} {
		old := "  scan: scrub repaired 0B in 07:32:17 with 0 errors on Tue Oct  6 09:36:01 2026\n"
		if !strings.Contains(towertest.ZpoolStatusOut, old) {
			t.Fatal("fixture changed: hdd's scan line not found")
		}
		ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ZpoolStatusOut, old, "  scan: "+line+"\n", 1))}, tower.ArgvZpoolStatus...)
		body := ts.do("GET", "/storage", nil, true).Body.String()
		hdd := body[strings.Index(body, `id="pool-hdd"`):]
		hdd = hdd[:strings.Index(hdd, "</section>")]
		for _, w := range wants {
			if !strings.Contains(hdd, w) {
				t.Errorf("%q: hdd lacks %q: %s", line, w, hdd)
			}
		}
	}
}

func TestScrubPause(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{}, locked("zpool", "scrub", "-p", "nvme")...)
	w := ts.do("POST", "/pool/nvme/scrub/pause", nil, true)
	if errOf(t, w) != "" || !ran(ts, "zpool", "scrub", "-p", "nvme") {
		t.Fatalf("err %q", errOf(t, w))
	}
	if w := ts.do("POST", "/pool/tank/scrub/start", nil, true); !strings.Contains(errOf(t, w), "no pool") {
		t.Fatalf("unknown pool: %q", errOf(t, w))
	}
	// Its answer is on the page the form was on: both show the pools.
	for back, want := range map[string]string{"/": "/?", "/storage": "/storage?", "": "/storage?", "https://evil.example/": "/storage?"} {
		w := ts.do("POST", "/pool/nvme/scrub/pause", url.Values{"back": {back}}, true)
		if errOf(t, w) != "" || !strings.HasPrefix(location(w), want) {
			t.Errorf("back %q: %q", back, location(w))
		}
	}
	for path, back := range map[string]string{"/": "/", "/storage": "/storage"} {
		if body := ts.do("GET", path, nil, true).Body.String(); !strings.Contains(body, `action="/pool/nvme/scrub/pause"><input type="hidden" name="back" value="`+back+`">`) {
			t.Errorf("%s's scrub form does not come back to it", path)
		}
	}
}

// A paused scrub offers Cancel next to Resume; an idle pool offers neither Cancel nor Pause.
func TestPausedScrubCanBeCancelled(t *testing.T) {
	ts := newTestServer(t)
	running := "  scan: scrub in progress since Sat Oct 10 10:00:00 2026\n" +
		"\t1311419616848 / 1969083654144 scanned at 1073741824/s, 655709808424 / 1969083654144 issued at 536870912/s\n" +
		"\t0 repaired, 33.30% done, 00:40:46 to go\n"
	paused := "  scan: scrub paused since Sat Oct 10 10:30:00 2026\n" +
		"\tscrub started on Sat Oct 10 10:00:00 2026\n" +
		"\t1311419616848 / 1969083654144 scanned, 655709808424 / 1969083654144 issued, 0 repaired, 33.30% done\n"
	if !strings.Contains(towertest.ZpoolStatusOut, running) {
		t.Fatal("fixture changed: nvme's scan block not found")
	}
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ZpoolStatusOut, running, paused, 1))}, tower.ArgvZpoolStatus...)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	if !strings.Contains(body, `<button>Resume scrub</button>`) || strings.Contains(body, "Pause scrub") {
		t.Fatalf("paused nvme: want Resume and no Pause: %s", body)
	}
	if strings.Count(body, `action="/pool/nvme/scrub/cancel"`) != 1 || strings.Contains(body, `action="/pool/hdd/scrub/cancel"`) {
		t.Fatalf("want one Cancel, for the paused nvme only: %s", body)
	}
	// Beside the buttons: the pause icon, dim, and how far it got.
	if want := `<button class="scan idle" popovertarget="scrub-nvme" title="Scrub nvme" aria-label="Scrub nvme: Paused since 2026-10-10 10:30, 33% done">` + scanPauseSVG + `</button>`; !strings.Contains(body, want) || !strings.Contains(body, `<p class="scanlines"><span>Paused since 2026-10-10 10:30</span><span>33% done</span></p>`) {
		t.Errorf("paused nvme lacks %q", want)
	}
	ts.fake.Set(runner.Result{}, locked("zpool", "scrub", "-s", "nvme")...)
	if w := ts.do("POST", "/pool/nvme/scrub/cancel", nil, true); errOf(t, w) != "" || !ran(ts, "zpool", "scrub", "-s", "nvme") {
		t.Fatalf("cancel: err %q", errOf(t, w))
	}
}

func TestSnapshotCreate(t *testing.T) {
	ts := newTestServer(t)
	// Desktop 11 has this minute's name. Were puck.v2 a copy of it, deleting Desktop 11 would promote
	// puck.v2, and zfs refuses that when the two have a snapshot of one name.
	argv := locked("zfs", "snapshot", "-r", "nvme/vms/puck.v2@ui-20261010-1200-2")
	ts.fake.Set(runner.Result{}, argv...)
	w := ts.do("POST", "/snapshot/create", url.Values{"dataset": {"nvme/vms/puck.v2"}, "recursive": {"on"}}, true)
	if errOf(t, w) != "" || !slices.ContainsFunc(ts.fake.Calls(), func(c []string) bool { return slices.Equal(c, argv) }) {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
	// Desktop 11 below nvme/vms has this minute's name: zfs takes a recursive snapshot everywhere or
	// nowhere, so the name must be free on every dataset below.
	argv = locked("zfs", "snapshot", "-r", "nvme/vms@ui-20261010-1200-2")
	ts.fake.Set(runner.Result{}, argv...)
	w = ts.do("POST", "/snapshot/create", url.Values{"dataset": {"nvme/vms"}, "recursive": {"on"}}, true)
	if errOf(t, w) != "" || runs(ts, argv) == 0 {
		t.Fatalf("a name taken below: err %q", errOf(t, w))
	}
	argv = locked("zfs", "snapshot", "nvme/vms@ui-20261010-1200")
	ts.fake.Set(runner.Result{}, argv...)
	w = ts.do("POST", "/snapshot/create", url.Values{"dataset": {"nvme/vms"}}, true)
	if errOf(t, w) != "" || runs(ts, argv) == 0 {
		t.Fatalf("not recursive, the name below is no matter: err %q", errOf(t, w))
	}
	before := len(ts.fake.Calls())
	w = ts.do("POST", "/snapshot/create", url.Values{"dataset": {"hdd"}, "recursive": {"on"}}, true)
	if errOf(t, w) == "" {
		t.Fatal("recursive snapshot of hdd must be refused")
	}
	for _, c := range ts.fake.Calls()[before:] {
		if slices.Contains(c, "snapshot") {
			t.Fatalf("zfs snapshot ran: %q", c)
		}
	}
	w = ts.do("POST", "/snapshot/create", url.Values{"dataset": {"hdd/backups/nvme"}}, true)
	if !strings.Contains(errOf(t, w), "backups") {
		t.Fatalf("backups: %q", errOf(t, w))
	}
}

func TestSnapshotDestroy(t *testing.T) {
	ts := newTestServer(t)
	ds, snap := "nvme/vms/Desktop 11", "ui-20261010-1200"
	ts.fake.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo(ds, snap)...)
	ts.fake.Set(runner.Result{}, locked(tower.ArgvDestroySnapshot(ds, snap)...)...)
	w := ts.do("POST", "/snapshot/destroy", url.Values{"dataset": {ds}, "snap": {snap}, "confirm": {snap}}, true)
	if errOf(t, w) != "" || !ran(ts, tower.ArgvDestroySnapshot(ds, snap)...) {
		t.Fatalf("err %q", errOf(t, w))
	}
	ts.fake.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo(ds, "cutover")...)
	w = ts.do("POST", "/snapshot/destroy", url.Values{"dataset": {ds}, "snap": {"cutover"}, "confirm": {"cutover"}}, true)
	if !strings.Contains(errOf(t, w), "only ui-") || ran(ts, tower.ArgvDestroySnapshot(ds, "cutover")...) {
		t.Fatalf("protected: %q", errOf(t, w))
	}
}

func TestRollbackStartsJob(t *testing.T) {
	ts := newTestServer(t)
	ds := "nvme/vms/Desktop 11"
	launch := tower.ArgvStartJob(tower.ArgvRollback("Desktop 11", ds, "cutover"))
	ts.fake.Set(runner.Result{}, launch...)
	w := ts.do("POST", "/snapshot/rollback", url.Values{"dataset": {ds}, "snap": {"cutover"}, "confirm": {"Desktop 11"}}, true)
	if errOf(t, w) != "" || !strings.HasPrefix(location(w), "/job") {
		t.Fatalf("err %q location %q", errOf(t, w), location(w))
	}
	if !slices.ContainsFunc(ts.fake.Calls(), func(c []string) bool { return slices.Equal(c, launch) }) {
		t.Fatal("job not launched")
	}
	if !audited(ts, "password rollback nvme/vms/Desktop 11@cutover -> started") {
		t.Fatalf("a launch is audited as started, not ok: %q", ts.fake.Calls())
	}
	w = ts.do("POST", "/snapshot/rollback", url.Values{"dataset": {"nvme/vms/puck.v2"}, "snap": {"cutover"}, "confirm": {"puck.v2"}}, true)
	if !strings.Contains(errOf(t, w), "puck.v2 is running") {
		t.Fatalf("running VM: %q", errOf(t, w))
	}
}

func TestUpdatesAndInstall(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/updates", nil, true).Body.String()
	if !strings.Contains(body, "toweros-20261012.1") || strings.Count(body, `action="/updates/install"`) != 2 {
		t.Fatalf("updates page: %s", body)
	}
	// The running version says so in the row's figures; every other staged version can be installed.
	for _, want := range []string{
		`<h3>toweros-20261012.1</h3>`,
		`<h3>toweros-20261015.1</h3>`,
		`<p class="readout"><span>running</span></p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("updates page lacks %q", want)
		}
	}
	if strings.Contains(body, "smoke") {
		t.Error("no smoke wording")
	}
	launch := tower.ArgvStartJob(tower.ArgvInstall("toweros-20261012.1"))
	ts.fake.Set(runner.Result{}, launch...)
	w := ts.do("POST", "/updates/install", url.Values{"id": {"toweros-20261012.1"}, "confirm": {"toweros-20261012.1"}}, true)
	if errOf(t, w) != "" || !strings.HasPrefix(location(w), "/job") {
		t.Fatalf("install: %q %q", errOf(t, w), location(w))
	}
	if !audited(ts, "password install toweros-20261012.1 -> started") {
		t.Fatalf("a launch is audited as started, not ok: %q", ts.fake.Calls())
	}
	w = ts.do("POST", "/updates/install", url.Values{"id": {"toweros-20261007.2"}, "confirm": {"toweros-20261007.2"}}, true)
	if !strings.Contains(errOf(t, w), "already booted") {
		t.Fatalf("booted version: %q", errOf(t, w))
	}
	w = ts.do("POST", "/updates/install", url.Values{"id": {"--untested"}, "confirm": {"--untested"}}, true)
	if !strings.Contains(errOf(t, w), "invalid") {
		t.Fatalf("--untested: %q", errOf(t, w))
	}
}

func TestJobPage(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Stdout: []byte("tower-update toweros-20261012.1\n--towerui--\nwriting\n--towerui--\n")}, tower.ArgvJobStatus...)
	body := ts.do("GET", "/job", nil, true).Body.String()
	if !strings.Contains(body, `http-equiv="refresh"`) || !strings.Contains(body, "writing") {
		t.Fatalf("running job page: %s", body)
	}
	ts.fake.Set(runner.Result{Stdout: []byte("tower-update toweros-20261012.1\n--towerui--\ndone\n--towerui--\n0\n")}, tower.ArgvJobStatus...)
	body = ts.do("GET", "/job", nil, true).Body.String()
	if strings.Contains(body, `http-equiv="refresh"`) || !strings.Contains(body, "Finished OK") {
		t.Fatalf("finished job page: %s", body)
	}
}

// One failed status read (a blip during tower-update) must not end the refresh: it stops only once
// job.rc exists or there is no job.
func TestJobPageKeepsRefreshingOnStatusError(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		return runner.Result{}, slices.Equal(argv, tower.ArgvJobStatus), fmt.Errorf("%w: connection reset", runner.ErrTransport)
	}
	body := ts.do("GET", "/job", nil, true).Body.String()
	if !strings.Contains(body, `content="3; url=/job"`) || !strings.Contains(body, "connection reset") {
		t.Fatalf("status error: want the error and a refresh: %s", body)
	}
	ts.fake.Func = nil
	ts.fake.Set(runner.Result{Stdout: []byte("--towerui--\n--towerui--\n")}, tower.ArgvJobStatus...)
	body = ts.do("GET", "/job", nil, true).Body.String()
	if strings.Contains(body, `http-equiv="refresh"`) || !strings.Contains(body, "No job has run") {
		t.Fatalf("no job: want no refresh: %s", body)
	}
}

func TestLogsPage(t *testing.T) {
	ts := newTestServer(t)
	qemuLog := func(vm string) []string { return []string{"tail", "-n", "50", "/var/log/libvirt/qemu/" + vm + ".log"} }
	ts.fake.Set(runner.Result{Stdout: []byte("Oct 10 boot line\n")}, qemuLog("Desktop 11")...)
	ts.fake.Set(runner.Result{Stdout: []byte("Oct 9 last words\n")}, qemuLog("deleted")...)
	syslog, _ := tower.ArgvLog(tower.LogMessages, "", 0)
	ts.fake.Set(runner.Result{Stdout: []byte("Oct 10 syslog line\n")}, syslog...)
	for path, want := range map[string][]string{
		"/logs": {"Oct 10 syslog line", `<option value="messages" selected>System log</option>`, `<option value="messages-all">System log, with cron's lines</option>`,
			`<option value="qemu:puck.v2">QEMU: puck.v2</option>`, `<option value="bless">Checks of a new towerOS</option>`},
		// a VM's log, as the list names it and as the VM's panel and old links do
		"/logs?src=qemu%3ADesktop+11&n=50":  {"Oct 10 boot line", `<option value="qemu:Desktop 11" selected>QEMU: Desktop 11</option>`, `href="/logs?n=50&src=qemu%3ADesktop+11">Refresh<`},
		"/logs?src=qemu&vm=Desktop+11&n=50": {"Oct 10 boot line", `<option value="qemu:Desktop 11" selected>`, `href="/logs?n=50&src=qemu&vm=Desktop+11">Refresh<`},
		"/logs?src=qemu%3Adeleted&n=50":     {"Oct 9 last words", `<option value="qemu:deleted" selected>`},
		"/logs?src=/etc/shadow":             {"unknown log source"},
		"/logs?src=qemu":                    {"invalid VM name"},
	} {
		body := pageOf(t, ts, path)
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q:\n%s", path, w, body)
			}
		}
		if strings.Contains(body, `name="vm"`) || strings.Count(body, " selected>") > 1 {
			t.Errorf("%s asks for a VM, or selects two logs:\n%s", path, body)
		}
	}
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("error: failed to connect to the hypervisor")}, tower.ArgvVirshList...)
	if body := pageOf(t, ts, "/logs"); strings.Contains(body, "QEMU:") || strings.Contains(body, "banner err") {
		t.Errorf("with the VMs unread the other logs still show:\n%s", body)
	}
}

func TestJobPageRefreshDropsQuery(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Stdout: []byte("tower-update x\n--towerui--\nwriting\n--towerui--\n")}, tower.ArgvJobStatus...)
	body := ts.do("GET", "/job?msg=started", nil, true).Body.String()
	if !strings.Contains(body, `content="3; url=/job"`) {
		t.Fatalf("refresh must reload /job without the query: %s", body)
	}
}

func TestDestroyNearMissConfirmation(t *testing.T) {
	ts := newTestServer(t)
	ds, snap := "nvme/vms/Desktop 11", "ui-20261010-1200"
	ts.fake.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo(ds, snap)...)
	w := ts.do("POST", "/snapshot/destroy", url.Values{"dataset": {ds}, "snap": {snap}, "confirm": {"ui-20261010-120"}}, true)
	if !strings.Contains(errOf(t, w), `type "`+snap+`" to confirm`) || ran(ts, tower.ArgvDestroySnapshot(ds, snap)...) {
		t.Fatalf("near miss: %q", errOf(t, w))
	}
}

func TestRollbackNearMissConfirmation(t *testing.T) {
	ds := "nvme/vms/Desktop 11"
	launch := tower.ArgvStartJob(tower.ArgvRollback("Desktop 11", ds, "cutover"))
	for _, c := range []string{"desktop 11", ds, ""} {
		ts := newTestServer(t)
		w := ts.do("POST", "/snapshot/rollback", url.Values{"dataset": {ds}, "snap": {"cutover"}, "confirm": {c}}, true)
		if !strings.Contains(errOf(t, w), `type "Desktop 11" to confirm`) || runs(ts, launch) > 0 {
			t.Fatalf("confirm %q: %q", c, errOf(t, w))
		}
	}
}

func TestInstallNearMissConfirmation(t *testing.T) {
	ts := newTestServer(t)
	launch := tower.ArgvStartJob(tower.ArgvInstall("toweros-20261012.1"))
	w := ts.do("POST", "/updates/install", url.Values{"id": {"toweros-20261012.1"}, "confirm": {"toweros-20261012."}}, true)
	if !strings.Contains(errOf(t, w), `type "toweros-20261012.1" to confirm`) || runs(ts, launch) > 0 {
		t.Fatalf("near miss: %q", errOf(t, w))
	}
}

// An invalid id is refused and audited on one line: the line break it carries is escaped, so it
// forges no second line.
func TestInstallInvalidIDIsAuditedOnOneLine(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("POST", "/updates/install", url.Values{"id": {"toweros-1\nforged audit line"}, "confirm": {"x"}}, true)
	if !strings.Contains(errOf(t, w), "invalid") {
		t.Fatalf("err %q", errOf(t, w))
	}
	want := `password install "toweros-1\nforged audit line" -> refused: invalid towerOS id "toweros-1\nforged audit line"`
	if c := ts.fake.Calls(); len(c) != 1 || !audited(ts, want) {
		t.Fatalf("calls %q, want only %q", c, want)
	}
}

func TestUnlock(t *testing.T) {
	ts := newTestServer(t)
	ds := "nvme/vms/puck/disk0"
	argv := locked(tower.ArgvLoadKey(ds)...)
	ts.fake.Set(runner.Result{}, argv...)
	w := ts.do("POST", "/dataset/unlock", url.Values{"dataset": {ds}, "passphrase": {"s3cret"}}, true)
	if errOf(t, w) != "" || !ran(ts, tower.ArgvLoadKey(ds)...) {
		t.Fatalf("err %q", errOf(t, w))
	}
	if got := string(ts.fake.Stdin(argv...)); got != "s3cret\n" {
		t.Fatalf("stdin %q", got)
	}
	if c := argvMentions(ts, "s3cret"); c != nil {
		t.Fatalf("passphrase left the stdin: %q", c)
	}
	if !audited(ts, "password unlock "+ds+" -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}

	ts.fake.Set(runner.Result{Exit: 255, Stderr: []byte("Key load error: Incorrect key provided for '" + ds + "'.\n")}, argv...)
	w = ts.do("POST", "/dataset/unlock", url.Values{"dataset": {ds}, "passphrase": {"s4cret"}}, true)
	if errOf(t, w) != "wrong passphrase for "+ds || !audited(ts, "password unlock "+ds+" -> failed: wrong passphrase for "+ds) {
		t.Fatalf("wrong key: %q", errOf(t, w))
	}

	before := len(ts.fake.Calls())
	for _, form := range []url.Values{
		{"dataset": {ds}}, // no passphrase
		{"dataset": {"nvme/vms/puck"}, "passphrase": {"x"}},    // not encrypted
		{"dataset": {"nvme/vms/gateway"}, "passphrase": {"x"}}, // not encrypted
		{"dataset": {"tank/x"}, "passphrase": {"x"}},           // invalid name
	} {
		if w := ts.do("POST", "/dataset/unlock", form, true); errOf(t, w) == "" {
			t.Fatalf("%v: want a refusal", form)
		}
	}
	for _, c := range ts.fake.Calls()[before:] {
		if slices.Contains(c, "load-key") {
			t.Fatalf("zfs load-key ran: %q", c)
		}
	}
}

// An unlock from a VM's panel on the overview reports there; any other back is Storage.
func TestUnlockFromOverviewReturnsThere(t *testing.T) {
	ts := newTestServer(t)
	ds := "nvme/vms/puck/disk0"
	ts.fake.Set(runner.Result{}, locked(tower.ArgvLoadKey(ds)...)...)
	for back, want := range map[string]string{"/": "/?", "": "/storage?", "https://evil.example/": "/storage?", "/logs": "/storage?"} {
		w := ts.do("POST", "/dataset/unlock", url.Values{"dataset": {ds}, "passphrase": {"s3cret"}, "back": {back}}, true)
		if loc := location(w); errOf(t, w) != "" || !strings.HasPrefix(loc, want) {
			t.Errorf("back %q: %q err %q", back, loc, errOf(t, w))
		}
	}
}

// The locked zvol is open on Storage with an Unlock form; unlocked datasets get none.
func TestStorageShowsUnlock(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	// The closed padlock is a button that opens a panel holding the passphrase form.
	id := "unlock-nvme%2Fvms%2Fpuck%2Fdisk0"
	for _, want := range []string{
		`<button class="tagic info" popovertarget="` + id + `" aria-label="encrypted, locked: click to unlock it">` + lockSVG + `<span class="tip">`, "encrypted, locked",
		`<div class="modal narrow" id="` + id + `" popover>`, `<h3>Unlock nvme/vms/puck/disk0</h3>`, `<p class="muted">Loads the disk's key on Tower; it locks again on its own once puck has stopped.</p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("storage lacks %q", want)
		}
	}
	if strings.Count(body, `action="/dataset/unlock"`) != 1 || strings.Contains(body, `action="/dataset/unlock" class="row"`) {
		t.Fatalf("one unlock form, in the panel, not inline:\n%s", body)
	}
	if !strings.Contains(body, `name="passphrase"`) || strings.Contains(body, `type="text" name="passphrase"`) {
		t.Fatal("passphrase must be a password field")
	}
}

// The Unlock panel of a locked VM disk says the disk locks again on its own once its VM has
// stopped, while the relock sweep is on; a locked filesystem that holds no VM's disk, or any disk
// with the sweep off, is promised nothing.
func TestUnlockPanelSaysItRelocks(t *testing.T) {
	ts := newTestServer(t)
	setVault(ts, "unavailable", "no")
	body := ts.do("GET", "/storage", nil, true).Body.String()
	if !strings.Contains(body, `<p class="muted">Loads the disk's key on Tower; it locks again on its own once puck has stopped.</p>`) ||
		!strings.Contains(body, `<p class="muted">Loads its key on Tower and mounts it with the filesystems below it.</p>`) {
		t.Fatalf("storage: %s", body)
	}
	ts.opt.AutoLock = false
	if body := ts.do("GET", "/storage", nil, true).Body.String(); strings.Contains(body, "locks again") || !strings.Contains(body, `<p class="muted">Loads the disk's key on Tower.</p>`) {
		t.Fatalf("sweep off: must not promise a relock: %s", body)
	}
}

// setKey rewrites the fixture so nvme/vms/puck/disk0's key is loaded or not.
func setKey(ts *testServer, status string) {
	out := strings.Replace(towertest.ZfsListOut, "\tunavailable\tnvme/vms/puck/disk0", "\t"+status+"\tnvme/vms/puck/disk0", 1)
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvZfsList...)
}

func TestLock(t *testing.T) {
	ts := newTestServer(t)
	ds := "nvme/vms/puck/disk0"
	argv := tower.ArgvUnloadKey(ds)
	ts.fake.Set(runner.Result{}, locked(argv...)...)
	w := ts.do("POST", "/dataset/lock", url.Values{"dataset": {ds}}, true)
	if !strings.Contains(errOf(t, w), "already locked") || ran(ts, argv...) {
		t.Fatalf("locked: %q", errOf(t, w))
	}
	setKey(ts, "available")
	setDominfo(ts, "puck", "running")
	if w := ts.do("POST", "/dataset/lock", url.Values{"dataset": {ds}}, true); !strings.Contains(errOf(t, w), "puck is running") || ran(ts, argv...) {
		t.Fatalf("running: %q", errOf(t, w))
	}
	setDominfo(ts, "puck", "shut off")
	if w := ts.do("POST", "/dataset/lock", url.Values{"dataset": {ds}}, true); errOf(t, w) != "" || !ran(ts, argv...) || !audited(ts, "password lock "+ds+" -> ok") {
		t.Fatalf("lock: %q", errOf(t, w))
	}
}

// offersLock reports whether a page carries the Lock form for ds.
func offersLock(body, ds string) bool {
	return strings.Contains(body, `<form method="post" action="/dataset/lock" class="row">
    <input type="hidden" name="dataset" value="`+ds+`">`)
}

// setVault rewrites the fixture with the encrypted filesystem nvme/vault after nvme, its key
// status and whether it is mounted as given.
func setVault(ts *testServer, status, mounted string) {
	out := strings.Replace(towertest.ZfsListOut, "nvme/vms\t",
		"nvme/vault\t1024\t2557431614496\t1024\t1791733958\t/mnt/nvme/vault\t"+status+"\tnvme/vault\t"+mounted+"\nnvme/vms\t", 1)
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvZfsList...)
}

// Lock of a filesystem, mounted or not, unmounts every filesystem mounted at or below it and unloads
// its key and those of the encryption roots below it, in one script (tower.ArgvUnmountUnload: zfs
// unmount -u, never -f, then zfs unload-key); never zfs unload-key alone.
func TestLockAFilesystem(t *testing.T) {
	ts := newTestServer(t)
	setVault(ts, "available", "yes")
	if body := ts.do("GET", "/storage", nil, true).Body.String(); !offersLock(body, "nvme/vault") {
		t.Fatalf("Storage offers no Lock for the mounted, unlocked filesystem:\n%s", body)
	}
	unmount, unload := tower.ArgvUnmountUnload("nvme/vault"), tower.ArgvUnloadKey("nvme/vault")
	ts.fake.Set(runner.Result{}, locked(unmount...)...)
	ts.fake.Set(runner.Result{}, locked(unload...)...)
	w := ts.do("POST", "/dataset/lock", url.Values{"dataset": {"nvme/vault"}}, true)
	if errOf(t, w) != "" || !ran(ts, unmount...) || ran(ts, unload...) || !audited(ts, "password lock nvme/vault -> ok") {
		t.Fatalf("lock: %q %q", errOf(t, w), ts.fake.Calls())
	}
	setVault(ts, "available", "no")
	before := len(scriptCalls(ts, "towerui-lockfs"))
	w = ts.do("POST", "/dataset/lock", url.Values{"dataset": {"nvme/vault"}}, true)
	if errOf(t, w) != "" || len(scriptCalls(ts, "towerui-lockfs")) != before+1 || ran(ts, unload...) {
		t.Fatalf("lock of one not mounted: %q %q", errOf(t, w), ts.fake.Calls())
	}
}

// A lock zfs refuses because something on Tower holds the filesystem open says so, and is audited
// as a failure.
func TestLockBusyFilesystem(t *testing.T) {
	ts := newTestServer(t)
	setVault(ts, "available", "yes")
	ts.fake.Set(runner.Result{Exit: 3, Stderr: []byte("UNMOUNT\tnvme/vault\tcannot unmount '/mnt/nvme/vault/child': pool or dataset is busy\n")}, locked(tower.ArgvUnmountUnload("nvme/vault")...)...)
	want := "nvme/vault is busy: something on Tower holds it open; close it and try again (cannot unmount '/mnt/nvme/vault/child': pool or dataset is busy)"
	w := ts.do("POST", "/dataset/lock", url.Values{"dataset": {"nvme/vault"}}, true)
	if errOf(t, w) != want || !audited(ts, "password lock nvme/vault -> failed: "+want) {
		t.Fatalf("busy: %q %q", errOf(t, w), ts.fake.Calls())
	}
}

// A filesystem locked while zfs refused the key of an encryption root below it says which and why,
// and is audited as a failure.
func TestLockFilesystemKeyLeftBelow(t *testing.T) {
	ts := newTestServer(t)
	setVault(ts, "available", "yes")
	ts.fake.Set(runner.Result{Exit: 3, Stderr: []byte("KEPT\tnvme/vault/zv\tKey unload error: 'nvme/vault/zv' is busy.\n")}, locked(tower.ArgvUnmountUnload("nvme/vault")...)...)
	want := "nvme/vault is locked, but below it the key of nvme/vault/zv is still loaded: nvme/vault/zv is busy: something on Tower holds it open; close it and try again (Key unload error: 'nvme/vault/zv' is busy.)"
	w := ts.do("POST", "/dataset/lock", url.Values{"dataset": {"nvme/vault"}}, true)
	if errOf(t, w) != want || !audited(ts, "password lock nvme/vault -> failed: "+want) {
		t.Fatalf("key left: %q %q", errOf(t, w), ts.fake.Calls())
	}
}

// Lock of a filesystem is refused, naming the share, while a towerui share's folder is on it; nothing
// runs under Tower's lock.
func TestLockRefusedUnderAShare(t *testing.T) {
	ts := newTestServer(t)
	setVault(ts, "available", "yes")
	if body := ts.do("GET", "/storage", nil, true).Body.String(); !offersLock(body, "nvme/vault") {
		t.Fatal("positive control: with no share on it, Storage offers Lock")
	}
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + "nvme/vault\ttowerui:share:vault\tname=Vault path=. smb=guest-ro\n")}, tower.ArgvShareRecords...)
	folders := append(slices.Clone(towertest.ShareFolders), tower.FolderAt{Base: "/mnt/nvme/vault", Folder: "/mnt/nvme/vault"})
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.FoldersOut + "dir /mnt/nvme/vault\n")}, tower.ArgvFolders(folders)...)
	w := ts.do("POST", "/dataset/lock", url.Values{"dataset": {"nvme/vault"}}, true)
	want := "the share Vault is on nvme/vault; locking nvme/vault would unmount its folder, so unshare it first"
	if errOf(t, w) != want || !audited(ts, "password lock nvme/vault -> refused: "+want) {
		t.Fatalf("lock: %q", errOf(t, w))
	}
	if ranUnderLock(ts) {
		t.Fatalf("a refusal ran under Tower's lock: %q", ts.fake.Calls())
	}
	if body := ts.do("GET", "/storage", nil, true).Body.String(); offersLock(body, "nvme/vault") {
		t.Fatal("Storage offers a Lock the policy refuses")
	}
}

// Unlock of a filesystem loads its key and mounts it with every filesystem below it; the
// passphrase goes to zfs on stdin only, never in argv or the audit line.
func TestUnlockAFilesystem(t *testing.T) {
	ts := newTestServer(t)
	setVault(ts, "unavailable", "no")
	body := ts.do("GET", "/storage", nil, true).Body.String()
	if !strings.Contains(body, "<h3>Unlock nvme/vault</h3>") || !strings.Contains(body, "Loads its key on Tower and mounts it with the filesystems below it.") {
		t.Fatalf("Storage's unlock panel for a filesystem:\n%s", body)
	}
	argv := locked(tower.ArgvLoadMount("nvme/vault")...)
	ts.fake.Set(runner.Result{}, argv...)
	w := ts.do("POST", "/dataset/unlock", url.Values{"dataset": {"nvme/vault"}, "passphrase": {"s3cret"}}, true)
	if errOf(t, w) != "" || runs(ts, argv) == 0 || runs(ts, locked(tower.ArgvLoadKey("nvme/vault")...)) > 0 || !audited(ts, "password unlock nvme/vault -> ok") {
		t.Fatalf("unlock: %q %q", errOf(t, w), ts.fake.Calls())
	}
	if got := string(ts.fake.Stdin(argv...)); got != "s3cret\n" {
		t.Fatalf("stdin %q", got)
	}
	ts.fake.Set(runner.Result{Exit: 255, Stderr: []byte("Key load error: Incorrect key provided for 'nvme/vault'.\n")}, argv...)
	w = ts.do("POST", "/dataset/unlock", url.Values{"dataset": {"nvme/vault"}, "passphrase": {"s4cret"}}, true)
	if errOf(t, w) != "wrong passphrase for nvme/vault" || audits(ts, "password unlock nvme/vault -> ") != 2 {
		t.Fatalf("wrong key: %q", errOf(t, w))
	}
	// A filesystem below that does not mount: the key is loaded, which the message says and the sweep knows.
	ts.relock.forget("nvme/vault")
	ts.fake.Set(runner.Result{Exit: 3, Stderr: []byte("UNMOUNTED\tnvme/vault/a\nMOUNT\tcannot mount '/x': no luck\n")}, argv...)
	w = ts.do("POST", "/dataset/unlock", url.Values{"dataset": {"nvme/vault"}, "passphrase": {"s3cret"}}, true)
	if want := "nvme/vault is unlocked, but nvme/vault/a did not mount (cannot mount '/x': no luck)"; errOf(t, w) != want || !audited(ts, "password unlock nvme/vault -> failed: "+want) {
		t.Fatalf("not all mounted: %q", errOf(t, w))
	}
	if _, ok := ts.relock.since["nvme/vault"]; !ok {
		t.Error("the relock sweep does not know of the unlock")
	}
	if c := argvMentions(ts, "s3cret", "s4cret"); c != nil {
		t.Fatalf("passphrase left the stdin: %q", c)
	}
}

// A filesystem with a key of its own is not unlocked below a locked one, whose later mount would
// hide it; nothing runs under Tower's lock.
func TestUnlockRefusedBelowALockedFilesystem(t *testing.T) {
	ts := newTestServer(t)
	out := strings.Replace(towertest.ZfsListOut, "nvme/vms\t",
		"nvme/vault\t1024\t2557431614496\t1024\t1791733958\t/mnt/nvme/vault\tunavailable\tnvme/vault\tno\n"+
			"nvme/vault/own\t1024\t2557431614496\t1024\t1791733958\t/mnt/nvme/vault/own\tunavailable\tnvme/vault/own\tno\nnvme/vms\t", 1)
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvZfsList...)
	w := ts.do("POST", "/dataset/unlock", url.Values{"dataset": {"nvme/vault/own"}, "passphrase": {"s3cret"}}, true)
	want := "nvme/vault/own is below nvme/vault, which is locked; unlock nvme/vault first"
	if errOf(t, w) != want || !audited(ts, "password unlock nvme/vault/own -> refused: "+want) {
		t.Fatalf("unlock: %q", errOf(t, w))
	}
	if ranUnderLock(ts) {
		t.Fatalf("a refusal ran under Tower's lock: %q", ts.fake.Calls())
	}
}

// An unlocked VM disk shows Lock and says it relocks on its own; a locked one shows Unlock only.
func TestStorageShowsLock(t *testing.T) {
	ts := newTestServer(t)
	setKey(ts, "available")
	body := ts.do("GET", "/storage", nil, true).Body.String()
	if strings.Count(body, `action="/dataset/lock"`) != 1 || strings.Contains(body, `action="/dataset/unlock"`) ||
		!strings.Contains(body, `<span class="tagic info" tabindex="0" role="img" aria-label="encrypted, unlocked">`+unlockSVG+`<span class="tip"><span>encrypted, unlocked: its key is loaded</span>`) || !strings.Contains(body, "Locks again on its own once puck has stopped") {
		t.Fatalf("storage: %s", body)
	}
	setDominfo(ts, "puck", "running")
	body = ts.do("GET", "/storage", nil, true).Body.String()
	if strings.Contains(body, `action="/dataset/lock"`) || !strings.Contains(body, "Locks again on its own") {
		t.Fatalf("in use: %s", body)
	}
	ts.opt.AutoLock = false
	if body := ts.do("GET", "/storage", nil, true).Body.String(); strings.Contains(body, "Locks again") {
		t.Fatal("sweep off: must not promise a relock")
	}
}

// Storage is compact: a dataset's Snapshot form heads its snapshots panel, before the snapshot
// rows, and snapshot actions are inline small buttons, not full-height stacked ones.
func TestStoragePageIsCompact(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	card := body[strings.Index(body, `<section class="card dense"`):]
	card = card[:strings.Index(card, "</section>")]
	form, snap := strings.Index(card, `action="/snapshot/create"`), strings.Index(card, `class="snap"`)
	if form < 0 || snap < 0 || form > snap {
		t.Fatalf("snapshot form at %d, first snapshot row at %d:\n%s", form, snap, card)
	}
	if !strings.Contains(card, `<div class="dshead cols">`) || !strings.Contains(body, `<div class="snap">`) || !strings.Contains(body, `class="actions small"`) {
		t.Fatalf("compact markup missing:\n%s", card)
	}
}

// A resilver's panel says so and offers no action: towerui pauses and cancels scrubs only.
func TestResilverPanelHasNoActions(t *testing.T) {
	ts := newTestServer(t)
	old := "  scan: scrub in progress since Sat Oct 10 10:00:00 2026\n"
	if !strings.Contains(towertest.ZpoolStatusOut, old) {
		t.Fatal("fixture changed: nvme's scan line not found")
	}
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ZpoolStatusOut, old, "  scan: resilver in progress since Sat Oct 10 10:00:00 2026\n", 1))}, tower.ArgvZpoolStatus...)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	nvme := body[strings.Index(body, `id="pool-nvme"`):]
	nvme = nvme[:strings.Index(nvme, "</section>")]
	if !strings.Contains(nvme, "Resilver running since 2026-10-10 10:00") || !strings.Contains(nvme, "A resilver runs to its end; it is not paused or canceled here.") || strings.Contains(nvme, `action="/pool/nvme/scrub/`) {
		t.Errorf("a resilver's panel: its status, the note, no action: %s", nvme)
	}
}
