package tower_test

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

func runShareFolder(t *testing.T, proto, holder, key, value, file, folder, base, mode string, create bool, text string) (runner.Result, error) {
	t.Helper()
	argv := tower.ArgvShareFolder(proto, holder, key, value, file, folder, base, mode, create, "65534:100", "", false)
	return runner.Local{}.Run(context.Background(), argv, []byte(text))
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func TestShareFolderCreates(t *testing.T) {
	root, calls := stubRoot(t)
	base := filepath.Join(root, "mnt/hdd/tank")
	mustWrite(t, filepath.Join(base, ".keep"), "")
	value := "name=x path=New/Sub smb=guest-ro"
	res, err := runShareFolder(t, "smb", "hdd/tank", "x", value, tower.DefaultSMBFile, "/mnt/hdd/tank/New/Sub", "/mnt/hdd/tank", tower.ModeKeep, true, "# t\n")
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	for _, d := range []string{"New", "New/Sub"} {
		if m := permOf(t, filepath.Join(base, d)); m != 0o775 {
			t.Fatalf("%s mode %o, want 0775", d, m)
		}
	}
	inOrder(t, calls(), "chown 65534:100 . in "+base+"/New\n", "chown 65534:100 . in "+base+"/New/Sub\n",
		"zfs set towerui:share:x="+value+" hdd/tank\n", "testparm -s ")
}

func TestShareFolderNoCreate(t *testing.T) {
	root, calls := stubRoot(t)
	base := filepath.Join(root, "mnt/hdd/tank")
	mustWrite(t, filepath.Join(base, ".keep"), "")
	res, _ := runShareFolder(t, "smb", "hdd/tank", "x", "name=x path=New/Sub smb=guest-ro", tower.DefaultSMBFile, "/mnt/hdd/tank/New/Sub", "/mnt/hdd/tank", tower.ModeKeep, false, "# t\n")
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	if isDir(filepath.Join(base, "New")) {
		t.Fatal("a folder was created without create")
	}
	if strings.Contains(calls(), "zfs ") || strings.Contains(calls(), "chown") {
		t.Fatalf("calls %q", calls())
	}
}

func TestShareFolderSymlink(t *testing.T) {
	root, calls := stubRoot(t)
	base := filepath.Join(root, "mnt/hdd/tank")
	mustWrite(t, filepath.Join(base, ".keep"), "")
	if err := os.Symlink("/etc", filepath.Join(base, "Link")); err != nil {
		t.Fatal(err)
	}
	res, _ := runShareFolder(t, "smb", "hdd/tank", "x", "name=x", tower.DefaultSMBFile, "/mnt/hdd/tank/Link/x", "/mnt/hdd/tank", tower.ModeKeep, true, "# t\n")
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: /mnt/hdd/tank/Link is a symlink") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	if strings.Contains(calls(), "zfs ") {
		t.Fatalf("calls %q", calls())
	}
	// a plain file on the way is refused too
	mustWrite(t, filepath.Join(base, "File"), "x")
	res, _ = runShareFolder(t, "smb", "hdd/tank", "x", "name=x", tower.DefaultSMBFile, "/mnt/hdd/tank/File/x", "/mnt/hdd/tank", tower.ModeKeep, true, "# t\n")
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "/mnt/hdd/tank/File is not a directory") {
		t.Fatalf("file: exit %d stderr %s", res.Exit, res.Stderr)
	}
}

func TestShareFolderOutsideBase(t *testing.T) {
	root, calls := stubRoot(t)
	mustWrite(t, filepath.Join(root, "mnt/hdd/tank/.keep"), "")
	mustWrite(t, filepath.Join(root, "mnt/hdd/other/.keep"), "")
	for _, folder := range []string{"/mnt/hdd/other", "/mnt/hdd/tankx", "/mnt/hdd/tank/../other", "mnt/hdd/tank"} {
		res, _ := runShareFolder(t, "smb", "hdd/tank", "x", "name=x", tower.DefaultSMBFile, folder, "/mnt/hdd/tank", tower.ModeKeep, true, "# t\n")
		if res.Exit != 2 {
			t.Fatalf("%s: exit %d stderr %s", folder, res.Exit, res.Stderr)
		}
	}
	if strings.Contains(calls(), "zfs ") {
		t.Fatalf("calls %q", calls())
	}
}

