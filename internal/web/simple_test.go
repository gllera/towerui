package web

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// The overview is status at a glance: one row per VM and pool, whose actions wait in panels.
func TestOverviewIsGlanceable(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/", nil, true).Body.String()
	for _, want := range []string{
		`popovertarget="vm-Desktop%2011"`, `popovertarget="vm-puck.v2"`, `popovertarget="vm-gateway"`,
		"toweros-20261007.2", `aria-label="Scrub nvme: Scrub running since 2026-10-10 10:00, 33% done, 00:40:46 to go"`,
		`<b class="info" tabindex="0">21.5 GiB<span class="tip">`, "</b> free for VMs", "MemAvailable", "ARC",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	if strings.Contains(body, "Host details") {
		t.Error("the host details fold should be a tip on the free-for-VMs figure")
	}
	// Its forms: Sign out, Restart in Tower's panel, the scrub actions inside each pool's Scrub panel
	// (the same row as Storage's) and each VM's actions inside its panel, hidden behind the scan icon
	// and the ⋯. No VM of the scene can start as it is, so no row has a Start (TestRowStart).
	vms := body[strings.Index(body, `<ul class="list rows vms">`):]
	vms = vms[:strings.Index(vms, "<h2>Pools</h2>")]
	rows := strings.Split(vms, `<li><span class="led `)[1:]
	if len(rows) != 4 {
		t.Fatalf("%d VM rows, want 4", len(rows))
	}
	for _, row := range rows {
		if before, _, ok := strings.Cut(row, `<div class="modal narrow vmpanel"`); !ok || strings.Contains(before, "<form") {
			t.Errorf("a VM row holds a form outside its panel: %s", row)
		}
	}
	power, scrub, vm := strings.Count(body, `action="/tower/`), strings.Count(body, `action="/pool/`), strings.Count(vms, `method="post"`)
	if n := strings.Count(body, `method="post"`); n != 1+power+scrub+vm || power != 1 || scrub != 3 || strings.Count(body, `id="scrub-`) != 2 {
		t.Errorf("overview has %d POST forms, %d in Tower's panel, %d of them scrub actions and %d in the VM panels; want Sign out plus Restart, hdd's Start and nvme's Pause and Cancel, and the VMs'", n, power, scrub, vm)
	}
	if strings.Contains(body, `href="/storage#pool-`) {
		t.Error("a pool row is still a link to Storage, which would show the same row")
	}
}

// The nav is four tabs (Overview, Storage, Logs, Updates) with the current one marked; Refresh
// sits in the header and the last job in the footer.
func TestNavTabs(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	head, foot, ok := strings.Cut(body, "<main>")
	if !ok {
		t.Fatal("no <main>")
	}
	nav := head[strings.Index(head, `<nav class="tabs">`):]
	for _, want := range []string{`href="/"`, `href="/storage" aria-current="page"`, `href="/logs"`, `href="/updates"`} {
		if !strings.Contains(nav, want) {
			t.Errorf("nav lacks %s: %s", want, nav)
		}
	}
	if strings.Count(nav, "aria-current") != 1 || !strings.Contains(head, `href="/storage">Refresh`) {
		t.Errorf("header: %s", head)
	}
	if !strings.Contains(foot[strings.Index(foot, "<footer>"):], `href="/job"`) {
		t.Error("footer lacks the last job")
	}
	for path, want := range map[string]string{"/": `href="/" aria-current`, "/vm/puck.v2/xml": `href="/" aria-current`, "/logs?src=boots": `href="/logs" aria-current`, "/updates": `href="/updates" aria-current`} {
		if b := ts.do("GET", path, nil, true).Body.String(); !strings.Contains(b, want) {
			t.Errorf("%s: no %s", path, want)
		}
	}
}

// A healthy Tower shows "Healthy" with the report's age in a tip on that word.
func TestHealthyLabelCarriesAgeInTip(t *testing.T) {
	ts := newTestServer(t)
	now := ts.opt.Now()
	report := "tower-health 1\nnow " + strconv.FormatInt(now.Add(-29*time.Second).Unix(), 10) + "\noom_kill 0\nmce_lines 0\nzpool_x healthy\n" +
		"pool hdd ONLINE 1 2 -\nboot_trial none\nearly ok\nlast_shutdown clean\npstore_records 0\nwatchdog watchdog0 active\nend\n"
	path := filepath.Join(t.TempDir(), "tower-health.report")
	if err := os.WriteFile(path, []byte(report), 0o644); err != nil {
		t.Fatal(err)
	}
	ts.opt.HealthReport = path
	body := ts.do("GET", "/", nil, true).Body.String()
	want := `<span class="info" tabindex="0">Healthy<span class="tip"><span>report 29s old</span></span></span>`
	if !strings.Contains(body, want) {
		t.Fatalf("overview lacks %q", want)
	}
	if strings.Contains(body, "<small>report") {
		t.Error("the age should be in the tip, not beside the label")
	}
}

// A pool row says how much is used of how much, as plain text: free space is the gauge's to show,
// and fragmentation is said only when it matters, at 50% or more, as a warning icon after the size
// whose tip says what to do, the same on Storage and the overview.
func TestPoolCardOmitsFree(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	if !strings.Contains(body, `<span class="size">6.9 TiB of 21.8 TiB</span>`) || !strings.Contains(body, `<span class="size">1.8 TiB of 5.5 TiB</span>`) ||
		strings.Contains(body, "TiB free") || strings.Contains(body, "frag") || strings.Contains(body, "fragmented") {
		t.Errorf("pool rows (frag 0%% and 40%%) should read used of size, plain, with no fragmentation and no free figure")
	}
	if !strings.Contains(towertest.ZpoolListOut, "\t40\t32\t") {
		t.Fatal("fixture changed: nvme's frag and cap not found")
	}
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ZpoolListOut, "\t40\t32\t", "\t62\t32\t", 1))}, tower.ArgvZpoolList...)
	warn := `Free space 62% fragmented: writes slow down as the pool fills; keep it under 80% used`
	body = ts.do("GET", "/storage", nil, true).Body.String()
	if want := `<span class="size">1.8 TiB of 5.5 TiB<span class="fragwarn info" tabindex="0" role="img" aria-label="` + warn + `">` + warnSVG + `<span class="tip"><span>` + warn + `</span></span></span></span>`; !strings.Contains(body, want) {
		t.Errorf("storage lacks nvme's fragmentation warning %q", want)
	}
	body = ts.do("GET", "/", nil, true).Body.String()
	if want := `<span class="size">1.8 TiB of 5.5 TiB<span class="fragwarn info" tabindex="0" role="img" aria-label="` + warn + `">`; !strings.Contains(body, want) {
		t.Errorf("overview lacks nvme's fragmentation warning %q", want)
	}
}

