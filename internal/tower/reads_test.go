package tower_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// Every status command Gather runs is marked as a read, so the SSH runner kills one still running
// at its deadline instead of leaving it to hold an sshd session on Tower.
func TestGatherMarksEveryCommandARead(t *testing.T) {
	f := towertest.NewFake()
	var mu sync.Mutex
	var unmarked [][]string
	f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if !runner.IsRead(ctx) {
			mu.Lock()
			unmarked = append(unmarked, argv)
			mu.Unlock()
		}
		return runner.Result{}, false, nil
	}
	gather(t, f)
	if len(f.Calls()) == 0 || len(unmarked) != 0 {
		t.Fatalf("%d commands ran, these without the read mark: %q", len(f.Calls()), unmarked)
	}
	if runner.IsRead(context.Background()) {
		t.Fatal("an unmarked context reads as a read")
	}
}

// The reads outside Gather are marked too: a VM's definition, the ISO and update listings, a log,
// the job's status and a snapshot's clones, and the reads a delete makes between its commands. So
// a hung one (a dumpxml against a stuck libvirtd, zpool events on a suspended pool) is killed at
// its deadline; a command under Tower's lock never is.
func TestReadsOutsideGatherAreMarked(t *testing.T) {
	ctx := context.Background()
	f := deleteFake(t)
	type call struct {
		argv []string
		read bool
	}
	var mu sync.Mutex
	var calls []call
	answer := f.Func
	f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		mu.Lock()
		calls = append(calls, call{argv, runner.IsRead(ctx)})
		mu.Unlock()
		return answer(ctx, argv)
	}
	_, _ = tower.DomainXML(ctx, f, "puck", false)
	_, _ = tower.DomainXML(ctx, f, "puck", true)
	_, _ = tower.ListISOs(ctx, f, "/mnt/hdd/isos")
	_, _ = tower.ListUpdates(ctx, f, "")
	for _, src := range []tower.LogSource{tower.LogBoots, tower.LogZpoolEvents} {
		_, _ = tower.ReadLog(ctx, f, src, "", 50)
	}
	_, _ = tower.JobStatus(ctx, f)
	_, _, _ = tower.SnapInfo(ctx, f, "nvme/vms/old", "p0")
	if steps, err := tower.DeleteVM(ctx, f, deleteScene(), "old"); err != nil {
		t.Fatalf("delete: %v (steps %q)", err, steps)
	}
	reads, locked := 0, 0
	for _, c := range calls {
		switch underLock := len(c.argv) > 3 && c.argv[3] == "towerui-lock"; {
		case underLock && c.read:
			t.Errorf("a command under Tower's lock is marked a read: %q", c.argv[3:])
		case underLock:
			locked++
		case !c.read:
			t.Errorf("a read is not marked: %q", c.argv)
		default:
			reads++
		}
	}
	if reads != 14 || locked != 4 {
		t.Fatalf("%d reads and %d locked commands, want 14 and 4: %+v", reads, locked, calls)
	}
}

// ReadUpdates reads the host line and the listing in one round and marks the booted version. A
// host line that fails marks none (an install decides on a fresh read, which refuses an unknown
// booted version); the listing's failure, or Tower's being down, is the error.
func TestReadUpdates(t *testing.T) {
	ctx := context.Background()
	f := towertest.NewFake()
	booted := func(u tower.UpdateEntry) bool { return u.Booted }
	ups, err := tower.ReadUpdates(ctx, f)
	if err != nil || len(ups) != 3 || len(f.Calls()) != 3 {
		t.Fatalf("%v %+v, %d commands", err, ups, len(f.Calls()))
	}
	if i := slices.IndexFunc(ups, booted); i < 0 || ups[i].ID != "toweros-20261007.2" {
		t.Fatalf("booted: %+v", ups)
	}
	f.Set(runner.Result{Exit: 1, Stderr: []byte("no manifest")}, tower.ArgvHost...)
	if ups, err := tower.ReadUpdates(ctx, f); err != nil || len(ups) != 3 || slices.ContainsFunc(ups, booted) {
		t.Fatalf("host failed: %v %+v", err, ups)
	}
	f.Set(runner.Result{Exit: 2, Stderr: []byte("Permission denied")}, tower.ArgvUpdates...)
	if _, err := tower.ReadUpdates(ctx, f); err == nil || err.Error() != "towerui-updates /mnt/hdd/backups/toweros: exit 2: Permission denied" {
		t.Fatalf("listing failed: %v", err)
	}
	f.SetErr(runner.ErrTransport, tower.ArgvHost...)
	if _, err := tower.ReadUpdates(ctx, f); !errors.Is(err, runner.ErrTransport) {
		t.Fatalf("Tower down: %v", err)
	}
}