func TestShareFolderMode(t *testing.T) {
	root, calls := stubRoot(t)
	folder := filepath.Join(root, "mnt/hdd/tank/M")
	mustWrite(t, filepath.Join(folder, ".keep"), "")
	os.Chmod(folder, 0o755)
	keptFile := root + "/calls.log.sharemode.m.hdd_tank"
	run := func(value, mode string) runner.Result {
		t.Helper()
		res, err := runShareFolder(t, "smb", "hdd/tank", "m", value, tower.DefaultSMBFile, "/mnt/hdd/tank/M", "/mnt/hdd/tank", mode, false, "# t\n")
		if err != nil || res.Exit != 0 {
			t.Fatalf("%s: exit %d err %v stderr %s", mode, res.Exit, err, res.Stderr)
		}
		return res
	}
	run("name=m path=M smb=guest-rw", tower.ModeWritable)
	inOrder(t, calls(), "zfs set towerui:share:m=name=m path=M smb=guest-rw hdd/tank\n", "zfs get -H -o value -s local towerui:sharemode:m hdd/tank\n", "zfs set towerui:sharemode:m=755 hdd/tank\n")
	if m := permOf(t, folder); m != 0o777 {
		t.Fatalf("mode %o, want 0777", m)
	}
	if got, _ := readFile(t, keptFile); got != "755\n" {
		t.Fatalf("kept %q", got)
	}
	// the kept mode is found, so a second writable run sets nothing new
	before := calls()
	run("name=m path=M smb=guest-rw", tower.ModeWritable)
	if strings.Contains(strings.TrimPrefix(calls(), before), "towerui:sharemode:m=") {
		t.Fatalf("second writable kept again: %q", strings.TrimPrefix(calls(), before))
	}
	// restore: the mode is back and the property goes
	before = calls()
	run("name=m path=M smb=guest-ro", tower.ModeRestore)
	inOrder(t, strings.TrimPrefix(calls(), before), "zfs get -H -o value -s local towerui:sharemode:m hdd/tank\n", "zfs inherit towerui:sharemode:m hdd/tank\n")
	if m := permOf(t, folder); m != 0o755 {
		t.Fatalf("restored %o, want 0755", m)
	}
	if _, err := os.Stat(keptFile); err == nil {
		t.Fatal("the kept mode survived the restore")
	}
}

// A mode that cannot be put back does not stop the run: the record is written, or gone, so the file
// goes in and the clients are cut off, and the run warns of the mode. An unshare drops the kept
// mode, which nothing would read again but a later share of the same key; an edit keeps it.
func TestShareFolderModeTroubleEndsTheShare(t *testing.T) {
	const why = "WARN: /mnt/hdd/tank/M does not get back its mode from before: "
	for name, c := range map[string]struct {
		value, kept, fail string
		warn              string
		keeps             bool
	}{
		"unshare, not a mode":           {"", "u+s", "", why + "towerui:sharemode:m on hdd/tank is not a mode: u+s\n", false},
		"unshare, zfs get fails":        {"", "755", "zfs:get", why + "zfs get towerui:sharemode:m on hdd/tank failed\n", false},
		"unshare, chmod fails":          {"", "755", "chmod:755", why + "chmod 755: stub: chmod 755 failed\n", false},
		"unshare, the kept mode stays":  {"", "755", "zfs:inherit:mode", "WARN: zfs inherit towerui:sharemode:m on hdd/tank: ", true},
		"made read-only, chmod fails":   {"name=m path=M smb=guest-ro", "755", "chmod:755", why + "chmod 755: stub: chmod 755 failed\n", true},
		"made read-only, not a mode":    {"name=m path=M smb=guest-ro", "u+s", "", why + "towerui:sharemode:m on hdd/tank is not a mode: u+s\n", true},
		"the holder's mount point gone": {"", "755", "mountpoint:-q zfs:inherit:mode", "WARN: zfs inherit towerui:sharemode:m on hdd/tank: ", true},
	} {
		t.Run(name, func(t *testing.T) {
			root, calls := stubRoot(t)
			folder := filepath.Join(root, "mnt/hdd/tank/M")
			mustMkdir(t, folder, 0o777)
			keptFile := root + "/calls.log.sharemode.m.hdd_tank"
			mustWrite(t, keptFile, c.kept+"\n")
			stubFirst(t, "chmod", `case "$1" in 755) case " $STUB_FAIL " in *" chmod:755 "*) echo "stub: chmod 755 failed" >&2; exit 1 ;; esac ;; esac`)
			stubFirst(t, "zfs", `case "$1 $2 $STUB_FAIL" in "inherit towerui:sharemode:"*zfs:inherit:mode*) echo "stub: pool is suspended" >&2; exit 1 ;; esac`)
			t.Setenv("STUB_FAIL", c.fail)
			argv := tower.ArgvShareFolder("smb", "hdd/tank", "m", c.value, tower.DefaultSMBFile, "/mnt/hdd/tank/M", "/mnt/hdd/tank", tower.ModeRestore, false, "65534:100", "m", false)
			res, err := runner.Local{}.Run(context.Background(), argv, []byte("# t\n"))
			if err != nil || res.Exit != 0 || !strings.Contains(string(res.Stderr), c.warn) {
				t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
			}
			if got, _ := readFile(t, filepath.Join(root, tower.DefaultSMBFile)); got != "# t\n" {
				t.Errorf("the file is %q", got)
			}
			inOrder(t, calls(), "smbcontrol smbd reload-config\n", "smbcontrol smbd close-share m\n")
			if fileExists(keptFile) != c.keeps {
				t.Errorf("the kept mode is there: %v, want %v", !c.keeps, c.keeps)
			}
		})
	}
	// a record that cannot be removed leaves everything as it was
	root, calls := stubRoot(t)
	mustMkdir(t, filepath.Join(root, "mnt/hdd/tank/M"), 0o777)
	t.Setenv("STUB_FAIL", "zfs:inherit")
	res, _ := runShareFolder(t, "smb", "hdd/tank", "m", "", tower.DefaultSMBFile, "/mnt/hdd/tank/M", "/mnt/hdd/tank", tower.ModeRestore, false, "# t\n")
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: zfs inherit towerui:share:m on hdd/tank: stub: zfs inherit failed") || strings.Contains(calls(), "testparm") {
		t.Errorf("the record stays: exit %d stderr %s", res.Exit, res.Stderr)
	}
}

