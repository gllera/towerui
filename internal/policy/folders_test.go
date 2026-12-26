package policy

import (
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/tower"
)

// sceneWithFolders is sceneWithShares with the mounts the folder rules read: every mounted
// filesystem is mounted on its mountpoint, nvme too (nvme/vms is canmount=off, so its
// directory is a plain folder of nvme), an encrypted unlocked hdd/safe, NFS up, and one
// recorded share, "docs", on hdd/tank's folder Docs.
func sceneWithFolders() *tower.State {
	st := sceneWithShares()
	st.Datasets = append(st.Datasets,
		tower.Dataset{Name: "hdd/safe", Mountpoint: "/mnt/hdd/safe", Mounted: true, EncryptionRoot: "hdd/safe", KeyStatus: "available"},
	)
	for i := range st.Datasets {
		d := &st.Datasets[i]
		if d.Mounted && strings.HasPrefix(d.Mountpoint, "/") {
			d.MountedOn = d.Mountpoint
		}
	}
	st.Dataset("nvme/vms").Mounted, st.Dataset("nvme/vms").MountedOn = false, "" // canmount=off
	st.Dataset("nvme").Mounted, st.Dataset("nvme").MountedOn = true, "/mnt/nvme"
	st.Shares.NFSTools, st.Shares.NFSServer = true, true
	st.Shares.Records = []tower.ShareRecord{
		{Holder: "hdd/tank", Key: "docs", Value: "name=Docs path=Docs smb=guest-ro users=studio", Folder: "/mnt/hdd/tank/Docs"},
	}
	return st
}

func TestFolderShareableRefusals(t *testing.T) {
	st := sceneWithFolders()
	for _, c := range []struct{ folder, want string }{
		{"/mnt/hdd", "contains another dataset"},
		{"/mnt/nvme/vms/x", "VMs' tree"},
		{"/mnt/hdd/backups/x", "replica"},
		{"/mnt/hdd/backups", "replica"},
		{"/mnt/hdd/safe/x", "encrypted"},
		{"/mnt/hdd/tank/Docs", "already shared"},
		{"/tmp/x", "absolute path under"},
		{"/mnt/hdd/tank/../x", "component"},
		{"/mnt/zzz/x", "absolute path under"},
	} {
		_, err := FolderShareable(st, c.folder)
		if err == nil {
			t.Errorf("%s: passed", c.folder)
			continue
		}
		refused(t, err, c.want)
	}
	st.Errors = map[string]string{"shares": "boom"}
	_, err := FolderShareable(st, "/mnt/hdd/tank/New")
	refused(t, err, "could not be read")
}

func TestFolderShareablePass(t *testing.T) {
	st := sceneWithFolders()
	d, err := FolderShareable(st, "/mnt/hdd/tank/New") // a missing folder is fine
	if err != nil || d == nil || d.Name != "hdd/tank" {
		t.Fatalf("got %v %v", d, err)
	}
	if d, err := FolderShareable(st, "/mnt/hdd/tank"); err != nil || d.Name != "hdd/tank" {
		t.Fatalf("holder's top: %v %v", d, err)
	}
}

func TestFolderShareableByPathOnly(t *testing.T) {
	// the holder is nvme (plain), but the folder is in nvme/vms' mount point: refused by path
	st := sceneWithFolders()
	if h := st.HolderOf("/mnt/nvme/vms/x"); h == nil || h.Name != "nvme" {
		t.Fatalf("scene: holder %v", h)
	}
	_, err := FolderShareable(st, "/mnt/nvme/vms/x")
	refused(t, err, "VMs' tree")
	st.Dataset("nvme/sys").Mountpoint = "/mnt/nvme/sys"
	_, err = FolderShareable(st, "/mnt/nvme/sys/x")
	refused(t, err, "towerOS's own state")
}