// The update reads also read host.conf: UPDATE_GATE=none marks every staged version Ungated (the
// host installs it without a smoke file); another value, none, or a host.conf that cannot be read
// marks none, and only Tower's being down is an error.
func TestUpdatesReadTheGate(t *testing.T) {
	ctx := context.Background()
	ungated := func(u tower.UpdateEntry) bool { return u.Ungated }
	for _, c := range []struct {
		name string
		res  runner.Result
		want bool
	}{
		{"no gate", runner.Result{Stdout: []byte(towertest.HostConfOut)}, false},
		{"gate none", runner.Result{Stdout: []byte(towertest.HostConfOut + "UPDATE_GATE=\"none\"\n")}, true},
		{"gate smoke", runner.Result{Stdout: []byte("UPDATE_GATE=smoke\n")}, false},
		{"unreadable", runner.Result{Exit: 1, Stderr: []byte("cat: can't open '/etc/toweros/host.conf': No such file or directory")}, false},
	} {
		f := towertest.NewFake()
		f.Set(c.res, tower.ArgvHostConf...)
		ups, err := tower.ReadUpdates(ctx, f)
		if err != nil || len(ups) != 3 || slices.ContainsFunc(ups, ungated) != c.want || (c.want && !all(ups, ungated)) {
			t.Errorf("%s: ReadUpdates %v %+v", c.name, err, ups)
		}
		ups, err = tower.ListUpdates(ctx, f, "toweros-20261007.2")
		if err != nil || len(ups) != 3 || slices.ContainsFunc(ups, ungated) != c.want || (c.want && !all(ups, ungated)) {
			t.Errorf("%s: ListUpdates %v %+v", c.name, err, ups)
		}
	}
	f := towertest.NewFake()
	f.SetErr(runner.ErrTransport, tower.ArgvHostConf...)
	if _, err := tower.ListUpdates(ctx, f, ""); !errors.Is(err, runner.ErrTransport) {
		t.Fatalf("Tower down on host.conf: %v", err)
	}
}

func all[T any](s []T, f func(T) bool) bool {
	return !slices.ContainsFunc(s, func(v T) bool { return !f(v) })
}

// A towerOS without the staged versions' directory (a fresh install, or no hdd pool) has nothing
// staged: the listing prints nothing and succeeds, where a bare ls failed; with the directory it
// is ls -1p's listing.
func TestUpdatesListingWithoutTheDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "toweros")
	argv := slices.Clone(tower.ArgvUpdates)
	argv[len(argv)-1] = dir
	res, err := runner.Local{}.Run(context.Background(), argv, nil)
	if err != nil || res.Exit != 0 || len(res.Stdout) != 0 {
		t.Fatalf("no directory: exit %d err %v stdout %q stderr %q", res.Exit, err, res.Stdout, res.Stderr)
	}
	mustWrite(t, filepath.Join(dir, "toweros-20261021.1", "kernel"), "")
	mustWrite(t, filepath.Join(dir, "toweros-20261021.1.smoke"), "")
	res, err = runner.Local{}.Run(context.Background(), argv, nil)
	if ups := tower.ParseUpdates(res.Stdout, ""); err != nil || res.Exit != 0 || len(ups) != 1 || ups[0].ID != "toweros-20261021.1" || !ups[0].Smoke {
		t.Fatalf("a staged version: exit %d err %v stdout %q", res.Exit, err, res.Stdout)
	}
}

// The ISO directory's listing keeps the .iso files; a failure is an empty list, with the error.
func TestListISOs(t *testing.T) {
	f := &runner.Fake{}
	f.Set(runner.Result{Stdout: []byte("b.iso\na.iso\nnotes.txt\n")}, tower.ArgvListISOs("/mnt/hdd/isos")...)
	if isos, err := tower.ListISOs(context.Background(), f, "/mnt/hdd/isos"); err != nil || !slices.Equal(isos, []string{"a.iso", "b.iso"}) {
		t.Fatalf("%v %q", err, isos)
	}
	var ce *tower.CmdError
	if isos, err := tower.ListISOs(context.Background(), f, "/nope"); isos != nil || !errors.As(err, &ce) {
		t.Fatalf("no directory: %v %q", err, isos)
	}
}

// A VM's definition is read without its secrets, or with them (the editor's and a copy's); a
// failure reads as every command's does.
func TestDomainXML(t *testing.T) {
	ctx := context.Background()
	f := towertest.NewFake()
	f.Set(runner.Result{Stdout: []byte("<domain>secret</domain>")}, tower.ArgvDumpXMLSecure("puck")...)
	if x, err := tower.DomainXML(ctx, f, "puck", false); err != nil || x != towertest.DumpXML["puck"] {
		t.Fatalf("%v %q", err, x)
	}
	if x, err := tower.DomainXML(ctx, f, "puck", true); err != nil || x != "<domain>secret</domain>" {
		t.Fatalf("secure: %v %q", err, x)
	}
	f.Set(runner.Result{Exit: 1, Stderr: []byte("error: failed to get domain 'gone'")}, tower.ArgvDumpXML("gone")...)
	if x, err := tower.DomainXML(ctx, f, "gone", false); x != "" || err == nil || err.Error() != "virsh dumpxml --inactive gone: exit 1: error: failed to get domain 'gone'" {
		t.Fatalf("gone: %v %q", err, x)
	}
}

// A log is one of the fixed sources, tailed; an unknown source runs nothing.
func TestReadLog(t *testing.T) {
	ctx := context.Background()
	f := &runner.Fake{}
	f.Set(runner.Result{Stdout: []byte("boot line\n")}, "tail", "-n", "50", "/var/log/toweros/boots")
	if text, err := tower.ReadLog(ctx, f, tower.LogBoots, "", 50); err != nil || text != "boot line\n" {
		t.Fatalf("%v %q", err, text)
	}
	if _, err := tower.ReadLog(ctx, f, "/etc/shadow", "", 0); err == nil || !strings.Contains(err.Error(), "unknown log source") || len(f.Calls()) != 1 {
		t.Fatalf("unknown source: %v, %d commands", err, len(f.Calls()))
	}
	f.Set(runner.Result{Exit: 1, Stderr: []byte("tail: cannot open")}, "tail", "-n", "200", "/var/log/messages")
	if _, err := tower.ReadLog(ctx, f, tower.LogMessages, "", 0); err == nil || err.Error() != "tail -n 200 /var/log/messages: exit 1: tail: cannot open" {
		t.Fatalf("failed: %v", err)
	}
}
