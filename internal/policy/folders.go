package policy

import (
	"slices"
	"strings"

	"github.com/gllera/towerui/internal/tower"
)

// FindShare is the recorded folder share named name (without case: records are keyed by the
// lower-case name), or nil.
func FindShare(st *tower.State, name string) *tower.ShareRecord {
	key := tower.ShareKey(name)
	if i := slices.IndexFunc(st.Shares.Records, func(r tower.ShareRecord) bool { return r.Key == key }); i >= 0 {
		return &st.Shares.Records[i]
	}
	return nil
}

// ShareRecord is the share recorded as key on holder, or nil. A share is changed or taken away by
// these two and not by its name, which a person may have given to two records, or recorded under
// another key.
func ShareRecord(st *tower.State, holder, key string) *tower.ShareRecord {
	if i := slices.IndexFunc(st.Shares.Records, func(r tower.ShareRecord) bool { return r.Holder == holder && r.Key == key }); i >= 0 {
		return &st.Shares.Records[i]
	}
	return nil
}

// HoldsShares is true when a recorded share sits on ds, the dataset holding its folder.
func HoldsShares(st *tower.State, ds string) bool {
	return slices.ContainsFunc(st.Shares.Records, func(r tower.ShareRecord) bool { return r.Holder == ds })
}

// ShareAbove names a share whose folder lies below mountpoint while mountpoint lies below the
// share's holder's mount point, "" when none does: a dataset mounted there would mount over the
// path to the shared folder, which would then be on that dataset (final review I2).
func ShareAbove(st *tower.State, mountpoint string) string {
	mp := strings.TrimSuffix(mountpoint, "/")
	for _, r := range st.Shares.Records {
		base := st.MountBase(r.Holder)
		if base == "" || r.Folder == "" || !strings.HasPrefix(mp, base+"/") || !strings.HasPrefix(r.Folder, mp+"/") {
			continue
		}
		return r.Name()
	}
	return ""
}

// ShareOver names a share whose folder is mountpoint or a parent of it, "" when none is: a
// dataset mounted there would be served by that share.
func ShareOver(st *tower.State, mountpoint string) string {
	mp := strings.TrimSuffix(mountpoint, "/")
	for _, r := range st.Shares.Records {
		f := strings.TrimSuffix(r.Folder, "/")
		if f == "" || !tower.Within(mp, f) {
			continue
		}
		return r.Name()
	}
	return ""
}

// MountOnTheWay names a filesystem other than h whose mount point, where it is mounted or where
// its mountpoint property would put it, lies below h's mount point base and at or above folder,
// with that mount point; "" when none does. Such a dataset holds the folder once it is mounted.
func MountOnTheWay(st *tower.State, h *tower.Dataset, folder string) (ds, mountpoint string) {
	base := strings.TrimSuffix(h.MountedOn, "/")
	for _, d := range st.Datasets {
		if d.Volume || d.Name == h.Name {
			continue
		}
		for _, p := range []string{d.MountedOn, d.Mountpoint} {
			p = strings.TrimSuffix(p, "/")
			if strings.HasPrefix(p, base+"/") && under(folder, p) {
				return d.Name, p
			}
		}
	}
	return "", ""
}

// under is true when path is dir or lies below it.
func under(path, dir string) bool {
	dir = strings.TrimSuffix(dir, "/")
	return strings.HasPrefix(dir, "/") && tower.Within(path, dir)
}

