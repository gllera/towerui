// Package policy holds towerui's safety rules as pure functions over a fresh tower.State.
// Tower does not enforce them; every towerui mutation must pass its rule first.
package policy

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gllera/towerui/internal/tower"
)

// Refusal is a rule saying no; its message is shown to the user as is.
type Refusal struct{ Msg string }

func (r *Refusal) Error() string { return r.Msg }

func refuse(format string, a ...any) error { return &Refusal{Msg: fmt.Sprintf(format, a...)} }

const startSlack = 512 << 20 // bytes kept free above a starting VM's memory

var protectedSnaps = []string{"p0", "pre", "cutover", "cutover-prev"}

// pciSlot is a PCI address without its function, "0000:01:00.1" → "0000:01:00": one card's
// functions (a GPU and its audio) share an IOMMU group, which VFIO gives to one VM at a time.
func pciSlot(addr string) string {
	if i := strings.LastIndexByte(addr, '.'); i >= 0 {
		return addr[:i]
	}
	return addr
}

// sharedDevice says which of other's passthrough devices vm cannot have while other holds it: one
// vm passes through too, else another function of the same card as one of vm's; "" when none.
func sharedDevice(vm, other *tower.VM) string {
	for _, o := range other.Hostdevs {
		if slices.Contains(vm.Hostdevs, o) {
			return fmt.Sprintf("%s, which %s passes through too", o, vm.Name)
		}
	}
	for _, o := range other.Hostdevs {
		if i := slices.IndexFunc(vm.Hostdevs, func(h string) bool { return pciSlot(h) == pciSlot(o) }); i >= 0 {
			return fmt.Sprintf("%s, on the same card as %s's %s", o, vm.Name, vm.Hostdevs[i])
		}
	}
	return ""
}

// deviceRival names the first VM other than vm that matches pred and shares a passthrough device
// with it, with that device (sharedDevice); "" when none does. A VM that could not be read may
// hold any device whatever it seems to be (a failed dominfo leaves it "unknown" and not
// autostarting, a failed dumpxml leaves it without hostdevs), so it is a refusal of its own.
func deviceRival(st *tower.State, vm *tower.VM, pred func(*tower.VM) bool) (name, dev string, err error) {
	for i := range st.VMs {
		o := &st.VMs[i]
		if o.Name == vm.Name {
			continue
		}
		if _, bad := st.Errors[tower.VMKey(o.Name)]; bad {
			return "", "", refuse("%s could not be read, so it may hold a device %s passes through; try again", o.Name, vm.Name)
		}
		if d := sharedDevice(vm, o); d != "" && pred(o) {
			return o.Name, d, nil
		}
	}
	return "", "", nil
}

// partial refuses when any of the named State.Errors sections (or a VM's own key, if anyVM) was not
// read at all, or is set: a rule must never pass on data Gather was not asked for or could not
// read. An unread section is unknown, not empty.
func partial(st *tower.State, anyVM bool, sections ...string) error {
	for _, k := range sections {
		if !st.HasRead(k) {
			return refuse("Tower's %s were not read", tower.KeySection(k))
		}
		if _, bad := st.Errors[k]; bad {
			return refuse("Tower's %s could not be read completely (%s); try again", k, st.Errors[k])
		}
	}
	if anyVM {
		if !st.HasRead("vms") {
			return refuse("Tower's vms were not read")
		}
		for k, v := range st.Errors {
			if tower.IsVMKey(k) {
				return refuse("%s could not be read completely (%s); try again", k, v)
			}
		}
	}
	return nil
}

// refuseReplica is the one refusal for anything under hdd/backups.
func refuseReplica(ds string) error {
	return refuse("%s is under hdd/backups (the replica): read-only here", ds)
}

// refuseSys is the one refusal for a dataset made or deleted under nvme/sys: towerOS mounts those
// itself (legacy) as libvirt's, the logs', Samba's and NFS's state, the VMs' vTPMs included.
func refuseSys(st *tower.State, ds string) error {
	if d := st.Dataset(ds); d != nil && d.MountedOn != "" {
		return refuse("%s is towerOS's own state, mounted at %s", ds, d.MountedOn)
	}
	return refuse("%s is towerOS's own state", ds)
}

