package tower_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

func TestParseFolders(t *testing.T) {
	got, err := tower.ParseFolders([]byte("dir /mnt/hdd/a b\nmissing /mnt/hdd/c\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"/mnt/hdd/a b": true, "/mnt/hdd/c": false}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%v", got)
	}
	if _, err := tower.ParseFolders([]byte("weird /x\n")); err == nil {
		t.Error("an unknown verdict parsed")
	}
}

func TestArgvFolders(t *testing.T) {
	root := t.TempDir()
	hdd := filepath.Join(root, "mnt", "hdd")
	for _, d := range []string{"a b", "real"} {
		if err := os.MkdirAll(filepath.Join(hdd, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(hdd, "real"), filepath.Join(hdd, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hdd, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOWERUI_R", root)
	at := func(folders ...string) (out []tower.FolderAt) {
		for _, f := range folders {
			out = append(out, tower.FolderAt{Base: "/mnt/hdd", Folder: f})
		}
		return out
	}
	argv := tower.ArgvFolders(at("/mnt/hdd/a b", "/mnt/hdd/link", "/mnt/hdd/file", "/mnt/hdd/none"))
	res, err := runner.Local{}.Run(context.Background(), argv, nil)
	if err != nil || res.Exit != 0 {
		t.Fatalf("%v %d %s", err, res.Exit, res.Stderr)
	}
	got, err := tower.ParseFolders(res.Stdout)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"/mnt/hdd/a b": true, "/mnt/hdd/link": false, "/mnt/hdd/file": false, "/mnt/hdd/none": false}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%v from %q", got, res.Stdout)
	}
	// a symlink in a middle component is missing too, not only one in the last (final review I1)
	if err := os.MkdirAll(filepath.Join(hdd, "real", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err = runner.Local{}.Run(context.Background(), tower.ArgvFolders(at("/mnt/hdd/link/sub", "/mnt/hdd/real/sub")), nil)
	if err != nil || res.Exit != 0 {
		t.Fatalf("%v %d %s", err, res.Exit, res.Stderr)
	}
	if got, _ := tower.ParseFolders(res.Stdout); !reflect.DeepEqual(got, map[string]bool{"/mnt/hdd/link/sub": false, "/mnt/hdd/real/sub": true}) {
		t.Errorf("middle symlink: %v from %q", got, res.Stdout)
	}
	// the walk starts at the base: a folder outside it, or a base that is itself a symlink, is missing
	argv = tower.ArgvFolders([]tower.FolderAt{{Base: "/mnt/hdd/real", Folder: "/mnt/hdd/a b"}, {Base: "/mnt/hdd/link", Folder: "/mnt/hdd/link/sub"}, {Base: "/mnt/hdd/real", Folder: "/mnt/hdd/real"}})
	res, err = runner.Local{}.Run(context.Background(), argv, nil)
	if err != nil || res.Exit != 0 {
		t.Fatalf("%v %d %s", err, res.Exit, res.Stderr)
	}
	if got, _ := tower.ParseFolders(res.Stdout); !reflect.DeepEqual(got, map[string]bool{"/mnt/hdd/a b": false, "/mnt/hdd/link/sub": false, "/mnt/hdd/real": true}) {
		t.Errorf("bases: %v from %q", got, res.Stdout)
	}
}

// A towerui share named like a section of towerOS's own smb.conf is left out of the SMB file
// (Samba would take one of the two), not out of the exports (final review M4).
func TestRenderFolderSharesImageSection(t *testing.T) {
	st := gather(t, towertest.NewFake())
	st.Shares.Records = append(st.Shares.Records, tower.ShareRecord{Holder: "hdd/tank", Key: "studio", Value: "name=STUDIO path=Sub smb=guest-ro nfs=ro clients=*", Folder: "/mnt/hdd/tank/Sub"})
	smb, err := tower.RenderFolderShares(st, "smb", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(smb, "[STUDIO]") || strings.Contains(smb, "/mnt/hdd/tank/Sub") || !strings.Contains(smb, "[tank]") {
		t.Fatalf("smb:\n%s", smb)
	}
	nfs, err := tower.RenderFolderShares(st, "nfs", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(nfs, `"/mnt/hdd/tank/Sub" *(`) {
		t.Fatalf("nfs:\n%s", nfs)
	}
}

func TestRenderFolderSharesSMB(t *testing.T) {
	st := gather(t, towertest.NewFake())
	got, err := tower.RenderFolderShares(st, "smb", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[tank]\n\tpath = /mnt/hdd/tank\n\tforce user = nobody\n\tforce group = users\n\tguest ok = yes\n\tread only = yes\n\twrite list = studio\n",
		"[Frames]\n\tpath = /mnt/hdd/studio/Gallery Frames\n\tforce user = nobody\n\tforce group = users\n\tguest ok = yes\n\tread only = no\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if !strings.HasPrefix(got, "# towerui writes") {
		t.Errorf("header: %q", got)
	}
}

func TestRenderFolderSharesNFS(t *testing.T) {
	st := gather(t, towertest.NewFake())
	st.Shares.Records = append(st.Shares.Records, tower.ShareRecord{Holder: "hdd/studio", Key: "framesnfs", Value: "name=FramesNfs path=Gallery%20Frames nfs=rw clients=*", Folder: "/mnt/hdd/studio/Gallery Frames"})
	got, err := tower.RenderFolderShares(st, "nfs", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "\"/mnt/hdd/studio/Gallery Frames\" *(rw,sync,no_subtree_check,all_squash,anonuid=65534,anongid=100)\n"; !strings.Contains(got, want) {
		t.Errorf("missing %q in\n%s", want, got)
	}
	if want := "\"/mnt/hdd/tank\" 192.0.2.0/24(rw,"; !strings.Contains(got, want) {
		t.Errorf("missing %q in\n%s", want, got)
	}
	if strings.Contains(got, "[") {
		t.Errorf("smb text in nfs file: %s", got)
	}
}

// exportfs -ra fails on a client given twice for one folder, and names are the same whatever their
// case: a record that repeats one is exported to it once.
func TestRenderFolderSharesNFSClientTwice(t *testing.T) {
	st := gather(t, towertest.NewFake())
	st.Shares.Records = []tower.ShareRecord{{Holder: "hdd/tank", Key: "t", Value: "name=t path=. nfs=ro clients=nas.lan;192.0.2.4;NAS.lan;192.0.2.4", Folder: "/mnt/hdd/tank"}}
	got, err := tower.RenderFolderShares(st, "nfs", nil)
	if err != nil {
		t.Fatal(err)
	}
	const opts = "(ro,sync,no_subtree_check,all_squash,anonuid=65534,anongid=100)"
	if want := "\"/mnt/hdd/tank\" nas.lan" + opts + " 192.0.2.4" + opts + "\n"; !strings.HasSuffix(got, want) {
		t.Errorf("got\n%s\nwant the line\n%s", got, want)
	}
}

func TestRenderFolderSharesLeavesOut(t *testing.T) {
	st := gather(t, towertest.NewFake())
	add := func(holder, key, value, folder string, missing bool) {
		st.Shares.Records = append(st.Shares.Records, tower.ShareRecord{Holder: holder, Key: key, Value: value, Folder: folder, Missing: missing})
	}
	add("hdd/studio", "bad", "name=Bad smb=bogus", "/mnt/hdd/studio", false)
	add("nvme/vms", "unmounted", "name=Unmounted smb=guest-rw nfs=rw clients=*", "/mnt/nvme/vms", false)
	add("hdd/studio", "gone", "name=Gone path=gone smb=guest-rw nfs=rw clients=*", "/mnt/hdd/studio/gone", true)
	add("hdd/studio", "moved", "name=Moved path=. smb=guest-rw nfs=rw clients=*", "/mnt/hdd/tank", false)
	add("hdd", "nest", "name=Nest path=. smb=guest-rw nfs=rw clients=*", "/mnt/hdd", false)
	add("hdd/studio", "ghost", "name=Ghost path=g owner=ghost smb=guest-rw nfs=rw clients=*", "/mnt/hdd/studio/g", false)
	add("hdd/studio", "music", "name=Music path=m1 smb=guest-rw", "/mnt/hdd/studio/m1", false)
	add("hdd/tank", "music", "name=music path=m2 smb=guest-rw", "/mnt/hdd/tank/m2", false)
	for _, proto := range []string{"smb", "nfs"} {
		got, err := tower.RenderFolderShares(st, proto, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, no := range []string{"Bad", "nvme/vms", "gone", "Moved", "Nest", "Ghost", "/mnt/hdd/studio/g\n", "/mnt/hdd\"", "/mnt/hdd\n", "m2"} {
			if strings.Contains(got, no) {
				t.Errorf("%s file holds %q:\n%s", proto, no, got)
			}
		}
		if proto == "smb" && (!strings.Contains(got, "[Music]\n\tpath = /mnt/hdd/studio/m1") || strings.Contains(got, "[music]")) {
			t.Errorf("music: first key must win:\n%s", got)
		}
	}
}

func TestRenderFolderSharesChange(t *testing.T) {
	st := gather(t, towertest.NewFake())
	// a new key: the folder is taken as present
	got, err := tower.RenderFolderShares(st, "smb", &tower.ShareChange{Holder: "hdd/studio", Key: "new", Value: "name=New path=new smb=guest-rw", Folder: "/mnt/hdd/studio/new"})
	if err != nil || !strings.Contains(got, "[New]\n\tpath = /mnt/hdd/studio/new\n") || !strings.Contains(got, "[Frames]") {
		t.Errorf("new: %v\n%s", err, got)
	}
	// an edited value
	got, err = tower.RenderFolderShares(st, "smb", &tower.ShareChange{Holder: "hdd/tank", Key: "tank", Value: "name=tank path=. smb=guest-rw", Folder: "/mnt/hdd/tank"})
	if err != nil || !strings.Contains(got, "[tank]\n\tpath = /mnt/hdd/tank\n\tforce user = nobody\n\tforce group = users\n\tguest ok = yes\n\tread only = no\n") || strings.Contains(got, "write list") {
		t.Errorf("edit: %v\n%s", err, got)
	}
	// a removed key
	got, err = tower.RenderFolderShares(st, "smb", &tower.ShareChange{Holder: "hdd/tank", Key: "tank"})
	if err != nil || strings.Contains(got, "[tank]") || !strings.Contains(got, "[Frames]") {
		t.Errorf("remove: %v\n%s", err, got)
	}
	// the state itself is not changed
	if len(st.Shares.Records) != 2 {
		t.Errorf("records changed: %+v", st.Shares.Records)
	}
	if _, err := tower.RenderFolderShares(st, "smb", &tower.ShareChange{Holder: "hdd/tank", Key: "x", Value: "name=x smb=bogus"}); err == nil {
		t.Error("a bad value rendered")
	}
	if _, err := tower.RenderFolderShares(st, "afp", nil); err == nil {
		t.Error("unknown protocol rendered")
	}
}

func TestGatherFolderShares(t *testing.T) {
	st := gather(t, towertest.NewFake())
	if len(st.Errors) != 0 {
		t.Fatalf("errors %v", st.Errors)
	}
	recs := st.Shares.Records
	if len(recs) != 2 || recs[0].Key != "frames" || recs[0].Holder != "hdd/studio" || recs[0].Folder != "/mnt/hdd/studio/Gallery Frames" ||
		recs[1].Key != "tank" || recs[1].Folder != "/mnt/hdd/tank" || recs[0].Missing || recs[1].Missing {
		t.Fatalf("%+v", recs)
	}
	if f := st.ShareFlag(recs[0]); f != "" {
		t.Errorf("flag %q", f)
	}
	if st.Shares.ImagePaths["studio"] != "/mnt/hdd/studio" {
		t.Errorf("%v", st.Shares.ImagePaths)
	}

	f := towertest.NewFake()
	f.Set(runner.Result{Stdout: []byte("missing /mnt/hdd/studio/Gallery Frames\ndir /mnt/hdd/tank\n")}, tower.ArgvFolders(towertest.ShareFolders)...)
	st, err := tower.Gather(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Shares.Records[0].Missing || st.Shares.Records[1].Missing {
		t.Errorf("%+v", st.Shares.Records)
	}
	if f := st.ShareFlag(st.Shares.Records[0]); f != "folder missing" {
		t.Errorf("flag %q", f)
	}

	// a failing folders round is a shares error and the state is still returned
	f = towertest.NewFake()
	f.Set(runner.Result{Exit: 3, Stderr: []byte("boom")}, tower.ArgvFolders(towertest.ShareFolders)...)
	st, err = tower.Gather(context.Background(), f)
	if err != nil || st.Errors["shares"] == "" || len(st.Datasets) == 0 {
		t.Errorf("%v %v", err, st.Errors)
	}
}

// The files open with a header naming the record they are written from.
func TestRenderFolderSharesHeader(t *testing.T) {
	st := gather(t, towertest.NewFake())
	const header = "# towerui writes this file from the towerui:share:* properties of the folder shares; do not edit.\n"
	for _, proto := range []string{"smb", "nfs"} {
		got, _ := tower.RenderFolderShares(st, proto, nil)
		if !strings.HasPrefix(got, header) {
			t.Errorf("%s: %q", proto, got)
		}
	}
}

// At a boot hdd is imported after nvme, and mounted after that: until a filesystem of it is, its
// records are not read, or read as not mounted, and a file rendered without its shares would lose
// them. They are taken over from the file, but for one that is known to be gone, and the shares of
// a pool that is up go by their records alone.
func TestRenderFolderSharesOfAPoolToCome(t *testing.T) {
	const (
		header    = "# towerui writes this file from the towerui:share:* properties of the folder shares; do not edit.\n"
		opts      = "\tforce user = nobody\n\tforce group = users\n\tguest ok = yes\n\tread only = no\n"
		movies    = "[Movies]\n\tpath = /mnt/nvme/Movies\n" + opts
		moviesNFS = "\"/mnt/nvme/Movies\" *(ro,sync,no_subtree_check,all_squash,anonuid=65534,anongid=100)\n"
		gone      = "[gone]\n\tpath = /mnt/nvme/gone\n" + opts
		goneNFS   = "\"/mnt/nvme/gone\" *(rw,sync,no_subtree_check,all_squash,anonuid=65534,anongid=100)\n"
	)
	fileSMB, fileNFS := strings.TrimPrefix(towertest.SMBFileText, header), strings.TrimPrefix(towertest.NFSFileText, header)
	i := strings.Index(fileSMB, "[tank]")
	frames, tank := fileSMB[:i], fileSMB[i:]
	drop := func(key string) func(*tower.State) {
		return func(st *tower.State) {
			st.Shares.Records = slices.DeleteFunc(st.Shares.Records, func(r tower.ShareRecord) bool { return r.Key == key })
		}
	}
	const absent, imported, mounted = "not imported", "imported, nothing mounted", "mounted"
	for _, c := range []struct {
		name, hdd, smb, nfs string // the files before, without their header
		set                 func(*tower.State)
		ch                  *tower.ShareChange
		wantSMB, wantNFS    string
	}{
		{name: "as the records have it, in another order", hdd: absent, smb: tank + movies + frames, nfs: fileNFS + moviesNFS,
			wantSMB: tank + movies + frames, wantNFS: fileNFS + moviesNFS},
		{name: "as the records have it, in another order", hdd: imported, smb: tank + movies + frames, nfs: fileNFS + moviesNFS,
			wantSMB: tank + movies + frames, wantNFS: fileNFS + moviesNFS},
		{name: "a share of the pool that is up is gone", hdd: absent, smb: frames + gone + tank + movies, nfs: goneNFS + fileNFS + moviesNFS,
			wantSMB: movies + frames + tank, wantNFS: moviesNFS + fileNFS},
		{name: "a share of the pool that is up is missing", hdd: absent, smb: frames + tank, nfs: fileNFS,
			wantSMB: movies + frames + tank, wantNFS: moviesNFS + fileNFS},
		{name: "a new share", hdd: absent, smb: frames + movies + tank, nfs: moviesNFS + fileNFS,
			ch:      &tower.ShareChange{Holder: "nvme", Key: "gone", Value: "name=gone path=gone smb=guest-rw nfs=rw clients=*", Folder: "/mnt/nvme/gone"},
			wantSMB: gone + movies + frames + tank, wantNFS: goneNFS + moviesNFS + fileNFS},
		{name: "a new share takes the name", hdd: absent, smb: frames + movies + tank, nfs: moviesNFS + fileNFS,
			ch:      &tower.ShareChange{Holder: "nvme", Key: "tank", Value: "name=Tank path=gone smb=guest-rw", Folder: "/mnt/nvme/gone"},
			wantSMB: movies + strings.Replace(gone, "[gone]", "[Tank]", 1) + frames, wantNFS: moviesNFS + fileNFS},
		{name: "towerOS takes the name", hdd: absent, smb: frames + movies + tank, nfs: moviesNFS + fileNFS,
			set:     func(st *tower.State) { st.Shares.Sections = append(st.Shares.Sections, "frames") },
			wantSMB: movies + tank, wantNFS: moviesNFS + fileNFS},
		{name: "unshared", hdd: imported, smb: frames + movies + tank, nfs: moviesNFS + fileNFS,
			ch:      &tower.ShareChange{Holder: "hdd/tank", Key: "tank", Folder: "/mnt/hdd/tank"},
			wantSMB: movies + frames, wantNFS: moviesNFS},
		{name: "unshared before the boot, the files not written", hdd: imported, smb: frames + movies + tank, nfs: moviesNFS + fileNFS,
			set: drop("tank"), wantSMB: movies + frames, wantNFS: moviesNFS},
		{name: "SMB or NFS alone by the records", hdd: imported, smb: frames + movies + tank, nfs: moviesNFS + "\"/mnt/hdd/studio/Gallery Frames\" *(ro)\n" + fileNFS,
			set: func(st *tower.State) {
				for i, r := range st.Shares.Records {
					st.Shares.Records[i].Value = strings.Replace(r.Value, "smb=guest-ro users=studio ", "", 1)
				}
			}, wantSMB: movies + frames, wantNFS: moviesNFS + fileNFS},
		{name: "the dataset deleted", hdd: mounted, smb: frames + movies + tank, nfs: moviesNFS + fileNFS,
			set: drop("tank"), wantSMB: frames + movies, wantNFS: moviesNFS},
	} {
		st := gather(t, towertest.NewFake())
		st.Shares.Records = append(st.Shares.Records, tower.ShareRecord{Holder: "nvme", Key: "movies", Value: "name=Movies path=Movies smb=guest-rw nfs=ro clients=*", Folder: "/mnt/nvme/Movies"})
		slices.SortFunc(st.Shares.Records, func(a, b tower.ShareRecord) int { return strings.Compare(a.Key, b.Key) })
		onHDD := func(d tower.Dataset) bool { return tower.Within(d.Name, "hdd") }
		switch c.hdd {
		case absent:
			st.Datasets = slices.DeleteFunc(st.Datasets, onHDD)
			st.Shares.Records = slices.DeleteFunc(st.Shares.Records, func(r tower.ShareRecord) bool { return tower.Within(r.Holder, "hdd") })
		case imported:
			for i, d := range st.Datasets {
				if onHDD(d) {
					st.Datasets[i].Mounted, st.Datasets[i].MountedOn = false, ""
				}
			}
		}
		st.Shares.SMBText, st.Shares.NFSText = header+c.smb, header+c.nfs
		if c.set != nil {
			c.set(st)
		}
		for proto, want := range map[string]string{"smb": header + c.wantSMB, "nfs": header + c.wantNFS} {
			if got, err := tower.RenderFolderShares(st, proto, c.ch); err != nil || got != want {
				t.Errorf("%s, hdd %s, %s: %v\n%s\nwant\n%s", c.name, c.hdd, proto, err, got, want)
			}
		}
	}
}

// The per-share options: a comment, hidden, an owner (force user and the account's own group),
// readers (read only, with the writers in the write list), a user named as writer and reader once.
func TestRenderFolderSharesOptions(t *testing.T) {
	st := gather(t, towertest.NewFake())
	st.Shares.Accounts = append(st.Shares.Accounts, tower.Account{Name: "anne", UID: 1004, GID: 100, Group: "users"})
	add := func(key, value string) {
		st.Shares.Records = []tower.ShareRecord{{Holder: "hdd/studio", Key: key, Value: value, Folder: "/mnt/hdd/studio"}}
	}
	for _, c := range []struct{ value, want string }{
		{"name=S2 path=. owner=studio smb=users users=studio readers=anne;bob comment=Family+photos browseable=no",
			"[S2]\n\tpath = /mnt/hdd/studio\n\tcomment = Family photos\n\tbrowseable = no\n\tforce user = studio\n\tforce group = users\n" +
				"\tguest ok = no\n\tread only = yes\n\tvalid users = studio anne bob\n\twrite list = studio\n"},
		{"name=S2 path=. smb=users readers=anne",
			"[S2]\n\tpath = /mnt/hdd/studio\n\tforce user = nobody\n\tforce group = users\n\tguest ok = no\n\tread only = yes\n\tvalid users = anne\n"},
		{"name=S2 path=. smb=users users=studio;bob readers=anne;studio;bob",
			"\tguest ok = no\n\tread only = yes\n\tvalid users = studio bob anne\n\twrite list = studio bob\n"},
		{"name=S2 path=. smb=guest-rw", "\tguest ok = yes\n\tread only = no\n"},
	} {
		add("s2", c.value)
		got, err := tower.RenderFolderShares(st, "smb", nil)
		if err != nil || !strings.Contains(got, c.want) {
			t.Errorf("%s: %v\n%s\nwant:\n%s", c.value, err, got, c.want)
		}
	}
	add("s2", "name=S2 path=. owner=studio nfs=rw clients=*.lan")
	got, _ := tower.RenderFolderShares(st, "nfs", nil)
	if want := "\"/mnt/hdd/studio\" *.lan(rw,sync,no_subtree_check,all_squash,anonuid=1002,anongid=100)\n"; !strings.Contains(got, want) {
		t.Errorf("nfs owner:\n%s\nwant:\n%s", got, want)
	}
}

// What smbd serves is what its file had, so who loses something is told from the file before a
// write and the one after it: a share gone from it with its record, or serving fewer people, another
// folder or as another owner. A section towerui did not write so is taken to give more than it reads
// as.
func TestSMBNarrowed(t *testing.T) {
	st := gather(t, towertest.NewFake())
	st.Shares.Accounts = append(st.Shares.Accounts, tower.Account{Name: "anne", UID: 1004, GID: 100, Group: "users"})
	file := func(values ...string) string {
		st.Shares.Records = nil
		for _, v := range values {
			s, err := tower.ParseShare(v)
			if err != nil {
				t.Fatal(err)
			}
			st.Shares.Records = append(st.Shares.Records, tower.ShareRecord{Holder: "hdd/tank", Key: tower.ShareKey(s.Name), Value: v, Folder: "/mnt/hdd/tank/" + s.Path})
		}
		text, err := tower.RenderFolderShares(st, "smb", nil)
		if err != nil || strings.Count(text, "[") != len(values) {
			t.Fatalf("%v\n%s", err, text)
		}
		return text
	}
	const a, b = "name=A path=a ", "name=B path=b "
	for _, c := range []struct {
		name, before string
		after        []string // the records
		want         []string
	}{
		{"nothing changes", file(a+"smb=guest-rw", b+"smb=guest-ro"), []string{a + "smb=guest-rw", b + "smb=guest-ro"}, nil},
		{"both gone", file(a+"smb=guest-rw", b+"smb=guest-ro"), []string{}, []string{"A", "B"}},
		{"no file", "", []string{a + "smb=guest-rw"}, nil},
		{"made read-only, the other gets a comment", file(a+"smb=guest-rw", b+"smb=guest-ro"), []string{a + "smb=guest-ro", b + "smb=guest-ro comment=x browseable=no"}, []string{"A"}},
		{"guests shut out", file(a + "smb=guest-ro users=anne"), []string{a + "smb=users users=anne"}, []string{"A"}},
		{"a writer less", file(a + "smb=guest-ro users=anne;bob"), []string{a + "smb=guest-ro users=anne"}, []string{"A"}},
		{"a member less", file(a + "smb=users users=anne;bob"), []string{a + "smb=users users=anne"}, []string{"A"}},
		{"a member only reads", file(a + "smb=users users=anne;bob"), []string{a + "smb=users users=anne readers=bob"}, []string{"A"}},
		{"a reader less", file(a + "smb=users users=anne readers=bob"), []string{a + "smb=users users=anne"}, []string{"A"}},
		{"a member more", file(a + "smb=users users=anne"), []string{a + "smb=users users=anne;bob"}, nil},
		{"a reader more", file(a + "smb=users users=anne"), []string{a + "smb=users users=anne readers=bob"}, nil},
		{"a reader writes", file(a + "smb=users users=anne readers=bob"), []string{a + "smb=users users=anne;bob"}, nil},
		{"opened to all", file(a + "smb=users users=anne"), []string{a + "smb=guest-rw"}, nil},
		{"another owner", file(a + "smb=guest-rw"), []string{a + "smb=guest-rw owner=anne"}, []string{"A"}},
		{"another folder", file(a + "smb=guest-rw"), []string{"name=A path=c smb=guest-rw"}, []string{"A"}},
		{"another case of the name", file(a + "smb=guest-rw"), []string{"name=a path=a smb=guest-rw"}, nil},
		{"by hand: a section of its own", "[My Share]\npath=/srv\n" + file(a+"smb=guest-rw"), []string{a + "smb=guest-rw"}, []string{"My Share"}},
		{"by hand: an option of its own", file(a+"smb=guest-ro") + "\twritable = yes\n", []string{a + "smb=guest-ro"}, []string{"A"}},
		{"by hand: writable", strings.Replace(file(a+"smb=guest-ro"), "read only = yes", "read only=no", 1), []string{a + "smb=guest-ro"}, []string{"A"}},
		{"by hand: no newline at the end", strings.TrimSuffix(file(a+"smb=guest-rw"), "\n"), []string{a + "smb=guest-ro"}, []string{"A"}},
		{"by hand: a comment, and no newline at the end", file(a+"smb=guest-ro") + "\n# mine", []string{a + "smb=guest-ro"}, nil},
	} {
		after := file(c.after...)
		st.Shares.SMBText = c.before
		if got := tower.SMBNarrowed(st, nil, after); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q\n%s\nto\n%s", c.name, got, c.want, c.before, after)
		}
	}
}
