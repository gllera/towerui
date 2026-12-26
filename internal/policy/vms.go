package policy

import (
	"slices"
	"strings"

	"github.com/gllera/towerui/internal/tower"
)

// IsProtectedVM: a VM the config says is never deleted or redefined from the UI (gateway by default).
func IsProtectedVM(name string, protected []string) bool { return slices.Contains(protected, name) }

func refuseProtected(name string) error {
	return refuse("%s is protected in towerui's config ([vms] protected); it cannot be changed or deleted here", name)
}

// CanCreate: a free name for a new VM. The datasets must have been read, or an existing
// nvme/vms/<name> would be missed and the create script's own refusal is all that stands.
//
// SAFETY: [VM-4] A new VM is towerui's own generic recipe, defined, never started. This checks its
// name is free; the recipe is tower.BlankXML's, and the previewed XML passes tower.CheckDomainXML. (That
// the VM's folder is free or empty is the check of the scripts that make its dataset, tower's freeVMFolder.)
func CanCreate(st *tower.State, name string) error {
	if err := tower.ValidNewVM(name); err != nil {
		return refuse("%v", err)
	}
	if err := partial(st, false, "vms", "datasets"); err != nil {
		return err
	}
	if st.VM(name) != nil {
		return refuse("a VM named %q exists", name)
	}
	ds := tower.VMDataset(name)
	for _, d := range st.Datasets {
		if tower.Within(d.Name, ds) {
			return refuse("dataset %s exists", d.Name)
		}
	}
	return nil
}

// CanKeepUUID: a new VM's XML may carry the UUID the VM had before (on another towerOS, or before
// a rebuild), which its vTPM state under /var/lib/libvirt/swtpm/<uuid> and some guests' licences
// are keyed on, when it is written as libvirt writes one and no VM on Tower has it. libvirt reads a
// UUID without regard to case, so neither does this. Every VM must have been read: one that was
// not may have it.
//
// SAFETY: [VM-4] A new VM keeps a <uuid> only when no VM on Tower has it.
func CanKeepUUID(st *tower.State, uuid string) error {
	if !tower.UUIDRe.MatchString(strings.ToLower(uuid)) {
		return refuse("the XML's <uuid> %q is not a UUID written as libvirt writes one (8-4-4-4-12 hex digits)", uuid)
	}
	if err := partial(st, false, "vms"); err != nil {
		return err
	}
	for i := range st.VMs {
		o := &st.VMs[i]
		if _, bad := st.Errors[tower.VMKey(o.Name)]; bad {
			return refuse("%s could not be read, so it may have the UUID %s; try again", o.Name, uuid)
		}
		if strings.EqualFold(o.UUID, uuid) {
			return refuse("%s has the UUID %s already: libvirt would refuse a second VM with it", o.Name, uuid)
		}
	}
	return nil
}

// CanCreateOnDisk: New VM defines name on the disk already at nvme/vms/<name>/disk0 (one Restore
// made) instead of a new one. No VM has the name, the disk is a zvol that no VM uses, by any path,
// and the VM's tree holds nothing besides it, since deleting the VM destroys the whole tree. Every VM
// must have been read, and its paths placed: one that was not may use the disk.
//
// SAFETY: [VM-10] New VM on the disk Restore made: no VM named so, using it or with a path towerui
// cannot place, nothing else in its tree.
func CanCreateOnDisk(st *tower.State, name string) error {
	if err := tower.ValidNewVM(name); err != nil {
		return refuse("%v", err)
	}
	if err := partial(st, false, "vms", "datasets"); err != nil {
		return err
	}
	if st.VM(name) != nil {
		return refuse("a VM named %q exists", name)
	}
	ds, zv := tower.VMDataset(name), tower.VMZvol(name)
	if d := st.Dataset(zv); d == nil || !d.Volume {
		return refuse("there is no disk %s: Restore makes one from a nightly copy", zv)
	}
	for _, d := range st.Datasets {
		if d.Name != ds && d.Name != zv && tower.Within(d.Name, ds) {
			return refuse("%s holds %s besides its disk", ds, d.Name)
		}
	}
	for i := range st.VMs {
		o := &st.VMs[i]
		if _, bad := st.Errors[tower.VMKey(o.Name)]; bad {
			return refuse("%s could not be read, so it may use %s; try again", o.Name, zv)
		}
		if len(st.On(o, zv)) > 0 {
			return refuse("%s uses %s", o.Name, zv)
		}
	}
	if o, p := unplaced(st, false, name); o != nil {
		return refuseUnplaced(o, p, zv)
	}
	return nil
}

