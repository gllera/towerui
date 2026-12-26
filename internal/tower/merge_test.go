package tower_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// mergeRoot lays out a dataset nvme/data mounted at /mnt/nvme/data under its parent /mnt/nvme,
// with a file, a nested file and a symlink, which the stub's unmount takes away and its mount brings back.
func mergeRoot(t *testing.T) (root string, calls func() string) {
	t.Helper()
	root, calls = stubRoot(t)
	mustWrite(t, filepath.Join(root, "mnt/nvme/data/a.txt"), "alpha")
	mustWrite(t, filepath.Join(root, "mnt/nvme/data/sub/b.txt"), "bravo")
	if err := os.Symlink("a.txt", filepath.Join(root, "mnt/nvme/data/link")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUB_DATASETS", "nvme/data")
	t.Setenv("STUB_MNT", filepath.Join(root, "mnt/nvme/data"))
	return root, calls
}

// logCp puts a cp on PATH that logs its call beside the stubs' and then runs the real one, or fails
// when fail is set.
func logCp(t *testing.T, root string, fail bool) {
	t.Helper()
	real, err := exec.LookPath("cp")
	if err != nil {
		t.Fatal(err)
	}
	then := `exec "` + real + `" "$@"`
	if fail {
		then = "exit 1"
	}
	mustWrite(t, filepath.Join(root, "bin/cp"), "#!/bin/sh\nprintf 'cp %s\\n' \"$*\" >> \"$STUB_LOG\"\n"+then+"\n")
	if err := os.Chmod(filepath.Join(root, "bin/cp"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
}

func runMerge(t *testing.T) (runner.Result, error) {
	t.Helper()
	return runner.Local{}.Run(context.Background(), tower.ArgvDatasetMerge("nvme/data", "/mnt/nvme/data", "/mnt/nvme"), nil)
}

func TestMergeScriptLocally(t *testing.T) {
	root, calls := mergeRoot(t)
	logCp(t, root, false)
	res, err := runMerge(t)
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s stdout %s", res.Exit, err, res.Stderr, res.Stdout)
	}
	inOrder(t, calls(), "zfs get -H -o value mounted nvme/data\n", "zfs get -H -o value mounted nvme\n", "zfs get -H -o value snapdir nvme/data\n",
		"zfs mount -o remount,ro nvme/data\n", "cp -ax ", "zfs unmount nvme/data\n", "zfs list -H -o name -t snapshot -d 1 nvme/data\n", "zfs destroy nvme/data@%\n", "zfs destroy nvme/data\n")
	if strings.Contains(calls(), "destroy -r") {
		t.Fatalf("the merge must never destroy recursively (a child made meanwhile would go too):\n%s", calls())
	}
	if strings.Contains(calls(), "zfs mount nvme/data\n") || strings.Contains(calls(), "remount,rw") {
		t.Fatalf("a dataset on its way to the destroy is never mounted back:\n%s", calls())
	}
	if a, _ := readFile(t, filepath.Join(root, "mnt/nvme/data/a.txt")); a != "alpha" {
		t.Fatalf("a.txt %q", a)
	}
	if b, _ := readFile(t, filepath.Join(root, "mnt/nvme/data/sub/b.txt")); b != "bravo" {
		t.Fatalf("sub/b.txt %q", b)
	}
	if l, err := os.Readlink(filepath.Join(root, "mnt/nvme/data/link")); err != nil || l != "a.txt" {
		t.Fatalf("link %q %v", l, err)
	}
	if left, _ := filepath.Glob(filepath.Join(root, "mnt/nvme/.towerui-merge-*")); len(left) != 0 {
		t.Fatalf("temp copy left: %v", left)
	}
	out := string(res.Stdout)
	if !strings.Contains(out, "4 entries") || !strings.Contains(out, "DONE: nvme/data deleted; its files are at /mnt/nvme/data") {
		t.Fatalf("stdout %q", out)
	}
}

func TestMergeScriptRefusesUnmounted(t *testing.T) {
	root, calls := mergeRoot(t)
	t.Setenv("STUB_MOUNTED", "no")
	res, _ := runMerge(t)
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: nvme/data is not mounted") || strings.Contains(calls(), "zfs destroy") {
		t.Fatalf("exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
	if left, _ := filepath.Glob(filepath.Join(root, "mnt/nvme/.towerui-merge-*")); len(left) != 0 {
		t.Fatalf("temp copy left: %v", left)
	}
}

// The copy is what stays, so nothing may change the source once it began: the dataset is read-only
// from before the copy. zfs refuses that while a file in it is open for writing, and the merge stops
// there, with nothing copied.
func TestMergeScriptRefusesADatasetBeingWritten(t *testing.T) {
	root, calls := mergeRoot(t)
	logCp(t, root, false)
	t.Setenv("STUB_FAIL", "zfs:mount")
	res, _ := runMerge(t)
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: nvme/data could not be made read-only for the copy: close what has a file in it open for writing, and try again") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	if strings.Contains(calls(), "cp -ax") || strings.Contains(calls(), "zfs unmount") || strings.Contains(calls(), "zfs destroy") {
		t.Fatalf("calls %s", calls())
	}
}

// A merge that fails before the unmount leaves the dataset writable, as it was.
func TestMergeScriptMakesTheDatasetWritableAgain(t *testing.T) {
	root, calls := mergeRoot(t)
	logCp(t, root, true)
	res, _ := runMerge(t)
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "FAILED: copy into ") || !strings.Contains(string(res.Stderr), "nothing deleted") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "zfs mount -o remount,ro nvme/data\n", "cp -ax ", "zfs mount -o remount,rw nvme/data\n")
	if strings.Contains(calls(), "zfs unmount") {
		t.Fatalf("calls %s", calls())
	}
}