// FolderShareable says where folder may be shared from, or nil, and returns the dataset holding
// it: a well-formed folder on a mounted filesystem, outside the VMs' tree, towerOS's state and
// the replica (by the holder and by path: nvme/vms is canmount=off, so /mnt/nvme/vms/x is a
// plain folder of nvme), not encrypted, not at or below where another filesystem is mounted or
// would mount below its holder's mount point (a locked or unmounted dataset's mount point is a
// plain folder of the holder now; the share would be on that dataset, or hidden by it, once it
// mounts), with no other filesystem mounted (or mountable) inside it and no towerui share on it
// already. A folder that does not exist yet is fine. Every folder rule here, and the files a
// change renders, read where filesystems are mounted: without the mounts read, each share would
// look on another dataset now, so new, edit and unshare are refused.
func FolderShareable(st *tower.State, folder string) (*tower.Dataset, error) {
	if err := tower.ValidFolder(folder); err != nil {
		return nil, refuse("%v", err)
	}
	if err := partial(st, false, "datasets", "mounts", "shares"); err != nil {
		return nil, err
	}
	h := st.HolderOf(folder)
	if h == nil {
		return nil, refuse("%s is not on a mounted filesystem", folder)
	}
	for _, d := range st.Datasets {
		if d.Volume {
			continue
		}
		for _, p := range []string{d.MountedOn, d.Mountpoint} {
			if !under(folder, p) {
				continue
			}
			switch {
			case UnderVMs(d.Name):
				return nil, refuse("%s is in the VMs' tree (%s); a VM's disk is not shared", folder, d.Name)
			case UnderSys(d.Name):
				return nil, refuse("%s is towerOS's own state (%s)", folder, d.Name)
			case UnderBackups(d.Name):
				return nil, refuse("%s is in the replica (%s): read-only here", folder, d.Name)
			}
		}
	}
	if h.EncryptionRoot != "" {
		return nil, refuse("%s is on %s, which is encrypted; it is unmounted when it locks, so it is not shared", folder, h.Name)
	}
	if d, mp := MountOnTheWay(st, h, folder); d != "" {
		return nil, refuse("%s is at or below %s, where %s mounts; a share there would be on that dataset, or hidden by it, once it is mounted", folder, mp, d)
	}
	if in := st.MountInside(folder); in != "" {
		return nil, refuse("%s contains another dataset (%s); a share of it would serve that dataset's files too", folder, in)
	}
	for _, r := range st.Shares.Records {
		if r.Folder == strings.TrimSuffix(folder, "/") {
			return nil, refuse("%s is already shared as %s", folder, r.Key)
		}
	}
	return h, nil
}

// RelFolder is folder's path below base (its holder's mount point), "." for base itself: a
// share's path= token.
func RelFolder(base, folder string) string {
	base = strings.TrimSuffix(base, "/")
	if folder == base {
		return "."
	}
	return strings.TrimPrefix(folder, base+"/")
}

// checkShareValue checks what a share's value asks of Tower, beyond its shape: the protocols are
// served, Samba users and the owner exist, and with isNew the name is not towerOS's own.
func checkShareValue(st *tower.State, name, value string, isNew bool) (tower.FolderShare, error) {
	s, err := tower.ParseShare(value)
	if err != nil {
		return s, refuse("%v", err)
	}
	if s.Name != name {
		return s, refuse("the value names the share %q, not %q", s.Name, name)
	}
	if isNew && st.Shares.HasSection(s.Name) {
		return s, refuse("the share name %q is towerOS's own (in its smb.conf)", s.Name)
	}
	if s.SMB != nil {
		if err := SMBServed(st); err != nil {
			return s, refuse("SMB is %v", err)
		}
		for _, u := range slices.Concat(s.SMB.Users, s.SMB.Readers) {
			if !st.Shares.HasUser(u) {
				return s, refuse("no Samba user %q on Tower (pdbedit -L)", u)
			}
		}
	}
	if s.NFS != nil {
		if err := NFSServed(st); err != nil {
			return s, refuse("NFS is %v", err)
		}
	}
	return s, ownerOnTower(st, s.Owner)
}

// nameAwaited refuses a name that the SMB file has for a share of a pool still to be imported: that
// one is served by it again once the pool is back, and whoever connects to the new share would be
// reading and writing in its folder.
func nameAwaited(st *tower.State, name string) error {
	if folder := st.AwaitedShare(name); folder != "" {
		return refuse("the share name %q is taken by the share of %s, whose pool is not imported yet", name, folder)
	}
	return nil
}