// vmOrRefuse is the VM an action is for. Every rule on one VM's action starts here. A virsh list
// that failed leaves no VMs, which says nothing about name: the refusal is then the list's.
//
// SAFETY: [VM-11] No action on a VM whose name virsh would take for the ID or the UUID of another.
func vmOrRefuse(st *tower.State, name string) (*tower.VM, error) {
	vm := st.VM(name)
	if vm == nil {
		if err := partial(st, false, "vms"); err != nil {
			return nil, err
		}
		return nil, refuse("no VM named %q", name)
	}
	if err := tower.VirshName(name, vm.UUID); err != nil {
		return nil, refuse("%v", err)
	}
	return vm, nil
}

// SAFETY: [VM-1] A PCI device passed through (a hostdev) runs in one VM at a time: a VM is not
// started while another VM that is not shut off passes through the same device or another function
// of the same card, nor, if it passes through any, while another VM could not be read (that one may
// hold it); a VM starts only if MemAvailable + (ARC − c_min) ≥ its memory + 0.5 GiB. A VM whose
// disk is locked is not started.
func CanStart(st *tower.State, name string) error {
	vm, err := vmOrRefuse(st, name)
	if err != nil {
		return err
	}
	if vm.Active() {
		return refuse("%s is %s, not shut off", name, vm.State)
	}
	if err := partial(st, false, "host", "vms", "datasets", tower.VMKey(name)); err != nil {
		return err
	}
	if locked := st.LockedDisks(vm); len(locked) > 0 {
		return refuse("%s's disk is locked; unlock %s first", name, strings.Join(locked, ", "))
	}
	if len(vm.Hostdevs) > 0 {
		// Anything not shut off may hold its hostdevs (paused, crashed, pmsuspended, unknown ...).
		o, dev, err := deviceRival(st, vm, (*tower.VM).Active)
		if err != nil {
			return err
		}
		if o != "" {
			return refuse("%s holds %s; shut it down first", o, dev)
		}
	}
	need := vm.MemoryKiB*1024 + startSlack
	if have := st.Host.Headroom(); have < need {
		return refuse("not enough memory: %s free (MemAvailable + ARC above its floor), %s needs %s",
			tower.HumanBytes(have), name, tower.HumanBytes(need))
	}
	return nil
}

// CanAutostart: switching autostart off is always fine (reversible, protected VMs included).
// Switching it on is about boot, when no key is loaded and every autostarting VM starts at once:
// a VM on an encrypted disk would fail, and two VMs passing through one device would fight over it.
//
// SAFETY: [VM-2] Autostart can be switched on only for a VM whose disk is not encrypted (the key is
// never loaded at boot) and which opens nothing on hdd, on an encrypted dataset or on no dataset
// towerui knows, where it cannot tell whether that is there when Tower starts its VMs
// (notThereAtBoot), and, for a VM that passes through a PCI device, only while no other VM that
// passes through the same device (or another function of its card) autostarts and every other VM
// could be read (one that could not may autostart with it).
func CanAutostart(st *tower.State, name string, on bool) error {
	vm, err := vmOrRefuse(st, name)
	if err != nil {
		return err
	}
	if err := partial(st, false, "vms", "datasets", tower.VMKey(name)); err != nil {
		return err
	}
	if !on {
		return nil
	}
	if len(vm.Hostdevs) > 0 {
		o, dev, err := deviceRival(st, vm, func(v *tower.VM) bool { return v.Autostart })
		if err != nil {
			return err
		}
		if o != "" {
			return refuse("%s already autostarts with %s; one at a time", o, dev)
		}
	}
	if len(st.EncryptedDisks(vm)) > 0 {
		return refuse("%s's disk is encrypted and its key is never loaded at boot, so autostart would fail", name)
	}
	return notThereAtBoot(st, vm)
}

// notThereAtBoot refuses a VM that opens something libvirt cannot find when it starts the VMs of a
// boot: a file, CD-ROMs included, or a shared folder on the pool hdd, which towerOS imports in the
// background once libvirtd is up, or on an encrypted dataset, whose key no boot loads. A path
// towerui cannot place (tower.State.Place) it refuses too, since it cannot tell whether that is
// there: a /dev/zdN may be an encrypted zvol, a file may be on Tower's root, which is in memory and
// new at every boot, and a whole disk, Tower's CD drive or a network image may well be there. Only
// /var/lib/libvirt is known to be, which towerOS mounts from nvme before libvirtd. An empty drive
// opens nothing. A disk on an encrypted dataset is the caller's to refuse, in its own words.
func notThereAtBoot(st *tower.State, vm *tower.VM) error {
	paths := vm.HostPaths()
	for _, d := range vm.Disks {
		if d.Device == "cdrom" && !d.Empty {
			paths = append(paths, tower.HostPath{Kind: "CD-ROM", Target: d.Target, Path: d.Source})
		}
	}
	for _, p := range paths {
		on, ok := st.Place(p)
		if !ok && !tower.Within(p.Path, "/var/lib/libvirt") {
			return refuse("%s's %s is not on a known dataset, so towerui cannot tell whether it is there when Tower starts its VMs", vm.Name, p)
		}
		for _, ds := range on {
			if tower.Within(ds, "hdd") {
				return refuse("%s's %s is on hdd, which Tower imports only after it has started its VMs, so it would not start at boot", vm.Name, p)
			}
			if d := st.Dataset(ds); d != nil && d.EncryptionRoot != "" {
				return refuse("%s's %s is on %s, which is encrypted and locked at boot, so it would not start then", vm.Name, p, ds)
			}
		}
	}
	return nil
}

