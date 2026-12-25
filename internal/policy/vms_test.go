package policy

import (
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/tower"
)

var protectedVMs = []string{"gateway"}

// withCopy adds a shut-off VM "copy" on a clone of puck's disk (sharing its key) to the scene.
func withCopy(st *tower.State) *tower.State {
	st.VMs = append(st.VMs, tower.VM{Name: "copy", State: "shut off", MemoryKiB: 1 << 20,
		Disks: []tower.Disk{{Device: "disk", Source: "/dev/zvol/nvme/vms/copy/disk0"}}})
	st.Datasets = append(st.Datasets,
		tower.Dataset{Name: "nvme/vms/copy", Mountpoint: "/mnt/nvme/vms/copy"},
		tower.Dataset{Name: "nvme/vms/copy/disk0", KeyStatus: "available", EncryptionRoot: "nvme/vms/puck/disk0"})
	st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available"
	return st
}

func TestCanCreate(t *testing.T) {
	st := scene()
	if err := CanCreate(st, "ui-test"); err != nil {
		t.Fatalf("ui-test: %v", err)
	}
	refused(t, CanCreate(st, "Desktop 12"), "invalid VM name")
	refused(t, CanCreate(st, "puck"), `a VM named "puck" exists`)
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/vms/ui-test"})
	refused(t, CanCreate(st, "ui-test"), "dataset nvme/vms/ui-test exists")
	st = scene()
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/vms/ui-test/disk0"})
	refused(t, CanCreate(st, "ui-test"), "dataset nvme/vms/ui-test/disk0 exists")
}

// A new VM may keep the UUID it had elsewhere (its vTPM state is filed under it) when it is a
// well-formed UUID that no VM on Tower has, compared as libvirt does, whatever the case.
func TestCanKeepUUID(t *testing.T) {
	st := scene()
	st.VM("Desktop 11").UUID = winUUID
	if err := CanKeepUUID(st, "0e6bd1b1-5a7c-4f27-9a3c-6c0e9d1f2a10"); err != nil {
		t.Fatalf("a free UUID: %v", err)
	}
	refused(t, CanKeepUUID(st, winUUID), "Desktop 11 has the UUID "+winUUID)
	refused(t, CanKeepUUID(st, strings.ToUpper(winUUID)), "Desktop 11 has the UUID")
	refused(t, CanKeepUUID(st, "c3babe45e935538ac19cb6502fd810c3"), "is not a UUID written as libvirt writes one")
	refused(t, CanKeepUUID(st, "x"), `the XML's <uuid> "x" is not a UUID`)
	st.Errors = map[string]string{tower.VMKey("puck"): "boom"}
	refused(t, CanKeepUUID(st, "0e6bd1b1-5a7c-4f27-9a3c-6c0e9d1f2a10"), "puck could not be read, so it may have the UUID 0e6bd1b1-5a7c-4f27-9a3c-6c0e9d1f2a10; try again")
}

// sceneWithCopies is the scene with the nightly copies a rebuilt nvme would be restored from:
// gw's disk with two bk- snapshots, Desktop 11's with one, and a filesystem under hdd/backups.
func sceneWithCopies() *tower.State {
	st := scene()
	gw, win := "hdd/backups/vms/gw/disk0", "hdd/backups/vms/Desktop 11/disk0"
	st.Datasets = append(st.Datasets,
		tower.Dataset{Name: gw, Volume: true, Snapshots: []tower.Snapshot{
			{Dataset: gw, Name: "bk-20261203-013000", Refer: 40 << 30},
			{Dataset: gw, Name: "bk-20261204-013000", Refer: 41 << 30},
		}},
		tower.Dataset{Name: win, Volume: true, Snapshots: []tower.Snapshot{{Dataset: win, Name: "bk-20261204-013000", Refer: 90 << 30}}},
		tower.Dataset{Name: "hdd/backups/vms/old", Snapshots: []tower.Snapshot{{Dataset: "hdd/backups/vms/old", Name: "bk-20261204-013000"}}},
		tower.Dataset{Name: "hdd/backups/vms/bare/disk0", Volume: true},
	)
	st.Dataset("nvme").Avail = 500 << 30
	return st
}