func TestCanShareNew(t *testing.T) {
	st := sceneWithFolders()
	ok := "name=New path=New smb=guest-rw nfs=ro clients=192.0.2.0/24"
	if err := CanShareNew(st, "New", "/mnt/hdd/tank/New", ok); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, folder, value, want string }{
		{"docs", "/mnt/hdd/tank/Other", "name=docs path=Other smb=guest-ro", "already"},
		{"DOCS", "/mnt/hdd/tank/Other", "name=DOCS path=Other smb=guest-ro", "already"},
		{"studio", "/mnt/hdd/tank/Other", "name=studio path=Other smb=guest-ro", "towerOS's own"},
		{"u", "/mnt/hdd/tank/u", "name=u path=u smb=users", "users"},
		{"o", "/mnt/hdd/tank/o", "name=o path=o owner=ghost smb=guest-rw", "no account"},
		{"o", "/mnt/hdd/tank/o", "name=o path=o smb=users users=ghost", "no Samba user"},
		{"o", "/mnt/hdd/tank/o", "name=o path=o smb=users readers=ghost users=studio", "no Samba user"},
		{"o", "/mnt/hdd/tank/o", "name=o path=zzz smb=guest-rw", "path"},
		{"o", "/mnt/hdd/tank/o", "name=p path=o smb=guest-rw", "name"},
		{"o", "/mnt/hdd/tank/o", "garbage", ""},
	} {
		err := CanShareNew(st, c.name, c.folder, c.value)
		if err == nil {
			t.Errorf("%s: passed", c.value)
			continue
		}
		refused(t, err, c.want)
	}
	if err := CanShareNew(st, "a", "/mnt/hdd/tank/a", "name=a path=a smb=guest-rw"); err != nil {
		t.Fatal(err)
	}
	st.Shares.SMBIncluded = false
	refused(t, CanShareNew(st, "a", "/mnt/hdd/tank/a", "name=a path=a smb=guest-rw"), "SMB is not served")
	if err := CanShareNew(st, "a", "/mnt/hdd/tank/a", "name=a path=a nfs=ro clients=*"); err != nil {
		t.Fatalf("nfs only does not need smb: %v", err)
	}
	st.Shares.NFSServer = false
	refused(t, CanShareNew(st, "a", "/mnt/hdd/tank/a", "name=a path=a nfs=ro clients=*"), "NFS is not running")
	st.Shares.NFSTools = false
	refused(t, CanShareNew(st, "a", "/mnt/hdd/tank/a", "name=a path=a nfs=ro clients=*"), "NFS is not installed")
}

// While hdd is not imported its shares' records cannot be read, but the SMB file keeps the shares. A
// new share does not take the name of one: once hdd is back that one is served by the name again,
// and what is written to the new share would land in its folder. Nor does a share that goes to SMB
// only then. With the pool imported the records tell, and a share the file alone has is gone.
func TestShareNameOfAPoolToCome(t *testing.T) {
	const absent, imported, mounted = "not imported", "imported", "mounted"
	scene := func(hdd string) *tower.State {
		st := sceneWithFolders()
		st.Shares.SMBText = "# t\n[Docs]\n\tpath = /mnt/hdd/tank/Docs\n\tguest ok = yes\n[Pics]\n\tpath = /mnt/nvme/pics\n"
		st.Shares.Records = []tower.ShareRecord{{Holder: "nvme", Key: "docs", Value: "name=docs path=d nfs=ro clients=*", Folder: "/mnt/nvme/d"}}
		onHDD := func(d tower.Dataset) bool { return tower.Within(d.Name, "hdd") }
		switch hdd {
		case absent:
			st.Datasets = slices.DeleteFunc(st.Datasets, onHDD)
		case imported:
			for i, d := range st.Datasets {
				if onHDD(d) {
					st.Datasets[i].Mounted, st.Datasets[i].MountedOn = false, ""
				}
			}
		}
		return st
	}
	const why = "is taken by the share of /mnt/hdd/tank/Docs, whose pool is not imported yet"
	for _, c := range []struct {
		hdd, name, protos string
		refused           bool
	}{
		{absent, "Docs", "smb=guest-rw", true},
		{absent, "DOCS", "smb=users users=studio", true},
		{absent, "docs", "nfs=ro clients=*", true},
		{absent, "Doc", "smb=guest-rw", false},
		{absent, "Pics", "smb=guest-rw", false},
		{imported, "Docs", "smb=guest-rw", false},
		{mounted, "Docs", "smb=guest-rw", false},
	} {
		st := scene(c.hdd)
		st.Shares.Records = nil
		err := CanShareNew(st, c.name, "/mnt/nvme/new", "name="+c.name+" path=new "+c.protos)
		if c.refused {
			refused(t, err, why)
		} else if err != nil {
			t.Errorf("hdd %s, %s %s: %v", c.hdd, c.name, c.protos, err)
		}
	}
	const nfs, both = "name=docs path=d nfs=rw clients=*", "name=docs path=d smb=guest-rw nfs=ro clients=*"
	refused(t, CanShareEdit(scene(absent), "nvme", "docs", both), why)
	if err := CanShareEdit(scene(absent), "nvme", "docs", nfs); err != nil {
		t.Errorf("an edit that leaves SMB off: %v", err)
	}
	if err := CanShareEdit(scene(imported), "nvme", "docs", both); err != nil {
		t.Errorf("SMB on, hdd imported: %v", err)
	}
	st := scene(absent)
	st.Shares.Records[0].Value = both // it has the name in the SMB file already
	if err := CanShareEdit(st, "nvme", "docs", "name=docs path=d smb=guest-ro"); err != nil {
		t.Errorf("an edit of a share SMB serves: %v", err)
	}
}

