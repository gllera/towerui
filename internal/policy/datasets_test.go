package policy

import (
	"slices"
	"testing"

	"github.com/gllera/towerui/internal/tower"
)

// sceneWithData is the scene plus a plain dataset nvme/data with a child and a ui- snapshot, and
// a locked encryption root nvme/vault, for the dataset rules.
func sceneWithData() *tower.State {
	st := scene()
	st.Dataset("nvme/vms/puck/disk0").Volume = true
	st.Datasets = append(st.Datasets,
		tower.Dataset{Name: "nvme/data", Mountpoint: "/mnt/nvme/data", Mounted: true, Snapshots: []tower.Snapshot{{Dataset: "nvme/data", Name: "ui-1"}}},
		tower.Dataset{Name: "nvme/data/sub", Mountpoint: "/mnt/nvme/data/sub", Mounted: true},
		tower.Dataset{Name: "nvme/vault", Mountpoint: "/mnt/nvme/vault", KeyStatus: "unavailable", EncryptionRoot: "nvme/vault"},
		tower.Dataset{Name: "nvme/vms/orphan", Mountpoint: "/mnt/nvme/vms/orphan", Mounted: true},
		tower.Dataset{Name: "hdd", Mountpoint: "/mnt/hdd", Mounted: true},
		tower.Dataset{Name: "hdd/backups", Mountpoint: "/mnt/hdd/backups", Mounted: true},
		tower.Dataset{Name: "nvme/sys"}, // legacy: no mountpoint property, and not mounted
		tower.Dataset{Name: "nvme/sys/libvirt", Mounted: true, MountedOn: "/var/lib/libvirt"},
	)
	for i := range st.Datasets {
		if st.Datasets[i].Mountpoint != "" && st.Datasets[i].KeyStatus != "unavailable" && !st.Datasets[i].Mounted {
			st.Datasets[i].Mounted = true
		}
	}
	return st
}

func TestDatasetParents(t *testing.T) {
	st := sceneWithData()
	got := DatasetParents(st)
	want := []string{"hdd", "nvme", "nvme/data", "nvme/data/sub"}
	if !slices.Equal(got, want) {
		t.Fatalf("parents %q, want %q (no VM tree, no replica, no towerOS state, no zvol, no locked root)", got, want)
	}
}

func TestCanDatasetCreate(t *testing.T) {
	st := sceneWithData()
	ds, err := CanDatasetCreate(st, "nvme", "media")
	if err != nil || ds != "nvme/media" {
		t.Fatalf("nvme/media: %q %v", ds, err)
	}
	if ds, err := CanDatasetCreate(st, "nvme/data/sub", "deep"); err != nil || ds != "nvme/data/sub/deep" {
		t.Fatalf("nested: %q %v", ds, err)
	}
	for _, c := range []struct{ parent, name, want string }{
		{"nvme", "data", "already exists"},
		{"nvme", "with space", "invalid dataset name"},
		{"nvme", "a/b", "invalid dataset name"},
		{"nvme/nope", "x", "no dataset"},
		{"nvme/vms", "x", "is the VMs'"},
		{"nvme/vms/gateway", "x", "is the VMs'"},
		{"hdd/backups", "x", "the replica"},
		{"hdd/backups/nvme", "x", "the replica"},
		{"nvme/sys", "x", "towerOS's own state"},
		{"nvme/sys/libvirt", "x", "towerOS's own state"},
		{"nvme/vms/puck/disk0", "x", "is a zvol"},
		{"nvme/vault", "x", "is locked"},
		{"bogus", "x", "invalid dataset"},
	} {
		_, err := CanDatasetCreate(st, c.parent, c.name)
		refused(t, err, c.want)
	}
}