// A nightly copy is restored as the disk of a new VM: a free name (as New VM's), a zvol under
// hdd/backups with a bk- snapshot, the newest of which is received, and room for it on nvme.
func TestCanRestoreDisk(t *testing.T) {
	st := sceneWithCopies()
	snap, err := CanRestoreDisk(st, "hdd/backups/vms/gw/disk0", "gw")
	if err != nil || snap.Name != "bk-20261204-013000" {
		t.Fatalf("gw: %+v %v", snap, err)
	}
	if _, err := CanRestoreDisk(st, "hdd/backups/vms/Desktop 11/disk0", "Desktop-11"); err != nil {
		t.Fatalf("Desktop 11 under a new name: %v", err)
	}
	for k, c := range map[string]struct{ replica, name, want string }{
		"a name with a space": {"hdd/backups/vms/Desktop 11/disk0", "Desktop 11", "invalid VM name"},
		"a VM's name":         {"hdd/backups/vms/gw/disk0", "puck", `a VM named "puck" exists`},
		"no such copy":        {"hdd/backups/vms/nope/disk0", "x", "hdd/backups/vms/nope/disk0 does not exist"},
		"not a copy":          {"nvme/vms/puck/disk0", "x", "nvme/vms/puck/disk0 is not a nightly copy: only a VM disk under hdd/backups is restored"},
		"a filesystem":        {"hdd/backups/vms/old", "x", "hdd/backups/vms/old is not a VM disk (a zvol)"},
		"no bk- snapshot":     {"hdd/backups/vms/bare/disk0", "x", "hdd/backups/vms/bare/disk0 has no nightly copy (a bk- snapshot)"},
	} {
		if _, err := CanRestoreDisk(st, c.replica, c.name); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", k, err, c.want)
		}
	}
	st.Dataset("nvme").Avail = 40 << 30
	_, err = CanRestoreDisk(st, "hdd/backups/vms/gw/disk0", "gw")
	refused(t, err, "nvme has 40.0 GiB free; hdd/backups/vms/gw/disk0@bk-20261204-013000 is 41.0 GiB and may take 54.7 GiB there")
	// The copy's size is what it takes on hdd, a mirror: on nvme's raidz the same blocks take up to a third more.
	st.Dataset("nvme").Avail = 54 << 30
	_, err = CanRestoreDisk(st, "hdd/backups/vms/gw/disk0", "gw")
	refused(t, err, "nvme has 54.0 GiB free; hdd/backups/vms/gw/disk0@bk-20261204-013000 is 41.0 GiB and may take 54.7 GiB there")
	st.Dataset("nvme").Avail = 55 << 30
	if _, err := CanRestoreDisk(st, "hdd/backups/vms/gw/disk0", "gw"); err != nil {
		t.Errorf("room for the copy and the third more: %v", err)
	}
}

// sceneWithRestored is the scene with a disk Restore made: nvme/vms/gw holding only its zvol
// disk0, which no VM uses.
func sceneWithRestored() *tower.State {
	st := scene()
	st.Datasets = append(st.Datasets,
		tower.Dataset{Name: "nvme/vms/gw", Mountpoint: "/mnt/nvme/vms/gw"},
		tower.Dataset{Name: "nvme/vms/gw/disk0", Volume: true, Snapshots: []tower.Snapshot{{Dataset: "nvme/vms/gw/disk0", Name: "bk-20261204-013000"}}},
	)
	return st
}

