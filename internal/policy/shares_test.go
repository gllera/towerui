package policy

import (
	"slices"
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
}

// At a boot hdd is imported after nvme, and mounted after that: until a filesystem of it is, its
// records are not read or read as not mounted, and a rewrite would drop every share of hdd from a
// file that has them. With the pool up, a share whose dataset is gone is not kept.
func TestCanRepairSharesWaitsForThePool(t *testing.T) {
	const (
		smb = "[Docs]\n\tpath = /mnt/hdd/tank/Docs\n"
		nfs = "\"/mnt/hdd/tank/Docs\" *(ro)\n"
	)
	onHDD := func(d tower.Dataset) bool { return tower.Within(d.Name, "hdd") }
	for name, c := range map[string]struct {
		smb, nfs string
		set      func(*tower.State)
		waits    bool
	}{
		"not imported": {smb, nfs, func(st *tower.State) {
			st.Datasets, st.Shares.Records = slices.DeleteFunc(st.Datasets, onHDD), nil
		}, true},
		"imported, nothing mounted yet": {smb, nfs, func(st *tower.State) {
			for i, d := range st.Datasets {
				if onHDD(d) {
					st.Datasets[i].Mounted, st.Datasets[i].MountedOn = false, ""
				}
			}
		}, true},
		"not imported, no share of it in the files": {"[x]\n\tpath = /mnt/nvme/x\n", "\"/mnt/nvme/x\" *(ro)\n", func(st *tower.State) {
			st.Datasets, st.Shares.Records = slices.DeleteFunc(st.Datasets, onHDD), nil
		}, false},
		"the share's dataset deleted": {smb, nfs, func(st *tower.State) {
			st.Datasets, st.Shares.Records = slices.DeleteFunc(st.Datasets, func(d tower.Dataset) bool { return d.Name == "hdd/tank" }), nil
		}, false},
		"the share's dataset not mounted": {smb, nfs, func(st *tower.State) {
			st.Dataset("hdd/tank").Mounted, st.Dataset("hdd/tank").MountedOn = false, ""
		}, false},
	} {
		st := sceneWithFolders()
		st.Shares.SMBText, st.Shares.NFSText = c.smb, c.nfs
		c.set(st)
		for _, proto := range []string{"smb", "nfs"} {
			err := CanRepairShares(st, proto)
			if c.waits {
				refused(t, err, "hdd is not mounted")
			} else if err != nil {
				t.Errorf("%s, %s: %v", name, proto, err)
			}
		}
	}
}
