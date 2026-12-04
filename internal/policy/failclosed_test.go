package policy

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/tower"
)

// readSections are what Gather can fail to read: its Errors keys, with "self" for the key of the VM a
// call is about ("vm <name>") and "other" for another VM's.
var readSections = []string{"host", "vms", "datasets", "mounts", "shares", "pools", "self", "other"}

// failClosed is one row of the matrix: a call that passes on its scene with everything read, the
// sections it must refuse without, and one line on why it may pass with any other section unread.
type failClosed struct {
	name  string // the rule it calls, then what sets the row apart
	vm    string // the VM the call is about, "" for none
	scene func() *tower.State
	call  func(*tower.State) error
	reads string            // the sections it refuses without, space-separated
	why   string            // why every other section may be unread
	open  map[string]string // section → a known fail-open, skipped and reported, not whitelisted
}

// key is the Errors key a section stands for in this row.
func (c failClosed) key(section string) string {
	switch section {
	case "self":
		return "vm " + c.vm
	case "other":
		if c.vm == "puck.v2" {
			return "vm gateway"
		}
		return "vm puck.v2"
	}
	return section
}

// sceneWith is a scene maker: base, then set.
func sceneWith(base func() *tower.State, set func(*tower.State)) func() *tower.State {
	return func() *tower.State { st := base(); set(st); return st }
}

var (
	trioFree   = sceneWith(scene, func(st *tower.State) { st.VM("puck.v2").State = "shut off" })
	keyLoaded  = sceneWith(sceneWithData, func(st *tower.State) { st.Dataset("nvme/vms/puck/disk0").KeyStatus = "available" })
	powerOK    = sceneWith(trioFree, func(st *tower.State) { st.VM("gateway").Autostart = true })
	uuidPinned = sceneWith(scene, func(st *tower.State) {
		st.VM("Desktop 11").UUID, st.VM("Desktop 11").NVRAM = winUUID, tower.NVRAMPath("Desktop 11")
	})
	mergeable = sceneWith(sceneWithFolders, func(st *tower.State) {
		st.Dataset("nvme/data/sub").Refer, st.Dataset("nvme/data").Avail = 1<<30, 2<<30
	})
	// vaultLoaded has the encrypted filesystem nvme/vault mounted, its key loaded
	vaultLoaded = sceneWith(sceneWithFolders, func(st *tower.State) {
		d := st.Dataset("nvme/vault")
		d.KeyStatus, d.Mounted, d.MountedOn = "available", true, "/mnt/nvme/vault"
	})
	smokedUpdates = []tower.UpdateEntry{{ID: "toweros-20261012.1", Smoke: true}}
	// withData is the scene with a plain filesystem nvme/data mounted at /mnt/nvme/data
	withData = func(st *tower.State) {
		st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/data", Mountpoint: "/mnt/nvme/data", Mounted: true})
	}
	pinnedData = sceneWith(uuidPinned, withData)
	// lostShutOff has a shut-off VM whose disk towerui cannot place (a zvol by its minor)
	lostShutOff = sceneWith(keyLoaded, func(st *tower.State) {
		st.VMs = append(st.VMs, tower.VM{Name: "lost", State: "shut off", MemoryKiB: 1 << 20, Disks: []tower.Disk{{Device: "disk", Source: "/dev/zd32", Target: "vdb"}}})
	})
	// sharingTank has small sharing a folder of hdd/tank
	sharingTank = sceneWith(sceneWithFolders, func(st *tower.State) {
		st.VM("small").Filesystems = []tower.Filesystem{{Type: "mount", Source: "/mnt/hdd/tank/Media", Target: "media"}}
	})
	// foldersAndBoot is a definition sharing a folder of nvme/data and booting a kernel from it and
	// an initrd from Tower's root
	foldersAndBoot = tower.VM{Filesystems: []tower.Filesystem{{Type: "mount", Source: "/mnt/nvme/data", Target: "data"}},
		Kernel: "/mnt/nvme/data/vmlinuz", Initrd: "/boot/initrd.img"}
)

// stopOnly is why the two stops may pass with any section unread.
const stopOnly = "only the VM's own state counts: a failed virsh list keeps no VMs (no VM named), and a failed dominfo leaves it " +
	"unknown, which Shut down refuses and Force off may stop as it may anything but shut off; its XML plays no part"