// A dataset row shows one figure, its used size, with the referenced and available space in a tip
// on it; whether and where it is mounted is its kind icon, and a VM's disk or an encrypted dataset
// gets an icon after its name, each with a tip for the detail: the VM, the key state, the relock note.
func TestDatasetFiguresInTip(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	for _, want := range []string{
		`<span class="info size" tabindex="0">301.8 GiB<span class="tip">`,
		`<span class="info size" tabindex="0">528.0 GiB<span class="tip"><span>496.8 GiB referenced</span>`,
		`<h3>` + fsAt("/mnt/nvme/vms/puck.v2") + `nvme/vms/puck.v2 ` + vmIcon("puck.v2") + `</h3>`,
		`<span class="info size" tabindex="0">141.1 GiB<span class="tip">`,
		`<h3>` + volIcon + `nvme/vms/puck/disk0 ` + vmIcon("puck") + ` <button class="tagic info" popovertarget="unlock-nvme%2Fvms%2Fpuck%2Fdisk0" aria-label="encrypted, locked: click to unlock it">` + lockSVG + `<span class="tip"><span>encrypted, locked: its key is not loaded</span><span>Click to unlock it</span></span></button></h3>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("storage lacks %q", want)
		}
	}
	for _, gone := range []string{"301.8 GiB used", "528.0 GiB used", "referenced</span><button", "<small>VM ", ">VM puck", "available</span><span>/mnt"} {
		if strings.Contains(body, gone) {
			t.Errorf("storage puts on the row what belongs in the tip: %q", gone)
		}
	}
}

// Storage opens only VM datasets, locked ones and those with ui- snapshots; the rest fold away.
func TestStorageFoldsUnrelatedDatasets(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	other := strings.Index(body, "Other datasets (8)")
	backups := strings.Index(body, "Backups (read-only)")
	if other < 0 || backups < 0 {
		t.Fatalf("missing folds: %s", body)
	}
	for _, open := range []string{"<h3>" + fsAt("/mnt/nvme/vms/puck.v2") + "nvme/vms/puck.v2 ", "<h3>" + fsAt("/mnt/nvme/vms/gateway") + "nvme/vms/gateway ", "<h3>" + fsAt("/mnt/nvme/vms/Desktop 11") + "nvme/vms/Desktop 11 ", "<h3>" + volIcon + "nvme/vms/puck/disk0 "} {
		if i := strings.Index(body, open); i < 0 || i > other {
			t.Errorf("%q should be listed before the Other fold (at %d, fold at %d)", open, i, other)
		}
	}
	for _, folded := range []string{"<h3>" + fsAt("/mnt/nvme") + "nvme</h3>", "<h3>" + fsOff + "nvme/vms</h3>", "<h3>" + fsAt("/mnt/nvme/vms/puck") + "nvme/vms/puck</h3>", "<h3>" + fsAt("/mnt/hdd") + "hdd</h3>", "<h3>" + fsAt("/mnt/hdd/tank") + "hdd/tank</h3>"} {
		if i := strings.Index(body, folded); i < other || i > backups {
			t.Errorf("%q should be inside the Other fold (at %d)", folded, i)
		}
	}
	// A legacy dataset's kind icon says where towerOS mounted it: it has no mountpoint property.
	if !strings.Contains(body, "<h3>"+fsAt("/var/lib/libvirt")+"nvme/sys/libvirt</h3>") {
		t.Errorf("nvme/sys/libvirt's kind icon should name /var/lib/libvirt")
	}
	if !strings.Contains(body, `id="pool-nvme"`) {
		t.Error("pool cards need an anchor for the overview links")
	}
}

// A dataset row carries its snapshot count as a camera icon, which opens a panel (the popover
// attribute, no script) holding the Snapshot form (with its recursive checkbox) and then the ui- snapshots, the rest
// under "Made elsewhere"; rollback to one of those still works. The row itself has no form.
func TestDatasetSnapshotsOpenInPanel(t *testing.T) {
	ts := newTestServer(t)
	page := ts.do("GET", "/storage", nil, true).Body.String()
	body := page[strings.Index(page, "<h3>"+fsAt("/mnt/nvme/vms/Desktop 11")):]
	body = body[:strings.Index(body, "</section>")]
	id := "snaps-nvme%2Fvms%2FDesktop%2011"
	open := strings.Index(body, `<button class="link ic snaps" popovertarget="`+id+`" title="2 snapshots" aria-label="2 snapshots">`)
	panel := strings.Index(body, `<div class="modal" id="`+id+`" popover>`)
	form := strings.Index(body, `action="/snapshot/create"`)
	ui := strings.Index(body, "@ui-20261010-1200")
	sub := strings.Index(body, "Made elsewhere")
	cut := strings.Index(body, `@cutover</span><span class="tag">protected</span>`)
	if open < 0 || panel < 0 || form < 0 || ui < 0 || sub < 0 || cut < 0 || open >= panel || panel >= form || form >= ui || ui >= sub || sub >= cut {
		t.Fatalf("want the count button, then the panel holding the Snapshot form, the ui- snapshot, then @cutover under Made elsewhere (button %d, panel %d, form %d, ui %d, sub %d, cutover %d)", open, panel, form, ui, sub, cut)
	}
	if strings.Count(body, `action="/snapshot/create"`) != 1 {
		t.Error("the Snapshot form belongs in the panel only, not in the row")
	}
	if strings.Contains(body, "Other snapshots") {
		t.Error("the Other snapshots fold should be gone")
	}
	if n := strings.Count(body, `action="/snapshot/rollback"`); n != 2 {
		t.Errorf("rollback forms: %d, want 2 (ui- and @cutover)", n)
	}
	body = page
	if strings.Contains(body, "0 snapshots") || strings.Contains(body, "1 snapshots") {
		t.Error("the count's words are 'No snapshots' and '1 snapshot'")
	}
	if !strings.Contains(body, `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false">`) {
		t.Error("the icons are inline SVG hidden from the accessibility tree; their words are on the button")
	}
	// hdd (no snapshots) still opens its panel, which is where its Snapshot form and recursive box
	// live; the panel says it holds none yet.
	card := body[strings.Index(body, "<h3>"+fsAt("/mnt/hdd")+"hdd</h3>"):]
	card = card[:strings.Index(card, "</section>")]
	for _, want := range []string{`<button class="link ic snaps" popovertarget="snaps-hdd" title="No snapshots" aria-label="No snapshots">`, `<div class="modal" id="snaps-hdd" popover>`, `action="/snapshot/create"`, `None yet.`} {
		if !strings.Contains(card, want) {
			t.Errorf("hdd's card lacks %q:\n%s", want, card)
		}
	}
	if strings.Contains(card, `name="recursive"`) {
		t.Error("a recursive snapshot of hdd is refused, so its panel must not offer the box")
	}
	// A read-only backup without snapshots has nothing to open: the words say why there is no
	// button, and there is no panel; one with snapshots opens its panel, which lists them and
	// offers no Snapshot form.
	card = body[strings.Index(body, "<h3>"+fsAt("/mnt/hdd/backups")+"hdd/backups</h3>"):]
	card = card[:strings.Index(card, "</section>")]
	if !strings.Contains(card, `<span class="ic snaps" title="No snapshots, and none can be taken: hdd/backups is read-only" role="img" aria-label="No snapshots, and none can be taken: hdd/backups is read-only">`) || strings.Contains(card, "popovertarget") || strings.Contains(card, `action="/snapshot/create"`) {
		t.Errorf("a backup without snapshots gets no panel and no form:\n%s", card)
	}
	card = body[strings.Index(body, "<h3>"+fsOff+"hdd/backups/nvme</h3>"):]
	card = card[:strings.Index(card, "</section>")]
	if !strings.Contains(card, `<div class="modal" id="snaps-hdd%2Fbackups%2Fnvme" popover>`) || strings.Contains(card, `action="/snapshot/create"`) {
		t.Errorf("a backup's panel lists its snapshots and offers no Snapshot form:\n%s", card)
	}
}

