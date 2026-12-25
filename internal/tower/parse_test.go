package tower_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

func TestParseZpoolList(t *testing.T) {
	pools, err := tower.ParseZpoolList([]byte(towertest.ZpoolListOut))
	if err != nil {
		t.Fatal(err)
	}
	if len(pools) != 2 {
		t.Fatalf("got %d pools", len(pools))
	}
	n := pools[1]
	if n.Name != "nvme" || n.Size != 5995774345216 || n.Alloc != 1969083654144 ||
		n.Frag != 40 || n.Cap != 32 || n.Health != "ONLINE" {
		t.Fatalf("nvme: %+v", n)
	}
}

func TestParseZpoolListRejectsShortLines(t *testing.T) {
	if _, err := tower.ParseZpoolList([]byte("nvme\t1\t2\n")); err == nil {
		t.Fatal("want error")
	}
}

func TestParseZpoolStatus(t *testing.T) {
	st, err := tower.ParseZpoolStatus([]byte(towertest.ZpoolStatusOut))
	if err != nil {
		t.Fatal(err)
	}
	hdd, nvme := st["hdd"], st["nvme"]
	if hdd.Scan.Active || hdd.Scan.Kind != "scrub" || hdd.Errors != "No known data errors" {
		t.Fatalf("hdd: %+v", hdd)
	}
	if !nvme.Scan.Active || nvme.Scan.Paused || nvme.Scan.Kind != "scrub" || nvme.Scan.Percent != 33.30 || nvme.Scan.ToGo != "00:40:46" {
		t.Fatalf("nvme: %+v", nvme.Scan)
	}
	// hdd's finished line is read into fields; nvme's running one gives only when it started.
	want := time.Date(2026, 10, 6, 9, 36, 1, 0, time.Local)
	if s := hdd.Scan; !s.At.Equal(want) || s.Took != 7*time.Hour+32*time.Minute+17*time.Second || s.Repaired != "0B" || s.Errors != 0 || s.Canceled {
		t.Fatalf("hdd last scan: %+v", s)
	}
	if s := nvme.Scan; !s.At.Equal(time.Date(2026, 10, 10, 10, 0, 0, 0, time.Local)) || s.Took != 0 || s.Repaired != "" || s.Errors != -1 {
		t.Fatalf("nvme last scan: %+v", s)
	}
}