func TestCanDatasetDelete(t *testing.T) {
	st := sceneWithData()
	if err := CanDatasetDelete(st, "nvme/data/sub"); err != nil {
		t.Fatalf("leaf: %v", err)
	}
	if err := CanDatasetDelete(st, "nvme/vault"); err != nil {
		t.Fatalf("a locked root with nothing on it may go: %v", err)
	}
	for _, c := range []struct{ ds, want string }{
		{"nvme/data", "child dataset"},
		{"nvme", "pool"},
		{"hdd", "pool"},
		{"nvme/vms", "boot from nvme/vms"},
		{"nvme/vms/gateway", "gateway boots from"},
		{"nvme/vms/puck/disk0", "puck boots from"},
		{"nvme/vms/orphan", "VMs' tree"},
		{"hdd/backups", "the replica"},
		{"hdd/backups/nvme", "the replica"},
		{"nvme/sys", "towerOS's own state"},
		{"nvme/sys/libvirt", "towerOS's own state, mounted at /var/lib/libvirt"},
		{"nvme/nope", "no dataset"},
	} {
		refused(t, CanDatasetDelete(st, c.ds), c.want)
	}
	// A protected snapshot pins its dataset.
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/old", Snapshots: []tower.Snapshot{{Dataset: "nvme/old", Name: "cutover"}}})
	refused(t, CanDatasetDelete(st, "nvme/old"), "nvme/old@cutover")
}

// zfs does not unmount a dataset while another is mounted in it, and finds that out once it has
// destroyed the snapshots: the delete is refused, with the files kept or not, and names the other.
func TestCanDatasetDeleteSparesADatasetMountedInIt(t *testing.T) {
	const ds, at = "nvme/data/sub", "/mnt/nvme/data/sub"
	for name, c := range map[string]struct {
		own   string // where ds is mounted
		other tower.Dataset
		want  string
	}{
		"mounted in it":                    {at, tower.Dataset{Name: "nvme/films", Mountpoint: at + "/films", MountedOn: at + "/films"}, "nvme/films mounts at " + at + "/films, in " + at + ", which goes with " + ds + "; give it another mountpoint first"},
		"mounted over it":                  {at, tower.Dataset{Name: "hdd/my films", Mountpoint: at, MountedOn: at}, "hdd/my films mounts at " + at + ", in " + at},
		"mounted there by hand":            {at, tower.Dataset{Name: "nvme/films", Mountpoint: "legacy", MountedOn: at + "/a/films"}, "nvme/films mounts at " + at + "/a/films, in " + at},
		"would be, by its mountpoint":      {at, tower.Dataset{Name: "nvme/films", Mountpoint: at + "/films"}, "nvme/films mounts at " + at + "/films, in " + at},
		"in it, mounted elsewhere by hand": {"/srv/sub", tower.Dataset{Name: "nvme/films", Mountpoint: "/srv/sub/films", MountedOn: "/srv/sub/films"}, "nvme/films mounts at /srv/sub/films, in /srv/sub"},
		"it is not mounted":                {"", tower.Dataset{Name: "nvme/films", Mountpoint: at + "/films", MountedOn: at + "/films"}, ""},
		"beside it, the name longer":       {at, tower.Dataset{Name: "nvme/films", Mountpoint: at + ".v2/films", MountedOn: at + ".v2/films"}, ""},
		"no mountpoint":                    {at, tower.Dataset{Name: "nvme/films", Mountpoint: "none"}, ""},
	} {
		st := mergeable()
		st.Dataset(ds).MountedOn = c.own
		st.Datasets = append(st.Datasets, c.other)
		t.Run(name, func(t *testing.T) { allowed(t, CanDatasetDelete(st, ds), c.want) })
		t.Run(name+", its files kept", func(t *testing.T) { allowed(t, errOnly(CanDatasetMerge(st, ds)), c.want) })
	}
}