// New VM may define a VM on the disk already at nvme/vms/<name>/disk0 (one Restore made) when no
// VM has that name or uses that disk, every VM was read (one that was not may use it), and the
// VM's tree holds nothing else, since deleting the VM destroys it all.
func TestCanCreateOnDisk(t *testing.T) {
	st := sceneWithRestored()
	if err := CanCreateOnDisk(st, "gw"); err != nil {
		t.Fatalf("gw: %v", err)
	}
	refused(t, CanCreateOnDisk(st, "nope"), "there is no disk nvme/vms/nope/disk0: Restore makes one from a nightly copy")
	refused(t, CanCreateOnDisk(st, "puck"), `a VM named "puck" exists`)
	refused(t, CanCreateOnDisk(st, "Desktop 12"), "invalid VM name")
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/vms/gw/extra", Mountpoint: "/mnt/nvme/vms/gw/extra"})
	refused(t, CanCreateOnDisk(st, "gw"), "nvme/vms/gw holds nvme/vms/gw/extra besides its disk")
	st = sceneWithRestored()
	st.Dataset("nvme/vms/gw/disk0").Volume = false
	refused(t, CanCreateOnDisk(st, "gw"), "there is no disk nvme/vms/gw/disk0")
	st = sceneWithRestored()
	st.VM("small").Disks = []tower.Disk{{Device: "disk", Source: "/dev/zvol/nvme/vms/gw/disk0"}}
	refused(t, CanCreateOnDisk(st, "gw"), "small uses nvme/vms/gw/disk0")
	// a hand-defined VM's lun uses it as a disk does, and a path towerui cannot place may be it
	st.VM("small").Disks[0].Device = "lun"
	refused(t, CanCreateOnDisk(st, "gw"), "small uses nvme/vms/gw/disk0")
	st.VM("small").Disks[0] = tower.Disk{Device: "disk", Source: "/dev/zd32", Target: "vdb"}
	refused(t, CanCreateOnDisk(st, "gw"), "towerui cannot place small's disk /dev/zd32 on a dataset, so small may use nvme/vms/gw/disk0; "+
		"point it at a path on a dataset towerui knows (a zvol as /dev/zvol/<dataset>), or change it by hand on Tower (virsh edit)")
	st.VM("small").Disks[0].Source = "" // a volume or network disk has no path to name: its target does
	refused(t, CanCreateOnDisk(st, "gw"), "towerui cannot place small's disk vdb on a dataset, so small may use nvme/vms/gw/disk0; point it at")
	st = sceneWithRestored()
	st.Errors = map[string]string{tower.VMKey("puck"): "boom"}
	refused(t, CanCreateOnDisk(st, "gw"), "puck could not be read, so it may use nvme/vms/gw/disk0; try again")
}

func TestSourceDisk(t *testing.T) {
	st := scene()
	src, ds, file, err := SourceDisk(st, "puck")
	if err != nil || src != "/dev/zvol/nvme/vms/puck/disk0" || ds != "nvme/vms/puck/disk0" || file {
		t.Fatalf("puck: %q %q %v %v", src, ds, file, err)
	}
	src, ds, file, err = SourceDisk(st, "puck.v2")
	if err != nil || src != "/mnt/nvme/vms/puck.v2/vdisk1.img" || ds != "nvme/vms/puck.v2" || !file {
		t.Fatalf("puck.v2: %q %q %v %v", src, ds, file, err)
	}
	_, _, _, err = SourceDisk(st, "small")
	refused(t, err, "small has 0 disks")
	st.VM("puck").Disks = append(st.VM("puck").Disks, tower.Disk{Device: "disk", Source: "/mnt/hdd/x.img"})
	_, _, _, err = SourceDisk(st, "puck")
	refused(t, err, "puck has 2 disks")
	st.VM("Desktop 11").Disks[0].Source = "/mnt/hdd/backups/nvme/vms/Desktop 11/vdisk1.img"
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "hdd/backups/nvme/vms/Desktop 11", Mountpoint: "/mnt/hdd/backups/nvme/vms/Desktop 11"})
	_, _, _, err = SourceDisk(st, "Desktop 11")
	refused(t, err, "hdd/backups")
}

func TestCanCopy(t *testing.T) {
	st := scene()
	if err := CanCopy(st, "Desktop 11", "win-next"); err != nil {
		t.Fatalf("Desktop 11: %v", err)
	}
	refused(t, CanCopy(st, "gateway", "gw-next"), "gateway is running")
	refused(t, CanCopy(st, "Desktop 11", "puck"), "exists")
	refused(t, CanCopy(st, "nope", "x"), "no VM named")
	refused(t, CanCopy(st, "puck", "puck-next"), "puck's disk is locked; unlock nvme/vms/puck/disk0 first")
	st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available"
	if err := CanCopy(st, "puck", "puck-next"); err != nil {
		t.Fatalf("puck unlocked: %v", err)
	}
}

const winUUID = "c3babe45-e935-538a-c19c-b6502fd810c3"

