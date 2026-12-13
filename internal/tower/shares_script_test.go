package tower_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// nfsdUp makes the fake Tower's nfsd look up (threads running: /proc/fs/nfsd/threads above 0), as
// towerOS has it while the nfs service runs and /var/lib/nfs is mounted.
func nfsdUp(t *testing.T, root string) {
	t.Helper()
	nfsdThreads(t, root, "8\n")
}

// nfsdThreads writes the fake Tower's /proc/fs/nfsd as towerOS leaves it once the nfs service has
// started this boot: the nfsd filesystem stays mounted (versions is there) whatever rpc.nfsd did
// since, and threads says how many run ("0\n" after a stop, or after a start that failed past
// start_pre).
func nfsdThreads(t *testing.T, root, threads string) {
	t.Helper()
	mustWrite(t, filepath.Join(root, "proc/fs/nfsd/versions"), "+4\n")
	mustWrite(t, filepath.Join(root, "proc/fs/nfsd/threads"), threads)
}

func permOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestShareProbeScript(t *testing.T) {
	root, _ := stubRoot(t)
	mustWrite(t, filepath.Join(root, "etc/samba/smb.conf"), "[global]\n\tx = 1\n\ninclude = /var/lib/samba/shares.conf\n"+
		"[studio]\n\tpath = /mnt/hdd/studio\n\twrite list = studio, bob\n\tvalid users = studio @staff\n   read list=anne\n")
	mustWrite(t, filepath.Join(root, "var/lib/samba/shares.conf"), "# smb text\n")
	nfsdUp(t, root)
	mustWrite(t, filepath.Join(root, "etc/group"), "root:x:0:\nusers:x:100:\nnobody:x:65534:\n")
	// Gerald, g.smith, 1x (a leading digit) and a 33-character name are accounts whose names are
	// no user's shape: they are not offered as owners, and they do not fail the shares section.
	mustWrite(t, filepath.Join(root, "etc/passwd"), "root:x:0:0:root:/root:/bin/sh\ndaemon:x:2:2::/sbin:/sbin/nologin\n"+
		"nobody:x:65534:65534:nobody:/:/sbin/nologin\nstudio:x:1002:100::/home/studio:/sbin/nologin\nbob:x:1003:1003::/home/bob:/bin/sh\n"+
		"Gerald:x:1004:100::/home/g:/bin/sh\ng.smith:x:1005:100::/home/g:/bin/sh\n1x:x:1006:100::/:/bin/sh\n"+
		strings.Repeat("a", 33)+":x:1007:100::/:/bin/sh\n")
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile), nil)
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	var sh tower.Shares
	if err := tower.ParseShareProbe(res.Stdout, &sh); err != nil {
		t.Fatalf("%v: %q", err, res.Stdout)
	}
	if !sh.SMBIncluded || !sh.NFSServer || strings.Join(sh.Sections, ",") != "global,studio" || strings.Join(sh.Users, ",") != "studio" || sh.SMBText != "# smb text\n" || sh.NFSText != "" {
		t.Fatalf("%+v", sh)
	}
	if !sh.NFSTools {
		t.Fatal("exportfs is on PATH (the stub): nfs-tools must be 1")
	}
	// The image's own lists name studio, bob and anne (a group, @staff, is no user).
	if got := strings.Join(sh.ImageUsers, ","); got != "studio,bob,studio,anne" {
		t.Fatalf("image users %q", got)
	}
	// The accounts: the login range and nobody, never root or a system account, each with its
	// primary group's name; bob, whose gid 1003 has no line in /etc/group, is left out (Samba's
	// force group takes a name, so an owner never renders as a number); the names outside the user
	// shape are not printed at all.
	want := []tower.Account{{Name: "nobody", UID: 65534, GID: 65534, Group: "nobody"}, {Name: "studio", UID: 1002, GID: 100, Group: "users"}}
	if !slices.Equal(sh.Accounts, want) || strings.Contains(string(res.Stdout), "account=bob") || strings.Count(string(res.Stdout), "account=") != 2 {
		t.Fatalf("accounts %+v in %q", sh.Accounts, res.Stdout)
	}
	// nfsd up means threads run: nfs stopped by hand, or a start that failed past start_pre,
	// leaves the nfsd filesystem mounted with 0 threads; never started leaves no /proc/fs/nfsd; a
	// threads file with no number is not up either. None of them writes to stderr.
	for _, threads := range []string{"0\n", "", "x\n", "-"} {
		os.RemoveAll(filepath.Join(root, "proc"))
		if threads != "-" {
			nfsdThreads(t, root, threads)
		}
		res, _ = runner.Local{}.Run(context.Background(), tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile), nil)
		sh = tower.Shares{}
		if err := tower.ParseShareProbe(res.Stdout, &sh); err != nil || sh.NFSServer || !sh.NFSTools || len(res.Stderr) != 0 {
			t.Fatalf("threads %q: %v %+v stderr %q", threads, err, sh, res.Stderr)
		}
	}
	// nfsd not up (stopped by hand): the tools are there, the server is not. A commented-out
	// include, an include with a longer path, or one in a comment line is no include.
	nfsdThreads(t, root, "0\n")
	mustWrite(t, filepath.Join(root, "etc/samba/smb.conf"), "[global]\n; include = /var/lib/samba/shares.conf\n# include = /var/lib/samba/shares.conf\n\tinclude = /var/lib/samba/shares.conf.old\n")
	res, _ = runner.Local{}.Run(context.Background(), tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile), nil)
	sh = tower.Shares{}
	if err := tower.ParseShareProbe(res.Stdout, &sh); err != nil || sh.SMBIncluded || sh.NFSServer || !sh.NFSTools || len(sh.Sections) != 1 || len(sh.ImageUsers) != 0 {
		t.Fatalf("%v %+v", err, sh)
	}
	// Spacing around the = and a trailing blank are Samba's business, not a different include.
	mustWrite(t, filepath.Join(root, "etc/samba/smb.conf"), "[global]\n  include=/var/lib/samba/shares.conf  \n")
	res, _ = runner.Local{}.Run(context.Background(), tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile), nil)
	sh = tower.Shares{}
	if err := tower.ParseShareProbe(res.Stdout, &sh); err != nil || !sh.SMBIncluded {
		t.Fatalf("%v %+v", err, sh)
	}
	// No passwd at all: no accounts, and the probe still parses.
	os.Remove(filepath.Join(root, "etc/passwd"))
	res, _ = runner.Local{}.Run(context.Background(), tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile), nil)
	sh = tower.Shares{}
	if err := tower.ParseShareProbe(res.Stdout, &sh); err != nil || len(sh.Accounts) != 0 {
		t.Fatalf("%v %+v", err, sh)
	}
}