func TestCanDatasetMerge(t *testing.T) {
	st := sceneWithData()
	st.Dataset("nvme/data/sub").Refer = 1 << 30
	st.Dataset("nvme/data").Avail = 2 << 30
	parent, err := CanDatasetMerge(st, "nvme/data/sub")
	if err != nil || parent.Name != "nvme/data" {
		t.Fatalf("leaf: %v %v", parent, err)
	}
	// Everything delete refuses, merge refuses too.
	refused(t, errOnly(CanDatasetMerge(st, "nvme/vms/gateway")), "boots from")
	refused(t, errOnly(CanDatasetMerge(st, "nvme/data")), "child dataset")
	// A locked dataset is not mounted: nothing to copy. Unlocked, its key still differs from
	// the parent's, and the files would have to leave it.
	refused(t, errOnly(CanDatasetMerge(st, "nvme/vault")), "not mounted")
	st.Dataset("nvme/vault").KeyStatus, st.Dataset("nvme/vault").Mounted = "available", true
	refused(t, errOnly(CanDatasetMerge(st, "nvme/vault")), "encrypted differently")
	st.Dataset("nvme/vault").KeyStatus, st.Dataset("nvme/vault").Mounted = "unavailable", false
	// The files land at <parent mountpoint>/<name>, so that must be where they are today.
	st.Dataset("nvme/data/sub").Mountpoint = "/srv/sub"
	refused(t, errOnly(CanDatasetMerge(st, "nvme/data/sub")), "mounted at /srv/sub, not at /mnt/nvme/data/sub")
	st.Dataset("nvme/data/sub").Mountpoint = "/mnt/nvme/data/sub"
	// The parent must have room for a byte copy, in case the files cannot be cloned.
	st.Dataset("nvme/data").Avail = 1 << 20
	refused(t, errOnly(CanDatasetMerge(st, "nvme/data/sub")), "free")
	st.Dataset("nvme/data").Avail = 2 << 30
	// Both must actually be mounted: a mountpoint property alone (canmount=off, noauto) is not.
	st.Dataset("nvme/data/sub").Mounted = false
	refused(t, errOnly(CanDatasetMerge(st, "nvme/data/sub")), "not mounted")
	st.Dataset("nvme/data/sub").Mounted = true
	st.Dataset("nvme/data").Mounted = false
	refused(t, errOnly(CanDatasetMerge(st, "nvme/data/sub")), "nvme/data is not mounted")
}

func errOnly(_ *tower.Dataset, err error) error { return err }

func TestDatasetGuardsForFolderShares(t *testing.T) {
	st := sceneWithFolders()
	st.Shares.Records = append(st.Shares.Records, tower.ShareRecord{Holder: "hdd/studio", Key: "all", Value: "name=all smb=guest-ro", Folder: "/mnt/hdd/studio"})
	refused(t, CanDatasetDelete(st, "hdd/studio"), "holds shares")
	if _, err := CanDatasetCreate(st, "hdd/studio", "x"); err == nil {
		t.Fatal("create under a shared top passed")
	} else {
		refused(t, err, "would be served by the share")
	}
	if _, err := CanDatasetCreate(st, "hdd/tank", "Docs"); err == nil {
		t.Fatal("create inside a shared folder passed")
	} else {
		refused(t, err, "would be served by the share")
	}
	if _, err := CanDatasetCreate(st, "hdd/tank", "Other"); err != nil {
		t.Fatalf("a sibling of the shared folder: %v", err)
	}
	st2 := sceneWithData()
	st2.Dataset("hdd").MountedOn = "/mnt/hdd"
	if _, err := CanDatasetCreate(st2, "hdd", "fresh"); err != nil {
		t.Fatal(err)
	}
}

// A shut-off VM whose disk path runs through ".." boots from where the path lands: nvme/data is
// not deleted from under it.
func TestCanDatasetDeleteSeesDiskPathThroughDotDot(t *testing.T) {
	st := sceneWithData()
	st.Datasets = slices.DeleteFunc(st.Datasets, func(d tower.Dataset) bool { return d.Name == "nvme/data/sub" })
	if err := CanDatasetDelete(st, "nvme/data"); err != nil {
		t.Fatalf("nothing on nvme/data yet: %v", err)
	}
	st.VM("small").Disks = parsedVM(t, "small", "", "<disk type='file' device='disk'><source file='/mnt/nvme/vms/../data/small.img'/><target dev='vda' bus='virtio'/></disk>").Disks
	if got := st.DatasetOwners("nvme/data"); !slices.Equal(got, []string{"small"}) {
		t.Fatalf("owners of nvme/data %q, want [small]", got)
	}
	refused(t, CanDatasetDelete(st, "nvme/data"), "small boots from nvme/data")
}