// CanRestoreDisk: the nightly copy replica (a zvol under hdd/backups, written by towerOS's
// tower-vm-backup) is restored as nvme/vms/<name>/disk0, the disk of a new VM. The name must be
// free as for New VM (CanCreate); the copy must have a bk- snapshot, the newest of which is the one
// received and is returned; nvme must have room for what that snapshot takes there.
//
// SAFETY: [VM-9] Restore a disk from its nightly copy, under a free name, with room on nvme.
func CanRestoreDisk(st *tower.State, replica, name string) (tower.Snapshot, error) {
	if err := CanCreate(st, name); err != nil {
		return tower.Snapshot{}, err
	}
	d := st.Dataset(replica)
	switch {
	case d == nil:
		return tower.Snapshot{}, refuse("%s does not exist", replica)
	case !UnderBackups(replica):
		return tower.Snapshot{}, refuse("%s is not a nightly copy: only a VM disk under hdd/backups is restored", replica)
	case !d.Volume:
		return tower.Snapshot{}, refuse("%s is not a VM disk (a zvol)", replica)
	}
	snap, ok := tower.NewestBackup(*d)
	if !ok {
		return tower.Snapshot{}, refuse("%s has no nightly copy (a bk- snapshot)", replica)
	}
	// The snapshot's size is what its blocks take on hdd. On a raidz of three disks a 16K block that
	// compressed to 4, 8 or 12K takes a third more, parity and padding counted as zfs counts them (a
	// real copy measured 1.33 times its size), so a copy that seems to fit could fill the pool the
	// running VMs write to. On a mirror this asks for up to a third too much.
	need := snap.Refer + snap.Refer/3
	nv := st.Dataset("nvme")
	switch {
	case nv == nil:
		return tower.Snapshot{}, refuse("the pool nvme is not imported")
	case nv.Avail < need:
		return tower.Snapshot{}, refuse("nvme has %s free; %s is %s and may take %s there", tower.HumanBytes(nv.Avail), snap.Full(), tower.HumanBytes(snap.Refer), tower.HumanBytes(need))
	}
	return snap, nil
}

// SourceDisk is a VM's one disk and the dataset holding it: the zvol nvme/vms/<vm>/disk0 (file
// false) or the filesystem nvme/vms/<vm> for an image under /mnt/nvme/vms/<vm>/ (file true).
func SourceDisk(st *tower.State, src string) (source, ds string, file bool, err error) {
	vm, err := vmOrRefuse(st, src)
	if err != nil {
		return "", "", false, err
	}
	disks := vm.DiskSources()
	if len(disks) != 1 {
		return "", "", false, refuse("%s has %d disks; a copy needs exactly one", src, len(disks))
	}
	source = disks[0]
	ds = st.DiskDataset(source)
	switch {
	case ds == "":
		return "", "", false, refuse("%s's disk %s is not on a known dataset", src, source)
	case UnderBackups(ds):
		return "", "", false, refuseReplica(ds)
	case ds == tower.VMZvol(src) && strings.HasPrefix(source, "/dev/zvol/"):
		return source, ds, false, nil
	case ds == tower.VMDataset(src) && strings.HasPrefix(source, tower.VMDir(src)+"/") && !strings.Contains(strings.TrimPrefix(source, tower.VMDir(src)+"/"), "/"):
		return source, ds, true, nil
	}
	return "", "", false, refuse("%s's disk %s is not nvme/vms/%s/disk0 or an image directly in /mnt/nvme/vms/%s", src, source, src, src)
}