// A VM row on the overview says nothing about running or shut off in words: the LED's colour
// carries the state, with the word kept for its tip and screen readers (its panel says it).
func TestOverviewVMStateIsTheLED(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/", nil, true).Body.String()
	for _, want := range []string{
		`<span class="led on info" tabindex="0" role="img" aria-label="running"><span class="tip"><span>running</span></span></span><span class="name">gateway`,
		`<span class="led off info" tabindex="0" role="img" aria-label="shut off"><span class="tip"><span>shut off</span></span></span><span class="name">Desktop 11`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	if strings.Contains(body, `class="state`) {
		t.Error("overview still spells out the VM state next to the LED")
	}
}

// A dataset's heading opens with its kind as an icon: a folder for a filesystem, dashed when it is
// not mounted, a drive for a zvol, named with the mount path for the accessibility tree and in its
// tip. Pools are filesystems too. Nothing else on the heading says mounted.
func TestDatasetKindIcon(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	for _, want := range []string{"<h3>" + fsAt("/mnt/hdd/tank") + "hdd/tank</h3>", "<h3>" + fsAt("/mnt/hdd") + "hdd</h3>", "<h3>" + fsOff + "nvme/sys</h3>", "<h3>" + volIcon + "nvme/vms/puck/disk0 <span"} {
		if !strings.Contains(body, want) {
			t.Errorf("lacks %q", want)
		}
	}
	if strings.Contains(body, "<h3>nvme") || strings.Contains(body, "<h3>hdd") {
		t.Error("every dataset heading starts with its kind icon")
	}
}

// The overview has one row per VM and per pool. A VM row: its state light, its name and an icon
// for each thing worth knowing (it starts with Tower, it holds passthrough devices, a disk is
// locked), its memory and vCPUs (or, of a VM that can start, its Start; of one with a locked disk,
// the button to its unlock), then ⋯, which opens its panel; the light and the icons take focus
// so their tips open on a phone, and a locked disk's padlock opens the panel too. A pool row is
// Storage's, identical: its health light, name, gauge, percent and size, then its scan icon, which
// opens the Scrub panel.
func TestOverviewRows(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/", nil, true).Body.String()
	for _, want := range []string{
		`<li><span class="led on info" tabindex="0" role="img" aria-label="running"><span class="tip"><span>running</span></span></span><span class="name">gateway<span class="rowic info" tabindex="0" role="img" aria-label="Starts with Tower (autostart)">` + powerSVG + `<span class="tip"><span>Starts with Tower (autostart)</span></span></span></span><span class="mem">20.0 GiB</span><span class="cpu">30 vCPU</span>` +
			`<button class="ic more" popovertarget="vm-gateway" title="gateway" aria-label="gateway: start, stop and more">` + moreSVG + `</button>`,
		`<span class="name">puck.v2<span class="rowic info" tabindex="0" role="img" aria-label="Passthrough: 0000:01:00.0, 0000:01:00.1, 0000:00:14.0">` + pciSVG + `<span class="tip"><span>Passthrough</span><span>0000:01:00.0</span><span>0000:01:00.1</span><span>0000:00:14.0</span></span></span></span>`,
		`<span class="name">puck<button class="rowic info" popovertarget="vm-puck" aria-label="Locked: unlock nvme/vms/puck/disk0 to start it">` + lockSVG + `<span class="tip"><span>Locked: unlock nvme/vms/puck/disk0 to start it</span><span>Click to unlock it</span></span></button></span><span class="mem">4.0 GiB</span><button class="go" popovertarget="vm-puck" aria-label="Unlock puck to start it">Unlock</button>` +
			`<button class="ic more" popovertarget="vm-puck"`,
		`<section class="pool" id="pool-hdd"><span class="led on info" tabindex="0" role="img" aria-label="ONLINE"><span class="tip"><span>ONLINE</span><span>No known data errors</span></span></span><span class="name">hdd</span><svg class="gauge" viewBox="0 0 100 3" preserveAspectRatio="none"><rect width="31" height="3"/></svg><span class="pct">31%</span><span class="size">6.9 TiB of 21.8 TiB</span>` +
			`<button class="scan ok" popovertarget="scrub-hdd" title="Scrub hdd" aria-label="Scrub hdd: Last scrub 2026-10-06 09:36, took 7h 32m, 0 errors">` + scanOKSVG + `</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	if strings.Contains(body, `<a href="/vm/`) {
		t.Error("a VM row is still a link to the VM page, which is gone")
	}
	if strings.Count(body, `class="poolrows"`) != 1 {
		t.Error("the pools are the pool rows")
	}
	// The same row, byte for byte, on both pages, but for the page its scrub forms come back to.
	storage := ts.do("GET", "/storage", nil, true).Body.String()
	for _, name := range []string{"hdd", "nvme"} {
		row := func(b string) string {
			i := strings.Index(b, `<section class="pool" id="pool-`+name+`">`)
			if i < 0 {
				return ""
			}
			b = b[i : i+strings.Index(b[i:], "</section>")]
			return strings.ReplaceAll(b, `name="back" value="/storage"`, `name="back" value="/"`)
		}
		if o, s := row(body), row(storage); o == "" || o != s {
			t.Errorf("%s's row differs between the overview and Storage:\n%s\n%s", name, o, s)
		}
	}
}