// A dataset that was read-only before the merge is left read-only by one that fails.
func TestMergeScriptLeavesAReadOnlyDatasetReadOnly(t *testing.T) {
	root, calls := mergeRoot(t)
	logCp(t, root, true)
	t.Setenv("STUB_READONLY", "on local")
	res, _ := runMerge(t)
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "FAILED: copy into ") || strings.Contains(calls(), "remount") {
		t.Fatalf("exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
}

// A mount that is read-only for now ("temporary" to zfs, as a merge that was killed leaves it) is not
// the dataset's own setting: a merge that fails makes it writable.
func TestMergeScriptMakesATemporarilyReadOnlyDatasetWritable(t *testing.T) {
	root, calls := mergeRoot(t)
	logCp(t, root, true)
	t.Setenv("STUB_READONLY", "on temporary")
	res, _ := runMerge(t)
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "FAILED: copy into ") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "zfs mount -o remount,ro nvme/data\n", "cp -ax ", "zfs mount -o remount,rw nvme/data\n")
}

// What it cannot read of the dataset's readonly it does not guess: nothing is done.
func TestMergeScriptRefusesAnUnreadReadOnly(t *testing.T) {
	_, calls := mergeRoot(t)
	t.Setenv("STUB_READONLY", "")
	res, _ := runMerge(t)
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: could not read whether nvme/data is read-only") || strings.Contains(calls(), "zfs unmount") {
		t.Fatalf("exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
}

// A merge of a dataset that is read-only of its own is stopped as any other: the copy goes again, and
// the mount is not touched.
func TestMergeScriptInterruptedOnAReadOnlyDataset(t *testing.T) {
	root, calls := mergeRoot(t)
	mustWrite(t, filepath.Join(root, "bin/cp"), "#!/bin/sh\nmkdir \""+filepath.Join(root, "mnt/nvme/.towerui-merge-data")+"\"\nkill -TERM $PPID\n")
	if err := os.Chmod(filepath.Join(root, "bin/cp"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
	t.Setenv("STUB_READONLY", "on local")
	res, _ := runMerge(t)
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "FAILED: interrupted; nothing deleted") || strings.Contains(calls(), "remount") {
		t.Fatalf("exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
	if left, _ := filepath.Glob(filepath.Join(root, "mnt/nvme/.towerui-merge-*")); len(left) != 0 {
		t.Fatalf("temp copy left: %v", left)
	}
}

// A merge that is stopped (its shell gets a signal) puts things back too, as any failure does.
func TestMergeScriptInterruptedPutsThingsBack(t *testing.T) {
	root, calls := mergeRoot(t)
	t.Setenv("STUB_HOOK", "zfs:mount") // the remount's; the stub's parent is the script
	t.Setenv("STUB_HOOK_CMD", `kill -TERM "$(cut -d' ' -f4 "/proc/$PPID/stat")"`)
	res, _ := runMerge(t)
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "FAILED: interrupted; nothing deleted") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "zfs mount -o remount,ro nvme/data\n", "zfs mount -o remount,rw nvme/data\n")
	if strings.Contains(calls(), "zfs unmount") || strings.Contains(calls(), "zfs destroy") {
		t.Fatalf("calls %s", calls())
	}
	if left, _ := filepath.Glob(filepath.Join(root, "mnt/nvme/.towerui-merge-*")); len(left) != 0 {
		t.Fatalf("temp copy left: %v", left)
	}
}

// From the unmount on it takes seconds, and the copy may be all there is of the files: a signal does
// not stop it half way.
func TestMergeScriptIsNotInterruptedFromTheUnmountOn(t *testing.T) {
	for _, at := range []string{"zfs:unmount", "zfs:destroy"} {
		root, calls := mergeRoot(t)
		t.Setenv("STUB_HOOK", at)
		t.Setenv("STUB_HOOK_CMD", `kill -TERM "$(cut -d' ' -f4 "/proc/$PPID/stat")"`)
		res, _ := runMerge(t)
		if res.Exit != 0 || !strings.Contains(string(res.Stdout), "DONE: nvme/data deleted") || strings.Contains(calls(), "remount,rw") {
			t.Fatalf("%s: exit %d stderr %s calls %s", at, res.Exit, res.Stderr, calls())
		}
		if a, _ := readFile(t, filepath.Join(root, "mnt/nvme/data/a.txt")); a != "alpha" {
			t.Fatalf("%s: a.txt %q", at, a)
		}
	}
}

func TestMergeScriptKeepsDatasetWhenDestroyFails(t *testing.T) {
	root, calls := mergeRoot(t)
	t.Setenv("STUB_FAIL", "zfs:destroy")
	res, _ := runMerge(t)
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "FAILED: zfs destroy nvme/data") || !strings.Contains(string(res.Stderr), "nothing deleted") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	// The snapshots' destroy failed after the unmount: the dataset is mounted back as it was.
	inOrder(t, calls(), "zfs unmount nvme/data\n", "zfs destroy nvme/data@%\n", "zfs mount nvme/data\n")
	if a, _ := readFile(t, filepath.Join(root, "mnt/nvme/data/a.txt")); a != "alpha" {
		t.Fatalf("source touched: %q", a)
	}
	if left, _ := filepath.Glob(filepath.Join(root, "mnt/nvme/.towerui-merge-*")); len(left) != 0 {
		t.Fatalf("temp copy left: %v", left)
	}
}

// A dataset that is busy (a shell or an open file in it) fails its unmount, which comes before
// any destroy: nothing is deleted, the copy goes again and the dataset was never unmounted.
func TestMergeScriptBusyUnmountDeletesNothing(t *testing.T) {
	root, calls := mergeRoot(t)
	t.Setenv("STUB_FAIL", "zfs:unmount")
	res, _ := runMerge(t)
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "FAILED: zfs unmount nvme/data; the copy was removed again; nothing deleted") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	if strings.Contains(calls(), "zfs destroy") || strings.Contains(calls(), "zfs mount nvme/data\n") {
		t.Fatalf("calls %s", calls())
	}
	inOrder(t, calls(), "zfs unmount nvme/data\n", "zfs mount -o remount,rw nvme/data\n")
	if a, _ := readFile(t, filepath.Join(root, "mnt/nvme/data/a.txt")); a != "alpha" {
		t.Fatalf("source touched: %q", a)
	}
	if left, _ := filepath.Glob(filepath.Join(root, "mnt/nvme/.towerui-merge-*")); len(left) != 0 {
		t.Fatalf("temp copy left: %v", left)
	}
}