// CanUnlock: only an encryption root takes a key, and only while it is not loaded. A filesystem,
// which the unlock mounts, waits for every dataset above it to be unlocked: below a locked one, zfs
// would make its mount point in the plain directory the locked one mounts over once it is
// unlocked, hiding it there while writes to that path land in the parent. A dataset above that is
// only not mounted (canmount=off, as nvme/vms) is no reason to wait. The one to unlock first is
// the encryption root of the nearest locked dataset above.
//
// SAFETY: [DS-1] Unlock only for an encryption root whose key is not loaded, and, for a
// filesystem, only while no dataset above it is locked. (Loading the key, mounting a filesystem
// with those below it, and the passphrase on stdin are tower.Unlock's.)
func CanUnlock(st *tower.State, ds string) error {
	if err := partial(st, false, "datasets"); err != nil {
		return err
	}
	d, err := encryptionRoot(st, ds)
	if err != nil {
		return err
	}
	if !d.Locked() {
		return refuse("%s is already unlocked", ds)
	}
	if d.Volume {
		return nil
	}
	for p := ds; strings.Contains(p, "/"); {
		p = p[:strings.LastIndex(p, "/")]
		if a := st.Dataset(p); a != nil && a.Locked() {
			return refuse("%s is below %s, which is locked; unlock %s first", ds, p, a.EncryptionRoot)
		}
	}
	return nil
}

// CanUnlockStart decides on unlocking ds and starting name in one go: before the key is loaded, so
// that a start that would be refused leaves the disk locked.
//
// SAFETY: [DS-1, VM-1] The unlock's rules, then the start's on the state as the unlock leaves it. ds
// must be a locked one that name's disk is on.
func CanUnlockStart(st *tower.State, ds, name string) error {
	vm, err := vmOrRefuse(st, name)
	if err != nil {
		return err
	}
	if err := CanUnlock(st, ds); err != nil {
		return err
	}
	if !slices.Contains(st.LockedDisks(vm), ds) {
		return refuse("%s has no disk on %s", name, ds)
	}
	return CanStart(st.Unlocked(ds), name)
}

// encryptionRoot is the dataset if it is a loaded or unloaded encryption root, else a refusal.
func encryptionRoot(st *tower.State, ds string) (*tower.Dataset, error) {
	d, err := datasetOrRefuse(st, ds)
	if err != nil {
		return nil, err
	}
	switch {
	case d.KeyStatus == "":
		return nil, refuse("%s is not encrypted", ds)
	case d.EncryptionRoot != ds:
		return nil, refuse("%s takes its key from %s; lock or unlock that one", ds, d.EncryptionRoot)
	}
	return d, nil
}

