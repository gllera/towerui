package tower_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// placeScene is Tower's datasets as the dataset rules see them (by mountpoint property, legacy
// towerOS state with none), with a dataset inside hdd/tank, an encryption root and a clone that
// takes its key from it outside its name hierarchy.
func placeScene() *tower.State {
	return &tower.State{Datasets: []tower.Dataset{
		{Name: "hdd", Mountpoint: "/mnt/hdd"},
		{Name: "hdd/backups", Mountpoint: "/mnt/hdd/backups"},
		{Name: "hdd/backups/nvme"}, // mountpoint none
		{Name: "hdd/tank", Mountpoint: "/mnt/hdd/tank"},
		{Name: "hdd/tank/sub", Mountpoint: "/mnt/hdd/tank/sub"},
		{Name: "hdd/studio", Mountpoint: "/mnt/hdd/studio"},
		{Name: "hdd/vault", Mountpoint: "/mnt/hdd/vault", KeyStatus: "available", EncryptionRoot: "hdd/vault"},
		{Name: "hdd/vaultcopy", Mountpoint: "/mnt/hdd/vaultcopy", KeyStatus: "available", EncryptionRoot: "hdd/vault"},
		{Name: "nvme", Mountpoint: "/mnt/nvme"},
		{Name: "nvme/sys"},         // legacy
		{Name: "nvme/sys/libvirt"}, // legacy, mounted at /var/lib/libvirt
		{Name: "nvme/vms", Mountpoint: "/mnt/nvme/vms"},
		{Name: "nvme/vms/puck", Mountpoint: "/mnt/nvme/vms/puck"},
		{Name: "nvme/vms/puck/disk0", Volume: true},
		{Name: "nvme/vms/puck/old-part1", Volume: true},
	}}
}

// A folder is held by the dataset mounted at it, else by the one whose mountpoint is its nearest
// parent; a zvol holds no folders, and a path on no mountpoint is on no dataset.
func TestFolderDataset(t *testing.T) {
	st := placeScene()
	for dir, want := range map[string]string{
		"/mnt/hdd/tank":           "hdd/tank",
		"/mnt/hdd/tank/Docs":      "hdd/tank",
		"/mnt/hdd/tank/sub":       "hdd/tank/sub",
		"/mnt/hdd/isos":           "hdd",
		"/mnt/hdd":                "hdd",
		"/mnt/nvme/vms/x":         "nvme/vms",
		"/mnt/hdd/tankx":          "hdd",
		"/":                       "",
		"/mnt":                    "",
		"/var/lib/libvirt":        "",
		"/dev/zvol/nvme/vms/puck": "",
		"mnt/hdd/tank":            "",
	} {
		if got := st.FolderDataset(dir); got != want {
			t.Errorf("FolderDataset(%q) = %q, want %q", dir, got, want)
		}
	}
}