// stubFirst puts first on PATH a tool that runs body, which may exit, then the real one or the stub.
func stubFirst(t *testing.T, tool, body string) {
	t.Helper()
	bin := t.TempDir()
	rest := os.Getenv("PATH")
	mustWrite(t, filepath.Join(bin, tool), "#!/bin/sh\n"+body+"\nPATH="+runner.Quote(rest)+"\nexec "+tool+" \"$@\"\n")
	if err := os.Chmod(filepath.Join(bin, tool), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+rest)
}

func TestShareFolderUnshareUnmounted(t *testing.T) {
	_, calls := stubRoot(t)
	res, err := runShareFolder(t, "smb", "hdd/tank", "m", "", tower.DefaultSMBFile, "/mnt/hdd/tank/M", "/mnt/hdd/tank", tower.ModeRestore, false, "# t\n")
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	inOrder(t, calls(), "zfs inherit towerui:share:m hdd/tank\n", "zfs inherit towerui:sharemode:m hdd/tank\n")
	if !strings.Contains(string(res.Stdout), "the kept mode is dropped") {
		t.Fatalf("stdout %q", res.Stdout)
	}
}

func TestShareFolderSpaces(t *testing.T) {
	root, calls := stubRoot(t)
	base := filepath.Join(root, "mnt/hdd/studio")
	mustWrite(t, filepath.Join(base, ".keep"), "")
	value := "name=frames path=Gallery%20Frames smb=guest-ro"
	res, err := runShareFolder(t, "smb", "hdd/studio", "frames", value, tower.DefaultSMBFile, "/mnt/hdd/studio/Gallery Frames", "/mnt/hdd/studio", tower.ModeKeep, true, "# t\n")
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	if !isDir(filepath.Join(base, "Gallery Frames")) {
		t.Fatal("the folder with a space was not created")
	}
	inOrder(t, calls(), "chown 65534:100 . in "+base+"/Gallery Frames\n", "zfs set towerui:share:frames="+value+" hdd/studio\n")
}

func TestShareFolderFileOnly(t *testing.T) {
	root, calls := stubRoot(t)
	nfsdUp(t, root)
	text := "# towerui\n\"/mnt/hdd/tank/M\" *(rw)\n"
	res, err := runShareFolder(t, "nfs", "", "", "", tower.DefaultNFSFile, "", "", tower.ModeKeep, false, text)
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	if got, _ := readFile(t, filepath.Join(root, "var/lib/nfs/shares.exports")); got != text {
		t.Fatalf("file %q", got)
	}
	if c := calls(); strings.Contains(c, "zfs ") || strings.Contains(c, "chown") || !strings.Contains(c, "exportfs -ra\n") {
		t.Fatalf("calls %q", c)
	}
}