// CanLock: lock a loaded encryption root, only while no VM that uses it (a disk, a shared folder or
// a boot file on it, or below it, where its key is inherited) is anything but shut off, nor any VM
// with a path towerui cannot place, which may use it; and, for a filesystem, which the lock unmounts
// with every filesystem below it (tower.Lock), while no towerui share is on it (shareOn): the share
// would be cut. zfs refuses while the zvol, or a file on the filesystem, is open anyway; the rule is
// here for a clear message and so the sweep never tries. A zvol holds no share, so its lock reads
// none.
//
// SAFETY: [DS-2] Lock only while every VM that uses the dataset is shut off, and every
// VM with a disk or path towerui cannot place. The relock sweep's lock passes here too. (The
// unmount, the unload of its key and of the keys below it, and the busy refusal are tower.Lock's.)
// SAFETY: [SH-6] an encrypted filesystem is not locked while a towerui share is on it, on a
// dataset below it or on one keyed on it.
func CanLock(st *tower.State, ds string) error {
	if err := partial(st, true, "datasets", "vms"); err != nil {
		return err
	}
	d, err := encryptionRoot(st, ds)
	if err != nil {
		return err
	}
	if d.Locked() {
		return refuse("%s is already locked", ds)
	}
	for _, o := range st.DatasetOwners(ds) {
		if vm := st.VM(o); vm != nil && vm.Active() {
			return refuse("%s is %s; shut it off before locking %s", o, vm.State, ds)
		}
	}
	if vm, p := unplaced(st, true, ""); vm != nil {
		return refuse("%s is %s and towerui cannot place its %s on a dataset, so it may use %s; shut it off before locking %s", vm.Name, vm.State, p, ds, ds)
	}
	if d.Volume {
		return nil
	}
	if err := partial(st, false, "shares"); err != nil {
		return err
	}
	if share, on := shareOn(st, ds); share != "" {
		return refuse("the share %s is on %s; locking %s would unmount its folder, so unshare it first", share, on, ds)
	}
	return nil
}

// shareOn names a towerui share on the filesystem ds, and the dataset it is on; "" when none is. A
// share is on ds when its record is on ds, on a dataset below it or on one keyed on it (a clone
// elsewhere), or when its folder lies at or below the mountpoint property of such a filesystem,
// the deepest: one mounted over the path to the folder, or ds's tree holding the folder's own
// dataset mounted inside it. Locking ds unmounts the one, cutting the share, and fails busy on the
// other.
func shareOn(st *tower.State, ds string) (share, on string) {
	ofRoot := func(d *tower.Dataset) bool { return d != nil && (tower.Within(d.Name, ds) || d.EncryptionRoot == ds) }
	for _, r := range st.Shares.Records {
		on = ""
		if tower.Within(r.Holder, ds) || ofRoot(st.Dataset(r.Holder)) {
			on = r.Holder
		} else {
			mp := ""
			for i := range st.Datasets {
				if d := &st.Datasets[i]; !d.Volume && ofRoot(d) && under(r.Folder, d.Mountpoint) && len(d.Mountpoint) > len(mp) {
					on, mp = d.Name, d.Mountpoint
				}
			}
		}
		if on == "" {
			continue
		}
		return r.Name(), on
	}
	return "", ""
}

// unplaced is the first VM but except, of those not shut off when active, with a path towerui
// cannot place (tower.State.Unplaced), and that path, nil when there is none: a rule asking which
// VMs use a dataset cannot tell whether it does.
func unplaced(st *tower.State, active bool, except string) (*tower.VM, tower.HostPath) {
	for i := range st.VMs {
		vm := &st.VMs[i]
		if (active && !vm.Active()) || vm.Name == except {
			continue
		}
		if ps := st.Unplaced(vm); len(ps) > 0 {
			return vm, ps[0]
		}
	}
	return nil, tower.HostPath{}
}

// refuseUnplaced is the one refusal for a rule that destroys or rewrites ds while vm has the path p
// towerui cannot place, naming the ways out: the XML editor refuses such a path, and cannot edit a
// protected VM, so it is changed on Tower by hand.
func refuseUnplaced(vm *tower.VM, p tower.HostPath, ds string) error {
	return refuse("towerui cannot place %s's %s on a dataset, so %s may use %s; point it at a path on a dataset towerui knows (a zvol as /dev/zvol/<dataset>), or change it by hand on Tower (virsh edit)", vm.Name, p, vm.Name, ds)
}

// LoadedDisk is an unlocked encryption root that holds at least one VM's disk (HoldsVMDisk).
type LoadedDisk struct {
	Dataset string
	InUse   bool // a VM that uses it (a disk, a shared folder or a boot file on it) is not shut off
}

// HoldsVMDisk reports whether a VM has a disk on ds, below it, or on a dataset that takes its key
// from ds: the encryption roots the relock sweep locks again. A folder a VM shares or a file it
// boots from ds does not count: the sweep relocks VM disks, whose key a Start needed, and a
// folder share's filesystem stays the operator's to lock, from Storage.
func HoldsVMDisk(st *tower.State, ds string) bool {
	for i := range st.VMs {
		if slices.ContainsFunc(st.Uses(&st.VMs[i], ds), isDisk) {
			return true
		}
	}
	return false
}

// LoadedRoot reports whether d is an encryption root whose key is loaded: the only datasets
// LoadedDisks lists, so the only ones the relock sweep may lock again.
func LoadedRoot(d tower.Dataset) bool {
	return d.KeyStatus == "available" && d.EncryptionRoot == d.Name
}