func TestCanShareNewRootOfHolder(t *testing.T) {
	st := sceneWithFolders()
	if err := CanShareNew(st, "tank", "/mnt/hdd/tank", "name=tank smb=guest-ro"); err != nil {
		t.Fatal(err)
	}
}

func TestCanShareEdit(t *testing.T) {
	st := sceneWithFolders()
	if err := CanShareEdit(st, "hdd/tank", "docs", "name=Docs path=Docs smb=guest-rw"); err != nil {
		t.Fatal(err)
	}
	// the record is found by where it is and its key, not by the name in it
	refused(t, CanShareEdit(st, "hdd/tank", "DOCS", "name=Docs path=Docs smb=guest-rw"), "no share")
	refused(t, CanShareEdit(st, "hdd/studio", "docs", "name=Docs path=Docs smb=guest-rw"), "no share")
	refused(t, CanShareEdit(st, "hdd/tank", "docs", "name=Docs path=Other smb=guest-rw"), "path")
	refused(t, CanShareEdit(st, "hdd/tank", "docs", "name=Other path=Docs smb=guest-rw"), "name")
	refused(t, CanShareEdit(st, "hdd/tank", "nope", "name=nope smb=guest-rw"), "no share")
	refused(t, CanShareEdit(st, "hdd/tank", "docs", "name=Docs path=Docs smb=users"), "users")
	st.Shares.Records[0].Value = "junk"
	refused(t, CanShareEdit(st, "hdd/tank", "docs", "name=Docs path=Docs smb=guest-rw"), "unreadable")
}

// A flagged share can be edited only when its folder is missing, which saving recreates (design
// §6); any other flag allows only Unshare: a save would make, chown or chmod a folder inside
// another dataset, or on Tower's RAM root.
func TestCanShareEditFlagged(t *testing.T) {
	const ok = "name=Docs path=Docs smb=guest-rw"
	for _, c := range []struct {
		flag string
		set  func(*tower.State)
	}{
		{"unreadable", func(st *tower.State) { st.Shares.Records[0].Value = "junk" }},
		{"dataset not mounted", func(st *tower.State) { st.Dataset("hdd/tank").Mounted, st.Dataset("hdd/tank").MountedOn = false, "" }},
		{"on another dataset now", func(st *tower.State) {
			st.Datasets = append(st.Datasets, tower.Dataset{Name: "hdd/docs", Mountpoint: "/mnt/hdd/tank/Docs", MountedOn: "/mnt/hdd/tank/Docs", Mounted: true})
		}},
		{"contains another dataset", func(st *tower.State) {
			st.Datasets = append(st.Datasets, tower.Dataset{Name: "hdd/tank/sub", Mountpoint: "/mnt/hdd/tank/Docs/sub"}) // not mounted yet
		}},
	} {
		st := sceneWithFolders()
		c.set(st)
		if got := st.ShareFlag(st.Shares.Records[0]); got != c.flag {
			t.Fatalf("scene for %q: flag %q", c.flag, got)
		}
		err := CanShareEdit(st, "hdd/tank", "docs", ok)
		refused(t, err, "flagged "+c.flag)
		refused(t, err, "it can only be unshared")
	}
	st := sceneWithFolders()
	st.Shares.Records[0].Missing = true
	if f := st.ShareFlag(st.Shares.Records[0]); f != "folder missing" {
		t.Fatalf("scene: flag %q", f)
	}
	if err := CanShareEdit(st, "hdd/tank", "docs", ok); err != nil {
		t.Fatalf("folder missing: %v", err)
	}
}

func TestCanUnshareFolder(t *testing.T) {
	st := sceneWithFolders()
	if err := CanUnshareFolder(st, "hdd/tank", "docs"); err != nil {
		t.Fatal(err)
	}
	st.Shares.Records[0].Value = "junk"
	st.Shares.Records[0].Folder = ""
	if err := CanUnshareFolder(st, "hdd/tank", "docs"); err != nil {
		t.Fatalf("unreadable: %v", err)
	}
	refused(t, CanUnshareFolder(st, "hdd/tank", "nope"), "no share")
	refused(t, CanUnshareFolder(st, "hdd/studio", "docs"), "no share")
}