func TestGatherShares(t *testing.T) {
	f := towertest.NewFake()
	st, err := tower.GatherWith(context.Background(), f, tower.DefaultSharePaths, tower.All)
	if err != nil || len(st.Errors) != 0 {
		t.Fatalf("%v %v", err, st.Errors)
	}
	sh := st.Shares
	if !sh.SMBIncluded || sh.NFSServer || len(sh.Records) != 2 || sh.SMBText != towertest.SMBFileText ||
		len(sh.Accounts) != 2 || strings.Join(sh.ImageUsers, ",") != "studio" {
		t.Fatalf("%+v", sh)
	}
	f.Set(runner.Result{Exit: 1, Stderr: []byte("boom")}, tower.ArgvShareProbe("/x/smb", "/x/nfs")...)
	st, err = tower.GatherWith(context.Background(), f, tower.SharePaths{SMB: "/x/smb", NFS: "/x/nfs"}, tower.All)
	if err != nil || !strings.Contains(st.Errors["shares"], "boom") || len(st.Datasets) == 0 {
		t.Fatalf("%v %v", err, st.Errors)
	}
	if st.Shares.Paths != (tower.SharePaths{SMB: "/x/smb", NFS: "/x/nfs"}) {
		t.Fatalf("paths %+v", st.Shares.Paths)
	}
	// The state says which files it probed: the defaults where none is given.
	st, err = tower.GatherWith(context.Background(), f, tower.SharePaths{NFS: "/x/nfs"}, tower.SecShares)
	if err != nil || st.Shares.Paths != (tower.SharePaths{SMB: tower.DefaultSMBFile, NFS: "/x/nfs"}) || !calledAny(f, tower.ArgvShareProbe(tower.DefaultSMBFile, "/x/nfs")) {
		t.Fatalf("%v paths %+v", err, st.Shares.Paths)
	}
}

func calledAny(f *runnertest.Fake, argv []string) bool {
	return slices.ContainsFunc(f.Calls(), func(c []string) bool { return slices.Equal(c, argv) })
}

func TestSambaPassword(t *testing.T) {
	if got := tower.ArgvSmbPasswd("studio"); !slices.Equal(got, []string{"smbpasswd", "-s", "-a", "studio"}) {
		t.Fatalf("%q", got)
	}
	if got := tower.ArgvSmbPasswdRemove("studio"); !slices.Equal(got, []string{"smbpasswd", "-x", "studio"}) {
		t.Fatalf("%q", got)
	}
	f := &runnertest.Fake{}
	argv := tower.Locked(tower.ArgvSmbPasswd("studio"))
	f.Set(runner.Result{}, argv...)
	if err := tower.SetSambaPassword(context.Background(), f, "studio", "correct horse"); err != nil {
		t.Fatal(err)
	}
	// Twice on stdin (smbpasswd -s asks for it twice), never in argv.
	if got := string(f.Stdin(argv...)); got != "correct horse\ncorrect horse\n" {
		t.Fatalf("stdin %q", got)
	}
	for _, c := range f.Calls() {
		if strings.Contains(strings.Join(c, " "), "horse") {
			t.Fatalf("the password is in an argv: %q", c)
		}
	}
	f.Set(runner.Result{Exit: 1, Stderr: []byte("Failed to add entry for user studio.")}, argv...)
	err := tower.SetSambaPassword(context.Background(), f, "studio", "correct horse")
	if err == nil || !strings.Contains(err.Error(), "smbpasswd -s -a studio: exit 1: Failed to add entry") || strings.Contains(err.Error(), "horse") {
		t.Fatalf("%v", err)
	}
}