// CanCopy: the new name is free, the source is shut off and fully read, has one disk under its own
// dataset, and if that disk is encrypted its key is loaded (a clone needs the origin's key).
//
// SAFETY: [VM-5] A copy is of a shut-off VM, a zfs clone of a new ui-* snapshot of its disk; an
// encrypted disk must be unlocked to copy.
func CanCopy(st *tower.State, src, name string) error {
	if err := CanCreate(st, name); err != nil {
		return err
	}
	vm, err := vmOrRefuse(st, src)
	if err != nil {
		return err
	}
	if err := partial(st, false, tower.VMKey(src)); err != nil {
		return err
	}
	if vm.Active() {
		return refuse("%s is %s; shut it off before copying", src, vm.State)
	}
	_, ds, _, err := SourceDisk(st, src)
	if err != nil {
		return err
	}
	if d := st.Dataset(ds); d != nil && d.Locked() {
		return refuse("%s's disk is locked; unlock %s first", src, d.EncryptionRoot)
	}
	return nil
}

// CanEdit is CanDefine's state-only part: the VM exists, is shut off, is not protected, and was
// read cleanly. The editor page uses it to decide whether to offer Save at all.
//
// SAFETY: [VM-6, VM-8] The XML editor redefines only a shut-off VM; [vms] protected names VMs that
// are never redefined from the UI.
func CanEdit(st *tower.State, name string, protected []string) error {
	cur, err := vmOrRefuse(st, name)
	if err != nil {
		return err
	}
	if IsProtectedVM(name, protected) {
		return refuseProtected(name)
	}
	if err := partial(st, false, tower.VMKey(name), "datasets"); err != nil {
		return err
	}
	if cur.Active() {
		return refuse("%s is %s; shut it off before editing its definition", name, cur.State)
	}
	return nil
}

// CanDefine: redefine a shut-off, unprotected VM from an XML that names it, keeps its UUID and its
// own NVRAM file, and has every disk on a known dataset, none on the replica (a disk on no known
// dataset, such as /dev/zd32 or a /dev/disk/by-id alias, could be the replica under another
// name), and every other path it opens placed (CanHostPaths). vm is the parsed (and
// invariant-checked) new definition; the editor checks libvirt's reading of it again once defined.
//
// SAFETY: [VM-6, VM-6.4, VM-6.5] The XML editor: the name must stay, every disk is on a dataset
// towerui knows, none on the replica, and the CD-ROM rule (CanHostPaths). (The allowlist, console,
// disk-shape, read-alike and QEMU-namespace rules are tower.CheckDomainXML's; that the UUID stays
// and the NVRAM file is the VM's own is this function's own, which docs/SAFETY.md does not spell out;
// the check of libvirt's reading is the handler's.)
func CanDefine(st *tower.State, name string, protected []string, vm tower.VM) error {
	if err := CanEdit(st, name, protected); err != nil {
		return err
	}
	cur := st.VM(name)
	if vm.Name != name {
		return refuse("the XML names %q, not %q", vm.Name, name)
	}
	// libvirt looks a definition up by UUID first: pinning it is what keeps an edit of this VM
	// from redefining another. vm's UUID and name are the ones libvirt reads, since
	// tower.CheckDomainXML refuses a second <name> or <uuid> and one in a namespace.
	if cur.UUID == "" || vm.UUID != cur.UUID {
		return refuse("the XML's <uuid> must stay %s", cur.UUID)
	}
	if want := tower.NVRAMPath(name); vm.NVRAM != want {
		return refuse("the XML's <nvram> must be %s", want)
	}
	for _, src := range vm.DiskSources() {
		switch ds := st.DiskDataset(src); {
		case ds == "":
			return refuse("the XML's disk %s is not on a known dataset", src)
		case UnderBackups(ds):
			return refuseReplica(ds)
		}
	}
	return CanHostPaths(st, vm)
}