func TestCanDefineRefusesRenamedXML(t *testing.T) {
	st := scene()
	st.VM("Desktop 11").UUID, st.VM("Desktop 11").NVRAM = winUUID, "/etc/libvirt/qemu/nvram/Desktop 11_VARS.fd"
	vm := tower.VM{Name: "Desktop 11", UUID: winUUID, NVRAM: "/etc/libvirt/qemu/nvram/Desktop 11_VARS.fd", MemoryKiB: 1 << 20,
		Disks: []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vms/Desktop 11/vdisk1.img"}}}
	if err := CanDefine(st, "Desktop 11", protectedVMs, vm); err != nil {
		t.Fatalf("ok case: %v", err)
	}
	renamed := vm
	renamed.Name = "Desktop 12"
	refused(t, CanDefine(st, "Desktop 11", protectedVMs, renamed), `the XML names "Desktop 12", not "Desktop 11"`)
	other := vm
	other.UUID = "00000000-0000-4000-8000-000000000000"
	refused(t, CanDefine(st, "Desktop 11", protectedVMs, other), "the XML's <uuid> must stay "+winUUID)
	noUUID := vm
	noUUID.UUID = ""
	refused(t, CanDefine(st, "Desktop 11", protectedVMs, noUUID), "<uuid> must stay")
	nvram := vm
	nvram.NVRAM = "/etc/libvirt/qemu/nvram/gateway_VARS.fd"
	refused(t, CanDefine(st, "Desktop 11", protectedVMs, nvram), "the XML's <nvram> must be /etc/libvirt/qemu/nvram/Desktop 11_VARS.fd")
	refused(t, CanDefine(st, "gateway", protectedVMs, tower.VM{Name: "gateway", MemoryKiB: 1}), "gateway is protected")
	refused(t, CanDefine(st, "puck.v2", protectedVMs, tower.VM{Name: "puck.v2", MemoryKiB: 1}), "puck.v2 is running")
	onReplica := vm
	onReplica.Disks = []tower.Disk{{Device: "disk", Source: "/mnt/hdd/backups/nvme/x.img"}}
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "hdd/backups/nvme", Mountpoint: "/mnt/hdd/backups/nvme"})
	refused(t, CanDefine(st, "Desktop 11", protectedVMs, onReplica), "hdd/backups")
	refused(t, CanDefine(st, "nope", protectedVMs, tower.VM{Name: "nope"}), "no VM named")
}

// Delete removes the file <nvram> names, so that file must be the VM's own.
func TestCanDeleteRefusesForeignNVRAM(t *testing.T) {
	st := scene()
	st.VM("Desktop 11").NVRAM = "/etc/libvirt/qemu/nvram/gateway_VARS.fd"
	refused(t, CanDelete(st, "Desktop 11", protectedVMs), "Desktop 11's <nvram> is /etc/libvirt/qemu/nvram/gateway_VARS.fd, not its own")
	st.VM("Desktop 11").NVRAM = ""
	if err := CanDelete(st, "Desktop 11", protectedVMs); err != nil {
		t.Fatalf("no nvram: %v", err)
	}
}