// Place lists the datasets a path is on, the one holding it first, and for a folder every dataset
// mounted inside it, whose files the share reaches too. A disk, a filesystem or a boot file
// under /mnt or /dev on no known dataset, or relative, cannot be placed; a boot file elsewhere is
// on Tower's own root, on no dataset.
func TestPlace(t *testing.T) {
	st := placeScene()
	for k, c := range map[string]struct {
		p    tower.HostPath
		want []string
		ok   bool
	}{
		"folder at a mountpoint":          {tower.HostPath{Kind: "filesystem", Path: "/mnt/hdd/tank", Folder: true}, []string{"hdd/tank", "hdd/tank/sub"}, true},
		"folder in a dataset":             {tower.HostPath{Kind: "filesystem", Path: "/mnt/hdd/tank/Docs", Folder: true}, []string{"hdd/tank"}, true},
		"pool root":                       {tower.HostPath{Kind: "filesystem", Path: "/mnt/hdd", Folder: true}, []string{"hdd", "hdd/backups", "hdd/tank", "hdd/tank/sub", "hdd/studio", "hdd/vault", "hdd/vaultcopy"}, true},
		"nvme's root":                     {tower.HostPath{Kind: "filesystem", Path: "/mnt/nvme", Folder: true}, []string{"nvme", "nvme/vms", "nvme/vms/puck"}, true},
		"Tower's root":                    {tower.HostPath{Kind: "filesystem", Path: "/", Folder: true}, nil, false},
		"towerOS's state":                 {tower.HostPath{Kind: "filesystem", Path: "/var/lib/libvirt", Folder: true}, nil, false},
		"no folder":                       {tower.HostPath{Kind: "filesystem", Target: "vol"}, nil, false},
		"a file filesystem":               {tower.HostPath{Kind: "filesystem", Path: "/mnt/hdd/tank/fs.img"}, []string{"hdd/tank"}, true},
		"a block filesystem on a zvol":    {tower.HostPath{Kind: "filesystem", Path: "/dev/zvol/nvme/vms/puck/disk0"}, []string{"nvme/vms/puck/disk0"}, true},
		"a template's name":               {tower.HostPath{Kind: "filesystem", Path: "tpl"}, nil, false},
		"disk on a zvol":                  {tower.HostPath{Kind: "disk", Path: "/dev/zvol/nvme/vms/puck/disk0"}, []string{"nvme/vms/puck/disk0"}, true},
		"disk on a zvol's partition":      {tower.HostPath{Kind: "disk", Path: "/dev/zvol/nvme/vms/puck/disk0-part2"}, []string{"nvme/vms/puck/disk0"}, true},
		"disk on no zvol's partition":     {tower.HostPath{Kind: "disk", Path: "/dev/zvol/nvme/vms/puck/disk1-part2"}, nil, false},
		"disk on a zvol named as one":     {tower.HostPath{Kind: "disk", Path: "/dev/zvol/nvme/vms/puck/old-part1"}, []string{"nvme/vms/puck/old-part1"}, true},
		"disk by minor":                   {tower.HostPath{Kind: "disk", Path: "/dev/zd32"}, nil, false},
		"disk with no path":               {tower.HostPath{Kind: "disk", Target: "vdb"}, nil, false},
		"disk off the datasets":           {tower.HostPath{Kind: "disk", Path: "/var/lib/libvirt/images/x.img"}, nil, false},
		"kernel on a dataset":             {tower.HostPath{Kind: "kernel", Path: "/mnt/hdd/tank/vmlinuz"}, []string{"hdd/tank"}, true},
		"kernel on the replica":           {tower.HostPath{Kind: "kernel", Path: "/mnt/hdd/backups/vmlinuz"}, []string{"hdd/backups"}, true},
		"kernel on Tower's root":          {tower.HostPath{Kind: "kernel", Path: "/boot/vmlinuz"}, nil, true},
		"initrd in towerOS's state":       {tower.HostPath{Kind: "initrd", Path: "/var/lib/libvirt/boot/initrd"}, nil, true},
		"kernel under /mnt on none":       {tower.HostPath{Kind: "kernel", Path: "/mnt/usb/vmlinuz"}, nil, false},
		"kernel by a zvol's minor":        {tower.HostPath{Kind: "kernel", Path: "/dev/zd32"}, nil, false},
		"dtb by a by-id alias":            {tower.HostPath{Kind: "dtb", Path: "/dev/disk/by-id/wwn-0x5000c50000000001"}, nil, false},
		"kernel on a zvol":                {tower.HostPath{Kind: "kernel", Path: "/dev/zvol/nvme/vms/puck/disk0"}, []string{"nvme/vms/puck/disk0"}, true},
		"relative kernel":                 {tower.HostPath{Kind: "kernel", Path: "mnt/hdd/backups/vmlinuz"}, nil, false},
		"kernel through /proc":            {tower.HostPath{Kind: "kernel", Path: "/proc/self/root/mnt/hdd/backups/vmlinuz"}, nil, false},
		"initrd under /sys":               {tower.HostPath{Kind: "initrd", Path: "/sys/firmware/acpi/tables/DSDT"}, nil, false},
		"kernel wrapped in a space":       {tower.HostPath{Kind: "kernel", Path: " /boot/vmlinuz"}, nil, false},
		"folder beside a mountpoint":      {tower.HostPath{Kind: "filesystem", Path: "/mnt/hdd/tan", Folder: true}, []string{"hdd"}, true},
		"folder on canmount=off nvme/vms": {tower.HostPath{Kind: "filesystem", Path: "/mnt/nvme/vms", Folder: true}, []string{"nvme/vms", "nvme/vms/puck"}, true},
	} {
		got, ok := st.Place(c.p)
		if ok != c.ok || !slices.Equal(got, c.want) {
			t.Errorf("%s: Place = %q, %v; want %q, %v", k, got, ok, c.want, c.ok)
		}
	}
}

