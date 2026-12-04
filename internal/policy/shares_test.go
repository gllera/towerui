package policy

import (
	"testing"

	"github.com/gllera/towerui/internal/tower"
)

// sceneWithShares is sceneWithData plus hdd/tank, hdd/studio, two datasets with unsafe mountpoints and a
// Samba that includes towerui's file (at the default path), knows the section studio (which names the user studio) and the
// passdb users studio and anne; the accounts are studio, anne, bob (no Samba password) and nobody; no
// NFS server.
func sceneWithShares() *tower.State {
	st := sceneWithData()
	st.Datasets = append(st.Datasets,
		tower.Dataset{Name: "hdd/tank", Mountpoint: "/mnt/hdd/tank", Mounted: true},
		tower.Dataset{Name: "hdd/studio", Mountpoint: "/mnt/hdd/studio", Mounted: true},
		tower.Dataset{Name: "hdd/odd", Mountpoint: "/mnt/hdd/odd name", Mounted: true},
		tower.Dataset{Name: "hdd/off", Mountpoint: "/mnt/hdd/off"}, // canmount=off: a mountpoint, not a mount
		tower.Dataset{Name: "nvme/sys/samba"},
	)
	st.Shares = tower.Shares{
		Paths: tower.DefaultSharePaths, SMBIncluded: true, Sections: []string{"global", "studio"}, Users: []string{"studio", "anne"}, ImageUsers: []string{"studio"},
		Accounts: []tower.Account{{Name: "studio", UID: 1002, GID: 100, Group: "users"}, {Name: "anne", UID: 1004, GID: 100, Group: "users"},
			{Name: "bob", UID: 1003, GID: 1003, Group: "bob"}, {Name: "nobody", UID: 65534, GID: 65534, Group: "nobody"}},
	}
	return st
}

func TestCanSetSambaPassword(t *testing.T) {
	st := sceneWithShares()
	for _, ok := range []string{"studio", "anne", "bob"} { // bob is an account without a password yet: added
		if err := CanSetSambaPassword(st, ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, c := range []struct{ user, want string }{
		{"nobody", "guests"},
		{"", "no account"},
		{"ghost", `no account "ghost" on Tower`},
		{"root", `no account "root" on Tower`},
		{"Studio", `no account "Studio" on Tower`},
	} {
		refused(t, CanSetSambaPassword(st, c.user), c.want)
	}
	st.Errors = map[string]string{"shares": "probe failed"}
	refused(t, CanSetSambaPassword(st, "studio"), "could not be read")
}

func TestCanRemoveSambaUser(t *testing.T) {
	st := sceneWithShares()
	if err := CanRemoveSambaUser(st, "anne"); err != nil {
		t.Fatal(err)
	}
	refused(t, CanRemoveSambaUser(st, "studio"), "towerOS's own smb.conf")
	refused(t, CanRemoveSambaUser(st, "bob"), "no Samba password")
	refused(t, CanRemoveSambaUser(st, "ghost"), "no Samba password")
	// nobody, even with a passdb entry: the guests' account is neither set nor removed here.
	st.Shares.Users = append(st.Shares.Users, "nobody")
	refused(t, CanRemoveSambaUser(st, "nobody"), "guests")
	// Named in a folder share, as a writer or a reader: that share would lose a member.
	st.Shares.Records = []tower.ShareRecord{{Holder: "hdd/studio", Key: "s2", Value: "name=S2 path=. smb=users readers=anne", Folder: "/mnt/hdd/studio"}}
	refused(t, CanRemoveSambaUser(st, "anne"), "share S2 names anne")
	st.Shares.Records = []tower.ShareRecord{{Holder: "hdd/studio", Key: "s2", Value: "name=S2 path=. smb=guest-ro users=anne", Folder: "/mnt/hdd/studio"}}
	refused(t, CanRemoveSambaUser(st, "anne"), "share S2 names anne")
	// An NFS-only share names no Samba user, and an unreadable value is not served: neither holds anyone.
	st.Shares.Records = []tower.ShareRecord{
		{Holder: "hdd/studio", Key: "s2", Value: "name=S2 path=. nfs=rw clients=*", Folder: "/mnt/hdd/studio"},
		{Holder: "hdd/studio", Key: "s3", Value: "users=anne garbage"},
	}
	if err := CanRemoveSambaUser(st, "anne"); err != nil {
		t.Fatal(err)
	}
	st.Errors = map[string]string{"shares": "probe failed"}
	refused(t, CanRemoveSambaUser(st, "anne"), "could not be read")
}

// With the shares unread, nothing may rely on "not shared": a delete or a new child of a dataset
// that in fact holds a share would leave it pointing into the wrong place.
func TestSharesUnreadRefusesDeleteAndCreate(t *testing.T) {
	st := sceneWithShares()
	st.Errors = map[string]string{"shares": "zfs get failed"}
	refused(t, CanDatasetDelete(st, "hdd/tank"), "could not be read")
	refused(t, CanDatasetDelete(st, "hdd/studio"), "could not be read")
	_, err := CanDatasetCreate(st, "hdd/tank", "x")
	refused(t, err, "could not be read")
}

// The repair sweep rewrites a protocol's file only on a complete read of the datasets, the mounts
// and the shares, and only for a protocol Tower serves.
func TestCanRepairShares(t *testing.T) {
	st := sceneWithFolders()
	for _, proto := range []string{"smb", "nfs"} {
		if err := CanRepairShares(st, proto); err != nil {
			t.Errorf("%s: %v", proto, err)
		}
	}
	refused(t, CanRepairShares(st, "afp"), "afp")
	st.Shares.SMBIncluded = false
	refused(t, CanRepairShares(st, "smb"), "does not include")
	st.Shares.NFSServer = false
	refused(t, CanRepairShares(st, "nfs"), "not running")
	st.Shares.NFSTools = false
	refused(t, CanRepairShares(st, "nfs"), "not installed")
	// The refusal names the file this state's probe read.
	st.Shares.Paths.SMB = "/etc/samba/x.conf"
	refused(t, CanRepairShares(st, "smb"), "towerOS's smb.conf does not include /etc/samba/x.conf")
	refused(t, SMBServed(st), "towerOS's smb.conf does not include /etc/samba/x.conf")
	for _, section := range []string{"datasets", "mounts", "shares"} {
		st := sceneWithFolders()
		st.Errors = map[string]string{section: "boom"}
		refused(t, CanRepairShares(st, "smb"), "could not be read")
	}
}