// LoadedDisks lists the VM disks whose key is loaded, for the relock sweep. It refuses when the
// datasets or any VM could not be read: a VM in an unknown state may be using its disk.
func LoadedDisks(st *tower.State) ([]LoadedDisk, error) {
	if err := partial(st, true, "datasets", "vms"); err != nil {
		return nil, err
	}
	var out []LoadedDisk
	for _, d := range st.Datasets {
		if !LoadedRoot(d) || !HoldsVMDisk(st, d.Name) {
			continue
		}
		ld := LoadedDisk{Dataset: d.Name}
		for _, o := range st.DatasetOwners(d.Name) {
			if vm := st.VM(o); vm != nil && vm.Active() {
				ld.InUse = true
			}
		}
		out = append(out, ld)
	}
	return out, nil
}

// SAFETY: no rule of its own. Shut down takes only a running VM; Force off (CanForceOff) takes any
// VM that is not shut off.
func CanShutdown(st *tower.State, name string) error {
	vm, err := vmOrRefuse(st, name)
	if err != nil {
		return err
	}
	if vm.State != "running" {
		return refuse("%s is %s, not running", name, vm.State)
	}
	return nil
}

// CanForceOff: anything but shut off can be forced off (virsh destroy ends any active domain), an
// unread VM included, so a paused, pmsuspended or crashed VM, which blocks Restart and Power off
// and which Shut down does not take, always has a way out (but for one virsh cannot be given the name
// of, VM-11: it could force another off).
//
// SAFETY: [VM-3] Force off (virsh destroy) takes a VM in any state but shut off. (The VM's name
// typed back is the handler's.)
func CanForceOff(st *tower.State, name string) error {
	vm, err := vmOrRefuse(st, name)
	if err != nil {
		return err
	}
	if !vm.Active() {
		return refuse("%s is already shut off", name)
	}
	return nil
}

// CanPowerOff: Tower restarts or powers off through towerOS's own shutdown, which gives each running
// VM an ACPI shutdown and up to 180 s before forcing it off. A VM that starts with Tower (gateway)
// is left to that; one started by hand, in any state but shut off (a paused or pmsuspended guest
// keeps its work in memory), may be in use, so it must be shut off first.
//
// SAFETY: [PWR-3] Restart and Power off are refused while a VM that does not
// autostart is in any state but shut off, and while any VM could not be read. (The typed `tower`
// is the handler's; the refusals while towerui's lock or the stick lock is held, and the lock kept
// until Tower is down, are the power script's: tower.Power.)
func CanPowerOff(st *tower.State) error {
	if err := partial(st, true, "vms"); err != nil {
		return err
	}
	if vm := startedByHand(st, nil); vm != nil {
		if err := tower.VirshName(vm.Name, vm.UUID); err != nil { // its panel does not shut it off
			return refuse("%s is %s and does not start with Tower; %v", vm.Name, vm.State, err)
		}
		return refuse("%s is %s and does not start with Tower; shut it off first", vm.Name, vm.State)
	}
	return nil
}

// startedByHand is the first VM that is not shut off, does not start with Tower and is none of but.
func startedByHand(st *tower.State, but []string) *tower.VM {
	for i := range st.VMs {
		if vm := &st.VMs[i]; vm.Active() && !vm.Autostart && !slices.Contains(but, vm.Name) {
			return vm
		}
	}
	return nil
}

// CanStartOnce: a VM that does not start with Tower may be started by the next boot, once (libvirt's
// one-time mark), and its autostart stays off. What stands in the way of autostart (VM-2) stands
// in its way too: no key is loaded at boot, and a card goes to one VM. A VM that is neither running
// nor shut off is left out: a paused or suspended guest keeps its work in memory, and towerOS's
// shutdown cannot ask it to go down.
//
// SAFETY: [PWR-7, VM-2] Restart starts a VM again after the boot only when it is running or shut
// off, does not start with Tower already, its disk is not encrypted, nothing it opens is on hdd, on
// an encrypted dataset or on no dataset towerui knows, it shares no passthrough device (or card)
// with a VM that starts with Tower, and Tower's libvirt has the one-time mark.
func CanStartOnce(st *tower.State, name string) error {
	vm, err := vmOrRefuse(st, name)
	if err != nil {
		return err
	}
	if err := partial(st, false, "vms", "datasets", tower.VMKey(name)); err != nil {
		return err
	}
	if err := tower.ValidVM(name); err != nil {
		return refuse("%v", err)
	}
	switch {
	case vm.Autostart:
		return refuse("%s starts with Tower already", name)
	case !vm.HasOnce:
		return refuse("Tower's libvirt cannot start a VM just once after a boot (11.2 and later can)")
	case vm.State != "running" && vm.State != "shut off":
		return refuse("%s is %s: only a VM that is running or shut off can be started after the boot", name, vm.State)
	case len(st.EncryptedDisks(vm)) > 0:
		return refuse("%s's disk is encrypted and its key is never loaded at boot", name)
	}
	if len(vm.Hostdevs) > 0 {
		o, dev, err := deviceRival(st, vm, func(v *tower.VM) bool { return v.Autostart })
		if err != nil {
			return err
		}
		if o != "" {
			return refuse("%s starts with Tower and holds %s", o, dev)
		}
	}
	return notThereAtBoot(st, vm)
}