// Without the mounts every folder share reads as on another dataset now, and a change would render
// the files without them: new, edit and unshare are refused until /proc/mounts is read.
func TestFolderSharesNeedTheMounts(t *testing.T) {
	st := sceneWithFolders()
	st.Errors = map[string]string{"mounts": "boom"}
	_, err := FolderShareable(st, "/mnt/hdd/tank/New")
	refused(t, err, "mounts could not be read")
	refused(t, CanShareNew(st, "New", "/mnt/hdd/tank/New", "name=New path=New smb=guest-rw"), "mounts could not be read")
	refused(t, CanShareEdit(st, "hdd/tank", "docs", "name=Docs path=Docs smb=guest-rw"), "mounts could not be read")
	refused(t, CanUnshareFolder(st, "hdd/tank", "docs"), "mounts could not be read")
}

func TestHoldsSharesAndShareOver(t *testing.T) {
	st := sceneWithFolders()
	if !HoldsShares(st, "hdd/tank") || HoldsShares(st, "hdd/studio") {
		t.Fatal("HoldsShares")
	}
	for mp, want := range map[string]string{
		"/mnt/hdd/tank/Docs":     "Docs",
		"/mnt/hdd/tank/Docs/sub": "Docs",
		"/mnt/hdd/tank/Docsx":    "",
		"/mnt/hdd/tank":          "",
	} {
		if got := ShareOver(st, mp); got != want {
			t.Errorf("ShareOver(%s) = %q, want %q", mp, got, want)
		}
	}
	if FindShare(st, "DOCS") == nil || FindShare(st, "x") != nil {
		t.Fatal("FindShare")
	}
}

// A dataset made over the path to a shared folder (between its holder's mount point and the
// folder) is refused, naming the share; one there all the same (made by hand) flags the share "on
// another dataset now", not "folder missing" (its new top lacks the folder), and Edit is refused,
// since a save would make the folder on that dataset (final review I2).
func TestDatasetOverTheWayToAShare(t *testing.T) {
	st := sceneWithFolders()
	st.Shares.Records = []tower.ShareRecord{{Holder: "hdd/tank", Key: "music", Value: "name=Music path=Media/Music smb=guest-rw", Folder: "/mnt/hdd/tank/Media/Music"}}
	_, err := CanDatasetCreate(st, "hdd/tank", "Media")
	if err == nil {
		t.Fatal("a dataset over the path to Music passed")
	}
	refused(t, err, "the share Music")
	if _, err := CanDatasetCreate(st, "hdd/tank", "Med"); err != nil {
		t.Fatalf("a sibling of the path: %v", err)
	}
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "hdd/tank/Media", Mountpoint: "/mnt/hdd/tank/Media", MountedOn: "/mnt/hdd/tank/Media", Mounted: true})
	st.Shares.Records[0].Missing = true
	if f := st.ShareFlag(st.Shares.Records[0]); f != "on another dataset now" {
		t.Fatalf("flag %q", f)
	}
	refused(t, CanShareEdit(st, "hdd/tank", "music", "name=Music path=Media/Music smb=guest-rw"), "flagged on another dataset now")
	if err := CanUnshareFolder(st, "hdd/tank", "music"); err != nil {
		t.Fatalf("unshare: %v", err)
	}
}

// A folder at or below where another filesystem is mounted, or would mount, below its holder's
// mount point is refused: a locked (or not yet mounted) dataset's mount point is a plain folder of
// the holder now, and the share would end up on that dataset, or hidden by it, once it mounts
// (final review I2).
func TestFolderUnderAnUnmountedDataset(t *testing.T) {
	st := sceneWithFolders()
	st.Datasets = append(st.Datasets,
		tower.Dataset{Name: "hdd/tank/media", Mountpoint: "/mnt/hdd/tank/media", EncryptionRoot: "hdd/tank/media", KeyStatus: "unavailable"},
		tower.Dataset{Name: "hdd/tank/later", Mountpoint: "/mnt/hdd/tank/later"}, // canmount=noauto, say
	)
	for _, folder := range []string{"/mnt/hdd/tank/media/Music", "/mnt/hdd/tank/media", "/mnt/hdd/tank/later/x"} {
		rel := strings.TrimPrefix(folder, "/mnt/hdd/tank/")
		err := CanShareNew(st, "Music", folder, "name=Music path="+rel+" smb=guest-rw")
		if err == nil {
			t.Errorf("%s: passed", folder)
			continue
		}
		refused(t, err, "where hdd/tank/"+strings.SplitN(rel, "/", 2)[0]+" mounts")
	}
	if err := CanShareNew(st, "Music", "/mnt/hdd/tank/mediax", "name=Music path=mediax smb=guest-rw"); err != nil {
		t.Fatalf("a sibling: %v", err)
	}
}
