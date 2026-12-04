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
// message; a mount that fails once the key is loaded fails the unlock too.
func TestLoadMountScriptFailures(t *testing.T) {
	_, calls := stubRoot(t)
	t.Setenv("STUB_FAIL", "zfs:load-key")
	res, _, _ := runLoadMount(t, "wrong")
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "stub: zfs load-key failed") || strings.Contains(calls(), "zfs mount") {
		t.Fatalf("load-key failed: exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
	t.Setenv("STUB_FAIL", "zfs:mount")
	res, loadIn, _ := runLoadMount(t, "s3cret")
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "stub: zfs mount failed") || loadIn != "s3cret\n" {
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
// calls that change something (unmount, unload-key), in order.
func runLockFS(t *testing.T, tree string, calls func() string) (runner.Result, string) {
	t.Helper()
	t.Setenv("STUB_TREE", tree)
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvUnmountUnload("nvme/vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	var changed []string
	for _, l := range strings.SplitAfter(calls(), "\n") {
		if strings.HasPrefix(l, "zfs unmount ") || strings.HasPrefix(l, "zfs unload-key ") {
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
	if !strings.HasPrefix(calls(), "zfs list -H -r -t filesystem,volume -o name,encryptionroot,keystatus,mounted nvme/vault\n") {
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

// An unmount zfs refuses (busy) stops the lock there, before any key is unloaded, naming the
// dataset with zfs's message; a top-most filesystem unmounted before it is named too. A root that is
// mounted is the only unmount, so its refusal changes nothing.
func TestLockFSScriptUnmountRefused(t *testing.T) {
	_, calls := stubRoot(t)
	tree := "nvme/vault\tnvme/vault\tavailable\tno\n" +
		"nvme/vault/a\tnvme/vault\tavailable\tyes\n" +
		"nvme/vault/b\tnvme/vault/b\tavailable\tyes\n" +
		"nvme/vault/c\tnvme/vault/c\tavailable\tno\n"
	t.Setenv("STUB_FAIL", "zfs:unmount:nvme/vault/b")
	res, changed := runLockFS(t, tree, calls)
	if res.Exit != 3 || string(res.Stderr) != "UNMOUNTED\tnvme/vault/a\nUNMOUNT\tnvme/vault/b\tstub: zfs unmount failed\n" {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if strings.Contains(calls(), "unload-key") || strings.Contains(calls(), "zfs get") || changed != "zfs unmount -u nvme/vault/a\nzfs unmount -u nvme/vault/b\n" {
		t.Fatalf("a key was touched or the lock went on after the refusal: %q", calls())
	}

	_, calls = stubRoot(t)
	t.Setenv("STUB_FAIL", "zfs:unmount:nvme/vault")
	res, changed = runLockFS(t, vaultTree, calls)
	if res.Exit != 3 || string(res.Stderr) != "UNMOUNT\tnvme/vault\tstub: zfs unmount failed\n" || changed != "zfs unmount -u nvme/vault\n" {
		t.Fatalf("root busy: exit %d stderr %q changes %q", res.Exit, res.Stderr, changed)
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
	if res, _ := runLockFS(t, vaultTree, calls); res.Exit != 3 || string(res.Stderr) != "UNLISTED\tstub: zfs list failed\n" || calls() != "zfs list -H -r -t filesystem,volume -o name,encryptionroot,keystatus,mounted nvme/vault\n" {
		t.Fatalf("list failed: exit %d stderr %q calls %q", res.Exit, res.Stderr, calls())
	}
}