// CanRestart is CanPowerOff for a restart that starts the VMs start names again after the boot: one
// of those started by hand may run now, since saying so is what the tick is for. Libvirt starts
// whatever is marked without looking at the memory or at who holds a card, so all that would start
// at the boot, the VMs that start with Tower included, must go together.
//
// SAFETY: [PWR-3, PWR-7] Restart is refused while a VM that does not autostart, and is not to be
// started again after the boot, is in any state but shut off, and while any VM could not be read;
// the VMs to start again must each be one that may (CanStartOnce), share no passthrough device (or
// card), and fit, with those that start with Tower, its RAM less the ARC's floor and 0.5 GiB.
func CanRestart(st *tower.State, start []string) error {
	if err := partial(st, true, "vms"); err != nil {
		return err
	}
	for _, name := range start {
		if err := CanStartOnce(st, name); err != nil {
			return err
		}
	}
	if vm := startedByHand(st, start); vm != nil {
		why := CanStartOnce(st, vm.Name)
		byUUID := tower.VirshName(vm.Name, vm.UUID)
		switch {
		case byUUID != nil: // its panel does not shut it off
			return refuse("%s is %s and does not start with Tower; %v", vm.Name, vm.State, byUUID)
		case why == nil:
			return refuse("%s is %s and does not start with Tower; tick it to be started again after the boot, or shut it off first", vm.Name, vm.State)
		case vm.State != "running":
			return refuse("%s is %s and does not start with Tower; shut it off first", vm.Name, vm.State)
		}
		return refuse("%s is %s and does not start with Tower; shut it off first (it cannot be started again after the boot: %v)", vm.Name, vm.State, why)
	}
	if len(start) == 0 {
		return nil
	}
	for i, name := range start {
		o, dev, err := deviceRival(st, st.VM(name), func(v *tower.VM) bool { return slices.Contains(start[i+1:], v.Name) })
		if err != nil {
			return err
		}
		if o != "" {
			return refuse("%s holds %s; start only one of them after the boot", o, dev)
		}
	}
	return bootMemory(st, start)
}

// bootMemory refuses when the VMs that start with Tower and those of start do not fit its memory.
func bootMemory(st *tower.State, start []string) error {
	if err := partial(st, false, "host"); err != nil {
		return err
	}
	var names []string
	var need uint64
	for _, vm := range st.VMs {
		if vm.Autostart || slices.Contains(start, vm.Name) {
			names, need = append(names, vm.Name), need+vm.MemoryKiB*1024
		}
	}
	total, kept := st.Host.MemTotalKiB*1024, st.Host.ARCMin+startSlack
	if total < kept || total-kept < need {
		return refuse("not enough memory to start %s with Tower: they need %s and Tower has %s; leave one unticked (shut it off first if it runs)",
			tower.AndList(names), tower.HumanBytes(need), tower.HumanBytes(total-min(total, kept)))
	}
	return nil
}

// SAFETY: no rule of its own. A scrub is for a pool zpool list reports.
func CanScrub(st *tower.State, pool string) error {
	if err := partial(st, false, "pools"); err != nil {
		return err
	}
	if st.Pool(pool) == nil {
		return refuse("no pool named %q", pool)
	}
	return nil
}

// UnderBackups is true for hdd/backups and everything below it: the replica is read-only here.
func UnderBackups(ds string) bool { return tower.Within(ds, "hdd/backups") }

// Destroyable is true for a snapshot towerui may destroy, or let a rollback take with it: one of
// its own (ui-*) that is not protected.
func Destroyable(ds, snap string) bool { return tower.IsUISnapshot(snap) && !IsProtected(ds, snap) }