// CanShareNew checks sharing folder as name with value (a towerui:share value).
//
// SAFETY: [SH-3, SH-4, SH-8, SH-7, SH-9, SH-10, SH-15] the folder, holder and name rules
// (FolderShareable: an absolute path under /mnt/hdd or /mnt/nvme, on a mounted, unencrypted
// filesystem outside nvme/vms, nvme/sys and hdd/backups, not at or below where another dataset
// mounts, or would mount, under its holder (MountOnTheWay), containing no other filesystem, and
// not a folder another share has; a name no other share, nor one whose pool is not imported yet, and
// no section of towerOS's smb.conf has);
// SMB or NFS only while Tower serves it; users and readers in Samba's passdb; an owner Tower has;
// nothing on an incomplete read.
func CanShareNew(st *tower.State, name, folder, value string) error {
	h, err := FolderShareable(st, folder)
	if err != nil {
		return err
	}
	if r := FindShare(st, name); r != nil {
		return refuse("the share name %q is already taken (by %s's %s)", name, r.Holder, r.Key)
	}
	if err := nameAwaited(st, name); err != nil {
		return err
	}
	s, err := checkShareValue(st, name, value, true)
	if err != nil {
		return err
	}
	if want := RelFolder(h.MountedOn, folder); s.Path != want {
		return refuse("the value's path %q is not where %s sits on %s (%q)", s.Path, folder, h.Name, want)
	}
	return nil
}

// CanShareEdit checks changing the share recorded as key on holder to value: the share exists and reads, it carries no
// flag but "folder missing" (saving recreates the folder, design §6; any other flag allows only
// Unshare, as a save would make, chown or chmod a folder inside another dataset or on Tower's RAM
// root), and the value keeps its name and its path (the folder is the share's identity; moving
// it is a new share).
//
// SAFETY: [SH-12, SH-7, SH-8, SH-9, SH-10, SH-15] a share left out of the files can still be unshared;
// one flagged unreadable, holder not mounted, on another dataset now, or containing another
// dataset can only be unshared, and one whose folder is missing may be edited (saving makes it
// again); the protocol, user and owner rules as for a new share, and the name's when SMB comes on
// while a pool is not imported; nothing on an incomplete read.
func CanShareEdit(st *tower.State, holder, key, value string) error {
	if err := partial(st, false, "datasets", "mounts", "shares"); err != nil {
		return err
	}
	r := ShareRecord(st, holder, key)
	if r == nil {
		return refuse("no share %q on %s", key, holder)
	}
	name := r.Name()
	cur, err := tower.ParseShare(r.Value)
	if err != nil {
		return refuse("%s is flagged unreadable (%v): it can only be unshared", name, err)
	}
	if flag := st.ShareFlag(*r); flag != "" && flag != tower.FlagMissing {
		return refuse("%s is flagged %s: it can only be unshared", name, flag)
	}
	s, err := checkShareValue(st, cur.Name, value, false)
	if err != nil {
		return err
	}
	if s.SMB != nil && cur.SMB == nil { // it takes the name in the SMB file only now
		if err := nameAwaited(st, cur.Name); err != nil {
			return err
		}
	}
	if s.Path != cur.Path {
		return refuse("the share %s's path is %q; a changed path (%q) is a new share", name, cur.Path, s.Path)
	}
	return nil
}

// CanUnshareFolder: removing a share only reduces exposure, so it needs only the record, in any
// state (an unreadable or unserved share can always be taken away), and the mounts read, since
// the files are rendered anew from every other share.
//
// SAFETY: [SH-7, SH-15] unsharing is allowed whatever state the share is in (an unreadable record
// can only be unshared), but not on an incomplete read.
func CanUnshareFolder(st *tower.State, holder, key string) error {
	if err := partial(st, false, "datasets", "mounts", "shares"); err != nil {
		return err
	}
	if ShareRecord(st, holder, key) == nil {
		return refuse("no share %q on %s", key, holder)
	}
	return nil
}