// Every path a VM's definition opens counts where a rule asks which VMs use a dataset: a shared
// folder, a dataset mounted inside it and a boot file as a disk does, on the dataset, below it or
// keyed on it; a boot file on Tower's own root and a path towerui cannot place count for none.
func TestDatasetOwnersCountsHostPaths(t *testing.T) {
	st := placeScene()
	st.VMs = []tower.VM{
		{Name: "disk", Disks: []tower.Disk{{Device: "disk", Source: "/dev/zvol/nvme/vms/puck/disk0", Target: "vda"}}},
		{Name: "share", Filesystems: []tower.Filesystem{{Type: "mount", Source: "/mnt/hdd/tank", Target: "tank"}}},
		{Name: "boot", Kernel: "/mnt/hdd/studio/vmlinuz", Initrd: "/boot/initrd.img"},
		{Name: "keyed", Filesystems: []tower.Filesystem{{Source: "/mnt/hdd/vaultcopy/x", Target: "x"}}},
		{Name: "lost", Disks: []tower.Disk{{Device: "disk", Source: "/dev/zd32", Target: "vdb"}}, Kernel: "vmlinuz",
			Filesystems: []tower.Filesystem{{Type: "ram", Target: "/ram"}, {Type: "volume", Target: "vol"}}},
	}
	for ds, want := range map[string][]string{
		"hdd/tank":            {"share"},
		"hdd/tank/sub":        {"share"},
		"hdd":                 {"share", "boot", "keyed"},
		"hdd/studio":          {"boot"},
		"hdd/vault":           {"keyed"},
		"hdd/vaultcopy":       {"keyed"},
		"nvme/vms/puck/disk0": {"disk"},
		"nvme/vms":            {"disk"},
		"hdd/backups":         nil,
	} {
		if got := st.DatasetOwners(ds); !slices.Equal(got, want) {
			t.Errorf("DatasetOwners(%q) = %q, want %q", ds, got, want)
		}
	}
	if got := st.Uses(st.VM("share"), "hdd/tank/sub"); len(got) != 1 || got[0].String() != "filesystem /mnt/hdd/tank" {
		t.Errorf("share's uses of hdd/tank/sub: %+v", got)
	}
	want := []string{"disk /dev/zd32", "filesystem vol", "kernel vmlinuz"}
	var got []string
	for _, p := range st.Unplaced(st.VM("lost")) {
		got = append(got, p.String())
	}
	if !slices.Equal(got, want) {
		t.Errorf("lost's unplaced paths %q, want %q", got, want)
	}
	for _, vm := range []string{"disk", "share", "boot", "keyed"} {
		if got := st.Unplaced(st.VM(vm)); len(got) != 0 {
			t.Errorf("%s: unplaced %+v", vm, got)
		}
	}
}

// Every definition in the towertest scene and in the real capture places all it opens.
func TestTowerVMsArePlaced(t *testing.T) {
	for name, st := range map[string]*tower.State{
		"towertest": gather(t, towertest.NewFake()),
		"real":      gather(t, towertest.ReplayReal(t, filepath.Join("testdata", "real", "calls.json"))),
	} {
		if len(st.VMs) == 0 {
			t.Fatalf("%s: no VMs", name)
		}
		for i := range st.VMs {
			vm := &st.VMs[i]
			if len(vm.HostPaths()) == 0 {
				t.Errorf("%s %s: no host paths", name, vm.Name)
			}
			if got := st.Unplaced(vm); len(got) != 0 {
				t.Errorf("%s %s: unplaced %+v", name, vm.Name, got)
			}
		}
	}
}

// A hand-defined VM's lun and floppy are paths to place as its disks are (CheckDomainXML refuses
// both in a definition towerui writes); a CD-ROM is not.
func TestLunAndFloppyArePlaced(t *testing.T) {
	st := placeScene()
	vm := tower.VM{Name: "old", Disks: []tower.Disk{
		{Device: "lun", Source: "/dev/zvol/nvme/vms/puck/disk0", Target: "sda"},
		{Device: "floppy", Source: "/mnt/hdd/tank/f.img", Target: "fda"},
		{Device: "lun", Source: "/dev/sdb", Target: "sdb"},
		{Device: "cdrom", Source: "/mnt/hdd/isos/u.iso", Target: "hda"},
	}}
	want := []tower.HostPath{
		{Kind: "lun", Target: "sda", Path: "/dev/zvol/nvme/vms/puck/disk0"},
		{Kind: "floppy", Target: "fda", Path: "/mnt/hdd/tank/f.img"},
		{Kind: "lun", Target: "sdb", Path: "/dev/sdb"},
	}
	if got := vm.HostPaths(); !slices.Equal(got, want) {
		t.Fatalf("host paths %+v", got)
	}
	st.VMs = []tower.VM{vm}
	if got := st.DatasetOwners("hdd/tank"); !slices.Equal(got, []string{"old"}) {
		t.Fatalf("owners of hdd/tank: %q", got)
	}
	if got := st.Unplaced(&st.VMs[0]); len(got) != 1 || got[0].String() != "lun /dev/sdb" {
		t.Fatalf("unplaced %+v", got)
	}
}