// IsProtected marks snapshots the migration's rollback and replica depend on.
func IsProtected(ds, snap string) bool {
	return UnderBackups(ds) || slices.Contains(protectedSnaps, snap)
}

// datasetOrRefuse is the dataset ds. As in vmOrRefuse, a zfs list that failed is the refusal.
func datasetOrRefuse(st *tower.State, ds string) (*tower.Dataset, error) {
	if d := st.Dataset(ds); d != nil {
		return d, nil
	}
	if err := partial(st, false, "datasets"); err != nil {
		return nil, err
	}
	return nil, refuse("no dataset %q", ds)
}

// snapOf is the dataset ds and the index of its snapshot snap, refused when either is missing or
// ds is in the replica.
func snapOf(st *tower.State, ds, snap string) (*tower.Dataset, int, error) {
	d, err := datasetOrRefuse(st, ds)
	if err != nil {
		return nil, 0, err
	}
	i := slices.IndexFunc(d.Snapshots, func(s tower.Snapshot) bool { return s.Name == snap })
	if i < 0 {
		return nil, 0, refuse("no snapshot %s@%s", ds, snap)
	}
	if UnderBackups(ds) {
		return nil, 0, refuseReplica(ds)
	}
	return d, i, nil
}

// CanSnapshotCreate: a recursive snapshot of ds also snapshots everything below it, so it must
// not reach the replica either (a ui-* snapshot there breaks the next incremental receive).
//
// SAFETY: [SNAP-1] everything under hdd/backups/ is read-only.
func CanSnapshotCreate(st *tower.State, ds string, recursive bool) error {
	if _, err := datasetOrRefuse(st, ds); err != nil {
		return err
	}
	if UnderBackups(ds) {
		return refuseReplica(ds)
	}
	if recursive {
		if err := partial(st, false, "datasets"); err != nil {
			return err
		}
		for _, d := range st.Datasets {
			if strings.HasPrefix(d.Name, ds+"/") && UnderBackups(d.Name) {
				return refuse("a recursive snapshot of %s would also snapshot %s, under hdd/backups (the replica)", ds, d.Name)
			}
		}
	}
	return nil
}

// SAFETY: [SNAP-1] Only ui-* snapshots can be destroyed; @p0, @pre, @cutover,
// @cutover-prev and everything under hdd/backups/ are read-only.
func CanSnapshotDestroy(st *tower.State, ds, snap, clones string, userrefs int) error {
	if _, _, err := snapOf(st, ds, snap); err != nil {
		return err
	}
	if !Destroyable(ds, snap) {
		return refuse("only ui-* snapshots can be destroyed here; %s@%s is not one", ds, snap)
	}
	if clones != "" {
		return refuse("%s@%s has a clone (%s)", ds, snap, clones)
	}
	if userrefs != 0 {
		return refuse("%s@%s has %d hold(s)", ds, snap, userrefs)
	}
	return nil
}

// RollbackOwner is the one VM whose disk ds is (a dataset under nvme/vms/ that is exactly the
// dataset of one VM's disk), or "". The web views use it to decide whether to offer rollback.
// zfs rollback is not recursive, so the parent of a zvol disk (nvme/vms/<vm>, which keeps the
// frozen pre-zvol image) is not the VM's disk and is never offered.
func RollbackOwner(st *tower.State, ds string) string {
	if !strings.HasPrefix(ds, "nvme/vms/") {
		return ""
	}
	var owners []string
	for _, vm := range st.VMs {
		if slices.ContainsFunc(vm.DiskSources(), func(src string) bool { return st.DiskDataset(src) == ds }) {
			owners = append(owners, vm.Name)
		}
	}
	if len(owners) == 1 {
		return owners[0]
	}
	return ""
}