// zfs destroys a dataset's snapshots one by one and stops at one it cannot destroy (held or cloned
// since the check): the message must not say that nothing was deleted when some are gone.
func TestMergeScriptSaysWhenSomeSnapshotsAreGone(t *testing.T) {
	root, calls := mergeRoot(t)
	// zfs in front of the stub: s1 goes with the destroy of the snapshots, which s2 then stops
	bin, list := filepath.Join(root, "bin"), filepath.Join(root, "snapshots")
	stub, err := filepath.Abs("testdata/stubs/zfs")
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, list, "nvme/data@s1\nnvme/data@s2\n")
	mustWrite(t, filepath.Join(bin, "zfs"), `#!/bin/sh
case "$*" in
"list "*" snapshot "*) cat "`+list+`"; exit ;;
"destroy nvme/data@%") echo nvme/data@s2 > "`+list+`" ;;
esac
exec "`+stub+`" "$@"
`)
	if err := os.Chmod(filepath.Join(bin, "zfs"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("STUB_FAIL", "zfs:destroy")
	res, _ := runMerge(t)
	if want := "the copy was removed again; some of its snapshots are destroyed; the dataset and its files stay"; res.Exit != 1 || !strings.Contains(string(res.Stderr), want) {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "zfs unmount nvme/data\n", "zfs destroy nvme/data@%\n", "zfs mount nvme/data\n")
}

// A dataset that another mount namespace holds unmounts here and is not destroyed. It is read-only
// there still, and zfs mounts it back only so: it is mounted read-only and then made writable, unless
// it was read-only of its own.
func TestMergeScriptMountsBackWhatAnotherNamespaceHolds(t *testing.T) {
	for _, own := range []string{"off default", "on local"} {
		root, calls := mergeRoot(t)
		t.Setenv("STUB_READONLY", own)
		t.Setenv("STUB_FAIL", "zfs:destroy:nvme/data")
		t.Setenv("STUB_HELD", "nvme/data")
		res, _ := runMerge(t)
		if want := "FAILED: zfs destroy nvme/data; the copy was removed again; its snapshots are destroyed; the dataset and its files stay\n"; res.Exit != 1 || !strings.HasSuffix(string(res.Stderr), want) {
			t.Fatalf("readonly=%s: exit %d stderr %s", own, res.Exit, res.Stderr)
		}
		inOrder(t, calls(), "zfs unmount nvme/data\n", "zfs mount nvme/data\n", "zfs mount -o ro nvme/data\n")
		if rw := strings.Contains(calls(), "zfs mount -o remount,rw nvme/data\n"); rw != (own == "off default") {
			t.Fatalf("readonly=%s: made writable %v: %s", own, rw, calls())
		}
		if a, _ := readFile(t, filepath.Join(root, "mnt/nvme/data/a.txt")); a != "alpha" {
			t.Fatalf("source touched: %q", a)
		}
	}
}

// Files of the parent's that lie under the dataset's mountpoint show once it is unmounted: they stand
// where its files are to go, so the merge stops there, before anything is destroyed, and names them.
func TestMergeScriptStopsAtFilesUnderTheMountpoint(t *testing.T) {
	root, calls := mergeRoot(t)
	t.Setenv("STUB_UNDER", "a note|film.mkv")
	res, _ := runMerge(t)
	if want := "FAILED: /mnt/nvme/data holds files of nvme's own under nvme/data, hidden while it is mounted (a note, film.mkv): unmount it in a shell and move them away first; the copy was removed again; nothing deleted\n"; res.Exit != 1 || string(res.Stderr) != want {
		t.Fatalf("exit %d stderr %q, want %q", res.Exit, res.Stderr, want)
	}
	inOrder(t, calls(), "zfs unmount nvme/data\n", "zfs mount nvme/data\n")
	if strings.Contains(calls(), "zfs destroy") {
		t.Fatalf("something was destroyed:\n%s", calls())
	}
	if a, _ := readFile(t, filepath.Join(root, "mnt/nvme/data/a.txt")); a != "alpha" {
		t.Fatalf("source touched: %q", a)
	}
	if left, _ := filepath.Glob(filepath.Join(root, "mnt/nvme/.towerui-merge-*")); len(left) != 0 {
		t.Fatalf("temp copy left: %v", left)
	}
	// more than a few are counted, not listed
	mergeRoot(t)
	t.Setenv("STUB_UNDER", "1|2|3|4|5|6|7")
	if res, _ := runMerge(t); !strings.Contains(string(res.Stderr), "(1, 2, 3, 4, 5 and 2 more)") {
		t.Fatalf("stderr %s", res.Stderr)
	}
}

// The copy of a merge that was killed may be the only one: once its dataset was destroyed, the files
// are nowhere else. The refusal it causes says so, and leaves it.
func TestMergeScriptKeepsTheCopyOfAKilledMerge(t *testing.T) {
	root, _ := mergeRoot(t)
	mustWrite(t, filepath.Join(root, "mnt/nvme/.towerui-merge-data/old.txt"), "old")
	res, _ := runMerge(t)
	if want := "REFUSED: /mnt/nvme/.towerui-merge-data exists, left by a delete that was cut short: it may be the only copy of those files, so look before you remove it\n"; res.Exit != 2 || string(res.Stderr) != want {
		t.Fatalf("exit %d stderr %q, want %q", res.Exit, res.Stderr, want)
	}
	if o, _ := readFile(t, filepath.Join(root, "mnt/nvme/.towerui-merge-data/old.txt")); o != "old" {
		t.Fatalf("old.txt %q", o)
	}
}

// Once the snapshots are destroyed, a dataset that will not go says so: its snapshots are gone,
// it and its files stay (mounted back), and never "nothing deleted".
func TestMergeScriptSaysSnapshotsAreGoneWhenTheDatasetStays(t *testing.T) {
	root, calls := mergeRoot(t)
	t.Setenv("STUB_FAIL", "zfs:destroy:nvme/data")
	res, _ := runMerge(t)
	stderr := string(res.Stderr)
	if res.Exit != 1 || strings.Contains(stderr, "nothing deleted") ||
		!strings.Contains(stderr, "FAILED: zfs destroy nvme/data; the copy was removed again; its snapshots are destroyed; the dataset and its files stay") {
		t.Fatalf("exit %d stderr %s", res.Exit, stderr)
	}
	if n := strings.Count(calls(), "zfs destroy nvme/data\n"); n != 5 {
		t.Fatalf("%d dataset destroys, want 5 tries:\n%s", n, calls())
	}
	inOrder(t, calls(), "zfs unmount nvme/data\n", "zfs destroy nvme/data@%\n", "zfs destroy nvme/data\n", "zfs mount nvme/data\n")
	if a, _ := readFile(t, filepath.Join(root, "mnt/nvme/data/a.txt")); a != "alpha" {
		t.Fatalf("source touched: %q", a)
	}
	if left, _ := filepath.Glob(filepath.Join(root, "mnt/nvme/.towerui-merge-*")); len(left) != 0 {
		t.Fatalf("temp copy left: %v", left)
	}
}

// A remount that fails on the way back is named too, ahead of what was deleted.
func TestMergeScriptSaysWhenTheRemountFails(t *testing.T) {
	_, _ = mergeRoot(t)
	t.Setenv("STUB_FAIL", "zfs:destroy:nvme/data zfs:mount")
	t.Setenv("STUB_READONLY", "on local") // so that the mount back is the only zfs mount
	res, _ := runMerge(t)
	if want := "the copy was removed again; zfs mount nvme/data failed; its snapshots are destroyed; the dataset and its files stay"; res.Exit != 1 || !strings.Contains(string(res.Stderr), want) {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
}

// A dataset destroy that fails once (briefly busy) is tried again and the merge completes.
func TestMergeScriptRetriesTheDatasetDestroy(t *testing.T) {
	root, calls := mergeRoot(t)
	t.Setenv("STUB_FAIL_ONCE", "zfs:destroy:nvme/data")
	res, err := runMerge(t)
	if err != nil || res.Exit != 0 || !strings.Contains(string(res.Stdout), "DONE: nvme/data deleted") {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	if n := strings.Count(calls(), "zfs destroy nvme/data\n"); n != 2 {
		t.Fatalf("%d dataset destroys, want 2:\n%s", n, calls())
	}
	if a, _ := readFile(t, filepath.Join(root, "mnt/nvme/data/a.txt")); a != "alpha" {
		t.Fatalf("a.txt %q", a)
	}
}

func TestArgvDatasetMergeShape(t *testing.T) {
	argv := tower.ArgvDatasetMerge("nvme/data", "/mnt/nvme/data", "/mnt/nvme")
	if argv[0] != "sh" || argv[1] != "-c" || argv[3] != "towerui-merge" || len(argv) != 7 || argv[4] != "nvme/data" || argv[5] != "/mnt/nvme/data" || argv[6] != "/mnt/nvme" {
		t.Fatalf("argv %q", argv)
	}
}

func TestMergeScriptRefusesVisibleSnapdir(t *testing.T) {
	_, calls := mergeRoot(t)
	t.Setenv("STUB_SNAPDIR", "visible")
	res, _ := runMerge(t)
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: nvme/data shows its snapshots under .zfs") || strings.Contains(calls(), "zfs destroy") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
}

// A broken measurement must not pass as "0 = 0": du and find are checked for a number before
// and after the copy.
func TestMergeScriptFailsWhenItCannotMeasure(t *testing.T) {
	root, calls := mergeRoot(t)
	bin := filepath.Join(root, "bin")
	mustWrite(t, filepath.Join(bin, "du"), "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(filepath.Join(bin, "du"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	res, _ := runMerge(t)
	if res.Exit != 1 || !strings.Contains(string(res.Stderr), "could not measure") || strings.Contains(calls(), "zfs destroy") {
		t.Fatalf("exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
	if left, _ := filepath.Glob(filepath.Join(root, "mnt/nvme/.towerui-merge-*")); len(left) != 0 {
		t.Fatalf("temp copy left: %v", left)
	}
}