// CanHostPaths places what a definition towerui writes opens on Tower beyond its disks (vm, parsed
// and checked by tower.CheckDomainXML): a CD-ROM's ISO is a file on a dataset towerui knows (the
// replica's, read-only, included), never a /dev path; each filesystem's source is on a dataset
// towerui knows, and
// neither that dataset nor one mounted inside a folder it shares is in the replica, towerOS's own
// state or the VMs' tree, since virtiofsd shares the folder as root (a share of / or of towerOS's
// state would hand the VM Tower itself); the kernel, initrd and dtb are not on the replica, and one
// under /mnt, /dev, /proc or /sys, or relative, is on a dataset towerui knows (tower.State.Place),
// which one under /proc or /sys never is. It places no disk: CanDefine places those, and a new
// VM's zvol does not exist yet. The editor runs it within CanDefine, New VM and Copy on their
// previewed XML.
//
// SAFETY: [VM-6.5, VM-4, VM-5] a CD-ROM is an ISO file on a dataset towerui knows, never a /dev
// path; New VM and Copy's XML passes the same checks. (The filesystem and boot-file placement is
// this function's own: tower.CheckDomainXML accepts neither in a definition towerui writes, and the
// dataset rules place those of a VM defined by hand.)
func CanHostPaths(st *tower.State, vm tower.VM) error {
	if err := partial(st, false, "datasets"); err != nil {
		return err
	}
	for _, d := range vm.Disks {
		switch {
		case d.Device != "cdrom" || d.Source == "":
		case tower.Within(d.Source, "/dev"):
			return refuse("the XML's cdrom %s is a device: a CD-ROM is an ISO file on a dataset towerui knows", d.Source)
		case st.DiskDataset(d.Source) == "":
			return refuse("the XML's cdrom %s is not on a known dataset", d.Source)
		}
	}
	for _, p := range vm.HostPaths() {
		if p.Kind == "disk" {
			continue
		}
		on, ok := st.Place(p)
		if !ok {
			return refuse("the XML's %s is not on a known dataset", p)
		}
		for i, ds := range on {
			where := "is on " + ds
			if i > 0 {
				where = "reaches " + ds + ", mounted inside it"
			}
			switch {
			case UnderBackups(ds):
				return refuse("the XML's %s %s, which is under hdd/backups (the replica): read-only here", p, where)
			case p.Kind != "filesystem":
			case UnderSys(ds):
				return refuse("the XML's %s %s, which is towerOS's own state: a VM shares no folder of it", p, where)
			case UnderVMs(ds):
				return refuse("the XML's %s %s, which is in the VMs' tree: a VM shares no folder of it", p, where)
			}
		}
	}
	return nil
}

// isDisk is true for a disk's path, as tower.VM.HostPaths lists it.
func isDisk(p tower.HostPath) bool { return p.Kind == "disk" }

