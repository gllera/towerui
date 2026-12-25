package tower_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

func TestParseShareRoundTrip(t *testing.T) {
	s, err := tower.ParseShare("name=Frames path=Gallery%20Frames owner=studio smb=guest-ro users=studio nfs=rw clients=*")
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "Frames" || s.Path != "Gallery Frames" || s.Owner != "studio" || s.SMB == nil || s.NFS == nil {
		t.Fatalf("%+v", s)
	}
	if s.SMB.Access != "guest-ro" || !reflect.DeepEqual(s.SMB.Users, []string{"studio"}) {
		t.Errorf("smb %+v", s.SMB)
	}
	if !s.NFS.RW || !reflect.DeepEqual(s.NFS.Clients, []string{"*"}) {
		t.Errorf("nfs %+v", s.NFS)
	}
	if !s.Writable() {
		t.Error("not writable")
	}
	back, err := tower.ParseShare(s.String())
	if err != nil || !reflect.DeepEqual(back, s) {
		t.Errorf("%q reads back %+v %v", s.String(), back, err)
	}
	// A nested path keeps its slash, the top is ".", and NFS alone works.
	n, err := tower.ParseShare("name=x path=New/Sub%20a nfs=ro clients=10.0.0.0/24")
	if err != nil || n.Path != "New/Sub a" || n.SMB != nil || n.Writable() || n.String() != "name=x path=New/Sub%20a nfs=ro clients=10.0.0.0/24" {
		t.Errorf("%+v %v %q", n, err, n.String())
	}
	top, err := tower.ParseShare("name=t path=. smb=guest-rw")
	if err != nil || top.Path != "." || !top.Writable() || top.NFS != nil {
		t.Errorf("%+v %v", top, err)
	}
}