func TestParseZpoolStatusLastScanShapes(t *testing.T) {
	at := func(s string) string { return "  pool: p\n state: ONLINE\n  scan: " + s + "\nconfig:\n" }
	for _, c := range []struct {
		line string
		want tower.Scan
	}{
		{"scrub repaired 1.5M in 1 days 07:02:10 with 2 errors on Sat Oct 10 10:00:00 2026", // as zpool prints a day or more
			tower.Scan{Kind: "scrub", At: time.Date(2026, 10, 10, 10, 0, 0, 0, time.Local), Took: 31*time.Hour + 2*time.Minute + 10*time.Second, Repaired: "1.5M", Errors: 2}},
		{"scrub repaired 0 in 7h32m with 0 errors on Tue Oct  6 09:36:01 2026",
			tower.Scan{Kind: "scrub", At: time.Date(2026, 10, 6, 9, 36, 1, 0, time.Local), Took: 7*time.Hour + 32*time.Minute, Repaired: "0", Errors: 0}},
		{"resilvered 12.5G in 00:00:12 with 0 errors on Tue Oct  6 09:36:01 2026",
			tower.Scan{Kind: "resilver", At: time.Date(2026, 10, 6, 9, 36, 1, 0, time.Local), Took: 12 * time.Second, Repaired: "12.5G", Errors: 0}},
		{"resilvered 6.1T in 2 days 00:00:12 with 0 errors on Tue Oct  6 09:36:01 2026",
			tower.Scan{Kind: "resilver", At: time.Date(2026, 10, 6, 9, 36, 1, 0, time.Local), Took: 48*time.Hour + 12*time.Second, Repaired: "6.1T", Errors: 0}},
		{"scrub in progress since Sat Oct 10 10:00:00 2026\n\t1.5T / 5.2T scanned, 1.2T / 5.2T issued at 11M/s\n\t0B repaired, 23.10% done, 4 days 08:12:33 to go",
			tower.Scan{Kind: "scrub", Active: true, Percent: 23.10, ToGo: "4d 8h", At: time.Date(2026, 10, 10, 10, 0, 0, 0, time.Local), Errors: -1}},
		{"scrub canceled on Sat Oct 10 10:00:00 2026",
			tower.Scan{Kind: "scrub", At: time.Date(2026, 10, 10, 10, 0, 0, 0, time.Local), Errors: -1, Canceled: true}},
		{"scrub paused since Sat Oct 10 10:20:00 2026\n\tscrub started on Sat Oct 10 10:00:00 2026\n\t0 / 1 scanned, 0 / 1 issued, 0 repaired, 33.30% done",
			tower.Scan{Kind: "scrub", Paused: true, Percent: 33.30, At: time.Date(2026, 10, 10, 10, 20, 0, 0, time.Local), Errors: -1}},
		{"none requested", tower.Scan{Kind: "none", Errors: -1}},
	} {
		st, err := tower.ParseZpoolStatus([]byte(at(c.line)))
		if err != nil {
			t.Fatal(err)
		}
		got := st["p"].Scan
		got.Text = ""
		if c.want.Percent == 0 {
			c.want.Percent = -1
		}
		if !got.At.Equal(c.want.At) {
			t.Errorf("%q: At %v, want %v", c.line, got.At, c.want.At)
		}
		got.At, c.want.At = time.Time{}, time.Time{}
		if got != c.want {
			t.Errorf("%q:\n got %+v\nwant %+v", c.line, got, c.want)
		}
	}
}

func TestParseZpoolStatusResilverDegraded(t *testing.T) {
	st, err := tower.ParseZpoolStatus([]byte(towertest.ZpoolStatusResilverOut))
	if err != nil {
		t.Fatal(err)
	}
	hdd := st["hdd"]
	if hdd.Scan.Kind != "resilver" || !hdd.Scan.Active || hdd.Scan.Percent != 26.53 || hdd.Scan.ToGo != "10:15:00" {
		t.Fatalf("hdd: %+v", hdd)
	}
}

