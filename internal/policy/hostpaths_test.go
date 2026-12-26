package policy

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// hostPathsScene is sceneWithData with Desktop 11's UUID pinned, so that CanDefine reaches its
// placement rules, and nvme/sys/libvirt legacy-mounted as on Tower.
func hostPathsScene() *tower.State {
	st := sceneWithData()
	st.VM("Desktop 11").UUID, st.VM("Desktop 11").NVRAM = winUUID, tower.NVRAMPath("Desktop 11")
	return st
}

// domain is what ParseDomainXML reads from a minimal definition of name and uuid, with os as the
// content of its <os> and devices as its <devices>.
func domain(t *testing.T, name, uuid, os, devices string) tower.VM {
	t.Helper()
	vm, err := tower.ParseDomainXML([]byte("<domain type='kvm'><name>" + name + "</name><uuid>" + uuid + "</uuid>" +
		"<memory unit='KiB'>1048576</memory><os>" + os + "</os><devices>" + devices + "</devices></domain>"))
	if err != nil {
		t.Fatal(err)
	}
	return vm
}

// winWith is Desktop 11's definition, its own disk and NVRAM, with os added to its <os> and
// devices to its <devices>.
func winWith(t *testing.T, os, devices string) tower.VM {
	t.Helper()
	return domain(t, "Desktop 11", winUUID, os+"<nvram>"+tower.NVRAMPath("Desktop 11")+"</nvram>",
		"<disk type='file' device='disk'><source file='/mnt/nvme/vms/Desktop 11/vdisk1.img'/><target dev='hdc' bus='virtio'/></disk>"+devices)
}

func folder(dir string) string {
	return "<filesystem type='mount'><driver type='virtiofs'/><source dir='" + dir + "'/><target dir='share'/></filesystem>"
}