func TestParseShareRefuses(t *testing.T) {
	for _, v := range []string{
		"path=. smb=guest-rw",
		"name=x path=.",
		"name=x smb=bogus",
		"name=x nfs=maybe clients=*",
		"name=x path=.. smb=guest-rw",
		"name=x path=a/../b smb=guest-rw",
		"name=x path=a%2F%2Fb smb=guest-rw",
		"name=x colour=red smb=guest-rw",
		"name=global smb=guest-rw",
		"name=x nfs=rw",
		"name=x clients=* smb=guest-rw",
		"name=x nfs=rw clients=* comment=hi",
		"name=x path=%20a smb=guest-rw",
		"name=x path=a;b smb=guest-rw",
	} {
		if _, err := tower.ParseShare(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

func TestValidFolder(t *testing.T) {
	for _, p := range []string{"/mnt/hdd/tank", "/mnt/hdd/studio/Gallery Frames", "/mnt/nvme/x_(1)", "/mnt/hdd", "/mnt/nvme"} {
		if err := tower.ValidFolder(p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
	for _, p := range []string{"/mnt/hdd/tank/", "/srv/x", "/mnt/hdd/a/../b", "/mnt/hdd/ a", "/mnt/hdd/a ", "/mnt/hdd/a;b", "/mnt/hdd/a/./b", "/mnt/hdd//a", "mnt/hdd/a", "/mnt/hddx/a", "/mnt/hdd/" + strings.Repeat("a", 247)} {
		if err := tower.ValidFolder(p); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
	if err := tower.ValidFolder("/mnt/hdd/" + strings.Repeat("a", 246)); err != nil {
		t.Errorf("255 bytes: %v", err)
	}
}

func TestParseShareRecords(t *testing.T) {
	got, err := tower.ParseShareRecords([]byte("hdd/tank\ttowerui:share:frames\tname=Frames path=. smb=guest-rw\n" +
		"hdd/tank\ttowerui:sharemode:frames\t755\n" +
		"hdd/tank\tcompression\tlz4\n" +
		"hdd/studio\ttowerui:share:alpha\tname=Alpha path=x nfs=ro clients=*\n" +
		"hdd/studio\ttowerui:sharemode:ghost\t700\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []tower.ShareRecord{
		{Holder: "hdd/studio", Key: "alpha", Value: "name=Alpha path=x nfs=ro clients=*"},
		{Holder: "hdd/tank", Key: "frames", Value: "name=Frames path=. smb=guest-rw", Mode: "755"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if _, err := tower.ParseShareRecords([]byte("hdd/tank\ttowerui:share:frames\n")); err == nil {
		t.Error("short line accepted")
	}
	if _, err := tower.ParseShareRecords([]byte("hdd/tank\ttowerui:sharemode:frames\n")); err == nil {
		t.Error("short mode line accepted")
	}
	// The read takes every local property: another user property whose value holds a newline
	// splits into lines of fewer fields, which are not ours and are skipped (final review M1).
	got, err = tower.ParseShareRecords([]byte("hdd/tank\tcom.example:note\tfirst line\n" +
		"second line\n" +
		"hdd/tank\tcom.example:empty\n" +
		"hdd/tank\ttowerui:share:frames\tname=Frames path=. smb=guest-rw\n"))
	if err != nil || len(got) != 1 || got[0].Key != "frames" {
		t.Errorf("a multi-line foreign property: %+v %v", got, err)
	}
}

func TestHolderAndMountInside(t *testing.T) {
	st := gather(t, towertest.NewFake())
	if d := st.HolderOf("/mnt/hdd/tank/Music"); d == nil || d.Name != "hdd/tank" {
		t.Errorf("tank/Music: %+v", d)
	}
	if d := st.HolderOf("/mnt/hdd/tank"); d == nil || d.Name != "hdd/tank" {
		t.Errorf("tank: %+v", d)
	}
	if d := st.HolderOf("/mnt/hdd/tanker"); d == nil || d.Name != "hdd" {
		t.Errorf("tanker: %+v", d)
	}
	if d := st.HolderOf("/srv/x"); d != nil {
		t.Errorf("/srv/x: %+v", d)
	}
	if st.MountInside("/mnt/hdd") == "" {
		t.Error("/mnt/hdd holds mounts")
	}
	if got := st.MountInside("/mnt/hdd/tank"); got != "" {
		t.Errorf("tank: %q", got)
	}
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "hdd/tank/later", Mountpoint: "/mnt/hdd/tank/later"})
	if got := st.MountInside("/mnt/hdd/tank"); got != "hdd/tank/later" {
		t.Errorf("later: %q", got)
	}
}

func TestResolveFolders(t *testing.T) {
	st := gather(t, towertest.NewFake())
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "hdd/off", Mountpoint: "/mnt/hdd/off"},
		tower.Dataset{Name: "hdd/none", Mountpoint: "none"}, tower.Dataset{Name: "hdd/legacy", Mountpoint: "legacy"})
	st.Shares.Records = []tower.ShareRecord{
		{Holder: "hdd/tank", Key: "a", Value: "name=a path=. smb=guest-rw"},
		{Holder: "hdd/tank", Key: "b", Value: "name=b path=Gallery%20Frames/x nfs=ro clients=*"},
		{Holder: "hdd/off", Key: "c", Value: "name=c path=d smb=guest-rw"},
		{Holder: "hdd/tank", Key: "d", Value: "junk"},
		{Holder: "hdd/gone", Key: "e", Value: "name=e path=. smb=guest-rw"},
		{Holder: "hdd/none", Key: "f", Value: "name=f path=x smb=guest-rw"},
		{Holder: "hdd/legacy", Key: "g", Value: "name=g path=. smb=guest-rw"},
	}
	st.ResolveFolders()
	var got []string
	for _, r := range st.Shares.Records {
		got = append(got, r.Folder)
	}
	want := []string{"/mnt/hdd/tank", "/mnt/hdd/tank/Gallery Frames/x", "/mnt/hdd/off/d", "", "", "", ""}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestShareFlag(t *testing.T) {
	st := gather(t, towertest.NewFake())
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "hdd/off", Mountpoint: "/mnt/hdd/off"},
		tower.Dataset{Name: "hdd/away", Mountpoint: "/mnt/away", MountedOn: "/mnt/away", Mounted: true})
	good := "name=a path=. smb=guest-rw"
	for _, c := range []struct {
		r    tower.ShareRecord
		want string
	}{
		{tower.ShareRecord{Holder: "hdd/tank", Key: "a", Value: good, Folder: "/mnt/hdd/tank"}, ""},
		{tower.ShareRecord{Holder: "hdd/tank", Key: "a", Value: "junk", Folder: ""}, "unreadable"},
		{tower.ShareRecord{Holder: "hdd/off", Key: "a", Value: good, Folder: "/mnt/hdd/off"}, "dataset not mounted"},
		{tower.ShareRecord{Holder: "hdd/gone", Key: "a", Value: good, Folder: ""}, "dataset not mounted"},
		{tower.ShareRecord{Holder: "hdd/tank", Key: "a", Value: good, Folder: "/mnt/hdd/tank/x", Missing: true}, "folder missing"},
		{tower.ShareRecord{Holder: "hdd", Key: "a", Value: good, Folder: "/mnt/hdd/tank/x"}, "on another dataset now"},
		// a dataset mounted over the path since: its new, empty top lacks the folder, and the
		// holder is what says why (final review I2)
		{tower.ShareRecord{Holder: "hdd", Key: "a", Value: good, Folder: "/mnt/hdd/tank/x", Missing: true}, "on another dataset now"},
		{tower.ShareRecord{Holder: "hdd", Key: "a", Value: good, Folder: "/mnt/hdd"}, "contains another dataset"},
		// the holder's mount point was set by hand to one towerui shares nothing from: the files leave
		// it out
		{tower.ShareRecord{Holder: "hdd/away", Key: "a", Value: good, Folder: "/mnt/away"}, "folder cannot be shared"},
		{tower.ShareRecord{Holder: "hdd/away", Key: "a", Value: good, Folder: "/mnt/away/x", Missing: true}, "folder cannot be shared"},
	} {
		if got := st.ShareFlag(c.r); got != c.want {
			t.Errorf("%+v: %q want %q", c.r, got, c.want)
		}
	}
}
