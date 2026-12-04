package tower_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

const (
	replica = "hdd/backups/vms/gw/disk0"
	bk      = "bk-20261204-013000"
)

func runDiskRestore(t *testing.T, name string) runner.Result {
	t.Helper()
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvRestoreDisk(replica, bk, name), nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// The newest nightly copy is the bk- snapshot with the latest stamp; snapshots of other names
// (towerui's ui-*, a hand-made one) are not nightly copies.
func TestNewestBackup(t *testing.T) {
	d := tower.Dataset{Name: replica, Volume: true, Snapshots: []tower.Snapshot{
		{Dataset: replica, Name: "bk-20261202-013000"},
		{Dataset: replica, Name: "bk-20261204-013000"},
		{Dataset: replica, Name: "bk-20261203-013000"},
		{Dataset: replica, Name: "ui-20261205-1200"},
		{Dataset: replica, Name: "bk-later"},
	}}
	if s, ok := tower.NewestBackup(d); !ok || s.Name != "bk-20261204-013000" {
		t.Fatalf("%+v %v", s, ok)
	}
	if _, ok := tower.NewestBackup(tower.Dataset{Name: replica, Snapshots: []tower.Snapshot{{Dataset: replica, Name: "ui-1"}}}); ok {
		t.Fatal("a ui- snapshot read as a nightly copy")
	}
}

// The restore job runs its arguments as words, never spliced into the script, and names itself
// for the job page by them alone.
func TestArgvRestoreDiskShape(t *testing.T) {
	argv := tower.ArgvRestoreDisk(replica, bk, "gw")
	if argv[0] != "sh" || argv[1] != "-c" || argv[3] != "towerui-disk-restore" || !slices.Equal(argv[4:], []string{replica, bk, "gw"}) {
		t.Fatalf("argv %q", argv)
	}
}

// A restore holds the nightly backup's lock, makes the VM's dataset, receives the newest copy raw
// into its disk0 (an encrypted disk stays encrypted under its own key, and keeps the bk- snapshot
// the next nightly run continues from), clears the replica's readonly and volmode, sets lz4 for
// what the VM writes next, and logs it.
func TestDiskRestoreScript(t *testing.T) {
	root, calls := stubRoot(t)
	t.Setenv("STUB_DATASETS", "nvme/vms|"+replica+"@"+bk)
	res := runDiskRestore(t, "gw")
	if res.Exit != 0 || !strings.Contains(string(res.Stdout), "DONE: nvme/vms/gw/disk0 restored from "+replica+"@"+bk) {
		t.Fatalf("exit %d stdout %q stderr %q", res.Exit, res.Stdout, res.Stderr)
	}
	c := calls()
	inOrder(t, c, "virsh dominfo gw\n", "zfs list -H -o name nvme/vms/gw\n", "zfs list -H -o name "+replica+"@"+bk+"\n",
		"zfs create -o toweros:new=", " nvme/vms/gw\n")
	inOrder(t, c, "zfs send -w -v "+replica+"@"+bk+"\n")
	inOrder(t, c, "zfs recv -u nvme/vms/gw/disk0\n", "zfs inherit readonly nvme/vms/gw/disk0\n", "zfs inherit volmode nvme/vms/gw/disk0\n",
		"zfs set compression=lz4 nvme/vms/gw/disk0\n")
	if strings.Contains(c, "zfs create -o canmount=off nvme/vms\n") || strings.Contains(c, "destroy") {
		t.Fatalf("calls:\n%s", c)
	}
	if log, _ := readFile(t, filepath.Join(root, "var/log/toweros/vm-zvol.log")); !strings.Contains(log, "gw DISK RESTORED from "+replica+"@"+bk) {
		t.Fatalf("log %q", log)
	}
	if _, err := os.Stat(filepath.Join(root, "run/toweros/vm-backup.lock")); err != nil {
		t.Fatalf("the nightly backup's lock was not taken: %v", err)
	}
}

// On a fresh towerOS the restore makes the VMs' tree as the first VM does.
func TestDiskRestoreScriptMakesTheVMsTree(t *testing.T) {
	_, calls := stubRoot(t)
	t.Setenv("STUB_DATASETS", replica+"@"+bk)
	if res := runDiskRestore(t, "gw"); res.Exit != 0 {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "zfs create -o canmount=off nvme/vms\n", " nvme/vms/gw\n", "zfs recv -u nvme/vms/gw/disk0\n")
}

// What the policy checked is checked again on Tower, as the job that holds its lock: no domain or
// dataset of that name, the copy still there, and no nightly backup running (it may prune the
// copy's snapshots, or snapshot the disk being received). A refusal writes nothing.
func TestDiskRestoreScriptRefuses(t *testing.T) {
	root, calls := stubRoot(t)
	for k, c := range map[string]struct{ domains, datasets, want string }{
		"a domain":    {"gw", "nvme/vms|" + replica + "@" + bk, "REFUSED: a domain 'gw' exists"},
		"a dataset":   {"", "nvme/vms|nvme/vms/gw|" + replica + "@" + bk, "REFUSED: nvme/vms/gw exists"},
		"no snapshot": {"", "nvme/vms", "REFUSED: no " + replica + "@" + bk + " on Tower"},
	} {
		t.Setenv("STUB_DOMAINS", c.domains)
		t.Setenv("STUB_DATASETS", c.datasets)
		if res := runDiskRestore(t, "gw"); res.Exit != 2 || strings.TrimSpace(string(res.Stderr)) != c.want {
			t.Errorf("%s: exit %d stderr %q", k, res.Exit, res.Stderr)
		}
	}
	t.Setenv("STUB_DOMAINS", "")
	t.Setenv("STUB_DATASETS", "nvme/vms|"+replica+"@"+bk)
	lock := filepath.Join(root, "run/toweros/vm-backup.lock")
	mustWrite(t, lock, "")
	f, err := os.Open(lock)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	done := make(chan runner.Result)
	go func() { done <- runDiskRestore(t, "gw") }()
	select {
	case res := <-done:
		if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: the nightly VM backup (tower-vm-backup) is running; try again when it ends") {
			t.Errorf("backup running: exit %d stderr %q", res.Exit, res.Stderr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the restore waited for the nightly backup's lock")
	}
	_ = f.Close()
	if c := calls(); strings.Contains(c, "zfs create") || strings.Contains(c, "zfs recv") {
		t.Fatalf("a refusal wrote something:\n%s", c)
	}
}

// A failed send or receive is undone: the VM's dataset is destroyed (a receive is atomic, so no
// half disk is left), the report says so, and the nightly copy is never touched.
func TestDiskRestoreScriptUndo(t *testing.T) {
	for _, c := range []struct{ fail, want string }{
		{"zfs:recv", "FAILED: zfs recv nvme/vms/gw/disk0: rc 1; undone: nvme/vms/gw destroyed"},
		{"zfs:send", "FAILED: zfs send " + replica + "@" + bk + ": rc 1; undone: nvme/vms/gw destroyed"},
	} {
		root, calls := stubRoot(t)
		t.Setenv("STUB_DATASETS", "nvme/vms|"+replica+"@"+bk)
		t.Setenv("STUB_FAIL", c.fail)
		res := runDiskRestore(t, "gw")
		if res.Exit != 1 || !strings.HasSuffix(strings.TrimSpace(string(res.Stderr)), c.want) {
			t.Errorf("%s: exit %d stderr %q", c.fail, res.Exit, res.Stderr)
		}
		cl := calls()
		if !strings.Contains(cl, "zfs destroy -r nvme/vms/gw\n") || strings.Contains(cl, "inherit") || strings.Contains(cl, "destroy -r "+replica) {
			t.Errorf("%s: calls:\n%s", c.fail, cl)
		}
		if log, _ := readFile(t, filepath.Join(root, "var/log/toweros/vm-zvol.log")); !strings.Contains(log, "gw DISK RESTORE FAILED") {
			t.Errorf("%s: log %q", c.fail, log)
		}
	}
}

// lz4 is for what the VM writes next; if zfs refuses it, the restored disk is still whole and the
// restore succeeds, saying so.
func TestDiskRestoreScriptKeepsADiskWithoutLZ4(t *testing.T) {
	_, calls := stubRoot(t)
	t.Setenv("STUB_DATASETS", "nvme/vms|"+replica+"@"+bk)
	t.Setenv("STUB_FAIL", "zfs:set")
	res := runDiskRestore(t, "gw")
	if res.Exit != 0 || !strings.Contains(string(res.Stderr), "compression stays as inherited") || strings.Contains(calls(), "destroy") {
		t.Fatalf("exit %d stderr %q calls:\n%s", res.Exit, res.Stderr, calls())
	}
}