var failClosedRows = []failClosed{
	{name: "CanStart without passthrough", vm: "small", scene: scene,
		call:  func(st *tower.State) error { return CanStart(st, "small") },
		reads: "host vms datasets self",
		why:   "without passthrough no other VM counts; disks resolve by mountpoint property or zvol path, not the mounts; no share or pool counts"},
	{name: "CanStart with passthrough", vm: "Desktop 11", scene: trioFree,
		call:  func(st *tower.State) error { return CanStart(st, "Desktop 11") },
		reads: "host vms datasets self other",
		why:   "disks resolve by mountpoint property or zvol path, not the mounts; no share or pool counts"},
	{name: "CanAutostart on", vm: "Desktop 11", scene: scene,
		call:  func(st *tower.State) error { return CanAutostart(st, "Desktop 11", true) },
		reads: "vms datasets self other",
		why:   "it is about boot, so neither memory nor the booted version counts; no mount, share or pool either"},
	{name: "CanAutostart off", vm: "gateway", scene: scene,
		call:  func(st *tower.State) error { return CanAutostart(st, "gateway", false) },
		reads: "vms datasets self",
		why:   "switching it off is always allowed, whatever the other VMs; nothing else counts"},
	{name: "CanUnlock", scene: scene,
		call:  func(st *tower.State) error { return CanUnlock(st, "nvme/vms/puck/disk0") },
		reads: "datasets",
		why:   "loading a key reads only the datasets: that one's encryption and whether one above it is locked"},
	{name: "CanLock", scene: keyLoaded,
		call:  func(st *tower.State) error { return CanLock(st, "nvme/vms/puck/disk0") },
		reads: "datasets vms other",
		why:   "the VMs keyed on it are what counts; a zvol holds no share and mounts nothing, and no memory or pool counts"},
	{name: "CanLock of a filesystem", scene: vaultLoaded,
		call:  func(st *tower.State) error { return CanLock(st, "nvme/vault") },
		reads: "datasets vms other shares",
		why:   "as CanLock, and the shares on it or below it, found by their holder and by mountpoint property, not the mounts"},
	{name: "CanLock beside a shut-off VM towerui cannot place", scene: lostShutOff,
		call:  func(st *tower.State) error { return CanLock(st, "nvme/vms/puck/disk0") },
		reads: "datasets vms other",
		why:   "as CanLock: only a VM that is not shut off counts, and its state is the VMs'"},
	{name: "CanShutdown", vm: "puck.v2", scene: scene,
		call: func(st *tower.State) error { return CanShutdown(st, "puck.v2") },
		why:  stopOnly},
	{name: "CanForceOff", vm: "puck.v2", scene: scene,
		call: func(st *tower.State) error { return CanForceOff(st, "puck.v2") },
		why:  stopOnly},
	{name: "CanPower", scene: powerOK,
		call:  CanPower,
		reads: "vms other",
		why:   "only the VMs it would interrupt count; the stick lock is the script's to check, and encrypted disks just come back locked"},
	{name: "CanScrub", scene: scene,
		call:  func(st *tower.State) error { return CanScrub(st, "nvme") },
		reads: "pools",
		why:   "a scrub reads only the pool"},
	{name: "CanSnapshotCreate one", scene: scene,
		call: func(st *tower.State) error { return CanSnapshotCreate(st, "nvme/vms/puck.v2", false) },
		why:  "only ds's name counts, and a failed zfs list keeps no datasets (no dataset)"},
	{name: "CanSnapshotCreate recursive", scene: scene,
		call:  func(st *tower.State) error { return CanSnapshotCreate(st, "nvme", true) },
		reads: "datasets",
		why:   "only the datasets below ds count (the replica)"},
	{name: "CanSnapshotDestroy", scene: scene,
		call: func(st *tower.State) error { return CanSnapshotDestroy(st, "nvme/vms/puck.v2", "ui-1", "", 0) },
		why:  "the snapshot comes from zfs list, which keeps no datasets when it fails (no dataset); clones and holds are the caller's zfs get"},
	{name: "CanRollback", vm: "Desktop 11", scene: scene,
		call:  func(st *tower.State) error { _, err := CanRollback(st, "nvme/vms/Desktop 11", "cutover"); return err },
		reads: "datasets vms self other",
		why:   "a VM's own dataset in the VMs' tree, where no share may be; no memory, mount or pool counts"},
	{name: "CanInstall", scene: scene,
		call:  func(st *tower.State) error { return CanInstall(st, smokedUpdates, "toweros-20261012.1") },
		reads: "host",
		why:   "staging an image on the stick reads only the booted version"},
	{name: "CanCreate", scene: scene,
		call:  func(st *tower.State) error { return CanCreate(st, "ui-test") },
		reads: "vms datasets",
		why:   "a new, shut-off VM in its own nvme/vms/<name>, where no share may be; no other VM, memory, mount or pool counts"},
	{name: "CanKeepUUID", scene: uuidPinned,
		call:  func(st *tower.State) error { return CanKeepUUID(st, "0e6bd1b1-5a7c-4f27-9a3c-6c0e9d1f2a10") },
		reads: "vms other",
		why:   "only the UUIDs of the defined VMs count, each read from its definition; no dataset, memory, mount, share or pool"},
	{name: "CanRestoreDisk", scene: sceneWithCopies,
		call: func(st *tower.State) error {
			_, err := CanRestoreDisk(st, "hdd/backups/vms/gw/disk0", "gw")
			return err
		},
		reads: "vms datasets",
		why:   "a new VM's name and dataset, the copy and its snapshots, and nvme's room are all read from the VMs and the datasets; no VM's own state, memory, mount, share or pool counts"},
	{name: "CanCreateOnDisk", scene: sceneWithRestored,
		call:  func(st *tower.State) error { return CanCreateOnDisk(st, "gw") },
		reads: "vms datasets other",
		why:   "the disk and the VM's tree are datasets, and whether a VM uses it is in each VM's definition; no memory, mount, share or pool counts"},
	{name: "CanCopy", vm: "Desktop 11", scene: scene,
		call:  func(st *tower.State) error { return CanCopy(st, "Desktop 11", "win-next") },
		reads: "vms datasets self",
		why:   "as CanCreate, and the source's disk resolves by mountpoint property or zvol path, not the mounts"},
	{name: "CanEdit", vm: "Desktop 11", scene: scene,
		call:  func(st *tower.State) error { return CanEdit(st, "Desktop 11", protectedVMs) },
		reads: "datasets self",
		why:   "a failed virsh list keeps no VMs (no VM named); the definition is the VM's own, so no other VM, memory, mount, share or pool counts"},
	{name: "CanDefine", vm: "Desktop 11", scene: uuidPinned,
		call: func(st *tower.State) error {
			return CanDefine(st, "Desktop 11", protectedVMs, tower.VM{Name: "Desktop 11", UUID: winUUID, NVRAM: tower.NVRAMPath("Desktop 11"),
				MemoryKiB: 1 << 20, Disks: []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vms/Desktop 11/vdisk1.img"}}})
		},
		reads: "datasets self",
		why:   "as CanEdit, and the new disks resolve by mountpoint property or zvol path, not the mounts"},
	{name: "CanDefine with a folder and a kernel", vm: "Desktop 11", scene: pinnedData,
		call: func(st *tower.State) error {
			vm := foldersAndBoot
			vm.Name, vm.UUID, vm.NVRAM, vm.MemoryKiB = "Desktop 11", winUUID, tower.NVRAMPath("Desktop 11"), 1<<20
			vm.Disks = []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vms/Desktop 11/vdisk1.img"}}
			return CanDefine(st, "Desktop 11", protectedVMs, vm)
		},
		reads: "datasets self",
		why:   "as CanDefine, and the folder and the boot files resolve by mountpoint property, not the mounts"},
	{name: "CanHostPaths", scene: sceneWith(scene, withData),
		call:  func(st *tower.State) error { return CanHostPaths(st, foldersAndBoot) },
		reads: "datasets",
		why:   "a path is placed by the datasets' mountpoint properties and zvol names, not the mounts; the VM is the definition's, not one read; no share, memory or pool counts"},
	{name: "CanDelete", vm: "Desktop 11", scene: scene,
		call:  func(st *tower.State) error { return CanDelete(st, "Desktop 11", protectedVMs) },
		reads: "vms datasets self other",
		why:   "everything goes under its own nvme/vms/<name>, where no share may be; owners resolve without the mounts; no memory or pool counts"},
	{name: "CanDatasetCreate", scene: sceneWithFolders,
		call:  func(st *tower.State) error { _, err := CanDatasetCreate(st, "hdd/tank", "Other"); return err },
		reads: "datasets mounts shares",
		why:   "a new filesystem outside the VMs' tree: no VM, memory or pool counts"},
	{name: "CanDatasetDelete", scene: sceneWithFolders,
		call:  func(st *tower.State) error { return CanDatasetDelete(st, "nvme/data/sub") },
		reads: "datasets vms other shares",
		why:   "owners resolve by mountpoint property or zvol path and shares by their holder, not the mounts; no memory or pool counts"},
	{name: "CanDatasetDelete beside a folder share", scene: sharingTank,
		call:  func(st *tower.State) error { return CanDatasetDelete(st, "nvme/data/sub") },
		reads: "datasets vms other shares",
		why:   "as CanDatasetDelete: a folder is placed by mountpoint property, not the mounts"},
	{name: "CanDatasetMerge", scene: mergeable,
		call:  func(st *tower.State) error { _, err := CanDatasetMerge(st, "nvme/data/sub"); return err },
		reads: "datasets vms other shares",
		why:   "as CanDatasetDelete, and the placement reads zfs's mounted and mountpoint properties, not /proc/mounts"},
	{name: "CanSetSambaPassword", scene: sceneWithFolders,
		call:  func(st *tower.State) error { return CanSetSambaPassword(st, "anne") },
		reads: "shares",
		why:   "a password is per account, and the accounts come from the shares probe alone"},
	{name: "CanRemoveSambaUser", scene: sceneWithFolders,
		call:  func(st *tower.State) error { return CanRemoveSambaUser(st, "anne") },
		reads: "shares",
		why:   "the passdb, towerOS's users and the records naming the user all come from the shares section"},
	{name: "CanShareNew", scene: sceneWithFolders,
		call: func(st *tower.State) error {
			return CanShareNew(st, "New", "/mnt/hdd/tank/New", "name=New path=New smb=guest-rw nfs=ro clients=192.0.2.0/24")
		},
		reads: "datasets mounts shares",
		why:   "the VMs' tree is refused by path, so no VM counts; no memory or pool either"},
	{name: "CanShareEdit", scene: sceneWithFolders,
		call: func(st *tower.State) error {
			return CanShareEdit(st, "docs", "name=Docs path=Docs smb=guest-rw")
		},
		reads: "datasets mounts shares",
		why:   "as CanShareNew"},
	{name: "CanUnshareFolder", scene: sceneWithFolders,
		call:  func(st *tower.State) error { return CanUnshareFolder(st, "Docs") },
		reads: "datasets mounts shares",
		why:   "as CanShareNew"},
	{name: "CanRepairShares smb", scene: sceneWithFolders,
		call:  func(st *tower.State) error { return CanRepairShares(st, "smb") },
		reads: "datasets mounts shares",
		why:   "the render reads only the records, where their folders are mounted and the files on Tower; no VM, memory or pool counts"},
	{name: "CanRepairShares nfs", scene: sceneWithFolders,
		call:  func(st *tower.State) error { return CanRepairShares(st, "nfs") },
		reads: "datasets mounts shares",
		why:   "as CanRepairShares smb"},
}

// TestRulesFailClosed checks partial's promise for every rule: it never passes on data Gather
// could not read. Each row passes with everything read; with one section's error set, and its
// data left in place so that only the error tells, the row must refuse if it reads that section
// and pass otherwise, which keeps each row's whitelist exact.
func TestRulesFailClosed(t *testing.T) {
	for _, c := range failClosedRows {
		reads := strings.Fields(c.reads)
		for _, s := range reads {
			if !slices.Contains(readSections, s) {
				t.Fatalf("%s: unknown section %q", c.name, s)
			}
		}
		for s := range c.open {
			if !slices.Contains(readSections, s) || slices.Contains(reads, s) {
				t.Fatalf("%s: open section %q is unknown or also read", c.name, s)
			}
		}
		if err := c.call(c.scene()); err != nil {
			t.Fatalf("%s: refused with everything read: %v", c.name, err)
		}
		for _, s := range readSections {
			if s == "self" && c.vm == "" {
				continue
			}
			t.Run(c.name+"/"+s, func(t *testing.T) {
				if why, ok := c.open[s]; ok {
					t.Skip("known fail-open: " + why)
				}
				st := c.scene()
				st.Errors = map[string]string{c.key(s): "boom"}
				err := c.call(st)
				var r *Refusal
				if slices.Contains(reads, s) {
					if !errors.As(err, &r) {
						t.Fatalf("passed with %q unread: %v", c.key(s), err)
					}
				} else if err != nil {
					t.Fatalf("refused with %q unread, but the row says it may pass (%s): %v", c.key(s), c.why, err)
				}
			})
		}
	}
}

// unreadSections are the parts of the state a read can skip (State.Unread), each with the
// readSections it leaves unread: a VM's own key and another's are read with the VMs, or not at all.
var unreadSections = []struct {
	bit      tower.Sections
	sections []string
}{
	{tower.SecHost, []string{"host"}},
	{tower.SecPools, []string{"pools"}},
	{tower.SecDatasets, []string{"datasets"}},
	{tower.SecMounts, []string{"mounts"}},
	{tower.SecShares, []string{"shares"}},
	{tower.SecVMs, []string{"vms", "self", "other"}},
}

// TestRulesFailClosedOnUnread is TestRulesFailClosed for a read that skipped a section: with one
// left unread, and the data left in place so that only State.Unread tells, a row must refuse if
// it reads that section and pass otherwise. A rule never passes on a section nobody asked for.
func TestRulesFailClosedOnUnread(t *testing.T) {
	for _, c := range failClosedRows {
		reads := strings.Fields(c.reads)
		for _, u := range unreadSections {
			t.Run(c.name+"/unread "+u.sections[0], func(t *testing.T) {
				for _, s := range u.sections {
					if why, ok := c.open[s]; ok {
						t.Skip("known fail-open: " + why)
					}
				}
				st := c.scene()
				st.Unread = u.bit
				err := c.call(st)
				var r *Refusal
				if slices.ContainsFunc(u.sections, func(s string) bool { return slices.Contains(reads, s) }) {
					if !errors.As(err, &r) {
						t.Fatalf("passed with the %s unread: %v", u.sections[0], err)
					}
				} else if err != nil {
					t.Fatalf("refused with the %s unread, but the row says it may pass (%s): %v", u.sections[0], c.why, err)
				}
			})
		}
	}
}

// An unread section is refused as such, not as one that failed, and the relock sweep's list of
// loaded disks is refused the same way without the VMs.
func TestUnreadSectionRefusal(t *testing.T) {
	st := scene()
	st.Unread = tower.SecVMs
	refused(t, CanStart(st, "small"), "Tower's vms were not read")
	refused(t, CanPower(st), "Tower's vms were not read")
	if _, err := LoadedDisks(st); err == nil || !strings.Contains(err.Error(), "Tower's vms were not read") {
		t.Fatalf("LoadedDisks without the VMs: %v", err)
	}
	st = sceneWithFolders()
	st.Unread = tower.SecMounts
	refused(t, CanUnshareFolder(st, "Docs"), "Tower's mounts were not read")
}

// TestEveryRuleIsInTheMatrix: each exported Can* in this package has a row above, so a new rule
// cannot skip the matrix.
func TestEveryRuleIsInTheMatrix(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || !fd.Name.IsExported() || !strings.HasPrefix(fd.Name.Name, "Can") {
				continue
			}
			n++
			if !slices.ContainsFunc(failClosedRows, func(c failClosed) bool { return strings.Fields(c.name)[0] == fd.Name.Name }) {
				t.Errorf("%s (%s) has no row in failClosedRows", fd.Name.Name, f)
			}
		}
	}
	if n == 0 {
		t.Fatal("no Can* rule found")
	}
}
