package policy

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// trio is the scene's passthrough devices: a GPU, its audio function and a USB controller.
var trio = []string{"0000:01:00.0", "0000:01:00.1", "0000:00:14.0"}

func scene() *tower.State {
	return &tower.State{
		Host: tower.Host{MemTotalKiB: 65580884, MemAvailKiB: 15440360, ARCSize: 8399689760, ARCMin: 1073741824, TowerOSID: "toweros-20261007.2"},
		VMs: []tower.VM{
			{Name: "gateway", State: "running", MemoryKiB: 20971520, Disks: []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vms/gateway/vdisk1.img"}}},
			{Name: "puck.v2", State: "running", MemoryKiB: 31457280, Hostdevs: trio, Disks: []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vms/puck.v2/vdisk1.img"}}},
			{Name: "Desktop 11", State: "shut off", MemoryKiB: 16777216, Hostdevs: trio, Disks: []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vms/Desktop 11/vdisk1.img"}}},
			{Name: "small", State: "shut off", MemoryKiB: 1048576},
			{Name: "puck", State: "shut off", MemoryKiB: 4194304, Disks: []tower.Disk{{Device: "disk", Source: "/dev/zvol/nvme/vms/puck/disk0"}}},
		},
		Pools: []tower.Pool{{Name: "nvme"}, {Name: "hdd"}},
		Datasets: []tower.Dataset{
			{Name: "nvme", Mountpoint: "/mnt/nvme"},
			{Name: "nvme/vms", Mountpoint: "/mnt/nvme/vms", Snapshots: []tower.Snapshot{{Dataset: "nvme/vms", Name: "cutover"}}},
			{Name: "nvme/vms/Desktop 11", Mountpoint: "/mnt/nvme/vms/Desktop 11", Snapshots: []tower.Snapshot{
				{Dataset: "nvme/vms/Desktop 11", Name: "cutover", Created: time.Unix(1, 0)},
				{Dataset: "nvme/vms/Desktop 11", Name: "ui-20261010-1200", Created: time.Unix(2, 0)},
			}},
			{Name: "nvme/vms/puck.v2", Mountpoint: "/mnt/nvme/vms/puck.v2", Snapshots: []tower.Snapshot{
				{Dataset: "nvme/vms/puck.v2", Name: "ui-1"},
			}},
			{Name: "nvme/vms/gateway", Mountpoint: "/mnt/nvme/vms/gateway"},
			{Name: "nvme/vms/puck", Mountpoint: "/mnt/nvme/vms/puck"},
			{Name: "nvme/vms/puck/disk0", KeyStatus: "unavailable", EncryptionRoot: "nvme/vms/puck/disk0"},
			{Name: "hdd/backups/nvme", Snapshots: []tower.Snapshot{{Dataset: "hdd/backups/nvme", Name: "ui-x"}}},
		},
	}
}

func refused(t *testing.T, err error, want string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || !strings.Contains(r.Msg, want) {
		t.Fatalf("got %v, want a refusal containing %q", err, want)
	}
}

// allowed checks err against the refusal wanted, "" for none.
func allowed(t *testing.T, err error, want string) {
	t.Helper()
	if want != "" {
		refused(t, err, want)
	} else if err != nil {
		t.Fatalf("refused: %v", err)
	}
}

func TestCanStart(t *testing.T) {
	st := scene()
	refused(t, CanStart(st, "Desktop 11"), "puck.v2 holds 0000:01:00.0, which Desktop 11 passes through too; shut it down first")
	refused(t, CanStart(st, "puck.v2"), "is running")
	refused(t, CanStart(st, "nope"), "no VM named")
	if err := CanStart(st, "small"); err != nil {
		t.Fatalf("small: %v", err)
	}
	st.VMs[1].State = "shut off" // puck.v2 off: its devices are free, memory is the next gate
	if err := CanStart(st, "Desktop 11"); err != nil {
		t.Fatalf("Desktop 11 with puck.v2 off: %v", err)
	}
	st.Host.MemAvailKiB = 1024 * 1024 // 1 GiB + ARC above floor (~6.8 GiB) < 16.5 GiB
	refused(t, CanStart(st, "Desktop 11"), "not enough memory")
	st.Host = tower.Host{} // host unreadable: fail closed
	refused(t, CanStart(st, "small"), "not enough memory")
}

func TestCanShutdownForceOff(t *testing.T) {
	st := scene()
	if CanShutdown(st, "puck.v2") != nil || CanForceOff(st, "puck.v2") != nil {
		t.Fatal("running VM")
	}
	refused(t, CanShutdown(st, "Desktop 11"), "not running")
	// anything but shut off can be forced off: a paused, pmsuspended or crashed VM blocks Restart
	// and Power off (CanPowerOff), and Shut down takes only a running one
	for _, state := range []string{"paused", "pmsuspended", "crashed", "in shutdown", "unknown"} {
		st.VMs[1].State = state
		if err := CanForceOff(st, "puck.v2"); err != nil {
			t.Errorf("%s: %v", state, err)
		}
		refused(t, CanShutdown(st, "puck.v2"), "puck.v2 is "+state+", not running")
	}
	refused(t, CanForceOff(st, "Desktop 11"), "Desktop 11 is already shut off")
}

// The scene's gateway does not autostart, so it blocks too until it does.
func TestCanPowerOff(t *testing.T) {
	st := scene()
	refused(t, CanPowerOff(st), "gateway is running and does not start with Tower; shut it off first")
	st.VMs[0].Autostart = true
	refused(t, CanPowerOff(st), "puck.v2 is running and does not start with Tower")
	// anything but shut off may be in use: a paused or pmsuspended guest keeps its work in memory
	for _, state := range []string{"paused", "in shutdown", "pmsuspended", "crashed"} {
		st.VMs[1].State = state
		refused(t, CanPowerOff(st), "puck.v2 is "+state+" and does not start with Tower")
	}
	st.VMs[1].State = "shut off" // only gateway runs, and it starts with Tower
	if err := CanPowerOff(st); err != nil {
		t.Fatal(err)
	}
}

// bootScene is the scene on a libvirt that can start a VM once after a boot, gateway starting with
// Tower.
func bootScene() *tower.State {
	st := scene()
	for i := range st.VMs {
		st.VMs[i].HasOnce = true
	}
	st.VM("gateway").Autostart = true
	return st
}

func TestCanStartOnce(t *testing.T) {
	for _, vm := range []string{"puck.v2", "Desktop 11", "small"} { // running, or shut off
		if err := CanStartOnce(bootScene(), vm); err != nil {
			t.Errorf("%s: %v", vm, err)
		}
	}
	for name, c := range map[string]struct {
		vm   string
		set  func(*tower.State)
		want string
	}{
		"no such VM":                  {"nope", func(*tower.State) {}, "no VM named"},
		"it starts with Tower":        {"gateway", func(*tower.State) {}, "gateway starts with Tower already"},
		"an older libvirt":            {"puck.v2", func(st *tower.State) { st.VM("puck.v2").HasOnce = false }, "cannot start a VM just once"},
		"paused":                      {"puck.v2", func(st *tower.State) { st.VM("puck.v2").State = "paused" }, "puck.v2 is paused"},
		"suspended":                   {"puck.v2", func(st *tower.State) { st.VM("puck.v2").State = "pmsuspended" }, "puck.v2 is pmsuspended"},
		"encrypted and locked":        {"puck", func(*tower.State) {}, "puck's disk is encrypted and its key is never loaded at boot"},
		"encrypted, its key loaded":   {"puck", func(st *tower.State) { st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available" }, "puck's disk is encrypted"},
		"its card goes to another":    {"puck.v2", func(st *tower.State) { st.VM("Desktop 11").Autostart = true }, "Desktop 11 starts with Tower and holds 0000:01:00.0"},
		"its CD-ROM is on hdd":        {"puck.v2", cdrom("/mnt/hdd/isos/a.iso"), "puck.v2's CD-ROM /mnt/hdd/isos/a.iso is on hdd, which Tower imports only after it has started its VMs"},
		"a folder of hdd":             {"puck.v2", sharing("/mnt/hdd/tank"), "puck.v2's filesystem /mnt/hdd/tank is on hdd"},
		"a folder that is encrypted":  {"puck.v2", sharing("/mnt/nvme/secrets"), "/mnt/nvme/secrets is on nvme/secrets, which is encrypted and locked at boot"},
		"another could hold its card": {"puck.v2", func(st *tower.State) { st.Errors = map[string]string{"vm small": "timed out"} }, "small could not be read"},
	} {
		st := bootScene()
		c.set(st)
		t.Run(name, func(t *testing.T) { refused(t, CanStartOnce(st, c.vm), c.want) })
	}
}

// cdrom puts src in puck.v2's drive; sharing shares dir with it. bootScene has neither pool's
// datasets for them, so they add them.
func cdrom(src string) func(*tower.State) {
	return func(st *tower.State) {
		addAtBoot(st)
		vm := st.VM("puck.v2")
		vm.Disks = append(slices.Clone(vm.Disks), tower.Disk{Device: "cdrom", Target: "sda", Source: src, Empty: src == ""})
	}
}

func sharing(dir string) func(*tower.State) {
	return func(st *tower.State) {
		addAtBoot(st)
		st.VM("puck.v2").Filesystems = []tower.Filesystem{{Type: "mount", Source: dir, Target: "share"}}
	}
}

func addAtBoot(st *tower.State) {
	st.Datasets = append(slices.Clone(st.Datasets),
		tower.Dataset{Name: "hdd/isos", Mountpoint: "/mnt/hdd/isos"}, tower.Dataset{Name: "hdd/tank", Mountpoint: "/mnt/hdd/tank"},
		tower.Dataset{Name: "nvme/isos", Mountpoint: "/mnt/nvme/isos"},
		tower.Dataset{Name: "nvme/secrets", Mountpoint: "/mnt/nvme/secrets", EncryptionRoot: "nvme/secrets", KeyStatus: "available"})
}

// What a boot finds: a CD-ROM on nvme or in libvirt's own state, and an empty drive.
func TestStartsAtBootWithWhatIsThere(t *testing.T) {
	for _, src := range []string{"/mnt/nvme/isos/a.iso", "/var/lib/libvirt/images/a.iso", ""} {
		st := bootScene()
		cdrom(src)(st)
		if err := errors.Join(CanStartOnce(st, "puck.v2"), CanAutostart(st, "puck.v2", true)); err != nil {
			t.Errorf("%q: %v", src, err)
		}
	}
	st := bootScene()
	cdrom("/mnt/hdd/isos/a.iso")(st)
	refused(t, CanAutostart(st, "puck.v2", true), "puck.v2's CD-ROM /mnt/hdd/isos/a.iso is on hdd")
	if err := CanAutostart(st, "puck.v2", false); err != nil {
		t.Errorf("off: %v", err)
	}
}

// A path towerui cannot place may be on hdd or encrypted under another name, or on Tower's root,
// which is in memory and new at every boot, or there after all, as a whole disk is: towerui cannot
// tell, so such a VM is not started at boot, and its autostart can still be switched off.
func TestNotStartedAtBootWithAPathOnNoDataset(t *testing.T) {
	disk := func(src string) func(*tower.State) {
		return func(st *tower.State) {
			vm := st.VM("small")
			vm.Disks = append(slices.Clone(vm.Disks), tower.Disk{Device: "disk", Target: "vdb", Source: src})
		}
	}
	for name, c := range map[string]struct {
		vm   string
		set  func(*tower.State)
		what string
	}{
		"a zvol by its minor":           {"small", disk("/dev/zd32"), "disk /dev/zd32"},
		"a disk by its id":              {"small", disk("/dev/disk/by-id/ata-X"), "disk /dev/disk/by-id/ata-X"},
		"an image on hdd, not imported": {"small", disk("/mnt/hdd/x.img"), "disk /mnt/hdd/x.img"},
		"a CD-ROM on Tower's root":      {"puck.v2", cdrom("/root/a.iso"), "CD-ROM /root/a.iso"},
		"Tower's own CD drive":          {"puck.v2", cdrom("/dev/sr0"), "CD-ROM /dev/sr0"},
		"a folder of Tower's root":      {"puck.v2", sharing("/srv/share"), "filesystem /srv/share"},
	} {
		t.Run(name, func(t *testing.T) {
			st := bootScene()
			st.Datasets = slices.DeleteFunc(slices.Clone(st.Datasets), func(d tower.Dataset) bool { return tower.Within(d.Name, "hdd") })
			c.set(st)
			want := c.vm + "'s " + c.what + " is not on a known dataset, so towerui cannot tell whether it is there when Tower starts its VMs"
			refused(t, CanAutostart(st, c.vm, true), want)
			refused(t, CanStartOnce(st, c.vm), want)
			if err := CanAutostart(st, c.vm, false); err != nil {
				t.Errorf("off: %v", err)
			}
		})
	}
}

// diskOf gives small, whose own disk it leaves out, the <disk> x.
func diskOf(t *testing.T, x string) func(*tower.State) {
	return func(st *tower.State) { st.VM("small").Disks = domain(t, "small", "", "", x).Disks }
}

// A drive with nothing in it opens nothing. A disk or a CD-ROM on the network, or in a libvirt
// pool, has no path either, but it is not empty; a partition of a zvol is a path towerui does not
// place.
func TestStartsAtBootByWhatTheDefinitionOpens(t *testing.T) {
	floppy, cd := "<target dev='fda' bus='fdc'/></disk>", "<target dev='hda' bus='ide'/><readonly/></disk>"
	remote := "<source protocol='https' name='/a.iso'><host name='192.0.2.4' port='443'/></source>"
	unknown := " is not on a known dataset, so towerui cannot tell whether it is there when Tower starts its VMs"
	for name, c := range map[string]struct{ xml, want string }{
		"an empty floppy drive":       {"<disk type='file' device='floppy'>" + floppy, ""},
		"an empty block floppy drive": {"<disk type='block' device='floppy'>" + floppy, ""},
		"an empty CD-ROM":             {"<disk type='file' device='cdrom'>" + cd, ""},
		"a partition of a zvol":       {"<disk type='block' device='disk'><source dev='/dev/zvol/nvme/boot/vol-part1'/><target dev='vda'/></disk>", "small's disk /dev/zvol/nvme/boot/vol-part1" + unknown},
		"a floppy of a pool":          {"<disk type='volume' device='floppy'><source pool='p' volume='f.img'/>" + floppy, "small's floppy fda" + unknown},
		"a CD-ROM on the network":     {"<disk type='network' device='cdrom'>" + remote + cd, "small's CD-ROM hda" + unknown},
		"a disk on the network":       {"<disk type='network' device='disk'><source protocol='nbd' name='x'><host name='192.0.2.4'/></source><target dev='vdb'/></disk>", "small's disk vdb" + unknown},
		"a disk without the source":   {"<disk type='block' device='disk'><target dev='vdb'/></disk>", "small's disk vdb" + unknown},
	} {
		t.Run(name, func(t *testing.T) {
			st := bootScene()
			st.Datasets = append(slices.Clone(st.Datasets), tower.Dataset{Name: "nvme/boot/vol", Volume: true})
			diskOf(t, c.xml)(st)
			for _, err := range []error{CanAutostart(st, "small", true), CanStartOnce(st, "small")} {
				if c.want != "" {
					refused(t, err, c.want)
				} else if err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// Every VM of the real Tower opens only what a boot finds, but for a disk that is encrypted.
func TestRealVMsAreThereAtBoot(t *testing.T) {
	f := towertest.ReplayReal(t, filepath.Join("..", "tower", "testdata", "real", "calls.json"))
	st, err := tower.GatherWith(context.Background(), f, tower.DefaultSharePaths, tower.SecVMs|tower.SecDatasets)
	if err != nil {
		t.Fatal(err)
	}
	for i := range st.VMs {
		vm := &st.VMs[i]
		if err := notThereAtBoot(st, vm); err != nil && len(st.EncryptedDisks(vm)) == 0 {
			t.Error(err)
		}
	}
}

// A VM made elsewhere may have a name towerui sends no command with.
func TestCanStartOnceNeedsANameItCanSend(t *testing.T) {
	st := bootScene()
	st.VM("small").Name = "sm*ll"
	refused(t, CanStartOnce(st, "sm*ll"), "invalid VM name")
}

// virsh would take the name for an ID or a UUID, and act on the VM that has it: a VM so named gets no
// action at all, Force off included, whatever its state.
func TestNoActionOnAVMVirshTakesForAnother(t *testing.T) {
	const uuid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	for _, name := range []string{"3", uuid} {
		for _, state := range []string{"shut off", "running"} {
			st := bootScene()
			st.VM("puck.v2").State = "shut off" // or it stops the restart first
			vm := st.VM("small")
			vm.Name, vm.State = name, state
			vm.Disks = []tower.Disk{{Device: "disk", Source: tower.VMZvolDev(name), Target: "vda"}}
			st.Datasets = append(st.Datasets, tower.Dataset{Name: tower.VMDataset(name)},
				tower.Dataset{Name: tower.VMZvol(name), Volume: true, Snapshots: []tower.Snapshot{{Dataset: tower.VMZvol(name), Name: "ui-1"}}})
			_, rollback := CanRollback(st, tower.VMZvol(name), "ui-1")
			for action, err := range map[string]error{
				"start": CanStart(st, name), "start once": CanStartOnce(st, name), "shutdown": CanShutdown(st, name), "force off": CanForceOff(st, name),
				"autostart on": CanAutostart(st, name, true), "autostart off": CanAutostart(st, name, false),
				"unlock and start": CanUnlockStart(st, tower.VMZvol(name), name), "restart": CanRestart(st, []string{name}),
				"copy": CanCopy(st, name, "cp"), "edit": CanEdit(st, name, nil), "delete": CanDelete(st, name, nil), "rollback": rollback,
			} {
				if err == nil || !strings.Contains(err.Error(), "takes the name") {
					t.Errorf("%s of %q, %s: %v", action, name, state, err)
				}
			}
		}
	}
}

// While such a VM runs it blocks Restart and Power off, and the refusal says how to shut it off on Tower:
// its panel here refuses to.
func TestRestartAndPowerOffBesideAVMVirshTakesForAnother(t *testing.T) {
	const uuid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	for _, state := range []string{"running", "paused"} {
		st := bootScene()
		st.VM("puck.v2").State = "shut off"
		vm := st.VM("small")
		vm.Name, vm.UUID, vm.State = "3", uuid, state
		for action, err := range map[string]error{"restart": CanRestart(st, nil), "power off": CanPowerOff(st)} {
			refused(t, err, "3 is "+state+" and does not start with Tower; virsh takes the name")
			refused(t, err, "virsh shutdown "+uuid)
			if err != nil && strings.Contains(err.Error(), "shut it off first") {
				t.Errorf("%s, %s: sends the user to a panel that refuses: %v", action, state, err)
			}
		}
	}
}

func TestCanRestart(t *testing.T) {
	off := func(st *tower.State) { st.VM("puck.v2").State = "shut off" }
	for name, c := range map[string]struct {
		set   func(*tower.State)
		start []string
	}{
		"only gateway runs":                    {off, nil},
		"puck.v2 runs and is started again":    {func(*tower.State) {}, []string{"puck.v2"}},
		"one that is off is started":           {off, []string{"Desktop 11"}},
		"two are started":                      {func(*tower.State) {}, []string{"puck.v2", "small"}},
		"without the mark, nothing to restart": {func(st *tower.State) { off(st); st.VM("puck.v2").HasOnce = false }, nil},
	} {
		st := bootScene()
		c.set(st)
		if err := CanRestart(st, c.start); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string]struct {
		set   func(*tower.State)
		start []string
		want  string
	}{
		"puck.v2 runs and is not ticked": {func(*tower.State) {}, nil,
			"puck.v2 is running and does not start with Tower; tick it to be started again after the boot, or shut it off first"},
		"another one is ticked": {func(*tower.State) {}, []string{"small"}, "puck.v2 is running and does not start with Tower"},
		"it could not be started again": {func(st *tower.State) { st.VM("puck").State = "running"; off(st) }, nil,
			"puck is running and does not start with Tower; shut it off first (it cannot be started again after the boot: puck's disk is encrypted"},
		"its CD-ROM is on no dataset": {cdrom("/root/a.iso"), nil,
			"puck.v2 is running and does not start with Tower; shut it off first (it cannot be started again after the boot: puck.v2's CD-ROM /root/a.iso is not on a known dataset"},
		"its CD-ROM is on no dataset, ticked": {cdrom("/root/a.iso"), []string{"puck.v2"}, "puck.v2's CD-ROM /root/a.iso is not on a known dataset"},
		"a paused one":                        {func(st *tower.State) { st.VM("puck.v2").State = "paused" }, nil, "puck.v2 is paused and does not start with Tower; shut it off first"},
		"a paused one, ticked":                {func(st *tower.State) { st.VM("puck.v2").State = "paused" }, []string{"puck.v2"}, "puck.v2 is paused"},
		"gateway ticked":                      {func(*tower.State) {}, []string{"gateway", "puck.v2"}, "gateway starts with Tower already"},
		"no such VM":                          {off, []string{"nope"}, "no VM named"},
		"two with one card":                   {off, []string{"Desktop 11", "puck.v2"}, "puck.v2 holds 0000:01:00.0, which Desktop 11 passes through too; start only one of them"},
		"more than Tower's memory": {func(st *tower.State) { st.VM("small").MemoryKiB = 12 << 20 }, []string{"puck.v2", "small"},
			"not enough memory to start gateway, puck.v2 and small with Tower: they need 62.0 GiB and Tower has 61.0 GiB; leave one unticked (shut it off first if it runs)"},
		"a VM not read": {func(st *tower.State) { off(st); st.Errors = map[string]string{"vm small": "timed out"} }, nil, "vm small could not be read"},
	} {
		st := bootScene()
		c.set(st)
		t.Run(name, func(t *testing.T) { refused(t, CanRestart(st, c.start), c.want) })
	}
}

func TestProtected(t *testing.T) {
	for _, c := range []struct {
		ds, snap string
		want     bool
	}{
		{"nvme", "p0", true}, {"nvme/vms", "pre", true}, {"nvme", "cutover", true}, {"nvme", "cutover-prev", true},
		{"hdd/backups", "ui-1", true}, {"hdd/backups/nvme/vms", "ui-1", true},
		{"nvme", "ui-1", false}, {"hdd/backupsx", "ui-1", false},
	} {
		if got := IsProtected(c.ds, c.snap); got != c.want {
			t.Errorf("IsProtected(%q, %q) = %v", c.ds, c.snap, got)
		}
	}
}

func TestSnapshotCreateDestroy(t *testing.T) {
	st := scene()
	if err := CanSnapshotCreate(st, "nvme/vms/puck.v2", false); err != nil {
		t.Fatal(err)
	}
	refused(t, CanSnapshotCreate(st, "hdd/backups/nvme", false), "backups")
	refused(t, CanSnapshotCreate(st, "nvme/nope", false), "no dataset")
	if err := CanSnapshotDestroy(st, "nvme/vms/puck.v2", "ui-1", "", 0); err != nil {
		t.Fatal(err)
	}
	refused(t, CanSnapshotDestroy(st, "nvme/vms/Desktop 11", "cutover", "", 0), "only ui-")
	refused(t, CanSnapshotDestroy(st, "hdd/backups/nvme", "ui-x", "", 0), "backups")
	refused(t, CanSnapshotDestroy(st, "nvme/vms/puck.v2", "ui-1", "nvme/clone", 0), "clone")
	refused(t, CanSnapshotDestroy(st, "nvme/vms/puck.v2", "ui-1", "", 1), "hold")
	refused(t, CanSnapshotDestroy(st, "nvme/vms/puck.v2", "ui-9", "", 0), "no snapshot")
}

func TestCanRollback(t *testing.T) {
	st := scene()
	vm, err := CanRollback(st, "nvme/vms/Desktop 11", "cutover") // newer: only ui-*
	if err != nil || vm != "Desktop 11" {
		t.Fatalf("got %q, %v", vm, err)
	}
	_, err = CanRollback(st, "nvme/vms/puck.v2", "ui-1")
	refused(t, err, "puck.v2 is running")
	_, err = CanRollback(st, "nvme/vms", "cutover")
	refused(t, err, "not the dataset of exactly one VM")
	_, err = CanRollback(st, "hdd/backups/nvme", "ui-x")
	refused(t, err, "backups")
	st.Datasets[2].Snapshots = append(st.Datasets[2].Snapshots, tower.Snapshot{Dataset: "nvme/vms/Desktop 11", Name: "manual"})
	_, err = CanRollback(st, "nvme/vms/Desktop 11", "cutover")
	refused(t, err, "would destroy nvme/vms/Desktop 11@manual")
}

func TestCanInstall(t *testing.T) {
	st := scene()
	ups := []tower.UpdateEntry{{ID: "toweros-20261015.1"}, {ID: "toweros-20261012.1"}, {ID: "toweros-20261007.2", Booted: true}}
	// towerOS has no update gate (R175): any staged version but the booted one installs
	for _, id := range []string{"toweros-20261012.1", "toweros-20261015.1"} {
		if err := CanInstall(st, ups, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	refused(t, CanInstall(st, ups, "toweros-20261007.2"), "already booted")
	refused(t, CanInstall(st, ups, "toweros-20990101.1"), "not staged")
	refused(t, CanInstall(st, ups, "--untested"), "invalid")
}

func TestCanScrub(t *testing.T) {
	if err := CanScrub(scene(), "nvme"); err != nil {
		t.Fatal(err)
	}
	refused(t, CanScrub(scene(), "tank"), "no pool")
}

func TestCanStartLockedDisk(t *testing.T) {
	st := scene()
	refused(t, CanStart(st, "puck"), "unlock nvme/vms/puck/disk0 first")
	st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available"
	if err := CanStart(st, "puck"); err != nil {
		t.Fatalf("unlocked: %v", err)
	}
}

func TestCanUnlock(t *testing.T) {
	st := scene()
	if err := CanUnlock(st, "nvme/vms/puck/disk0"); err != nil {
		t.Fatalf("locked root: %v", err)
	}
	refused(t, CanUnlock(st, "nvme/vms/puck"), "not encrypted")
	refused(t, CanUnlock(st, "nope"), "no dataset")
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/vms/puck/disk1", KeyStatus: "unavailable", EncryptionRoot: "nvme/vms/puck/disk0"})
	refused(t, CanUnlock(st, "nvme/vms/puck/disk1"), "takes its key from nvme/vms/puck/disk0")
	st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available"
	refused(t, CanUnlock(st, "nvme/vms/puck/disk0"), "already unlocked")
}

// A filesystem with a key of its own is not unlocked while a dataset above it is locked: zfs would
// make its mount point in the plain directory that the locked one mounts over later, hiding it.
// The one to unlock first is the locked dataset's encryption root. A zvol mounts nothing, and a
// parent that is only not mounted (canmount=off) is not locked.
func TestCanUnlockBelowALockedDataset(t *testing.T) {
	st := sceneWithData() // nvme/vault is a locked filesystem
	st.Datasets = append(st.Datasets,
		tower.Dataset{Name: "nvme/vault/own", Mountpoint: "/mnt/nvme/vault/own", KeyStatus: "unavailable", EncryptionRoot: "nvme/vault/own"},
		tower.Dataset{Name: "nvme/vault/kept", Mountpoint: "/mnt/nvme/vault/kept", KeyStatus: "unavailable", EncryptionRoot: "nvme/vault"},
		tower.Dataset{Name: "nvme/vault/kept/deep", Mountpoint: "/mnt/nvme/vault/kept/deep", KeyStatus: "unavailable", EncryptionRoot: "nvme/vault/kept/deep"},
		tower.Dataset{Name: "nvme/vault/disk", Volume: true, KeyStatus: "unavailable", EncryptionRoot: "nvme/vault/disk"},
		tower.Dataset{Name: "nvme/vms/sealed", Mountpoint: "/mnt/nvme/vms/sealed", KeyStatus: "unavailable", EncryptionRoot: "nvme/vms/sealed"},
	)
	refused(t, CanUnlock(st, "nvme/vault/own"), "nvme/vault/own is below nvme/vault, which is locked; unlock nvme/vault first")
	refused(t, CanUnlock(st, "nvme/vault/kept/deep"), "nvme/vault/kept/deep is below nvme/vault/kept, which is locked; unlock nvme/vault first")
	if err := CanUnlock(st, "nvme/vault/disk"); err != nil {
		t.Fatalf("a zvol below a locked filesystem: %v", err)
	}
	if err := CanUnlock(st, "nvme/vms/sealed"); err != nil { // nvme/vms is canmount=off: not mounted, not locked
		t.Fatalf("below a parent that is only not mounted: %v", err)
	}
	st.Dataset("nvme/vault").KeyStatus, st.Dataset("nvme/vault/kept").KeyStatus = "available", "available" // kept takes vault's key
	for _, ds := range []string{"nvme/vault/own", "nvme/vault/kept/deep"} {
		if err := CanUnlock(st, ds); err != nil {
			t.Fatalf("%s with everything above it unlocked: %v", ds, err)
		}
	}
}

// Two VMs conflict on a passthrough device they both list, or on two functions of one card (they
// share its IOMMU group), and the device named is one both list when there is one; two different
// cards do not conflict, and neither does a VM without any.
func TestSharedDevice(t *testing.T) {
	vm := func(devs ...string) *tower.VM { return &tower.VM{Name: "a", Hostdevs: devs} }
	for _, c := range []struct {
		a, b *tower.VM
		want string
	}{
		{vm("0000:01:00.0"), vm("0000:01:00.0"), "0000:01:00.0, which a passes through too"},
		{vm("0000:01:00.0"), vm("0000:01:00.1"), "0000:01:00.1, on the same card as a's 0000:01:00.0"}, // a GPU and its audio
		{vm("0000:00:1f.3", "0000:01:00.1"), vm(trio...), "0000:01:00.1, which a passes through too"},  // the same before the same card
		{vm("0000:01:00.0"), vm("0000:02:00.0"), ""},                                                   // another card
		{vm("0000:01:00.0"), vm("0001:01:00.0"), ""},                                                   // another PCI domain
		{vm(), vm(trio...), ""},
		{vm(trio...), vm(), ""},
	} {
		if got := sharedDevice(c.a, c.b); got != c.want {
			t.Errorf("sharedDevice(%q, %q) = %q, want %q", c.a.Hostdevs, c.b.Hostdevs, got, c.want)
		}
	}
}

// A VM on one function of the GPU that puck.v2 (running) passes through is not started; one on a
// device nobody else uses is.
func TestCanStartSharedCard(t *testing.T) {
	st := scene()
	st.VM("small").Hostdevs = []string{"0000:01:00.1"}
	refused(t, CanStart(st, "small"), "puck.v2 holds 0000:01:00.1, which small passes through too; shut it down first")
	st.VM("small").Hostdevs = []string{"0000:01:00.3"}
	refused(t, CanStart(st, "small"), "puck.v2 holds 0000:01:00.0, on the same card as small's 0000:01:00.3; shut it down first")
	st.VM("small").Hostdevs = []string{"0000:02:00.0"}
	if err := CanStart(st, "small"); err != nil {
		t.Fatalf("a device of its own: %v", err)
	}
}

func TestDeviceConflictTreatsNonShutOffAsHolding(t *testing.T) {
	for _, state := range []string{"paused", "crashed", "pmsuspended", "unknown", "in shutdown"} {
		st := scene()
		st.VMs[1].State = state
		refused(t, CanStart(st, "Desktop 11"), "puck.v2 holds 0000:01:00.0, which Desktop 11 passes through too; shut it down first")
	}
	st := scene()
	st.VMs[1].State = "shut off"
	st.Errors = map[string]string{"vm puck.v2": "dumpxml failed"}
	refused(t, CanStart(st, "Desktop 11"), "puck.v2")
	// a VM without passthrough is not affected by others' unknown hostdevs
	st.Errors = map[string]string{"vm gateway": "x"}
	if err := CanStart(st, "small"); err != nil {
		t.Fatal(err)
	}
}

func TestCanInstallFailsClosed(t *testing.T) {
	ups := []tower.UpdateEntry{{ID: "toweros-20261012.1"}}
	st := scene()
	st.Host.TowerOSID = ""
	refused(t, CanInstall(st, ups, "toweros-20261012.1"), "booted")
	st = scene()
	st.Errors = map[string]string{"host": "x"}
	refused(t, CanInstall(st, ups, "toweros-20261012.1"), "booted")
}

func TestCanRollbackFailsClosed(t *testing.T) {
	for _, state := range []string{"paused", "crashed", "pmsuspended", "unknown"} {
		st := scene()
		st.VMs[2].State = state
		_, err := CanRollback(st, "nvme/vms/Desktop 11", "cutover")
		refused(t, err, "shut it off")
	}
}

func TestRollbackOwner(t *testing.T) {
	st := scene()
	if got := RollbackOwner(st, "nvme/vms/Desktop 11"); got != "Desktop 11" {
		t.Fatalf("got %q", got)
	}
	for _, ds := range []string{"nvme/vms", "nvme", "hdd/backups/nvme", "nvme/nope"} {
		if got := RollbackOwner(st, ds); got != "" {
			t.Errorf("%s: got %q", ds, got)
		}
	}
}

// A VM on its zvol: the zvol is its disk; the parent dataset (the frozen image) is not.
func TestRollbackOwnerZvol(t *testing.T) {
	st := scene()
	st.VMs[2].Disks[0].Source = "/dev/zvol/nvme/vms/Desktop+11/disk0"
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/vms/Desktop 11/disk0", Snapshots: []tower.Snapshot{
		{Dataset: "nvme/vms/Desktop 11/disk0", Name: "ui-1"},
	}})
	if got := RollbackOwner(st, "nvme/vms/Desktop 11/disk0"); got != "Desktop 11" {
		t.Fatalf("zvol: got %q", got)
	}
	if got := RollbackOwner(st, "nvme/vms/Desktop 11"); got != "" {
		t.Fatalf("the zvol's parent: got %q", got)
	}
	if vm, err := CanRollback(st, "nvme/vms/Desktop 11/disk0", "ui-1"); err != nil || vm != "Desktop 11" {
		t.Fatalf("CanRollback zvol: %q %v", vm, err)
	}
	_, err := CanRollback(st, "nvme/vms/Desktop 11", "cutover")
	refused(t, err, "not the dataset of exactly one VM")
}

func TestRecursiveSnapshotSkipsReplica(t *testing.T) {
	st := scene()
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "hdd"}, tower.Dataset{Name: "hdd/backups"})
	refused(t, CanSnapshotCreate(st, "hdd", true), "backups")
	if err := CanSnapshotCreate(st, "hdd", false); err != nil {
		t.Fatal(err)
	}
	if err := CanSnapshotCreate(st, "nvme", true); err != nil {
		t.Fatal(err)
	}
}

func TestCanLock(t *testing.T) {
	st := scene()
	refused(t, CanLock(st, "nvme/vms/puck/disk0"), "already locked")
	st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available"
	if err := CanLock(st, "nvme/vms/puck/disk0"); err != nil {
		t.Fatalf("puck off: %v", err)
	}
	refused(t, CanLock(st, "nvme/vms/puck"), "not encrypted")
	refused(t, CanLock(st, "nope"), "no dataset")
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/vms/puck/disk1", KeyStatus: "available", EncryptionRoot: "nvme/vms/puck/disk0"})
	refused(t, CanLock(st, "nvme/vms/puck/disk1"), "takes its key from nvme/vms/puck/disk0")
	for _, state := range []string{"running", "paused", "unknown", "in shutdown"} {
		st.VM("puck").State = state
		refused(t, CanLock(st, "nvme/vms/puck/disk0"), "puck is "+state+"; shut it off")
	}
}

// Locking a filesystem unmounts it with every filesystem below it, so it is refused, naming the
// share, while a towerui share is on it: its record on the root, on a dataset below it or on one
// keyed on it, or its folder at or below where one of those mounts. A zvol holds no share, so its
// lock reads none.
func TestCanLockRefusedUnderAShare(t *testing.T) {
	scene := func() *tower.State {
		st := sceneWithFolders() // its nvme/vms/puck/disk0 is a zvol, and its nvme/vault a filesystem
		st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available"
		vault := st.Dataset("nvme/vault")
		vault.KeyStatus, vault.Mounted, vault.MountedOn = "available", true, "/mnt/nvme/vault"
		st.Datasets = append(st.Datasets,
			tower.Dataset{Name: "nvme/vault/docs", Mountpoint: "/srv/docs", Mounted: true, MountedOn: "/srv/docs", KeyStatus: "available", EncryptionRoot: "nvme/vault"},
			tower.Dataset{Name: "nvme/vault/inner", Mountpoint: "/mnt/nvme/vault/inner", Mounted: true, MountedOn: "/mnt/nvme/vault/inner", KeyStatus: "available", EncryptionRoot: "nvme/vault"},
			tower.Dataset{Name: "nvme/copy", Mountpoint: "/mnt/nvme/copy", Mounted: true, MountedOn: "/mnt/nvme/copy", KeyStatus: "available", EncryptionRoot: "nvme/vault"}, // a clone of it
			tower.Dataset{Name: "nvme/plain", Mountpoint: "/mnt/nvme/vault/plain", Mounted: true, MountedOn: "/mnt/nvme/vault/plain"},
			tower.Dataset{Name: "nvme/vault2", Mountpoint: "/mnt/nvme/vault2", Mounted: true, MountedOn: "/mnt/nvme/vault2"},
		)
		return st
	}
	st := scene()
	if err := CanLock(st, "nvme/vault"); err != nil {
		t.Fatalf("no share on it: %v", err)
	}
	for _, c := range []struct {
		rec tower.ShareRecord
		on  string
	}{
		{tower.ShareRecord{Holder: "nvme/vault", Key: "vault", Value: "name=Vault path=. smb=guest-ro", Folder: "/mnt/nvme/vault"}, "the share Vault is on nvme/vault"},
		{tower.ShareRecord{Holder: "nvme/vault/docs", Key: "papers", Value: "name=Papers path=p smb=guest-ro", Folder: "/srv/docs/p"}, "the share Papers is on nvme/vault/docs"},
		{tower.ShareRecord{Holder: "nvme/copy", Key: "copy", Value: "name=Copy path=. smb=guest-ro", Folder: "/mnt/nvme/copy"}, "the share Copy is on nvme/copy"},
		{tower.ShareRecord{Holder: "nvme/plain", Key: "plain", Value: "name=Plain path=x smb=guest-ro", Folder: "/mnt/nvme/vault/plain/x"}, "the share Plain is on nvme/vault"},
		{tower.ShareRecord{Holder: "hdd/tank", Key: "moved", Value: "name=Moved path=m smb=guest-ro", Folder: "/srv/docs/m"}, "the share Moved is on nvme/vault/docs"},
		{tower.ShareRecord{Holder: "nvme", Key: "deep", Value: "name=Deep path=vault/inner/x smb=guest-ro", Folder: "/mnt/nvme/vault/inner/x"}, "the share Deep is on nvme/vault/inner"},
		{tower.ShareRecord{Holder: "nvme/vault", Key: "junk", Value: "garbage"}, "the share junk is on nvme/vault"},
	} {
		st := scene()
		st.Shares.Records = append(st.Shares.Records, c.rec)
		refused(t, CanLock(st, "nvme/vault"), c.on+"; locking nvme/vault would unmount its folder, so unshare it first")
	}
	// a share beside it, on a name or a path that only starts like it, is no share on it
	st.Shares.Records = append(st.Shares.Records,
		tower.ShareRecord{Holder: "nvme/vault2", Key: "next", Value: "name=Next path=. smb=guest-ro", Folder: "/mnt/nvme/vault2"},
		tower.ShareRecord{Holder: "nvme", Key: "top", Value: "name=Top path=vaultx smb=guest-ro", Folder: "/mnt/nvme/vaultx"})
	if err := CanLock(st, "nvme/vault"); err != nil {
		t.Fatalf("shares beside it: %v", err)
	}
	// the shares are read for a filesystem, never for a zvol
	st.Errors = map[string]string{"shares": "boom"}
	refused(t, CanLock(st, "nvme/vault"), "Tower's shares could not be read completely")
	if err := CanLock(st, "nvme/vms/puck/disk0"); err != nil {
		t.Fatalf("a zvol with the shares unreadable: %v", err)
	}
	st.Errors, st.Unread = nil, tower.SecShares
	refused(t, CanLock(st, "nvme/vault"), "Tower's shares were not read")
	if err := CanLock(st, "nvme/vms/puck/disk0"); err != nil {
		t.Fatalf("a zvol with the shares unread: %v", err)
	}
}

func TestCanAutostart(t *testing.T) {
	st := scene()
	if err := CanAutostart(st, "Desktop 11", true); err != nil {
		t.Fatalf("Desktop 11 on: %v", err)
	}
	st.VM("puck.v2").Autostart = true // running or not, a second VM on the same devices at boot is one too many
	refused(t, CanAutostart(st, "Desktop 11", true), "puck.v2 already autostarts with 0000:01:00.0, which Desktop 11 passes through too; one at a time")
	refused(t, CanAutostart(st, "puck", true), "puck's disk is encrypted and its key is never loaded at boot, so autostart would fail")
	st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available" // unlocked now is still locked at boot
	refused(t, CanAutostart(st, "puck", true), "encrypted")
	if err := CanAutostart(st, "puck", false); err != nil {
		t.Fatalf("puck off: %v", err)
	}
	if err := CanAutostart(st, "gateway", false); err != nil {
		t.Fatalf("gateway off: %v", err)
	}
	refused(t, CanAutostart(st, "nope", true), "no VM named")
}

// A VM whose dominfo failed reads as "unknown" and not autostarting, though its XML still lists
// its devices: it may well autostart, so no other VM on them may be switched on.
func TestCanAutostartDeviceUnread(t *testing.T) {
	st := scene()
	st.VM("puck.v2").Autostart = true
	refused(t, CanAutostart(st, "Desktop 11", true), "puck.v2 already autostarts with 0000:01:00.0, which Desktop 11 passes through too; one at a time")
	st = scene()
	st.VM("puck.v2").State, st.VM("puck.v2").Autostart = "unknown", false
	st.Errors = map[string]string{"vm puck.v2": "dominfo failed"}
	refused(t, CanAutostart(st, "Desktop 11", true), "puck.v2 could not be read, so it may hold a device Desktop 11 passes through")
	// a VM without passthrough is not affected by another's unknown state
	if err := CanAutostart(st, "gateway", true); err != nil {
		t.Fatalf("gateway on: %v", err)
	}
}

// A loaded root is an encryption root whose key is loaded: a dataset that inherits its key, one
// whose key is not loaded and an unencrypted one are not.
func TestLoadedRoot(t *testing.T) {
	for _, c := range []struct {
		d    tower.Dataset
		want bool
	}{
		{tower.Dataset{Name: "nvme/secrets", KeyStatus: "available", EncryptionRoot: "nvme/secrets"}, true},
		{tower.Dataset{Name: "nvme/secrets/a", KeyStatus: "available", EncryptionRoot: "nvme/secrets"}, false},
		{tower.Dataset{Name: "nvme/secrets", KeyStatus: "unavailable", EncryptionRoot: "nvme/secrets"}, false},
		{tower.Dataset{Name: "nvme/data", KeyStatus: "-", EncryptionRoot: "-"}, false},
	} {
		if got := LoadedRoot(c.d); got != c.want {
			t.Errorf("%+v: %v, want %v", c.d, got, c.want)
		}
	}
}

func TestLoadedDisks(t *testing.T) {
	st := scene()
	if got, err := LoadedDisks(st); err != nil || len(got) != 0 {
		t.Fatalf("all locked: %v %v", got, err)
	}
	st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available"
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/secrets", KeyStatus: "available", EncryptionRoot: "nvme/secrets"}) // no VM: not the sweep's
	got, err := LoadedDisks(st)
	if err != nil || len(got) != 1 || got[0] != (LoadedDisk{Dataset: "nvme/vms/puck/disk0"}) {
		t.Fatalf("puck off: %v %v", got, err)
	}
	// in use in every state but shut off: a paused or suspended guest keeps its disk open
	for _, state := range []string{"running", "paused", "pmsuspended", "crashed", "in shutdown"} {
		st.VM("puck").State = state
		if got, _ := LoadedDisks(st); len(got) != 1 || !got[0].InUse {
			t.Errorf("puck %s: %v", state, got)
		}
	}
	st.Errors = map[string]string{"vm gateway": "boom"}
	if _, err := LoadedDisks(st); err == nil {
		t.Fatal("a VM in an unknown state must stop the sweep")
	}
}

// stickOf is a stick holding versions newest first, "ID STATE" or "ID/BASE STATE", a * on the one
// that runs.
func stickOf(versions ...string) tower.Stick {
	var s tower.Stick
	for _, v := range versions {
		id, state, _ := strings.Cut(v, " ")
		id, base, own := strings.Cut(id, "/")
		if !own {
			base = id
		}
		state, running := strings.CutSuffix(state, "*")
		s.Generations = append(s.Generations, tower.Generation{ID: id, Base: base, State: state, Running: running})
	}
	return s
}

const (
	v13 = "toweros-20261213.1"
	v14 = "toweros-20261214.2"
	v17 = "toweros-20261217.1"
)

func TestCanBootOnce(t *testing.T) {
	switching := stickOf(v17+" trial*", v14+" blessed")
	switching.Switch = "a switch"
	for name, c := range map[string]struct {
		stick tower.Stick
		id    string
		want  string // the refusal, "" for none
	}{
		"out of the running trial":       {stickOf(v17+" trial*", v14+" blessed"), v14, ""},
		"on its last try":                {stickOf(v17+" bad*", v14+" blessed"), v14, ""},
		"past the trial that waits":      {stickOf(v17+" trial", v14+" blessed*"), v14, ""},
		"the trial itself":               {stickOf(v17+" trial*", v14+" blessed"), v17, "not the version Tower falls back to"},
		"an older one than the fallback": {stickOf(v17+" trial*", v14+" blessed", v13+" blessed"), v13, "not the version Tower falls back to"},
		"one that is not there":          {stickOf(v17+" trial*", v14+" blessed"), v13, "not the version Tower falls back to"},
		"nothing proven":                 {stickOf(v17 + " trial*"), v14, "not the version Tower falls back to"},
		"no trial":                       {stickOf(v17+" blessed*", v14+" blessed"), v14, "no version is on trial"},
		"the trial failed: it is over":   {stickOf(v17+" bad", v14+" blessed*"), v14, "no version is on trial"},
		"a switch waits":                 {switching, v14, "settings switch"},
		"the stick could not be read":    {tower.Stick{}, v14, "unknown"},
	} {
		t.Run(name, func(t *testing.T) { allowed(t, CanBootOnce(c.stick, c.id), c.want) })
	}
}

func TestCanGoBack(t *testing.T) {
	switching := stickOf(v17+" blessed*", v14+" blessed")
	switching.Switch = "a switch"
	for name, c := range map[string]struct {
		stick tower.Stick
		base  string
		want  string
	}{
		"to an older version":              {stickOf(v17+" blessed*", v14+" blessed"), v14, ""},
		"beside one that failed":           {stickOf(v17+" bad", v14+" blessed*", v13+" blessed"), v13, ""},
		"to one that failed":               {stickOf(v17+" bad", v14+" blessed*"), v17, "has not passed its checks"},
		"from newer settings":              {stickOf("toweros-20261220.1/"+v17+" blessed*", v14+" blessed"), v14, ""},
		"to the base that runs":            {stickOf("toweros-20261220.1/"+v17+" blessed*", v17+" blessed"), v17, "runs " + v17},
		"to an id that is no base":         {stickOf(v17+" blessed*", "toweros-20261215.1/"+v14+" blessed"), "toweros-20261215.1", "not on the boot stick"},
		"to one that is not there":         {stickOf(v17 + " blessed*"), v14, "not on the boot stick"},
		"while the running one is a trial": {stickOf(v17+" trial*", v14+" blessed"), v14, "on trial"},
		"while a trial waits":              {stickOf(v17+" trial", v14+" blessed*", v13+" blessed"), v13, "on trial"},
		"the running one is not there":     {stickOf(v17+" blessed", v14+" blessed"), v14, "not known to be proven"},
		"a switch waits":                   {switching, v14, "settings switch"},
		"the stick could not be read":      {tower.Stick{}, v14, "unknown"},
	} {
		t.Run(name, func(t *testing.T) { allowed(t, CanGoBack(c.stick, c.base), c.want) })
	}
}

func TestCanUnlockStart(t *testing.T) {
	const disk = "nvme/vms/puck/disk0"
	for name, c := range map[string]struct {
		ds, vm string
		set    func(*tower.State)
		want   string
	}{
		"locked, with room": {disk, "puck", nil, ""},
		"a wrong name":      {disk, "nope", nil, "no VM named"},
		"another VM's disk": {disk, "small", nil, "small has no disk on " + disk},
		"it runs":           {disk, "puck", func(st *tower.State) { st.VM("puck").State = "running" }, "puck is running"},
		"already unlocked":  {disk, "puck", func(st *tower.State) { st.Dataset(disk).KeyStatus = "available" }, "already unlocked"},
		"no memory for it":  {disk, "puck", func(st *tower.State) { st.VM("puck").MemoryKiB = 60 << 20 }, "not enough memory"},
		"its card is taken": {disk, "puck", func(st *tower.State) { st.VM("puck").Hostdevs = trio }, "puck.v2 holds"},
		"a second disk stays shut": {disk, "puck", func(st *tower.State) {
			st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/x", Volume: true, KeyStatus: "unavailable", EncryptionRoot: "nvme/x"})
			vm := st.VM("puck")
			vm.Disks = append(vm.Disks, tower.Disk{Device: "disk", Source: "/dev/zvol/nvme/x"})
		}, "unlock nvme/x first"},
	} {
		t.Run(name, func(t *testing.T) {
			st := scene()
			if c.set != nil {
				c.set(st)
			}
			key := st.Dataset(disk).KeyStatus
			allowed(t, CanUnlockStart(st, c.ds, c.vm), c.want)
			if st.Dataset(disk).KeyStatus != key {
				t.Error("the check changed the state it was given")
			}
		})
	}
}
