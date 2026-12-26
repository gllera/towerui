package tower_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// runLoadMount runs the unlock of a filesystem with passphrase on stdin, as Unlock sends it, and a
// line after it, and returns the line zfs load-key read and all zfs mount was given on stdin (""
// for one that never read it): what the mount would find there if it were not kept from it.
func runLoadMount(t *testing.T, passphrase string) (res runner.Result, loadIn, mountIn string) {
	t.Helper()
	in := filepath.Join(t.TempDir(), "stdin")
	t.Setenv("STUB_STDIN", in)
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvLoadMount("nvme/vault"), []byte(passphrase+"\nleft over\n"))
	if err != nil {
		t.Fatal(err)
	}
	l, _ := os.ReadFile(in + ".load-key")
	m, _ := os.ReadFile(in + ".mount")
	return res, string(l), string(m)
}

// A filesystem's unlock loads its key from the passphrase on stdin, then mounts it with every
// filesystem below it; the passphrase reaches load-key alone.
func TestLoadMountScriptLocally(t *testing.T) {
	_, calls := stubRoot(t)
	res, loadIn, mountIn := runLoadMount(t, "s3cret")
	if res.Exit != 0 {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "zfs load-key nvme/vault\n", "zfs mount -R nvme/vault\n")
	if loadIn != "s3cret\n" || mountIn != "" {
		t.Fatalf("load-key read %q, mount read %q", loadIn, mountIn)
	}
}