// CanDelete: a shut-off, unprotected VM whose disks all live in its own nvme/vms/<name>, which no
// other VM uses (a disk, a CD-ROM's ISO, a shared folder or a boot file there), nor may use: another VM with a
// path towerui cannot place (a /dev/zd32 could be the very zvol) stops it. Everything under that
// dataset goes, protected snapshots included, and the VM's directory, so a dataset from elsewhere that
// is mounted in there, or would be by its mountpoint property, stops it too.
//
// SAFETY: [VM-7, VM-8] Delete needs the VM shut off, every disk in its own tree (nvme/vms/<name>),
// no other VM using that tree, none with a disk or path towerui cannot place and no other dataset
// mounted in the VM's directory or in its own datasets, and removes the definition, NVRAM, TPM state
// and everything under nvme/vms/<name>; [vms] protected names VMs that are never deleted from the UI. (The typed name and
// that no snapshot under nvme/vms/<name> is held are the handler's, the re-check on Tower that the VM
// is shut off and nothing else is mounted there is tower.ArgvDeleteTail's script; that its <nvram>
// and any <varstore> are its own is this function's own, which docs/SAFETY.md does not spell out.)
func CanDelete(st *tower.State, name string, protected []string) error {
	vm, err := vmOrRefuse(st, name)
	if err != nil {
		return err
	}
	if IsProtectedVM(name, protected) {
		return refuseProtected(name)
	}
	if err := partial(st, true, "vms", "datasets", "mounts"); err != nil {
		return err
	}
	if vm.Active() {
		return refuse("%s is %s; shut it off before deleting it", name, vm.State)
	}
	home, dir := tower.VMDataset(name), tower.VMDir(name)
	goes := []string{dir} // and where its own datasets are mounted, if elsewhere: zfs destroys none with another mounted in it
	for _, d := range st.Datasets {
		if tower.Within(d.Name, home) && d.MountedOn != "" {
			goes = append(goes, d.MountedOn)
		}
	}
	for _, d := range st.Datasets {
		if tower.Within(d.Name, home) {
			continue
		}
		for _, p := range []string{d.MountedOn, d.Mountpoint} { // one not mounted now may be by then
			if i := slices.IndexFunc(goes, func(g string) bool { return tower.Within(p, g) }); i >= 0 {
				return refuse("%s mounts at %s, in %s, which goes with %s; give it another mountpoint first", d.Name, p, goes[i], name)
			}
		}
	}
	// undefine --nvram removes the file <nvram> names: it must be this VM's own
	if vm.NVRAM != "" && vm.NVRAM != tower.NVRAMPath(name) {
		return refuse("%s's <nvram> is %s, not its own; fix it in the XML editor first", name, vm.NVRAM)
	}
	// and a <varstore>'s, which the XML editor does not accept
	if vm.Varstore != "" && vm.Varstore != tower.NVRAMPath(name) {
		return refuse("%s's <varstore> is %s, not its own (%s): undefine --nvram would delete it; change it by hand on Tower (virsh edit)",
			name, vm.Varstore, tower.NVRAMPath(name))
	}
	for _, src := range vm.DiskSources() {
		if !tower.Within(st.DiskDataset(src), home) {
			return refuse("%s's disk %s is outside %s; remove it in the XML editor first", name, src, home)
		}
	}
	for _, o := range st.DatasetOwners(home) {
		if o == name {
			continue
		}
		uses := st.Uses(st.VM(o), home)
		if slices.ContainsFunc(uses, isDisk) {
			return refuse("%s also has a disk under %s", o, home)
		}
		return refuse("%s's %s uses %s; remove it in the XML editor first", o, uses[0], home)
	}
	// with no dataset at home, its directory is a plain one on the dataset above, and goes all the same
	for _, o := range st.VMs {
		if o.Name == name {
			continue
		}
		for _, p := range o.HostPaths() {
			if tower.Within(p.Path, dir) {
				return refuse("%s's %s is in %s, which goes with %s; move it elsewhere first", o.Name, p, dir, name)
			}
		}
		for _, d := range o.Disks { // HostPaths leaves the CD-ROMs out
			if d.Device != "cdrom" || d.Source == "" {
				continue
			}
			for _, in := range []struct{ at, tree string }{{d.Source, dir}, {st.DiskDataset(d.Source), home}} {
				if tower.Within(in.at, in.tree) {
					return refuse("%s's CD-ROM %s is in %s, which goes with %s; take it out in the XML editor, or move it elsewhere first", o.Name, d.Source, in.tree, name)
				}
			}
		}
	}
	if o, p := unplaced(st, false, name); o != nil {
		return refuseUnplaced(o, p, home)
	}
	return nil
}