// A folder a VM shares is on a dataset towerui knows, and neither it nor a dataset mounted inside it
// is in the replica, towerOS's state or the VMs' tree: virtiofsd shares it as root, so a share of
// / or of towerOS's state would hand the VM Tower itself. A kernel, initrd or dtb is not on the
// replica, and one under /mnt or /dev, or relative, is on a dataset towerui knows.
func TestCanDefinePlacesFoldersAndBootFiles(t *testing.T) {
	for k, c := range map[string]struct{ os, devices, want string }{
		"folder on the replica":            {"", folder("/mnt/hdd/backups/x"), "the XML's filesystem /mnt/hdd/backups/x is on hdd/backups, which is under hdd/backups (the replica)"},
		"the replica's mountpoint":         {"", folder("/mnt/hdd/backups"), "is on hdd/backups, which is under hdd/backups (the replica)"},
		"folder holding the replica":       {"", folder("/mnt/hdd"), "the XML's filesystem /mnt/hdd reaches hdd/backups, mounted inside it, which is under hdd/backups (the replica)"},
		"folder through .. to the replica": {"", folder("/mnt/nvme/data/../../hdd/backups/x"), "the XML's filesystem /mnt/hdd/backups/x is on hdd/backups"},
		"towerOS's state, legacy-mounted":  {"", folder("/var/lib/libvirt"), "the XML's filesystem /var/lib/libvirt is not on a known dataset"},
		"Tower's root":                     {"", folder("/"), "the XML's filesystem / is not on a known dataset"},
		"Tower's /etc":                     {"", folder("/etc"), "the XML's filesystem /etc is not on a known dataset"},
		"off any dataset":                  {"", folder("/mnt/usb/x"), "the XML's filesystem /mnt/usb/x is not on a known dataset"},
		"relative folder":                  {"", folder("hdd/tank"), "the XML's filesystem hdd/tank is not on a known dataset"},
		"in the VMs' tree":                 {"", folder("/mnt/nvme/vms/puck"), "the XML's filesystem /mnt/nvme/vms/puck is on nvme/vms/puck, which is in the VMs' tree"},
		"canmount=off nvme/vms":            {"", folder("/mnt/nvme/vms/x"), "is on nvme/vms, which is in the VMs' tree"},
		"holding the VMs' tree":            {"", folder("/mnt/nvme"), "the XML's filesystem /mnt/nvme reaches nvme/vms, mounted inside it, which is in the VMs' tree"},
		"a block filesystem on the replica": {"", "<filesystem type='block'><source dev='/dev/zvol/hdd/backups/nvme'/><target dir='/b'/></filesystem>",
			"the XML's filesystem /dev/zvol/hdd/backups/nvme is on hdd/backups/nvme, which is under hdd/backups (the replica)"},
		"a template's name":     {"", "<filesystem type='template'><source name='tpl'/><target dir='/'/></filesystem>", "the XML's filesystem tpl is not on a known dataset"},
		"kernel on the replica": {"<kernel>/mnt/hdd/backups/vmlinuz</kernel>", "", "the XML's kernel /mnt/hdd/backups/vmlinuz is on hdd/backups, which is under hdd/backups (the replica)"},
		"initrd on the replica's zvol": {"<initrd>/dev/zvol/hdd/backups/nvme</initrd>", "",
			"the XML's initrd /dev/zvol/hdd/backups/nvme is on hdd/backups/nvme, which is under hdd/backups (the replica)"},
		"kernel by a zvol's minor":  {"<kernel>/dev/zd32</kernel>", "", "the XML's kernel /dev/zd32 is not on a known dataset"},
		"dtb by a by-id alias":      {"<dtb>/dev/disk/by-id/wwn-0x5000c50000000001</dtb>", "", "the XML's dtb /dev/disk/by-id/wwn-0x5000c50000000001 is not on a known dataset"},
		"kernel under /mnt on none": {"<kernel>/mnt/usb/vmlinuz</kernel>", "", "the XML's kernel /mnt/usb/vmlinuz is not on a known dataset"},
		"relative kernel":           {"<kernel>mnt/hdd/backups/vmlinuz</kernel>", "", "the XML's kernel mnt/hdd/backups/vmlinuz is not on a known dataset"},
		"kernel through /proc":      {"<kernel>/proc/self/root/mnt/hdd/backups/vmlinuz</kernel>", "", "the XML's kernel /proc/self/root/mnt/hdd/backups/vmlinuz is not on a known dataset"},
		"initrd under /sys":         {"<initrd>/sys/firmware/acpi/tables/DSDT</initrd>", "", "the XML's initrd /sys/firmware/acpi/tables/DSDT is not on a known dataset"},
	} {
		t.Run(k, func(t *testing.T) {
			refused(t, CanDefine(hostPathsScene(), "Desktop 11", protectedVMs, winWith(t, c.os, c.devices)), c.want)
		})
	}
	// towerOS's state with a mountpoint of its own is refused as such, not only as unplaced
	st := hostPathsScene()
	st.Dataset("nvme/sys/libvirt").Mountpoint = "/mnt/nvme/sys/libvirt"
	refused(t, CanDefine(st, "Desktop 11", protectedVMs, winWith(t, "", folder("/mnt/nvme/sys/libvirt/qemu"))),
		"the XML's filesystem /mnt/nvme/sys/libvirt/qemu is on nvme/sys/libvirt, which is towerOS's own state")
	for k, c := range map[string]struct{ os, devices string }{
		"a folder of a dataset":         {"", folder("/mnt/nvme/data")},
		"a folder in a pool's root":     {"", folder("/mnt/hdd/isos")},
		"a folder on a locked dataset":  {"", folder("/mnt/nvme/vault/x")},
		"9p, libvirt's default type":    {"", "<filesystem accessmode='mapped'><source dir='/mnt/nvme/data/sub'/><target dir='sub'/></filesystem>"},
		"a ram filesystem":              {"", "<filesystem type='ram'><source usage='1024' units='KiB'/><target dir='/ram'/></filesystem>"},
		"boot files on Tower's root":    {"<kernel>/boot/vmlinuz</kernel><initrd>/var/lib/libvirt/boot/initrd.img</initrd><dtb>/usr/share/b.dtb</dtb>", ""},
		"a kernel on a dataset":         {"<kernel>/mnt/nvme/data/vmlinuz</kernel>", ""},
		"a kernel in the VM's own tree": {"<kernel>/mnt/nvme/vms/Desktop 11/vmlinuz</kernel>", ""},
	} {
		if err := CanDefine(hostPathsScene(), "Desktop 11", protectedVMs, winWith(t, c.os, c.devices)); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
}

// CanHostPaths is CanDefine's placement of what a definition opens beyond its disks, which New VM
// and Copy run on their previewed XML: it places no disk (a new VM's zvol does not exist yet), and
// it refuses on datasets it could not read.
func TestCanHostPaths(t *testing.T) {
	st := hostPathsScene()
	blank, err := tower.ParseDomainXML([]byte(tower.BlankXML(tower.BlankSpec{Name: "ui-test", MemoryGiB: 1, VCPUs: 1})))
	if err != nil {
		t.Fatal(err)
	}
	if err := CanHostPaths(st, blank); err != nil {
		t.Fatalf("the blank recipe: %v", err)
	}
	blank.Filesystems = []tower.Filesystem{{Type: "mount", Source: "/", Target: "root"}}
	refused(t, CanHostPaths(st, blank), "the XML's filesystem / is not on a known dataset")
	blank.Filesystems, blank.Kernel = nil, "/mnt/hdd/backups/vmlinuz"
	refused(t, CanHostPaths(st, blank), "the XML's kernel /mnt/hdd/backups/vmlinuz is on hdd/backups")
}

// A VM whose disk, folder or boot file towerui cannot place could boot from, share or key on any
// dataset, so a dataset is not deleted or merged while one is defined, whatever its state, and a
// key is not unloaded while one is not shut off. Starting it is not refused for it.
func TestUnplacedPathsBlockDatasetDeleteMergeAndLock(t *testing.T) {
	for k, c := range map[string]struct {
		vm   tower.VM
		path string // as the refusal names it
	}{
		"zvol by minor":     {tower.VM{Disks: []tower.Disk{{Device: "disk", Source: "/dev/zd32", Target: "vdb"}}}, "disk /dev/zd32"},
		"by-id alias":       {tower.VM{Disks: []tower.Disk{{Device: "disk", Source: "/dev/disk/by-id/wwn-0x5000c50000000001", Target: "vdb"}}}, "disk /dev/disk/by-id/wwn-0x5000c50000000001"},
		"relative disk":     {tower.VM{Disks: []tower.Disk{{Device: "disk", Source: "vdisk1.img", Target: "vdb"}}}, "disk vdisk1.img"},
		"volume disk":       {tower.VM{Disks: []tower.Disk{{Device: "disk", Target: "vdb"}}}, "disk vdb"},
		"folder of Tower":   {tower.VM{Filesystems: []tower.Filesystem{{Type: "mount", Source: "/", Target: "root"}}}, "filesystem /"},
		"volume filesystem": {tower.VM{Filesystems: []tower.Filesystem{{Type: "volume", Target: "vol"}}}, "filesystem vol"},
		"kernel by minor":   {tower.VM{Kernel: "/dev/zd32"}, "kernel /dev/zd32"},
		"initrd under /mnt": {tower.VM{Initrd: "/mnt/usb/initrd"}, "initrd /mnt/usb/initrd"},
		"a relative kernel": {tower.VM{Kernel: "vmlinuz"}, "kernel vmlinuz"},
	} {
		t.Run(k, func(t *testing.T) {
			st := sceneWithData()
			st.Dataset("nvme/data/sub").Refer, st.Dataset("nvme/data").Avail = 1<<30, 2<<30
			st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available"
			c.vm.Name, c.vm.State, c.vm.MemoryKiB = "lost", "shut off", 1<<20
			st.VMs = append(st.VMs, c.vm)
			want := "towerui cannot place lost's " + c.path + " on a dataset, so lost may use nvme/data/sub; point it at a path on a dataset towerui knows (a zvol as /dev/zvol/<dataset>), or change it by hand on Tower (virsh edit)"
			refused(t, CanDatasetDelete(st, "nvme/data/sub"), want)
			refused(t, errOnly(CanDatasetMerge(st, "nvme/data/sub")), want)
			if err := CanLock(st, "nvme/vms/puck/disk0"); err != nil {
				t.Fatalf("lock with lost shut off: %v", err)
			}
			if err := CanStart(st, "lost"); err != nil {
				t.Fatalf("start: %v", err)
			}
			for _, state := range []string{"running", "paused", "unknown"} {
				st.VM("lost").State = state
				refused(t, CanLock(st, "nvme/vms/puck/disk0"), "lost is "+state+" and towerui cannot place its "+c.path+
					" on a dataset, so it may use nvme/vms/puck/disk0; shut it off before locking nvme/vms/puck/disk0")
			}
		})
	}
	// a boot file on Tower's own root is placed, on no dataset
	st := sceneWithData()
	st.VMs = append(st.VMs, tower.VM{Name: "booted", State: "running", MemoryKiB: 1 << 20, Kernel: "/boot/vmlinuz", Initrd: "/var/lib/libvirt/boot/initrd"})
	st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available"
	if err := CanDatasetDelete(st, "nvme/data/sub"); err != nil {
		t.Fatalf("delete beside a VM booting from Tower's root: %v", err)
	}
	if err := CanLock(st, "nvme/vms/puck/disk0"); err != nil {
		t.Fatalf("lock beside a VM booting from Tower's root: %v", err)
	}
}

// A dataset a VM shares a folder from, one mounted inside that folder, or one a VM boots a file
// from is not deleted, merged or locked under it; a VM's own tree is not deleted under another VM
// sharing a folder of it.
func TestFolderSharesAndBootFilesUseTheirDataset(t *testing.T) {
	st := sceneWithData()
	st.Dataset("nvme/data/sub").Refer, st.Dataset("nvme/data").Avail = 1<<30, 2<<30
	st.VM("small").Filesystems = []tower.Filesystem{{Type: "mount", Source: "/mnt/nvme/data", Target: "data"}}
	refused(t, CanDatasetDelete(st, "nvme/data/sub"), "small's filesystem /mnt/nvme/data uses nvme/data/sub; remove it in the XML editor first")
	refused(t, errOnly(CanDatasetMerge(st, "nvme/data/sub")), "small's filesystem /mnt/nvme/data uses nvme/data/sub")
	st.VM("small").Filesystems = nil
	st.VM("small").DTB = "/mnt/nvme/data/sub/board.dtb"
	refused(t, CanDatasetDelete(st, "nvme/data/sub"), "small's dtb /mnt/nvme/data/sub/board.dtb uses nvme/data/sub")
	// a disk there still reads as booting from it, whatever else uses it
	st.VM("puck").Disks = append(st.VM("puck").Disks, tower.Disk{Device: "disk", Source: "/mnt/nvme/data/sub/x.img", Target: "vdb"})
	refused(t, CanDatasetDelete(st, "nvme/data/sub"), "puck boots from nvme/data/sub; delete the VM instead")

	// lock: an unlocked encryption root a running VM shares a folder from
	st = sceneWithData()
	st.Dataset("nvme/vault").KeyStatus = "available"
	st.VM("small").State = "running"
	st.VM("small").Filesystems = []tower.Filesystem{{Source: "/mnt/nvme/vault/docs", Target: "docs"}}
	refused(t, CanLock(st, "nvme/vault"), "small is running; shut it off before locking nvme/vault")
	st.VM("small").State = "shut off"
	if err := CanLock(st, "nvme/vault"); err != nil {
		t.Fatalf("small shut off: %v", err)
	}
	// the relock sweep locks again only a root that holds a VM's disk, whose key a Start needed: a
	// shared folder's filesystem stays the operator's to lock, from Storage
	for _, state := range []string{"shut off", "running"} {
		st.VM("small").State = state
		if disks, err := LoadedDisks(st); err != nil || slices.ContainsFunc(disks, func(d LoadedDisk) bool { return d.Dataset == "nvme/vault" }) {
			t.Fatalf("small %s: the relock sweep's list %+v %v holds a root no VM has a disk on", state, disks, err)
		}
		if HoldsVMDisk(st, "nvme/vault") {
			t.Fatal("a folder share counts as a disk")
		}
	}
	// a root holding a shut-off VM's disk is listed, in use while a VM sharing a folder of it runs
	st.VM("puck").Disks = []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vault/puck.img", Target: "vda"}}
	for state, inUse := range map[string]bool{"running": true, "shut off": false} {
		st.VM("small").State = state
		disks, err := LoadedDisks(st)
		if err != nil || !HoldsVMDisk(st, "nvme/vault") || !slices.ContainsFunc(disks, func(d LoadedDisk) bool { return d.Dataset == "nvme/vault" && d.InUse == inUse }) {
			t.Fatalf("small %s: the relock sweep's list %+v %v", state, disks, err)
		}
	}

	// VM delete: another VM sharing a folder of the VM's tree
	st = scene()
	st.VMs = append(st.VMs, tower.VM{Name: "guest", State: "shut off", Filesystems: []tower.Filesystem{{Source: "/mnt/nvme/vms/Desktop 11/iso", Target: "iso"}}})
	refused(t, CanDelete(st, "Desktop 11", protectedVMs), "guest's filesystem /mnt/nvme/vms/Desktop 11/iso uses nvme/vms/Desktop 11; remove it in the XML editor first")
}

// Every definition in the towertest scene and the real capture, and a copy of puck's full one,
// place all they open (none shares a folder or boots a file), and the shut-off ones redefine as
// they are.
func TestTowerDefinitionsArePlaced(t *testing.T) {
	for name, f := range map[string]func() (*tower.State, error){
		"towertest": func() (*tower.State, error) { return tower.Gather(t.Context(), towertest.NewFake()) },
		"real": func() (*tower.State, error) {
			return tower.Gather(t.Context(), towertest.ReplayReal(t, filepath.Join("..", "tower", "testdata", "real", "calls.json")))
		},
	} {
		st, err := f()
		if err != nil || len(st.VMs) == 0 {
			t.Fatalf("%s: %v", name, err)
		}
		redefined := 0
		for _, vm := range st.VMs {
			if err := CanHostPaths(st, vm); err != nil {
				t.Errorf("%s %s: %v", name, vm.Name, err)
			}
			if !vm.Active() && vm.UUID != "" && vm.NVRAM == tower.NVRAMPath(vm.Name) {
				redefined++
				if err := CanDefine(st, vm.Name, nil, vm); err != nil {
					t.Errorf("%s %s redefined as it is: %v", name, vm.Name, err)
				}
			}
		}
		if name == "real" && redefined == 0 {
			t.Errorf("no shut-off VM of the real capture was redefined as it is")
		}
	}
	b, err := os.ReadFile(filepath.Join("..", "tower", "testdata", "dumpxml-puck-full.xml"))
	if err != nil {
		t.Fatal(err)
	}
	x, _, err := tower.CopyXML(tower.CopySpec{Name: "puck-next", UUID: "u", SourceXML: string(b)})
	if err != nil {
		t.Fatal(err)
	}
	vm, err := tower.ParseDomainXML([]byte(x))
	if err != nil {
		t.Fatal(err)
	}
	if err := CanHostPaths(scene(), vm); err != nil {
		t.Fatalf("a copy of puck: %v", err)
	}
}

// The NVRAM file is read as libvirt reads it, the <source> of a typed <nvram> included, and
// cleaned: Delete (undefine --nvram removes that file) refuses one that is another VM's, however
// it is written, and takes its own however it is written.
func TestCanDeleteReadsTheNVRAMAsLibvirtDoes(t *testing.T) {
	for k, c := range map[string]struct{ nvram, want string }{
		"another VM's, typed":    {"<nvram type='file'><source file='/etc/libvirt/qemu/nvram/gateway_VARS.fd'/></nvram>", "small's <nvram> is /etc/libvirt/qemu/nvram/gateway_VARS.fd, not its own"},
		"another VM's, by block": {"<nvram type='block'><source dev='/dev/zvol/nvme/vms/puck/disk0'/></nvram>", "small's <nvram> is /dev/zvol/nvme/vms/puck/disk0, not its own"},
		"a network one":          {"<nvram type='network'><source protocol='nbd' name='x'><host name='192.0.2.4'/></source></nvram>", "small's <nvram> is <nvram type='network'>, not its own"},
		"a typed one, no source": {"<nvram type='file'/>", "small's <nvram> is <nvram type='file'>, not its own"},
		"another VM's, by ..":    {"<nvram>/etc/libvirt/qemu/nvram/x/../gateway_VARS.fd</nvram>", "small's <nvram> is /etc/libvirt/qemu/nvram/gateway_VARS.fd, not its own"},
	} {
		st := scene()
		vm := domain(t, "small", "", c.nvram, "")
		vm.State = "shut off"
		*st.VM("small") = vm
		t.Run(k, func(t *testing.T) { refused(t, CanDelete(st, "small", protectedVMs), c.want) })
	}
	for k, nvram := range map[string]string{
		"its own, typed":         "<nvram type='file'><source file='/etc/libvirt/qemu/nvram/small_VARS.fd'/></nvram>",
		"its own, a double /":    "<nvram>/etc/libvirt/qemu/nvram//small_VARS.fd</nvram>",
		"its own, spaced around": "<nvram>\n  /etc/libvirt/qemu/nvram/small_VARS.fd\n</nvram>",
		"none":                   "",
	} {
		st := scene()
		vm := domain(t, "small", "", nvram, "")
		vm.State = "shut off"
		*st.VM("small") = vm
		if err := CanDelete(st, "small", protectedVMs); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
}

// A VM's delete and a rollback destroy or rewrite datasets a VM towerui cannot place may use (its
// /dev/zd32 could be the very zvol), so both are refused while another VM has such a path, naming
// it and the way out; the VM deleted or rolled back is not that other VM.
func TestCanDeleteAndRollbackRefuseBesideUnplacedPaths(t *testing.T) {
	way := "; point it at a path on a dataset towerui knows (a zvol as /dev/zvol/<dataset>), or change it by hand on Tower (virsh edit)"
	for k, c := range map[string]struct {
		vm   tower.VM
		path string
	}{
		"zvol by minor":     {tower.VM{Disks: []tower.Disk{{Device: "disk", Source: "/dev/zd32", Target: "vdb"}}}, "disk /dev/zd32"},
		"a lun by id":       {tower.VM{Disks: []tower.Disk{{Device: "lun", Source: "/dev/disk/by-id/wwn-0x5000c50000000001", Target: "sdb"}}}, "lun /dev/disk/by-id/wwn-0x5000c50000000001"},
		"a volume floppy":   {tower.VM{Disks: []tower.Disk{{Device: "floppy", Target: "fda"}}}, "floppy fda"},
		"a kernel by minor": {tower.VM{Kernel: "/dev/zd32"}, "kernel /dev/zd32"},
	} {
		t.Run(k, func(t *testing.T) {
			for _, state := range []string{"shut off", "running"} {
				st := scene()
				c.vm.Name, c.vm.State, c.vm.MemoryKiB = "lost", state, 1<<20
				st.VMs = append(st.VMs, c.vm)
				refused(t, CanDelete(st, "Desktop 11", protectedVMs), "towerui cannot place lost's "+c.path+" on a dataset, so lost may use nvme/vms/Desktop 11"+way)
				_, err := CanRollback(st, "nvme/vms/Desktop 11", "cutover")
				refused(t, err, "towerui cannot place lost's "+c.path+" on a dataset, so lost may use nvme/vms/Desktop 11"+way)
			}
		})
	}
	// an empty floppy drive has no path to place: it opens nothing
	st := scene()
	lost := domain(t, "lost", "", "", "<disk type='file' device='floppy'><target dev='fda' bus='fdc'/></disk>")
	lost.State = "running"
	st.VMs = append(st.VMs, lost)
	if err := CanDelete(st, "Desktop 11", protectedVMs); err != nil {
		t.Fatalf("delete beside an empty floppy drive: %v", err)
	}
	// the VM's own: its disk off its tree is CanDelete's own refusal, and a rollback of its
	// dataset is not stopped by a path of its own
	st = scene()
	st.VM("Desktop 11").Kernel = "/dev/zd32"
	if err := CanDelete(st, "Desktop 11", protectedVMs); err != nil {
		t.Fatalf("delete with its own kernel unplaceable: %v", err)
	}
	if _, err := CanRollback(st, "nvme/vms/Desktop 11", "cutover"); err != nil {
		t.Fatalf("rollback with the owner's kernel unplaceable: %v", err)
	}
	st.VM("Desktop 11").Disks = append(st.VM("Desktop 11").Disks, tower.Disk{Device: "disk", Source: "/dev/zd32", Target: "vdb"})
	refused(t, CanDelete(st, "Desktop 11", protectedVMs), "Desktop 11's disk /dev/zd32 is outside nvme/vms/Desktop 11")
}

// A VM with no dataset of its own may still have its directory, a plain one on the dataset above,
// and the delete removes it whole: not while another VM opens a file there.
// The ISO in another VM's CD-ROM is not a disk of its, but it goes with the directory or the dataset it
// is in all the same.
func TestCanDeleteSparesAnotherVMsISO(t *testing.T) {
	for _, vm := range []string{"Desktop 11", "small"} { // with a dataset of its own, and without
		iso := "/mnt/nvme/vms/" + vm + "/isos/setup.iso"
		st := scene()
		st.VMs = append(st.VMs, tower.VM{Name: "guest", State: "shut off", Disks: []tower.Disk{{Device: "cdrom", Target: "hda"}, {Device: "cdrom", Target: "hdb", Source: iso}}})
		refused(t, CanDelete(st, vm, protectedVMs), "guest's CD-ROM "+iso+" is in /mnt/nvme/vms/"+vm+", which goes with "+vm+"; take it out in the XML editor, or move it elsewhere first")
		st.VM("guest").Disks[1].Source = "/mnt/nvme/isos/setup.iso"
		if err := CanDelete(st, vm, protectedVMs); err != nil {
			t.Errorf("%s, the ISO elsewhere: %v", vm, err)
		}
	}
	st := scene() // the VM's dataset, mounted elsewhere
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/vms/small", Mountpoint: "/mnt/nvme/small"})
	st.VMs = append(st.VMs, tower.VM{Name: "guest", State: "shut off", Disks: []tower.Disk{{Device: "cdrom", Target: "hda", Source: "/mnt/nvme/small/setup.iso"}}})
	refused(t, CanDelete(st, "small", protectedVMs), "guest's CD-ROM /mnt/nvme/small/setup.iso is in nvme/vms/small, which goes with small")
	st = scene() // its own ISO is no reason
	st.VM("small").Disks = append(st.VM("small").Disks, tower.Disk{Device: "cdrom", Target: "hda", Source: "/mnt/nvme/vms/small/a.iso"})
	if err := CanDelete(st, "small", protectedVMs); err != nil {
		t.Errorf("its own ISO: %v", err)
	}
}

// The VM's own dataset may be mounted elsewhere: one mounted in there keeps zfs from destroying it,
// once the definition is gone.
func TestCanDeleteSparesADatasetMountedInTheVMsOwn(t *testing.T) {
	const own, at = "nvme/vms/Desktop 11/data", "/mnt/nvme/elsewhere"
	for name, c := range map[string]struct {
		own, other tower.Dataset
		want       string
	}{
		"mounted in it":                {tower.Dataset{Name: own, Mountpoint: at, MountedOn: at}, tower.Dataset{Name: "nvme/films", Mountpoint: at + "/films", MountedOn: at + "/films"}, "nvme/films mounts at " + at + "/films, in " + at + ", which goes with Desktop 11; give it another mountpoint first"},
		"would be, by its mountpoint":  {tower.Dataset{Name: own, Mountpoint: at, MountedOn: at}, tower.Dataset{Name: "nvme/films", Mountpoint: at + "/films"}, "nvme/films mounts at " + at + "/films, in " + at},
		"its own mounted by hand":      {tower.Dataset{Name: own, Mountpoint: "legacy", MountedOn: at}, tower.Dataset{Name: "nvme/films", Mountpoint: at + "/films", MountedOn: at + "/films"}, "nvme/films mounts at " + at + "/films, in " + at},
		"its own not mounted":          {tower.Dataset{Name: own, Mountpoint: at}, tower.Dataset{Name: "nvme/films", Mountpoint: at + "/films", MountedOn: at + "/films"}, ""},
		"its own":                      {tower.Dataset{Name: own, Mountpoint: at, MountedOn: at}, tower.Dataset{Name: own + "/x", Mountpoint: at + "/x", MountedOn: at + "/x"}, ""},
		"beside it, the name longer":   {tower.Dataset{Name: own, Mountpoint: at, MountedOn: at}, tower.Dataset{Name: "nvme/films", Mountpoint: at + ".v2/films", MountedOn: at + ".v2/films"}, ""},
		"neither has a mountpoint":     {tower.Dataset{Name: own, Mountpoint: "none"}, tower.Dataset{Name: "nvme/films", Mountpoint: "none"}, ""},
		"it is in the other, not over": {tower.Dataset{Name: own, Mountpoint: "/mnt/nvme/films/x", MountedOn: "/mnt/nvme/films/x"}, tower.Dataset{Name: "nvme/films", Mountpoint: "/mnt/nvme/films", MountedOn: "/mnt/nvme/films"}, ""},
	} {
		st := scene()
		st.Datasets = append(st.Datasets, c.own, c.other)
		t.Run(name, func(t *testing.T) { allowed(t, CanDelete(st, "Desktop 11", protectedVMs), c.want) })
	}
}

// A dataset outside the VM's tree that is mounted in the VM's directory, or would be once it is mounted,
// would lose its files with the directory: it stops the delete, whatever dataset the VM has.
func TestCanDeleteSparesADatasetMountedInTheVMsDirectory(t *testing.T) {
	for _, vm := range []string{"Desktop 11", "small"} { // with a dataset of its own, and without
		dir := "/mnt/nvme/vms/" + vm
		for name, c := range map[string]struct {
			d    tower.Dataset
			want string
		}{
			"mounted below":                  {tower.Dataset{Name: "nvme/films", Mountpoint: dir + "/films", MountedOn: dir + "/films"}, "nvme/films mounts at " + dir + "/films, in " + dir},
			"mounted on it":                  {tower.Dataset{Name: "nvme/my films", Mountpoint: dir, MountedOn: dir}, "nvme/my films mounts at " + dir + ", in " + dir},
			"mounted there by hand":          {tower.Dataset{Name: "nvme/films", Mountpoint: "/mnt/nvme/films", MountedOn: dir + "/films"}, "nvme/films mounts at " + dir + "/films, in " + dir},
			"would be, by its mountpoint":    {tower.Dataset{Name: "hdd/films", Mountpoint: dir + "/a/films"}, "hdd/films mounts at " + dir + "/a/films, in " + dir},
			"another VM's":                   {tower.Dataset{Name: "nvme/vms/puck/data", Mountpoint: dir + "/data", MountedOn: dir + "/data"}, "nvme/vms/puck/data mounts at " + dir + "/data, in " + dir},
			"its own":                        {tower.Dataset{Name: "nvme/vms/" + vm + "/data", Mountpoint: dir + "/data", MountedOn: dir + "/data"}, ""},
			"beside it, a name that is more": {tower.Dataset{Name: "nvme/films", Mountpoint: dir + ".v2/films", MountedOn: dir + ".v2/films"}, ""},
			"with no mountpoint of its own":  {tower.Dataset{Name: "nvme/films", Mountpoint: "legacy"}, ""},
		} {
			st := scene()
			st.Datasets = append(st.Datasets, c.d)
			t.Run(vm+", "+name, func(t *testing.T) { allowed(t, CanDelete(st, vm, protectedVMs), c.want) })
		}
	}
}

func TestCanDeleteWithoutADatasetSparesAnotherVMsFiles(t *testing.T) {
	st := scene()
	st.VM("small").Disks = nil
	if err := CanDelete(st, "small", nil); err != nil {
		t.Fatalf("no disk, no dataset: %v", err)
	}
	st.VMs = append(st.VMs, tower.VM{Name: "guest", State: "shut off", Disks: []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vms/small/guest.img", Target: "vda"}}})
	refused(t, CanDelete(st, "small", nil), "guest's disk /mnt/nvme/vms/small/guest.img is in /mnt/nvme/vms/small, which goes with small")
	st.VM("guest").Disks[0].Source = "/mnt/nvme/vms/small-2/guest.img"
	if err := CanDelete(st, "small", nil); err != nil {
		t.Fatalf("beside it: %v", err)
	}
}

// A hand-defined VM's lun or floppy counts as a path to place, as a disk does: on a dataset it
// uses it (and stops a delete, a merge or, while running, a lock), off the datasets it is
// unplaceable. The relock sweep still locks again only a root holding a disk.
func TestLunAndFloppyCountAsPaths(t *testing.T) {
	st := sceneWithData()
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/data/vol", Volume: true, KeyStatus: "available", EncryptionRoot: "nvme/data/vol"})
	st.Datasets = slices.DeleteFunc(st.Datasets, func(d tower.Dataset) bool { return d.Name == "nvme/data/sub" })
	st.VM("small").Disks = []tower.Disk{{Device: "lun", Source: "/dev/zvol/nvme/data/vol", Target: "sdb"}}
	if got := st.DatasetOwners("nvme/data/vol"); !slices.Equal(got, []string{"small"}) {
		t.Fatalf("owners of the lun's zvol: %q", got)
	}
	refused(t, CanDatasetDelete(st, "nvme/data/vol"), "small's lun /dev/zvol/nvme/data/vol uses nvme/data/vol; remove it in the XML editor first")
	st.VM("small").State = "running"
	refused(t, CanLock(st, "nvme/data/vol"), "small is running; shut it off before locking nvme/data/vol")
	if HoldsVMDisk(st, "nvme/data/vol") {
		t.Fatal("a lun counts as a disk for the relock sweep")
	}
	st = sceneWithData()
	st.VM("small").Disks = []tower.Disk{{Device: "floppy", Source: "/mnt/nvme/data/sub/f.img", Target: "fda"}}
	refused(t, CanDatasetDelete(st, "nvme/data/sub"), "small's floppy /mnt/nvme/data/sub/f.img uses nvme/data/sub")
	st.VM("small").Disks = []tower.Disk{{Device: "lun", Source: "/dev/sdb", Target: "sdb"}}
	refused(t, CanDatasetDelete(st, "nvme/data/sub"), "towerui cannot place small's lun /dev/sdb on a dataset")
}

// A rollback rewrites a dataset under every VM that uses it, so one is refused while a VM besides
// the owner uses it, a lun, a floppy or a boot file of a hand-defined VM included, quoting its use.
func TestCanRollbackRefusesAnotherUser(t *testing.T) {
	for k, c := range map[string]struct {
		vm   tower.VM
		want string
	}{
		"a boot file":     {tower.VM{Kernel: "/mnt/nvme/vms/Desktop 11/vmlinuz"}, "guest's kernel /mnt/nvme/vms/Desktop 11/vmlinuz uses nvme/vms/Desktop 11"},
		"a floppy":        {tower.VM{Disks: []tower.Disk{{Device: "floppy", Source: "/mnt/nvme/vms/Desktop 11/f.img", Target: "fda"}}}, "guest's floppy /mnt/nvme/vms/Desktop 11/f.img uses nvme/vms/Desktop 11"},
		"a shared folder": {tower.VM{Filesystems: []tower.Filesystem{{Type: "mount", Source: "/mnt/nvme/vms/Desktop 11", Target: "w"}}}, "guest's filesystem /mnt/nvme/vms/Desktop 11 uses nvme/vms/Desktop 11"},
	} {
		st := scene()
		c.vm.Name, c.vm.State = "guest", "running"
		st.VMs = append(st.VMs, c.vm)
		_, err := CanRollback(st, "nvme/vms/Desktop 11", "cutover")
		t.Run(k, func(t *testing.T) { refused(t, err, c.want+"; remove it in the XML editor first") })
	}
	st := scene()
	st.VMs = append(st.VMs, tower.VM{Name: "lun", State: "shut off", Disks: []tower.Disk{{Device: "lun", Source: "/dev/zvol/nvme/vms/puck/disk0", Target: "sdb"}}})
	st.Dataset("nvme/vms/puck/disk0").Snapshots = []tower.Snapshot{{Dataset: "nvme/vms/puck/disk0", Name: "ui-1"}}
	_, err := CanRollback(st, "nvme/vms/puck/disk0", "ui-1")
	refused(t, err, "lun's lun /dev/zvol/nvme/vms/puck/disk0 uses nvme/vms/puck/disk0")
}

// A <varstore> is a file undefine --nvram deletes, so Delete takes only the VM's own, as for its
// NVRAM; one elsewhere or without a path is refused with the way out, since the XML editor refuses
// a varstore.
func TestCanDeleteChecksTheVarstore(t *testing.T) {
	way := ": undefine --nvram would delete it; change it by hand on Tower (virsh edit)"
	for varstore, want := range map[string]string{
		"/etc/libvirt/qemu/nvram/gateway_VARS.fd": "Desktop 11's <varstore> is /etc/libvirt/qemu/nvram/gateway_VARS.fd, not its own (/etc/libvirt/qemu/nvram/Desktop 11_VARS.fd)" + way,
		"/etc/shadow": "Desktop 11's <varstore> is /etc/shadow, not its own",
		"<varstore>":  "Desktop 11's <varstore> is <varstore>, not its own",
	} {
		st := scene()
		st.VM("Desktop 11").Varstore = varstore
		refused(t, CanDelete(st, "Desktop 11", protectedVMs), want)
	}
	st := scene()
	st.VM("Desktop 11").Varstore = tower.NVRAMPath("Desktop 11")
	if err := CanDelete(st, "Desktop 11", protectedVMs); err != nil {
		t.Fatalf("its own varstore: %v", err)
	}
}

// A CD-ROM is an ISO file on a dataset towerui knows (the replica's, read-only, included): one
// off the datasets, or a host device, is refused.
func TestCanHostPathsPlacesTheCDROM(t *testing.T) {
	st := hostPathsScene()
	for k, c := range map[string]struct{ cdrom, want string }{
		"a host file":           {"<disk type='file' device='cdrom'><source file='/etc/shadow'/><target dev='hda' bus='ide'/><readonly/></disk>", "the XML's cdrom /etc/shadow is not on a known dataset"},
		"a host disk as a file": {"<disk type='file' device='cdrom'><source file='/dev/nvme0n1'/><target dev='hda' bus='ide'/><readonly/></disk>", "the XML's cdrom /dev/nvme0n1 is a device: a CD-ROM is an ISO file on a dataset towerui knows"},
		"a host disk":           {"<disk type='block' device='cdrom'><source dev='/dev/sr0'/><target dev='hda' bus='ide'/><readonly/></disk>", "the XML's cdrom /dev/sr0 is a device"},
		"a zvol":                {"<disk type='file' device='cdrom'><source file='/dev/zvol/nvme/vms/puck/disk0'/><target dev='hda' bus='ide'/></disk>", "the XML's cdrom /dev/zvol/nvme/vms/puck/disk0 is a device"},
		"through /proc":         {"<disk type='file' device='cdrom'><source file='/proc/self/root/etc/shadow'/><target dev='hda' bus='ide'/></disk>", "the XML's cdrom /proc/self/root/etc/shadow is not on a known dataset"},
	} {
		t.Run(k, func(t *testing.T) {
			refused(t, CanHostPaths(st, winWith(t, "", c.cdrom)), c.want)
			refused(t, CanDefine(st, "Desktop 11", protectedVMs, winWith(t, "", c.cdrom)), c.want)
		})
	}
	for k, cdrom := range map[string]string{
		"an ISO":                "<disk type='file' device='cdrom'><source file='/mnt/hdd/isos/u.iso'/><target dev='hda' bus='ide'/><readonly/></disk>",
		"an ISO in the replica": "<disk type='file' device='cdrom'><source file='/mnt/hdd/backups/u.iso'/><target dev='hda' bus='ide'/><readonly/></disk>",
		"an empty CD-ROM":       "<disk type='file' device='cdrom'><target dev='hda' bus='ide'/><readonly/></disk>",
	} {
		if err := CanDefine(st, "Desktop 11", protectedVMs, winWith(t, "", cdrom)); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
}

// A copy of an encrypted VM takes its key from the source's disk (a zfs clone keeps the origin's
// encryption root), but its disk is its own dataset: a rollback of the source's disk does not touch
// it, so it does not stop the rollback.
func TestCanRollbackBesideAnEncryptedCopy(t *testing.T) {
	st := withCopy(scene())
	st.Dataset("nvme/vms/puck/disk0").Snapshots = []tower.Snapshot{{Dataset: "nvme/vms/puck/disk0", Name: "ui-1"}}
	if got := st.DatasetOwners("nvme/vms/puck/disk0"); !slices.Equal(got, []string{"puck", "copy"}) {
		t.Fatalf("owners %q: the copy is keyed on puck's disk", got)
	}
	if owner, err := CanRollback(st, "nvme/vms/puck/disk0", "ui-1"); err != nil || owner != "puck" {
		t.Fatalf("rollback beside the copy: %q %v", owner, err)
	}
}