func TestCanDelete(t *testing.T) {
	st := scene()
	if err := CanDelete(st, "Desktop 11", protectedVMs); err != nil {
		t.Fatalf("Desktop 11: %v", err)
	}
	st.VM("gateway").State = "shut off"
	refused(t, CanDelete(st, "gateway", protectedVMs), "gateway is protected")
	refused(t, CanDelete(st, "puck.v2", protectedVMs), "puck.v2 is running")
	refused(t, CanDelete(st, "nope", protectedVMs), "no VM named")
	// another VM's disk inside its dataset
	st.VMs = append(st.VMs, tower.VM{Name: "guest", State: "shut off", Disks: []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vms/Desktop 11/other.img"}}})
	refused(t, CanDelete(st, "Desktop 11", protectedVMs), "guest also has a disk under nvme/vms/Desktop 11")
	// its own disk elsewhere
	st = scene()
	st.VM("Desktop 11").Disks[0].Source = "/mnt/nvme/vms/puck.v2/vdisk1.img"
	refused(t, CanDelete(st, "Desktop 11", protectedVMs), "Desktop 11's disk /mnt/nvme/vms/puck.v2/vdisk1.img is outside nvme/vms/Desktop 11")
}

func TestCanLockSeesClone(t *testing.T) {
	st := withCopy(scene())
	if err := CanLock(st, "nvme/vms/puck/disk0"); err != nil {
		t.Fatalf("both off: %v", err)
	}
	st.VM("copy").State = "running"
	refused(t, CanLock(st, "nvme/vms/puck/disk0"), "copy is running")
	disks, err := LoadedDisks(st)
	if err != nil || len(disks) != 1 || !disks[0].InUse {
		t.Fatalf("loaded: %+v %v", disks, err)
	}
}

func TestIsProtectedVM(t *testing.T) {
	if !IsProtectedVM("gateway", protectedVMs) || IsProtectedVM("puck", protectedVMs) || IsProtectedVM("gateway", nil) {
		t.Fatal("protected list")
	}
	if !strings.HasPrefix(CanDelete(scene(), "gateway", protectedVMs).Error(), "gateway is ") {
		t.Fatal("message")
	}
}

// parsedVM is what ParseDomainXML reads from a minimal definition of name with its own NVRAM and
// these devices: the VM as the state and the XML editor see it.
func parsedVM(t *testing.T, name, uuid, devices string) tower.VM {
	t.Helper()
	return domain(t, name, uuid, "<nvram>"+tower.NVRAMPath(name)+"</nvram>", devices)
}

// A disk towerui cannot place on a dataset (a zvol by its minor or a by-id alias, a relative
// path) could be the replica under another name, so the editor refuses it; a path through ".." is
// placed where it really is, and a disk where libvirt reads it (its type's attribute, the first
// <source>), not where a decoy beside it points.
func TestCanDefineFailsClosedOnDiskSources(t *testing.T) {
	st := scene()
	st.VM("Desktop 11").UUID = winUUID
	st.Dataset("hdd/backups/nvme").Mountpoint = "/mnt/hdd/backups/nvme"
	own := "/mnt/nvme/vms/Desktop 11/vdisk1.img"
	for k, c := range map[string]struct{ disk, want string }{
		"zvol by minor":               {"<disk type='block' device='disk'><source dev='/dev/zd32'/>", "the XML's disk /dev/zd32 is not on a known dataset"},
		"by-id alias":                 {"<disk type='block' device='disk'><source dev='/dev/disk/by-id/wwn-0x5000c50000000001'/>", "the XML's disk /dev/disk/by-id/wwn-0x5000c50000000001 is not on a known dataset"},
		"relative":                    {"<disk type='file' device='disk'><source file='vdisk1.img'/>", "the XML's disk vdisk1.img is not on a known dataset"},
		"dot-dot to the replica":      {"<disk type='file' device='disk'><source file='/mnt/nvme/../hdd/backups/nvme/x.img'/>", "hdd/backups/nvme is under hdd/backups"},
		"block disk, decoy file":      {"<disk type='block' device='disk'><source file='" + own + "' dev='/dev/zvol/hdd/backups/nvme/vms/puck/disk0'/>", "the XML's disk /dev/zvol/hdd/backups/nvme/vms/puck/disk0 is not on a known dataset"},
		"file disk, decoy dev":        {"<disk type='file' device='disk'><source dev='/dev/zvol/nvme/vms/Desktop 11/disk0' file='/mnt/hdd/backups/nvme/x.img'/>", "hdd/backups/nvme is under hdd/backups"},
		"first source on the replica": {"<disk type='file' device='disk'><source file='/mnt/hdd/backups/nvme/x.img'/><source file='" + own + "'/>", "hdd/backups/nvme is under hdd/backups"},
	} {
		t.Run(k, func(t *testing.T) {
			vm := parsedVM(t, "Desktop 11", winUUID, c.disk+"<target dev='hdc' bus='virtio'/></disk>")
			refused(t, CanDefine(st, "Desktop 11", protectedVMs, vm), c.want)
		})
	}
	// a CD-ROM is not a disk: its ISO may be on the replica (TestCanHostPathsPlacesTheCDROM), and an
	// empty one is fine
	vm := parsedVM(t, "Desktop 11", winUUID, "<disk type='file' device='disk'><source file='/mnt/nvme/vms/Desktop 11/./vdisk1.img'/><target dev='hdc' bus='virtio'/></disk>"+
		"<disk type='file' device='cdrom'><source file='/mnt/hdd/backups/nvme/u.iso'/><target dev='hda' bus='ide'/></disk><disk type='file' device='cdrom'><target dev='hdb' bus='ide'/></disk>")
	if err := CanDefine(st, "Desktop 11", protectedVMs, vm); err != nil {
		t.Fatalf("ok case: %v", err)
	}
}