func TestParseZpoolStatusPaused(t *testing.T) {
	out := "  pool: nvme\n state: ONLINE\n  scan: scrub paused since Sat Oct 10 10:20:00 2026\n" +
		"\tscrub started on Sat Oct 10 10:00:00 2026\n\t0 / 1 scanned, 0 / 1 issued, 0 repaired, 33.30% done\nconfig:\n"
	st, err := tower.ParseZpoolStatus([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if s := st["nvme"].Scan; s.Active || !s.Paused || s.Kind != "scrub" {
		t.Fatalf("paused scan: %+v", s)
	}
}

func TestParseZfsList(t *testing.T) {
	ds, err := tower.ParseZfsList([]byte(towertest.ZfsListOut))
	if err != nil {
		t.Fatal(err)
	}
	var win *tower.Dataset
	for i := range ds {
		if ds[i].Name == "nvme/vms/Desktop 11" {
			win = &ds[i]
		}
	}
	if win == nil {
		t.Fatal("no nvme/vms/Desktop 11")
	}
	if win.Mountpoint != "/mnt/nvme/vms/Desktop 11" || win.Used != 324042380992 || win.Avail != 2557431614496 {
		t.Fatalf("win: %+v", win)
	}
	if len(win.Snapshots) != 2 || win.Snapshots[1].Name != "ui-20261010-1200" || win.Snapshots[1].Full() != "nvme/vms/Desktop 11@ui-20261010-1200" {
		t.Fatalf("snapshots: %+v", win.Snapshots)
	}
	if !win.Snapshots[0].Created.Equal(time.Unix(1791412002, 0)) {
		t.Fatalf("created: %v", win.Snapshots[0].Created)
	}
	for _, d := range ds {
		if d.Name == "hdd/backups/nvme" && d.Mountpoint != "" {
			t.Fatalf("mountpoint none must read as empty, got %q", d.Mountpoint)
		}
		if d.Name == "nvme/vms/puck/disk0" && (!d.Locked() || d.KeyStatus != "unavailable" || d.EncryptionRoot != "nvme/vms/puck/disk0") {
			t.Fatalf("locked zvol: %+v", d)
		}
		if d.Name == "nvme/vms/puck" && (d.Locked() || d.KeyStatus != "" || d.EncryptionRoot != "") {
			t.Fatalf("unencrypted dataset: %+v", d)
		}
	}
}

func TestParseZfsListOrphanSnapshot(t *testing.T) {
	if _, err := tower.ParseZfsList([]byte("nvme@x\t0\t-\t0\t1\t-\t-\t-\n")); err == nil {
		t.Fatal("want error")
	}
}

func TestParseZfsListNeedsKeyColumns(t *testing.T) {
	if _, err := tower.ParseZfsList([]byte("nvme\t0\t0\t0\t1\t/mnt/nvme\n")); err == nil {
		t.Fatal("six columns must fail: the key status would silently read as not encrypted")
	}
}

func TestParseVirshList(t *testing.T) {
	names := tower.ParseVirshList([]byte(towertest.VirshListOut))
	if !slices.Equal(names, []string{"gateway", "puck.v2", "Desktop 11", "puck"}) {
		t.Fatalf("names %q", names)
	}
}

func TestParseDominfo(t *testing.T) {
	const mark = "Autostart Once: "
	for name, c := range map[string]struct {
		out  string
		want tower.Dominfo
	}{
		"running, starts with Tower":        {towertest.Dominfo["gateway"], tower.Dominfo{State: "running", Autostart: true, HasOnce: true}},
		"shut off":                          {towertest.Dominfo["Desktop 11"], tower.Dominfo{State: "shut off", HasOnce: true}},
		"a libvirt without one-time starts": {"State:          running\nAutostart:      disable\n", tower.Dominfo{State: "running"}},
		"marked to start once":              {"State:          shut off\nAutostart:      disable\n" + mark + "enable\n", tower.Dominfo{State: "shut off", Once: true, HasOnce: true}},
		"both":                              {"State:          shut off\nAutostart:      enable\n" + mark + "enable\n", tower.Dominfo{State: "shut off", Autostart: true, Once: true, HasOnce: true}},
	} {
		if got, err := tower.ParseDominfo([]byte(c.out)); err != nil || got != c.want {
			t.Errorf("%s: got %+v %v, want %+v", name, got, err, c.want)
		}
	}
	if _, err := tower.ParseDominfo([]byte("garbage\n")); err == nil {
		t.Error("garbage accepted")
	}
}

// Anything but shut off may be in use, a VM whose dominfo failed ("unknown") included.
func TestVMActive(t *testing.T) {
	for _, state := range []string{"running", "paused", "pmsuspended", "crashed", "in shutdown", "unknown"} {
		if !(tower.VM{State: state}).Active() {
			t.Errorf("%s is not active", state)
		}
	}
	if (tower.VM{State: "shut off"}).Active() {
		t.Error("shut off is active")
	}
}

func TestParseDomainXML(t *testing.T) {
	vm, err := tower.ParseDomainXML([]byte(towertest.DumpXML["puck.v2"]))
	if err != nil {
		t.Fatal(err)
	}
	if vm.Name != "puck.v2" || vm.MemoryKiB != 31457280 || vm.VCPUs != 14 || vm.Pins[1] != "1" {
		t.Fatalf("vm: %+v", vm)
	}
	if !slices.Equal(vm.Hostdevs, []string{"0000:01:00.0", "0000:01:00.1", "0000:00:14.0"}) {
		t.Fatalf("hostdevs %q", vm.Hostdevs)
	}
	if len(vm.Disks) != 2 || vm.Disks[0] != (tower.Disk{Device: "disk", Source: "/mnt/nvme/vms/puck.v2/vdisk1.img", Target: "hdc"}) || vm.Disks[1].Device != "cdrom" {
		t.Fatalf("disks %+v", vm.Disks)
	}
	win, err := tower.ParseDomainXML([]byte(towertest.DumpXML["Desktop 11"]))
	if err != nil || win.MemoryKiB != 16*1024*1024 {
		t.Fatalf("GiB unit: %+v %v", win, err)
	}
}

// The booted version is the base build: TOWEROS_BASE when the manifest has it (towerOS R174, a host
// whose settings are a generation), TOWEROS_ID otherwise, whichever line comes first.
func TestParseHostBootedBase(t *testing.T) {
	for _, c := range []struct{ name, manifest, want string }{
		{"base and generation", "TOWEROS_BASE=toweros-20261208.1\nTOWEROS_ID=toweros-20261209.1\n", "toweros-20261208.1"},
		{"generation first", "TOWEROS_ID=toweros-20261209.1\nTOWEROS_BASE=\"toweros-20261208.1\"\n", "toweros-20261208.1"},
		{"id alone", "TOWEROS_ID=toweros-20261007.2\n", "toweros-20261007.2"},
	} {
		out := strings.ReplaceAll(towertest.HostOut, "TOWEROS_ID=toweros-20261007.2\n", c.manifest)
		h, err := tower.ParseHost([]byte(out))
		if err != nil || h.TowerOSID != c.want {
			t.Errorf("%s: %q, %v, want %q", c.name, h.TowerOSID, err, c.want)
		}
	}
}

func TestParseHost(t *testing.T) {
	h, err := tower.ParseHost([]byte(towertest.HostOut))
	if err != nil {
		t.Fatal(err)
	}
	want := tower.Host{MemTotalKiB: 65580884, MemAvailKiB: 15440360, ARCSize: 8399689760, ARCMin: 1073741824,
		TowerOSID: "toweros-20261007.2", Uptime: 173865 * time.Second, NCPU: 20}
	if h != want {
		t.Fatalf("got %+v\nwant %+v", h, want)
	}
	if h.Headroom() != 15440360*1024+(8399689760-1073741824) {
		t.Fatalf("headroom %d", h.Headroom())
	}
	if _, err := tower.ParseHost([]byte("MemTotal: 1 kB\n")); err == nil {
		t.Fatal("missing MemAvailable must fail")
	}
}

func TestParseHostFailsClosedOnMissingARC(t *testing.T) {
	noCMin := strings.Replace(towertest.HostOut, "c_min                           4    1073741824\n", "", 1)
	if noCMin == towertest.HostOut {
		t.Fatal("fixture edit did not apply")
	}
	if _, err := tower.ParseHost([]byte(noCMin)); err == nil {
		t.Fatal("size without c_min must fail: Headroom would count the whole ARC")
	}
	noSize := strings.Replace(towertest.HostOut, "size                            4    8399689760\n", "", 1)
	if _, err := tower.ParseHost([]byte(noSize)); err == nil {
		t.Fatal("c_min without size must fail")
	}
}

func TestParseHostRejectsMalformedNumbers(t *testing.T) {
	bad := strings.Replace(towertest.HostOut, "c_min                           4    1073741824", "c_min                           4    10737x1824", 1)
	if _, err := tower.ParseHost([]byte(bad)); err == nil {
		t.Fatal("malformed c_min must fail")
	}
	bad = strings.Replace(towertest.HostOut, "MemAvailable:   15440360 kB", "MemAvailable:   1544x0360 kB", 1)
	if _, err := tower.ParseHost([]byte(bad)); err == nil {
		t.Fatal("malformed MemAvailable must fail")
	}
}

func TestParseDomainXMLRejectsNonDomainAndEmpty(t *testing.T) {
	for name, in := range map[string]string{
		"empty domain": "<domain/>",
		"foreign root": "<foo/>",
		"no memory":    "<domain><name>x</name></domain>",
		"no name":      "<domain><memory unit='KiB'>1024</memory></domain>",
		"truncated":    towertest.DumpXML["puck.v2"][:120],
	} {
		if vm, err := tower.ParseDomainXML([]byte(in)); err == nil {
			t.Fatalf("%s: want error, got %+v", name, vm)
		}
	}
}

func TestParseHostNCPU(t *testing.T) {
	base := strings.TrimSuffix(towertest.HostOut, "0-19\n")
	cases := map[string]int{base + "0-19\n": 20, base + "0-3,8-11\n": 8, base: 0}
	for in, want := range cases {
		h, err := tower.ParseHost([]byte(in))
		if err != nil {
			t.Fatalf("%q: %v", in[len(base):], err)
		}
		if h.NCPU != want {
			t.Errorf("%q: NCPU %d, want %d", in[len(base):], h.NCPU, want)
		}
	}
}

// A zvol prints "-" as its mountpoint; a filesystem prints a path, "none" or "legacy".
func TestParseZfsListMarksVolumes(t *testing.T) {
	ds, err := tower.ParseZfsList([]byte(towertest.ZfsListOut))
	if err != nil {
		t.Fatal(err)
	}
	vol := map[string]bool{}
	for _, d := range ds {
		vol[d.Name] = d.Volume
	}
	if !vol["nvme/vms/puck/disk0"] || vol["nvme/vms/puck"] || vol["hdd/backups/nvme"] {
		t.Fatalf("volumes: %v", vol)
	}
}

// The mounted column is the state, not the mountpoint property: nvme/vms has a mountpoint and
// is not mounted (canmount=off on Tower).
func TestParseZfsListMounted(t *testing.T) {
	ds, err := tower.ParseZfsList([]byte(towertest.ZfsListOut))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]bool{}
	for _, d := range ds {
		m[d.Name] = d.Mounted
	}
	if !m["nvme"] || m["nvme/vms"] || !m["nvme/vms/gateway"] || m["nvme/vms/puck/disk0"] {
		t.Fatalf("mounted: %v", m)
	}
	if tower.ArgvZfsList[len(tower.ArgvZfsList)-1] != "name,used,avail,refer,creation,mountpoint,keystatus,encryptionroot,mounted" {
		t.Fatalf("columns %q", tower.ArgvZfsList)
	}
}

// libvirt reads a part missing from a passed-through device's address as 0, so that a definition typed
// without its domain, as most examples have it, is one towerui reads too.
func TestHostdevAddressWithAPartMissing(t *testing.T) {
	for addr, want := range map[string]string{
		"bus='0x01' slot='0x02' function='0x1'":                 "0000:01:02.1",
		"domain='0x0000' bus='0x01' slot='0x02'":                "0000:01:02.0",
		"domain='0x0000' bus='0x01' slot='0x02' function='0x3'": "0000:01:02.3",
	} {
		vm, err := tower.ParseDomainXML([]byte("<domain><name>x</name><memory>1024</memory><devices><hostdev mode='subsystem' type='pci'><source><address " + addr + "/></source></hostdev></devices></domain>"))
		if err != nil || !slices.Equal(vm.Hostdevs, []string{want}) {
			t.Errorf("%s: %v %q, want %s", addr, err, vm.Hostdevs, want)
		}
	}
	if _, err := tower.ParseDomainXML([]byte("<domain><name>x</name><memory>1024</memory><devices><hostdev mode='subsystem' type='pci'><source><address bus='zz'/></source></hostdev></devices></domain>")); err == nil {
		t.Error("a bus that is no number was read")
	}
}
