package policy

import (
	"path"
	"slices"
	"strings"

	"github.com/gllera/towerui/internal/tower"
)

// UnderVMs is true for nvme/vms and everything below it: the VMs' tree, where towerui's VM
// lifecycle owns the names (a VM's home is nvme/vms/<name> and delete removes it whole).
func UnderVMs(ds string) bool { return strings.HasPrefix(ds+"/", tower.VMDataset("")) }

// canParent says why ds cannot take a new child, or nil.
func canParent(st *tower.State, ds string) error {
	d, err := datasetOrRefuse(st, ds)
	if err != nil {
		return err
	}
	switch {
	case d.Volume:
		return refuse("%s is a zvol; it cannot hold a dataset", ds)
	case UnderVMs(ds):
		return refuse("%s is the VMs' tree; new VMs are made from the overview", ds)
	case UnderBackups(ds):
		return refuseReplica(ds)
	case UnderSys(ds):
		return refuseSys(st, ds)
	case d.Locked():
		return refuse("%s is locked; unlock it first", ds)
	}
	return nil
}

// DatasetParents lists, sorted, the datasets a new one may be made under: filesystems with their
// key loaded, outside the VMs' tree, the replica and towerOS's own state (nvme/sys).
func DatasetParents(st *tower.State) []string {
	var out []string
	for _, d := range st.Datasets {
		if canParent(st, d.Name) == nil {
			out = append(out, d.Name)
		}
	}
	slices.Sort(out)
	return out
}

// CanDatasetCreate checks a new filesystem parent/name and returns its full name.
//
// SAFETY: [DS-3] A new dataset is a filesystem under a parent that is itself a filesystem
// with its key loaded, outside nvme/vms, hdd/backups and nvme/sys, never a zvol; it is refused while
// the datasets, the mounts or the shares (the records, the probe, the folders round) could not be
// read completely. (The passphrase, typed twice and 8 characters at least, is the handler's; that
// the path it would mount at is free or an empty folder is the check of tower.ArgvCreateDataset's
// script.)
// SAFETY: [SH-6] a new dataset is refused where a share's folder would serve it (ShareOver), or
// where it would mount over the path to a share's folder (ShareAbove).
func CanDatasetCreate(st *tower.State, parent, name string) (string, error) {
	if err := tower.ValidDataset(parent); err != nil {
		return "", refuse("%v", err)
	}
	if err := tower.ValidNewDatasetPart(name); err != nil {
		return "", refuse("%v", err)
	}
	// ShareOver and ShareAbove read the shares, and they and newMountpoint read where the shares'
	// holders and the parent are mounted (MountBase, which falls back to the mountpoint property
	// and so misses a legacy mount): both must be known
	if err := partial(st, false, "datasets", "mounts", "shares"); err != nil {
		return "", err
	}
	if err := canParent(st, parent); err != nil {
		return "", err
	}
	ds := parent + "/" + name
	if st.Dataset(ds) != nil {
		return "", refuse("%s already exists", ds)
	}
	if mp := newMountpoint(st, parent, name); mp != "" {
		if share := ShareOver(st, mp); share != "" {
			return "", refuse("%s would be served by the share %s (its folder holds %s); unshare it or share a folder elsewhere first", ds, share, mp)
		}
		if share := ShareAbove(st, mp); share != "" {
			return "", refuse("%s would mount at %s, over the path to the share %s's folder, which would then be on %s; unshare it first", ds, mp, share, ds)
		}
	}
	return ds, nil
}

// newMountpoint is where a new child of parent would mount, "" when the parent has no absolute
// mount point to inherit.
func newMountpoint(st *tower.State, parent, name string) string {
	if base := st.MountBase(parent); base != "" {
		return base + "/" + name
	}
	return ""
}