// CanRollback returns the VM whose dataset ds is. zfs rollback -r destroys every snapshot of ds
// newer than snap (never its children's), so those must all be ui-* snapshots. It rewrites ds under
// every VM with a path on it, so another VM with a lun, a floppy, a shared folder or a boot file on
// it stops the rollback (a copy that only takes its key from ds does not), as does another VM with
// a path towerui cannot place, which may be on it.
//
// SAFETY: [SNAP-2] Rollback only for a shut-off VM's own dataset, only when every
// newer snapshot is a ui-* one, and only while no other VM has a path on the dataset or a disk or
// path towerui cannot place. (The job's re-check on Tower is tower.ArgvRollback's script.)
func CanRollback(st *tower.State, ds, snap string) (string, error) {
	d, i, err := snapOf(st, ds, snap)
	if err != nil {
		return "", err
	}
	// DatasetOwners is only as complete as the VM and dataset reads behind it.
	if err := partial(st, true, "datasets", "vms"); err != nil {
		return "", err
	}
	owner := RollbackOwner(st, ds)
	if owner == "" {
		return "", refuse("%s is not the dataset of exactly one VM (owners: %s)", ds, strings.Join(st.DatasetOwners(ds), ", "))
	}
	vm, err := vmOrRefuse(st, owner)
	if err != nil {
		return "", err
	}
	if vm.Active() {
		return "", refuse("%s is %s; shut it off before rolling back", owner, vm.State)
	}
	// a rollback changes ds itself, not a clone that only takes its key from it
	for i := range st.VMs {
		if o := &st.VMs[i]; o.Name != owner {
			if on := st.On(o, ds); len(on) > 0 {
				return "", refuse("%s's %s uses %s; remove it in the XML editor first", o.Name, on[0], ds)
			}
		}
	}
	if vm, p := unplaced(st, false, owner); vm != nil {
		return "", refuseUnplaced(vm, p, ds)
	}
	var lost []string
	for _, s := range d.Snapshots[i+1:] {
		if !Destroyable(ds, s.Name) {
			lost = append(lost, s.Full())
		}
	}
	if len(lost) > 0 {
		return "", refuse("rolling back would destroy %s", strings.Join(lost, ", "))
	}
	return owner, nil
}

// SAFETY: [PWR-1] tower-update only for a staged version that is not the booted one; tower-update
// itself checks the build (towerOS has no update gate, R175).
func CanInstall(st *tower.State, ups []tower.UpdateEntry, id string) error {
	if err := tower.ValidUpdateID(id); err != nil {
		return refuse("%v", err)
	}
	if err := partial(st, false, "host"); err != nil || st.Host.TowerOSID == "" {
		return refuse("the booted towerOS version is unknown; try again")
	}
	i := slices.IndexFunc(ups, func(u tower.UpdateEntry) bool { return u.ID == id })
	if i < 0 {
		return refuse("%s is not staged in %s", id, tower.UpdatesDir)
	}
	if id == st.Host.TowerOSID {
		return refuse("%s is already booted", id)
	}
	return nil
}

// stickRead refuses while the boot stick was not read, or holds a live switch (tower-config switch)
// that is not kept yet, whose own timer restarts Tower.
func stickRead(stick tower.Stick) error {
	if len(stick.Generations) == 0 {
		return refuse("the versions on the boot stick are unknown; try again")
	}
	if stick.Switch != "" {
		return refuse("a settings switch is not kept yet (tower-config): confirm it, or let its timer restart Tower, first")
	}
	return nil
}

// CanBootOnce decides whether a restart may boot id once in place of the version on trial.
//
// SAFETY: [PWR-8] Only while a version is on trial, running or waiting for the next restart, and
// only the newest proven version, the one towerOS itself falls back to.
func CanBootOnce(stick tower.Stick, id string) error {
	if err := stickRead(stick); err != nil {
		return err
	}
	if stick.Trial() == nil {
		return refuse("no version is on trial, so a plain restart boots a proven one")
	}
	if p := stick.Proven(); p == nil || p.ID != id {
		return refuse("%s is not the version Tower falls back to", id)
	}
	return nil
}

// CanGoBack decides whether tower-config may make base, another towerOS version on the stick, the
// next boot's trial.
//
// SAFETY: [PWR-9] Only a base with a proven version on the stick, not the running version's, only
// while the running version is proven and none is on trial: the version that runs now is then the one that
// Tower falls back to.
func CanGoBack(stick tower.Stick, base string) error {
	if err := stickRead(stick); err != nil {
		return err
	}
	if t := stick.Trial(); t != nil {
		return refuse("%s is on trial; one version is tried at a time", t.ID)
	}
	run := stick.Running()
	switch {
	case run == nil || run.State != tower.GenBlessed:
		return refuse("the running version is not known to be proven")
	case !stick.HasBase(base):
		return refuse("%s is not on the boot stick", base)
	case base == run.Base:
		return refuse("Tower runs %s already", base)
	case !slices.ContainsFunc(stick.Generations, func(g tower.Generation) bool { return g.Base == base && g.State == tower.GenBlessed }):
		return refuse("%s has not passed its checks", base)
	}
	return nil
}
