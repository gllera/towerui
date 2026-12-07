package policy

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/tower"
)

// trio is the scene's passthrough devices: a GPU, its audio function and a USB controller.
var trio = []string{"0000:01:00.0", "0000:01:00.1", "0000:00:14.0"}

func scene() *tower.State {
	return &tower.State{
		Host: tower.Host{MemAvailKiB: 15440360, ARCSize: 8399689760, ARCMin: 1073741824, TowerOSID: "toweros-20261007.2"},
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
	// and Power off (CanPower), and Shut down takes only a running one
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
func TestCanPower(t *testing.T) {
	st := scene()
	refused(t, CanPower(st), "gateway is running and does not start with Tower; shut it off first")
	st.VMs[0].Autostart = true
	refused(t, CanPower(st), "puck.v2 is running and does not start with Tower")
	// anything but shut off may be in use: a paused or pmsuspended guest keeps its work in memory
	for _, state := range []string{"paused", "in shutdown", "pmsuspended", "crashed"} {
		st.VMs[1].State = state
		refused(t, CanPower(st), "puck.v2 is "+state+" and does not start with Tower")
	}
	st.VMs[1].State = "shut off" // only gateway runs, and it starts with Tower
	if err := CanPower(st); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"vms", "vm small"} {
		st.Errors = map[string]string{key: "boom"}
		refused(t, CanPower(st), "could not be read")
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
	refused2 := func(err error, want string) { refused(t, err, want) }
	_, err = CanRollback(st, "nvme/vms/puck.v2", "ui-1")
	refused2(err, "puck.v2 is running")
	_, err = CanRollback(st, "nvme/vms", "cutover")
	refused2(err, "not the dataset of exactly one VM")
	_, err = CanRollback(st, "hdd/backups/nvme", "ui-x")
	refused2(err, "backups")
	st.Datasets[2].Snapshots = append(st.Datasets[2].Snapshots, tower.Snapshot{Dataset: "nvme/vms/Desktop 11", Name: "manual"})
	_, err = CanRollback(st, "nvme/vms/Desktop 11", "cutover")
	refused2(err, "would destroy nvme/vms/Desktop 11@manual")
}

func TestCanInstall(t *testing.T) {
	st := scene()
	ups := []tower.UpdateEntry{{ID: "toweros-20261015.1"}, {ID: "toweros-20261012.1", Smoke: true}, {ID: "toweros-20261007.2", Smoke: true, Booted: true}}
	if err := CanInstall(st, ups, "toweros-20261012.1"); err != nil {
		t.Fatal(err)
	}
	refused(t, CanInstall(st, ups, "toweros-20261015.1"), "smoke")
	// a host whose image says UPDATE_GATE=none installs a version without a smoke file
	ups[0].Ungated = true
	if err := CanInstall(st, ups, "toweros-20261015.1"); err != nil {
		t.Fatalf("ungated: %v", err)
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
	st = scene()
	st.Errors = map[string]string{"datasets": "boom"}
	refused(t, CanUnlock(st, "nvme/vms/puck/disk0"), "could not be read")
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

func TestCanStartFailsClosed(t *testing.T) {
	for _, key := range []string{"host", "vms", "datasets", "vm small"} {
		st := scene()
		st.Errors = map[string]string{key: "boom"}
		refused(t, CanStart(st, "small"), "could not be read")
	}
	// an unrelated VM's error does not block a VM that passes through no device
	st := scene()
	st.Errors = map[string]string{"vm gateway": "boom"}
	if err := CanStart(st, "small"); err != nil {
		t.Fatalf("unrelated error: %v", err)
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
	ups := []tower.UpdateEntry{{ID: "toweros-20261012.1", Smoke: true}}
	st := scene()
	st.Host.TowerOSID = ""
	refused(t, CanInstall(st, ups, "toweros-20261012.1"), "booted")
	st = scene()
	st.Errors = map[string]string{"host": "x"}
	refused(t, CanInstall(st, ups, "toweros-20261012.1"), "booted")
}

func TestCanRollbackFailsClosed(t *testing.T) {
	for _, key := range []string{"datasets", "vms", "vm gateway"} {
		st := scene()
		st.Errors = map[string]string{key: "x"}
		_, err := CanRollback(st, "nvme/vms/Desktop 11", "cutover")
		refused(t, err, "could not be read")
	}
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

func TestCanScrubFailsClosed(t *testing.T) {
	st := scene()
	st.Errors = map[string]string{"pools": "x"}
	refused(t, CanScrub(st, "nvme"), "could not be read")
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
	st.Errors = map[string]string{"datasets": "x"}
	refused(t, CanSnapshotCreate(st, "nvme", true), "could not be read")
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
	st.VM("puck").State = "shut off"
	for _, key := range []string{"datasets", "vms", "vm puck"} {
		st.Errors = map[string]string{key: "boom"}
		refused(t, CanLock(st, "nvme/vms/puck/disk0"), "could not be read")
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
	st.Errors = map[string]string{"vms": "boom"}
	refused(t, CanAutostart(st, "Desktop 11", false), "could not be read")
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