// CanDatasetDelete: a dataset goes only when nothing else stands on it. Its own snapshots go with
// it (zfs destroy -r), so none may be protected; child datasets are refused rather than taken
// along, since the user named one dataset, not a subtree, and so is one of another name that mounts
// inside it: zfs would destroy the snapshots and then find the dataset busy. A VM's disk, or
// anything above it or keying it, is the VM lifecycle's to remove; a folder a VM shares from it (or
// one holding where it mounts) or a file a VM boots from it is the VM's definition's to drop first.
// While any VM has a path towerui cannot place (tower.State.Unplaced), no VM can be ruled out, so
// nothing goes. Clones and holds are checked against zfs by the caller.
//
// SAFETY: [DS-4] A dataset is deleted only when it is not a pool, not under
// hdd/backups, nvme/vms or nvme/sys, no VM boots from it or uses it through a lun or floppy, shares
// a folder from it or boots a file from it, or keys one of those on it, no VM has a disk or path
// towerui cannot place, it has no child datasets, no other dataset mounts inside it and none of its
// snapshots is protected. (None has a clone or a hold, and the full name typed back: the handler's.
// That it is unmounted first, and mounted in one place only: tower.ArgvDestroyRecursive's script.)
// SAFETY: [SH-6] a dataset holding a share is not deleted until it is unshared.
func CanDatasetDelete(st *tower.State, ds string) error {
	if err := tower.ValidDataset(ds); err != nil {
		return refuse("%v", err)
	}
	d, err := datasetOrRefuse(st, ds)
	if err != nil {
		return err
	}
	if !strings.Contains(ds, "/") {
		return refuse("%s is a pool; a pool cannot be deleted here", ds)
	}
	if UnderBackups(ds) {
		return refuseReplica(ds)
	}
	if UnderSys(ds) {
		return refuseSys(st, ds)
	}
	if err := partial(st, true, "datasets", "vms", "shares", "mounts"); err != nil {
		return err
	}
	if HoldsShares(st, ds) {
		return refuse("%s holds shares (a folder of it is shared); unshare them first", ds)
	}
	if err := usedBy(st, ds); err != nil {
		return err
	}
	if UnderVMs(ds) {
		return refuse("%s is in the VMs' tree; a VM's dataset goes with the VM", ds)
	}
	if vm, p := unplaced(st, false, ""); vm != nil {
		return refuseUnplaced(vm, p, ds)
	}
	var children []string
	for _, o := range st.Datasets {
		if strings.HasPrefix(o.Name, ds+"/") {
			children = append(children, o.Name)
		}
	}
	if len(children) > 0 {
		return refuse("%s has %d child dataset(s) (%s); delete those first", ds, len(children), strings.Join(children, ", "))
	}
	if d.MountedOn != "" { // zfs unmounts it for the destroy, which another dataset mounted in it stops
		for _, o := range st.Datasets {
			if o.Name == ds {
				continue
			}
			for _, p := range []string{o.MountedOn, o.Mountpoint} { // one not mounted now may be by then
				if tower.Within(p, d.MountedOn) {
					return refuse("%s mounts at %s, in %s, which goes with %s; give it another mountpoint first", o.Name, p, d.MountedOn, ds)
				}
			}
		}
	}
	for _, s := range d.Snapshots {
		if IsProtected(ds, s.Name) {
			return refuse("deleting %s would destroy its protected snapshot %s", ds, s.Full())
		}
	}
	return nil
}

// usedBy refuses ds while a VM uses it (tower.State.Uses): one with a disk on it boots from it, and
// the VM lifecycle removes it; one that shares a folder from it, or boots a file from it, must take
// that out of its definition first.
func usedBy(st *tower.State, ds string) error {
	var boots []string
	var other *tower.VM
	var path tower.HostPath
	for _, o := range st.DatasetOwners(ds) {
		vm := st.VM(o)
		uses := st.Uses(vm, ds)
		switch {
		case slices.ContainsFunc(uses, isDisk):
			boots = append(boots, o)
		case other == nil:
			other, path = vm, uses[0]
		}
	}
	if len(boots) > 0 {
		verb := "boots"
		if len(boots) > 1 {
			verb = "boot"
		}
		return refuse("%s %s from %s; delete the VM instead", strings.Join(boots, ", "), verb, ds)
	}
	if other != nil {
		return refuse("%s's %s uses %s; remove it in the XML editor first", other.Name, path, ds)
	}
	return nil
}

// MergePath is where a merged dataset's files end up: its name under the parent's mountpoint.
func MergePath(parent *tower.Dataset, ds string) string {
	return path.Join(parent.Mountpoint, ds[strings.LastIndex(ds, "/")+1:])
}

// CanDatasetMerge: delete ds but keep its files in the parent. Beyond CanDatasetDelete, both
// must be mounted filesystems (mounted now, not merely with a mountpoint), the dataset must sit
// at its name under the parent's mountpoint (that path is where the files stay), both under the
// same encryption (or none), so the files move as block clones inside one key rather than being
// copied out of it, and the parent must have room for a byte copy in case a file cannot be
// cloned. Returns the parent.
//
// SAFETY: [DS-5] "Keep its files" is offered when both the dataset and its parent are
// mounted, it sits at its name under the parent's mountpoint, both are under the same encryption
// and the parent has room. (The copy, the unmount and the destroys are tower.ArgvDatasetMerge's
// script.)
func CanDatasetMerge(st *tower.State, ds string) (*tower.Dataset, error) {
	if err := CanDatasetDelete(st, ds); err != nil {
		return nil, err
	}
	d := st.Dataset(ds)
	if d.Volume {
		return nil, refuse("%s is a zvol; it has no files to keep", ds)
	}
	if !d.Mounted {
		return nil, refuse("%s is not mounted; its files cannot be reached", ds)
	}
	parent := ds[:strings.LastIndex(ds, "/")]
	p, err := datasetOrRefuse(st, parent)
	if err != nil {
		return nil, err
	}
	switch {
	case !p.Mounted:
		return nil, refuse("%s is not mounted; there is nowhere to keep the files", parent)
	case d.Mountpoint != MergePath(p, ds):
		return nil, refuse("%s is mounted at %s, not at %s under its parent; the files would move", ds, d.Mountpoint, MergePath(p, ds))
	case p.EncryptionRoot != d.EncryptionRoot:
		return nil, refuse("%s and %s are encrypted differently; the files would have to leave their key", ds, parent)
	case p.Avail < d.Refer:
		return nil, refuse("%s has %s free; keeping the files of %s needs up to %s in case they must be copied rather than cloned",
			parent, tower.HumanBytes(p.Avail), ds, tower.HumanBytes(d.Refer))
	}
	return p, nil
}