// stubExportfs puts first on PATH an exportfs that takes every export of the file but complains, as
// nfs-utils 2.6.4 does, of each line that names "twice", and exits 1 then; with exit set it dies so
// at the first call, saying nothing.
func stubExportfs(t *testing.T, root string, exit int) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
printf 'exportfs %s\n' "$*" >> "$STUB_LOG"
if [ ` + strconv.Itoa(exit) + ` != 0 ] && [ ! -e "$STUB_LOG.died" ]; then : > "$STUB_LOG.died"; exit ` + strconv.Itoa(exit) + `; fi
sed -n 's/^"\(.*\)" .*twice.*/exportfs: duplicated export entries:\nexportfs: \ttwice:\1/p' "$TOWERUI_R` + tower.DefaultNFSFile + `" > "$STUB_LOG.said"
sed -n 's/^".*" \(nohost\)(.*/exportfs: Failed to resolve \1/p' "$TOWERUI_R` + tower.DefaultNFSFile + `" >&2
cat "$STUB_LOG.said" >&2
[ ! -s "$STUB_LOG.said" ]
`
	mustWrite(t, filepath.Join(bin, "exportfs"), script)
	if err := os.Chmod(filepath.Join(bin, "exportfs"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

// exportfs takes every export it can before it fails on one. So the previous file comes back only
// for a new or edited share that adds a complaint: an unshare, or the sweep, keeps the new file, or
// the share it ends would stay exported because of another's, and a complaint the previous file has
// too is another share's, which must not hold up this one. An exportfs that died took nothing. A
// client it cannot resolve is no failure to it, and is said all the same: nothing is exported there.
func TestShareFolderNFSRejected(t *testing.T) {
	const (
		header = "# towerui writes this file from the towerui:share:* properties of the folder shares; do not edit.\n"
		good   = "\"/mnt/hdd/good\" *(ro)\n"
		bad    = "\"/mnt/hdd/bad\" twice(ro) twice(ro)\n"
		worse  = "\"/mnt/hdd/worse\" twice(ro) twice(ro)\n"
		nohost = "\"/mnt/hdd/nohost\" nohost(ro)\n"
	)
	for name, c := range map[string]struct {
		prev, text string
		back       bool
		exit       int // of an exportfs that dies
		kept       bool
	}{
		"a change Tower takes":                 {header + good, header, true, 0, true},
		"a change that adds a complaint":       {header + good, header + bad + good, true, 0, false},
		"one more, beside another share's":     {header + bad, header + bad + worse, true, 0, false},
		"a change beside another share's":      {header + bad, header + bad + good, true, 0, true},
		"a client that does not resolve":       {header + good, header + good + nohost, true, 0, true},
		"one beside another share's":           {header + bad, header + bad + nohost, true, 0, true},
		"an unshare beside another share's":    {header + good, header + bad, false, 0, true},
		"a change under an exportfs that dies": {header + good, header, true, 137, false},
		"the sweep under one":                  {header + good, header, false, 137, false},
		"no file before":                       {"", header + bad, true, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := stubRoot(t)
			nfsdUp(t, root)
			stubExportfs(t, root, c.exit)
			file := filepath.Join(root, tower.DefaultNFSFile)
			if c.prev != "" {
				mustWrite(t, file, c.prev)
			}
			argv := tower.ArgvShareFolder("nfs", "", "", "", tower.DefaultNFSFile, "", "", tower.ModeKeep, false, "", "", c.back)
			res, err := runner.Local{}.Run(context.Background(), argv, []byte(c.text))
			if err != nil {
				t.Fatal(err)
			}
			want := c.text
			if !c.kept {
				want = cmp.Or(c.prev, header)
			}
			if got, _ := readFile(t, file); got != want {
				t.Errorf("the file is\n%s\nwant\n%s", got, want)
			}
			if fail := res.Exit == 1 && strings.Contains(string(res.Stderr), "FAILED: exportfs -ra rejected the new exports"); fail == c.kept {
				t.Errorf("exit %d stderr %s", res.Exit, res.Stderr)
			}
			if warn := strings.Contains(string(res.Stderr), "WARN: exportfs"); warn != (c.kept && (strings.Contains(c.text, "twice") || strings.Contains(c.text, "nohost"))) {
				t.Errorf("exit %d stderr %s", res.Exit, res.Stderr)
			}
			for _, f := range []string{file + ".tmp", file + ".prev"} {
				if fileExists(f) {
					t.Errorf("%s is left behind", f)
				}
			}
		})
	}
}

func TestShareFolderNFSDown(t *testing.T) {
	root, calls := stubRoot(t)
	res, _ := runShareFolder(t, "nfs", "", "", "", tower.DefaultNFSFile, "", "", tower.ModeKeep, false, "# t\n")
	if res.Exit != 0 || !strings.Contains(string(res.Stdout), "nfsd is down") || strings.Contains(calls(), "exportfs") {
		t.Fatalf("exit %d stdout %s calls %q", res.Exit, res.Stdout, calls())
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/nfs")); err == nil {
		t.Fatal("wrote under /var/lib/nfs with nfsd down")
	}
}

func TestShareFolderRefuses(t *testing.T) {
	_, calls := stubRoot(t)
	for name, argv := range map[string][]string{
		"proto":    tower.ArgvShareFolder("ftp", "", "", "", tower.DefaultSMBFile, "", "", "", false, "", "", false),
		"key":      tower.ArgvShareFolder("smb", "hdd/tank", "a b", "v", tower.DefaultSMBFile, "/mnt/hdd/tank", "/mnt/hdd/tank", "", false, "", "", false),
		"mode":     tower.ArgvShareFolder("smb", "hdd/tank", "x", "v", tower.DefaultSMBFile, "/mnt/hdd/tank", "/mnt/hdd/tank", "bogus", false, "", "", false),
		"modeless": tower.ArgvShareFolder("smb", "", "", "", tower.DefaultSMBFile, "", "", tower.ModeWritable, false, "", "", false),
		"owner":    tower.ArgvShareFolder("smb", "hdd/tank", "x", "v", tower.DefaultSMBFile, "/mnt/hdd/tank/N", "/mnt/hdd/tank", "", true, "root", "", false),
	} {
		res, err := runner.Local{}.Run(context.Background(), argv, []byte("# t\n"))
		if err != nil || res.Exit != 2 {
			t.Fatalf("%s: exit %d err %v stderr %s", name, res.Exit, err, res.Stderr)
		}
	}
	if strings.Contains(calls(), "zfs ") {
		t.Fatalf("calls %q", calls())
	}
}

// A Tower without Samba has no testparm to check the file with and no smbd to tell: the file is
// written all the same, so that an unshared share is not in it when Samba comes, and nothing is
// said of smbd. A testparm that is there and rejects the file still counts.
func TestShareFolderWithoutSamba(t *testing.T) {
	stubs, err := filepath.Abs("testdata/stubs")
	if err != nil {
		t.Fatal(err)
	}
	root, _ := stubRoot(t)
	bin := t.TempDir()
	for _, tool := range []string{"zfs", "mountpoint", "chown"} {
		if err := os.Symlink(filepath.Join(stubs, tool), filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", strings.Replace(os.Getenv("PATH"), stubs, bin, 1))
	if p, err := exec.LookPath("testparm"); err == nil {
		t.Skipf("this host has Samba (%s)", p)
	}
	mustMkdir(t, filepath.Join(root, "mnt/hdd/tank/M"), 0o755)
	for _, c := range []struct{ value, mode, text string }{
		{"name=M path=M nfs=rw clients=*", tower.ModeWritable, "# t\n"},
		{"", tower.ModeRestore, "# after the unshare\n"},
	} {
		argv := tower.ArgvShareFolder("smb", "hdd/tank", "m", c.value, tower.DefaultSMBFile, "/mnt/hdd/tank/M", "/mnt/hdd/tank", c.mode, false, "", "m", false)
		res, err := runner.Local{}.Run(context.Background(), argv, []byte(c.text))
		if err != nil || res.Exit != 0 || strings.Contains(string(res.Stderr), "WARN") {
			t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
		}
		if got, _ := readFile(t, filepath.Join(root, tower.DefaultSMBFile)); got != c.text {
			t.Errorf("the file is %q, want %q", got, c.text)
		}
	}
	if res, _ := runShareFolder(t, "smb", "hdd/tank", "m", "", "", "/mnt/hdd/tank/M", "/mnt/hdd/tank", tower.ModeRestore, false, "# t\n"); res.Exit != 2 {
		t.Errorf("no file: exit %d", res.Exit)
	}
}

// A share whose holder has no mount point (mountpoint=none or legacy) has no folder either, and a
// key set by hand may hold a colon: both can be unshared, the kept mode dropped. A share is still
// not made without its folder.
func TestShareFolderUnshareWithoutAFolder(t *testing.T) {
	for _, mode := range []string{tower.ModeRestore, tower.ModeKeep} {
		root, calls := stubRoot(t)
		res, err := runShareFolder(t, "smb", "hdd/tank", "a:b", "", tower.DefaultSMBFile, "", "", mode, false, "# t\n")
		if err != nil || res.Exit != 0 {
			t.Fatalf("%q: exit %d err %v stderr %s", mode, res.Exit, err, res.Stderr)
		}
		inOrder(t, calls(), "zfs inherit towerui:share:a:b hdd/tank\n", "zfs inherit towerui:sharemode:a:b hdd/tank\n")
		if note := strings.Contains(string(res.Stdout), "NOTE: hdd/tank is not mounted; the kept mode is dropped"); note != (mode == tower.ModeRestore) {
			t.Errorf("%q: stdout %q", mode, res.Stdout)
		}
		if got, _ := readFile(t, filepath.Join(root, tower.DefaultSMBFile)); got != "# t\n" {
			t.Errorf("%q: file %q", mode, got)
		}
	}
	for _, c := range []struct{ folder, base string }{{"", ""}, {"/mnt/hdd/tank", ""}, {"", "/mnt/hdd/tank"}} {
		_, calls := stubRoot(t)
		res, _ := runShareFolder(t, "smb", "hdd/tank", "a", "name=a", tower.DefaultSMBFile, c.folder, c.base, tower.ModeKeep, true, "# t\n")
		if res.Exit != 2 || strings.Contains(calls(), "zfs ") {
			t.Errorf("%+v: exit %d calls %q", c, res.Exit, calls())
		}
	}
}

// A holder that is not mounted has an empty directory on Tower's RAM root for a mount point: a
// share made then is refused with nothing written, while an unshare still goes through and drops
// the kept mode it cannot restore.
func TestShareFolderBaseNotMounted(t *testing.T) {
	root, calls := stubRoot(t)
	base := filepath.Join(root, "mnt/hdd/tank")
	mustWrite(t, filepath.Join(base, "M/.keep"), "")
	t.Setenv("STUB_FAIL", "mountpoint:-q")
	for _, mode := range []string{tower.ModeKeep, tower.ModeWritable} {
		res, _ := runShareFolder(t, "smb", "hdd/tank", "x", "name=x", tower.DefaultSMBFile, "/mnt/hdd/tank/New", "/mnt/hdd/tank", mode, true, "# t\n")
		if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: /mnt/hdd/tank is not a mount point") {
			t.Fatalf("%q: exit %d stderr %s", mode, res.Exit, res.Stderr)
		}
	}
	if isDir(filepath.Join(base, "New")) || permOf(t, filepath.Join(base, "M")) != 0o755 {
		t.Fatal("something was written under an unmounted holder")
	}
	if c := calls(); strings.Contains(c, "zfs ") || strings.Contains(c, "chown") {
		t.Fatalf("calls %q", c)
	}
	// the unshare, with the folder there (RAM root) all the same: the property and the kept mode go, the folder is left alone
	os.Chmod(filepath.Join(base, "M"), 0o777)
	res, err := runShareFolder(t, "smb", "hdd/tank", "m", "", tower.DefaultSMBFile, "/mnt/hdd/tank/M", "/mnt/hdd/tank", tower.ModeRestore, false, "# t\n")
	if err != nil || res.Exit != 0 || !strings.Contains(string(res.Stdout), "the kept mode is dropped") {
		t.Fatalf("unshare: exit %d err %v stdout %s stderr %s", res.Exit, err, res.Stdout, res.Stderr)
	}
	inOrder(t, calls(), "zfs inherit towerui:share:m hdd/tank\n", "zfs inherit towerui:sharemode:m hdd/tank\n")
	if permOf(t, filepath.Join(base, "M")) != 0o777 {
		t.Fatal("the unshare changed the mode of a folder on an unmounted holder")
	}
}

// An SMB write: a reload failure is only a warning, testparm rejecting the text leaves the old
// file and the record already written, and the file is not left beside a temp copy.
func TestShareFolderSMBFile(t *testing.T) {
	root, calls := stubRoot(t)
	file := filepath.Join(root, "var/lib/samba/shares.conf")
	mustWrite(t, file, "old\n")
	mustWrite(t, filepath.Join(root, "mnt/hdd/tank/.keep"), "")
	t.Setenv("STUB_FAIL", "smbcontrol:smbd")
	res, err := runShareFolder(t, "smb", "hdd/tank", "x", "name=x path=. smb=guest-ro", tower.DefaultSMBFile, "/mnt/hdd/tank", "/mnt/hdd/tank", tower.ModeKeep, false, "# towerui\n")
	if err != nil || res.Exit != 0 || !strings.Contains(string(res.Stderr), "WARN: smbd not reloaded") {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	if got, mode := readFile(t, file); got != "# towerui\n" || mode != 0o644 {
		t.Fatalf("file %q %o", got, mode)
	}
	if fileExists(file + ".tmp") {
		t.Fatal("the temp file was left behind")
	}
	t.Setenv("STUB_FAIL", "testparm:-s")
	res, err = runShareFolder(t, "smb", "hdd/tank", "x", "name=x path=. smb=guest-rw", tower.DefaultSMBFile, "/mnt/hdd/tank", "/mnt/hdd/tank", tower.ModeKeep, false, "bogus = 1\n")
	if err != nil || res.Exit != 1 || !strings.Contains(string(res.Stderr), "testparm rejects") {
		t.Fatalf("testparm: exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	if got, _ := readFile(t, file); got != "# towerui\n" {
		t.Fatalf("file changed on a rejected render: %q", got)
	}
	inOrder(t, calls(), "zfs set towerui:share:x=name=x path=. smb=guest-rw hdd/tank\n")
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// An unshare restores the kept mode only on the folder itself: a folder swapped for a symlink (to
// a file or a directory), a symlink in a middle component, or a component that is a mount point
// (another dataset mounted on the way) counts as not there. The property and the kept mode go, a
// NOTE says why, and nothing outside the folder is chmod-ed (final review I1).
func TestShareFolderUnshareNotThere(t *testing.T) {
	for name, c := range map[string]struct {
		set    func(t *testing.T, root, base string) (target string, mode os.FileMode)
		folder string
		why    string
	}{
		"symlinked file": {func(t *testing.T, root, base string) (string, os.FileMode) {
			secret := filepath.Join(root, "etc/shadow")
			mustWrite(t, secret, "root:x\n")
			os.Chmod(secret, 0o600)
			mustSymlink(t, secret, filepath.Join(base, "M"))
			return secret, 0o600
		}, "/mnt/hdd/tank/M", "/mnt/hdd/tank/M is a symlink"},
		"symlinked directory": {func(t *testing.T, root, base string) (string, os.FileMode) {
			dir := filepath.Join(root, "etc/ssh")
			mustMkdir(t, dir, 0o700)
			mustSymlink(t, dir, filepath.Join(base, "M"))
			return dir, 0o700
		}, "/mnt/hdd/tank/M", "/mnt/hdd/tank/M is a symlink"},
		"symlink in a middle component": {func(t *testing.T, root, base string) (string, os.FileMode) {
			dir := filepath.Join(root, "etc/ssh")
			mustMkdir(t, filepath.Join(dir, "M"), 0o700)
			mustSymlink(t, dir, filepath.Join(base, "A"))
			return filepath.Join(dir, "M"), 0o700
		}, "/mnt/hdd/tank/A/M", "/mnt/hdd/tank/A is a symlink"},
		"mount point on the way": {func(t *testing.T, root, base string) (string, os.FileMode) {
			t.Setenv("STUB_MOUNTPOINTS", "/mnt/hdd|/mnt/hdd/tank|/mnt/hdd/tank/A")
			dir := filepath.Join(base, "A/M")
			mustMkdir(t, dir, 0o777)
			return dir, 0o777
		}, "/mnt/hdd/tank/A/M", "/mnt/hdd/tank/A is a mount point"},
	} {
		t.Run(name, func(t *testing.T) {
			root, calls := stubRoot(t)
			base := filepath.Join(root, "mnt/hdd/tank")
			mustWrite(t, filepath.Join(base, ".keep"), "")
			target, mode := c.set(t, root, base)
			keptFile := root + "/calls.log.sharemode.m.hdd_tank"
			mustWrite(t, keptFile, "755\n")
			res, err := runShareFolder(t, "smb", "hdd/tank", "m", "", tower.DefaultSMBFile, c.folder, "/mnt/hdd/tank", tower.ModeRestore, false, "# t\n")
			if err != nil || res.Exit != 0 {
				t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
			}
			if m := permOf(t, target); m != mode {
				t.Fatalf("the unshare chmod-ed %s through the folder: %o, want %o", target, m, mode)
			}
			if fileExists(keptFile) {
				t.Fatal("the kept mode survived an unshare that could not restore it")
			}
			if out := string(res.Stdout); !strings.Contains(out, "NOTE: "+c.why) || !strings.Contains(out, "the kept mode is dropped") {
				t.Fatalf("stdout %q", out)
			}
			inOrder(t, calls(), "zfs inherit towerui:share:m hdd/tank\n", "zfs inherit towerui:sharemode:m hdd/tank\n")
		})
	}
}

// Every chmod of the folder goes through a cd into it and a pwd -P that must name it: the folder
// swapped for a symlink after the walk (here while zfs runs, between the walk and the chmod) is
// never followed, for a writable share or an unshare's restore (final review I1).
func TestShareFolderModeSwapped(t *testing.T) {
	for _, c := range []struct{ value, mode string }{
		{"name=m path=M smb=guest-rw", tower.ModeWritable},
		{"", tower.ModeRestore},
	} {
		root, _ := stubRoot(t)
		base := filepath.Join(root, "mnt/hdd/tank")
		mustMkdir(t, filepath.Join(base, "M"), 0o755)
		secret := filepath.Join(root, "etc/shadow")
		mustWrite(t, secret, "root:x\n")
		os.Chmod(secret, 0o600)
		mustWrite(t, root+"/calls.log.sharemode.m.hdd_tank", "750\n")
		t.Setenv("STUB_HOOK", "zfs:get")
		t.Setenv("STUB_HOOK_CMD", "mv '"+base+"/M' '"+base+"/M.old' && ln -s '"+secret+"' '"+base+"/M'")
		res, err := runShareFolder(t, "smb", "hdd/tank", "m", c.value, tower.DefaultSMBFile, "/mnt/hdd/tank/M", "/mnt/hdd/tank", c.mode, false, "# t\n")
		if err != nil || res.Exit != 0 {
			t.Fatalf("%s: exit %d err %v stderr %s", c.mode, res.Exit, err, res.Stderr)
		}
		if !fileExists(base + "/M.old") {
			t.Fatalf("%s: the hook did not swap the folder", c.mode)
		}
		if m := permOf(t, secret); m != 0o600 {
			t.Fatalf("%s: the chmod followed the swapped-in symlink: %s is %o", c.mode, secret, m)
		}
		want := os.FileMode(0o777)
		if c.mode == tower.ModeRestore {
			want = 0o750
		}
		if m := permOf(t, base+"/M.old"); m != want {
			t.Fatalf("%s: the folder checked is %o, want %o", c.mode, m, want)
		}
	}
}

// A folder being made is entered before it is chowned and chmod-ed: a component swapped for a
// symlink meanwhile is never followed, and the run fails (it made a folder) with no record set.
func TestShareFolderCreateSwapped(t *testing.T) {
	root, calls := stubRoot(t)
	base := filepath.Join(root, "mnt/hdd/tank")
	mustWrite(t, filepath.Join(base, ".keep"), "")
	dir := filepath.Join(root, "etc/ssh")
	mustMkdir(t, dir, 0o700)
	t.Setenv("STUB_HOOK", "chown:65534:100")
	t.Setenv("STUB_HOOK_CMD", "mv '"+base+"/New' '"+base+"/New.old' && ln -s '"+dir+"' '"+base+"/New'")
	res, _ := runShareFolder(t, "smb", "hdd/tank", "x", "name=x path=New/Sub smb=guest-ro", tower.DefaultSMBFile, "/mnt/hdd/tank/New/Sub", "/mnt/hdd/tank", tower.ModeKeep, true, "# t\n")
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "FAILED: ") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	if m := permOf(t, dir); m != 0o700 {
		t.Fatalf("the creation chmod-ed the swapped-in symlink's target: %o", m)
	}
	if isDir(filepath.Join(dir, "Sub")) {
		t.Fatal("the creation went on through the swapped-in symlink")
	}
	if m := permOf(t, base+"/New.old"); m != 0o775 {
		t.Fatalf("the folder made is %o, want 0775", m)
	}
	if strings.Contains(calls(), "zfs set") {
		t.Fatalf("a record was set: %q", calls())
	}
}

// A share whose path crosses another dataset's mount point below the holder's is refused with
// nothing written: the folder would be made on, and served from, that dataset (final review I2).
func TestShareFolderMountOnTheWay(t *testing.T) {
	root, calls := stubRoot(t)
	base := filepath.Join(root, "mnt/hdd/tank")
	mustMkdir(t, filepath.Join(base, "Media"), 0o755)
	t.Setenv("STUB_MOUNTPOINTS", "/mnt/hdd|/mnt/hdd/tank|/mnt/hdd/tank/Media")
	res, _ := runShareFolder(t, "smb", "hdd/tank", "music", "name=Music path=Media/Music smb=guest-rw", tower.DefaultSMBFile, "/mnt/hdd/tank/Media/Music", "/mnt/hdd/tank", tower.ModeWritable, true, "# t\n")
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: /mnt/hdd/tank/Media is a mount point") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	if isDir(filepath.Join(base, "Media/Music")) || permOf(t, filepath.Join(base, "Media")) != 0o755 {
		t.Fatal("something was written below the mount point")
	}
	if c := calls(); strings.Contains(c, "zfs ") || strings.Contains(c, "chown") {
		t.Fatalf("calls %q", c)
	}
	// the holder's own mount point is the base, not a mount on the way
	t.Setenv("STUB_MOUNTPOINTS", "/mnt/hdd|/mnt/hdd/tank")
	if res, err := runShareFolder(t, "smb", "hdd/tank", "media", "name=Media path=Media smb=guest-ro", tower.DefaultSMBFile, "/mnt/hdd/tank/Media", "/mnt/hdd/tank", tower.ModeKeep, false, "# t\n"); err != nil || res.Exit != 0 {
		t.Fatalf("plain: exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func mustMkdir(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
}

// An unshare that does not restore (ModeKeep: an unreadable record, whose folder is unknown)
// drops the kept mode too, so a later share of the same key does not inherit a stale one; the
// folder is left alone. An unshare never makes a folder writable (final review M2).
func TestShareFolderUnshareKeepDropsMode(t *testing.T) {
	root, calls := stubRoot(t)
	folder := filepath.Join(root, "mnt/hdd/tank")
	mustMkdir(t, folder, 0o777)
	keptFile := root + "/calls.log.sharemode.m.hdd_tank"
	mustWrite(t, keptFile, "755\n")
	res, err := runShareFolder(t, "smb", "hdd/tank", "m", "", tower.DefaultSMBFile, "/mnt/hdd/tank", "/mnt/hdd/tank", tower.ModeKeep, false, "# t\n")
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	if fileExists(keptFile) {
		t.Fatal("the kept mode survived an unshare that did not restore it")
	}
	if m := permOf(t, folder); m != 0o777 {
		t.Fatalf("the folder's mode changed: %o", m)
	}
	inOrder(t, calls(), "zfs inherit towerui:share:m hdd/tank\n", "zfs inherit towerui:sharemode:m hdd/tank\n")
	mustWrite(t, keptFile, "755\n")
	res, _ = runShareFolder(t, "smb", "hdd/tank", "m", "", tower.DefaultSMBFile, "/mnt/hdd/tank", "/mnt/hdd/tank", tower.ModeWritable, false, "# t\n")
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: an unshare does not make a folder writable") || permOf(t, folder) != 0o777 || !fileExists(keptFile) {
		t.Fatalf("writable unshare: exit %d stderr %s", res.Exit, res.Stderr)
	}
}

// smbd keeps serving a share to a client that has it open when the file no longer does, or no
// longer to that client: a change that takes something away names the share, and its clients are
// cut off once smbd has the new file. Any other write leaves them alone, and smbd being down is a
// warning.
func TestShareFolderCutsClientsOff(t *testing.T) {
	root, calls := stubRoot(t)
	mustWrite(t, filepath.Join(root, "mnt/hdd/tank/a file"), "") // which a * would match
	run := func(cutOff string) runner.Result {
		t.Helper()
		argv := tower.ArgvShareFolder("smb", "hdd/tank", "tank", "", tower.DefaultSMBFile, "/mnt/hdd/tank", "/mnt/hdd/tank", tower.ModeRestore, false, "", cutOff, false)
		res, err := runner.Local{}.Run(context.Background(), argv, []byte("# t\n"))
		if err != nil || res.Exit != 0 {
			t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
		}
		return res
	}
	run("")
	if strings.Contains(calls(), "close-share") {
		t.Fatalf("a change that takes nothing away cut clients off: %q", calls())
	}
	run("Tank")
	inOrder(t, calls(), "smbcontrol smbd reload-config\n", "smbcontrol smbd reload-config\n", "smbcontrol smbd close-share Tank\n")
	run("*/My Share")
	inOrder(t, calls(), "smbcontrol smbd close-share Tank\n", "smbcontrol smbd reload-config\n", "smbcontrol smbd close-share *\n", "smbcontrol smbd close-share My Share\n")
	t.Setenv("STUB_FAIL", "smbcontrol:smbd")
	if res := run("Tank"); !strings.Contains(string(res.Stderr), "WARN: smbd not reloaded") {
		t.Fatalf("stderr %s", res.Stderr)
	}
}