// A key that does not load (a wrong passphrase) stops the unlock there, with zfs's exit and
// message. A mount that fails once the key is loaded is reported apart (exit 3): zfs's message on one
// line, after the filesystems that should be mounted and are not, never one left unmounted by its own
// properties or for a key of its own.
func TestLoadMountScriptFailures(t *testing.T) {
	_, calls := stubRoot(t)
	t.Setenv("STUB_FAIL", "zfs:load-key")
	res, _, _ := runLoadMount(t, "wrong")
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "stub: zfs load-key failed") || strings.Contains(calls(), "zfs mount") {
		t.Fatalf("load-key failed: exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
	t.Setenv("STUB_FAIL", "zfs:mount")
	t.Setenv("STUB_TREE", "nvme/vault\ton\t/mnt/nvme/vault\tavailable\tyes\n"+
		"nvme/vault/a\ton\t/mnt/nvme/vault/a\tavailable\tyes\n"+
		"nvme/vault/my files\ton\t/mnt/nvme/vault/my files\tavailable\tno\n"+
		"nvme/vault/off\tnoauto\t/mnt/nvme/vault/off\tavailable\tno\n"+
		"nvme/vault/leg\ton\tlegacy\tavailable\tno\n"+
		"nvme/vault/own\ton\t/mnt/nvme/vault/own\tunavailable\tno\n")
	res, loadIn, _ := runLoadMount(t, "s3cret")
	if res.Exit != 3 || string(res.Stderr) != "UNMOUNTED\tnvme/vault/my files\nMOUNT\tstub: zfs mount failed\n" || loadIn != "s3cret\n" {
		t.Fatalf("mount failed: exit %d stderr %s load-key read %q", res.Exit, res.Stderr, loadIn)
	}
}

// vaultTree is what zfs list -r answers for nvme/vault before its lock (name, encryptionroot,
// keystatus, mounted): it is mounted, and below it are a filesystem that inherits its key, one with a
// key of its own (mounted, so zfs unmount -u unloads it), one with a key of its own that is not
// mounted (canmount=off, its key loaded) with a mounted filesystem that takes its key, a volume, and
// a filesystem named with a space that has a key of its own, loaded but not mounted.
const vaultTree = "nvme/vault\tnvme/vault\tavailable\tyes\n" +
	"nvme/vault/a\tnvme/vault\tavailable\tyes\n" +
	"nvme/vault/own\tnvme/vault/own\tavailable\tyes\n" +
	"nvme/vault/off\tnvme/vault/off\tavailable\tno\n" +
	"nvme/vault/off/in\tnvme/vault/off\tavailable\tyes\n" +
	"nvme/vault/zv\tnvme/vault/zv\tavailable\t-\n" +
	"nvme/vault/my files\tnvme/vault/my files\tavailable\tno\n"

// runLockFS locks nvme/vault with the stub zfs answering tree, and returns the run and the zfs
// calls that change something (unmount, unload-key, mount), in order.
func runLockFS(t *testing.T, tree string, calls func() string) (runner.Result, string) {
	t.Helper()
	t.Setenv("STUB_TREE", tree)
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvUnmountUnload("nvme/vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	var changed []string
	for _, l := range strings.SplitAfter(calls(), "\n") {
		if strings.HasPrefix(l, "zfs unmount ") || strings.HasPrefix(l, "zfs unload-key ") || strings.HasPrefix(l, "zfs mount ") {
			changed = append(changed, l)
		}
	}
	return res, strings.Join(changed, "")
}

// A mounted filesystem's lock lists the tree, unmounts the filesystem with every filesystem below
// it as zfs unmount -u unloads its key and those of the encryption roots it unmounts, then unloads
// the key of every encryption root below it still loaded: one that was not mounted, a volume, one
// named with a space; never one that takes its key from another, nor one -u unloaded.
func TestLockFSScriptUnloadsTheKeysBelow(t *testing.T) {
	_, calls := stubRoot(t)
	res, changed := runLockFS(t, vaultTree, calls)
	if res.Exit != 0 || len(res.Stderr) != 0 {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if !strings.HasPrefix(calls(), "zfs list -H -r -t filesystem,volume -o name,encryptionroot,keystatus,mounted,mountpoint nvme/vault\n") {
		t.Fatalf("the tree is not listed first: %q", calls())
	}
	want := "zfs unmount -u nvme/vault\n" +
		"zfs unload-key nvme/vault/off\n" +
		"zfs unload-key nvme/vault/zv\n" +
		"zfs unload-key nvme/vault/my files\n"
	if changed != want {
		t.Fatalf("changes %q, want %q", changed, want)
	}
}

// A root that is not mounted (canmount=off) has each top-most filesystem mounted below it unmounted,
// the one below that with it, and then its own key unloaded: one that only shares its key leaves it
// loaded through zfs unmount -u.
func TestLockFSScriptRootNotMounted(t *testing.T) {
	_, calls := stubRoot(t)
	tree := "nvme/vault\tnvme/vault\tavailable\tno\n" +
		"nvme/vault/a\tnvme/vault\tavailable\tyes\n" +
		"nvme/vault/a/b\tnvme/vault\tavailable\tyes\n" +
		"nvme/vault/off\tnvme/vault\tavailable\tno\n" +
		"nvme/vault/off/in\tnvme/vault\tavailable\tyes\n"
	res, changed := runLockFS(t, tree, calls)
	if res.Exit != 0 || len(res.Stderr) != 0 {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if want := "zfs unmount -u nvme/vault/a\nzfs unmount -u nvme/vault/off/in\nzfs unload-key nvme/vault\n"; changed != want {
		t.Fatalf("changes %q, want %q", changed, want)
	}
}

// A mounted root with an encryption root below it that is not mounted has both keys unloaded: its
// own by zfs unmount -u, the other's by zfs unload-key.
func TestLockFSScriptUnmountedChildRoot(t *testing.T) {
	_, calls := stubRoot(t)
	tree := "nvme/vault\tnvme/vault\tavailable\tyes\n" +
		"nvme/vault/off\tnvme/vault/off\tavailable\tno\n"
	res, changed := runLockFS(t, tree, calls)
	if res.Exit != 0 || len(res.Stderr) != 0 {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if want := "zfs unmount -u nvme/vault\nzfs unload-key nvme/vault/off\n"; changed != want {
		t.Fatalf("changes %q, want %q", changed, want)
	}
}

// An unmount zfs refuses (busy) stops the lock there, before the script unloads a key, naming the
// dataset with zfs's message; a top-most filesystem unmounted before it is mounted back.
func TestLockFSScriptUnmountRefused(t *testing.T) {
	_, calls := stubRoot(t)
	tree := "nvme/vault\tnvme/vault\tavailable\tno\n" +
		"nvme/vault/a\tnvme/vault\tavailable\tyes\n" +
		"nvme/vault/b\tnvme/vault/b\tavailable\tyes\n" +
		"nvme/vault/c\tnvme/vault/c\tavailable\tno\n"
	t.Setenv("STUB_FAIL", "zfs:unmount:nvme/vault/b")
	res, changed := runLockFS(t, tree, calls)
	if res.Exit != 3 || string(res.Stderr) != "UNMOUNT\tnvme/vault/b\tstub: zfs unmount failed\n" {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if strings.Contains(calls(), "unload-key") || changed != "zfs unmount -u nvme/vault/a\nzfs unmount -u nvme/vault/b\nzfs mount nvme/vault/a\n" {
		t.Fatalf("a key was touched or the lock went on after the refusal: %q", calls())
	}

	_, calls = stubRoot(t)
	t.Setenv("STUB_FAIL", "zfs:unmount:nvme/vault")
	res, changed = runLockFS(t, vaultTree, calls)
	if res.Exit != 3 || string(res.Stderr) != "UNMOUNT\tnvme/vault\tstub: zfs unmount failed\n" || changed != "zfs unmount -u nvme/vault\n" {
		t.Fatalf("root busy: exit %d stderr %q changes %q", res.Exit, res.Stderr, changed)
	}
}

// zfs unmounts, and locks, a filesystem below that has a key of its own before it refuses the one above
// it: that one cannot be mounted back without its passphrase, so it is named. One below it is named
// too and not tried, which would make its folder in the one above, where the locked one goes later.
func TestLockFSScriptNamesWhatStaysLocked(t *testing.T) {
	root, calls := stubRoot(t)
	tree := "nvme/vault\tnvme/vault\tavailable\tyes\t/mnt/nvme/vault\n" +
		"nvme/vault/a\tnvme/vault\tavailable\tyes\t/mnt/nvme/vault/a\n" +
		"nvme/vault/own\tnvme/vault/own\tavailable\tyes\t/mnt/nvme/vault/own\n" +
		"nvme/vault/own/deep\tnvme/vault/own/deep\tavailable\tyes\t/mnt/nvme/vault/own/deep\n"
	mustWrite(t, filepath.Join(root, "calls.log.unmounted"), "nvme/vault/own\nnvme/vault/own/deep\n") // by zfs unmount -u
	t.Setenv("STUB_FAIL", "zfs:unmount:nvme/vault zfs:mount:nvme/vault/own")
	res, changed := runLockFS(t, tree, calls)
	if res.Exit != 3 || string(res.Stderr) != "UNMOUNTED\tnvme/vault/own\nUNMOUNTED\tnvme/vault/own/deep\nUNMOUNT\tnvme/vault\tstub: zfs unmount failed\n" {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if want := "zfs unmount -u nvme/vault\nzfs mount nvme/vault/own\n"; changed != want {
		t.Fatalf("changes %q, want %q", changed, want)
	}
}

// A root that is not mounted and whose own key zfs refuses is not locked: what was mounted below it
// is mounted back.
func TestLockFSScriptMountsBackBelowARootThatKeepsItsKey(t *testing.T) {
	_, calls := stubRoot(t)
	tree := "nvme/vault\tnvme/vault\tavailable\tno\t/mnt/nvme/vault\n" +
		"nvme/vault/a\tnvme/vault\tavailable\tyes\t/mnt/nvme/vault/a\n" +
		"nvme/vault/own\tnvme/vault/own\tavailable\tyes\t/mnt/nvme/vault/own\n"
	t.Setenv("STUB_FAIL", "zfs:unload-key:nvme/vault zfs:mount:nvme/vault/own")
	res, changed := runLockFS(t, tree, calls)
	if res.Exit != 3 || string(res.Stderr) != "KEPT\tnvme/vault\tstub: zfs unload-key failed\nUNMOUNTED\tnvme/vault/own\n" {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if want := "zfs unmount -u nvme/vault/a\nzfs unmount -u nvme/vault/own\nzfs unload-key nvme/vault\nzfs mount nvme/vault/a\nzfs mount nvme/vault/own\n"; changed != want {
		t.Fatalf("changes %q, want %q", changed, want)
	}
}

// An unload-key zfs refuses is reported on its own line, naming the dataset with zfs's message, and
// the others are still unloaded; the script exits 3. A list that fails stops the lock before
// anything is done.
func TestLockFSScriptFailures(t *testing.T) {
	_, calls := stubRoot(t)
	t.Setenv("STUB_FAIL", "zfs:unload-key:nvme/vault/off")
	res, changed := runLockFS(t, vaultTree, calls)
	if res.Exit != 3 || string(res.Stderr) != "KEPT\tnvme/vault/off\tstub: zfs unload-key failed\n" || !strings.HasSuffix(changed, "zfs unload-key nvme/vault/my files\n") {
		t.Fatalf("unload-key refused: exit %d stderr %q calls %q", res.Exit, res.Stderr, calls())
	}

	_, calls = stubRoot(t)
	t.Setenv("STUB_FAIL", "zfs:list")
	if res, _ := runLockFS(t, vaultTree, calls); res.Exit != 3 || string(res.Stderr) != "UNLISTED\tstub: zfs list failed\n" || calls() != "zfs list -H -r -t filesystem,volume -o name,encryptionroot,keystatus,mounted,mountpoint nvme/vault\n" {
		t.Fatalf("list failed: exit %d stderr %q calls %q", res.Exit, res.Stderr, calls())
	}
}

// apartTree is a filesystem with others below it that mount away from it: at /data and at /data/in,
// which zfs lists the other way round, and one with a key of its own.
const apartTree = "nvme/vault\tnvme/vault\tavailable\tyes\t/mnt/nvme/vault\n" +
	"nvme/vault/a\tnvme/vault\tavailable\tyes\t/data/in\n" +
	"nvme/vault/b\tnvme/vault\tavailable\tyes\t/data\n" +
	"nvme/vault/off\tnvme/vault\tavailable\tno\t/mnt/nvme/vault/off\n" +
	"nvme/vault/own\tnvme/vault/own\tavailable\tyes\t/srv/own\n"

// zfs unmount -u unloads a key with the filesystem that has it, which is too early while one below
// that uses it is still mounted (at a path of its own): the lock then unmounts them all first and
// unloads the keys after.
func TestLockFSScriptUnloadsTheKeyApart(t *testing.T) {
	_, calls := stubRoot(t)
	t.Setenv("STUB_KEYBUSY", "nvme/vault")
	res, changed := runLockFS(t, apartTree, calls)
	if res.Exit != 0 || len(res.Stderr) != 0 {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if want := "zfs unmount -u nvme/vault\nzfs unmount nvme/vault\nzfs unload-key nvme/vault\nzfs unload-key nvme/vault/own\n"; changed != want {
		t.Fatalf("changes %q, want %q", changed, want)
	}
}

// A key that zfs still refuses once they are unmounted (a volume below open, say) has what was
// unmounted mounted back, a mountpoint before one inside it, and only what was mounted; one that will
// not mount is named. No key is unloaded, and the refusal is zfs's own, as before.
func TestLockFSScriptMountsBackWhenTheKeyStays(t *testing.T) {
	_, calls := stubRoot(t)
	t.Setenv("STUB_KEYBUSY", "nvme/vault")
	t.Setenv("STUB_FAIL", "zfs:unload-key:nvme/vault zfs:mount:nvme/vault/own")
	res, changed := runLockFS(t, apartTree, calls)
	if res.Exit != 3 || string(res.Stderr) != "UNMOUNTED\tnvme/vault/own\nUNMOUNT\tnvme/vault\tstub: zfs unload-key failed\n" {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if want := "zfs unmount -u nvme/vault\nzfs unmount nvme/vault\nzfs unload-key nvme/vault\n" +
		"zfs mount nvme/vault/b\nzfs mount nvme/vault/a\nzfs mount nvme/vault\nzfs mount nvme/vault/own\n"; changed != want {
		t.Fatalf("changes %q, want %q", changed, want)
	}
}

// A filesystem held open stops the lock in the second try too, and is named: no key is unloaded.
func TestLockFSScriptApartStillBusy(t *testing.T) {
	_, calls := stubRoot(t)
	t.Setenv("STUB_KEYBUSY", "nvme/vault")
	t.Setenv("STUB_FAIL", "zfs:unmount:nvme/vault")
	res, changed := runLockFS(t, apartTree, calls)
	if res.Exit != 3 || string(res.Stderr) != "UNMOUNT\tnvme/vault\tstub: zfs unmount failed\n" || changed != "zfs unmount -u nvme/vault\nzfs unmount nvme/vault\n" {
		t.Fatalf("exit %d stderr %q changes %q", res.Exit, res.Stderr, changed)
	}
}
