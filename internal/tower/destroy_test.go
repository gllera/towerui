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

// zfs destroy -r destroys the snapshots before it finds the dataset busy, so a mounted one is
// unmounted first: a busy one stops there, with everything it had, and one that zfs will not
// destroy even so is mounted back.
func TestDestroyUnmountsFirst(t *testing.T) {
	const (
		read, unmount, destroy = "zfs get -H -o value mountpoint,mounted,canmount nvme/data\n", "zfs unmount nvme/data\n", "zfs destroy -r nvme/data\n"
		list, mount, mountRO   = "zfs list -H -o name -t snapshot -d 1 nvme/data\n", "zfs mount nvme/data\n", "zfs mount -o ro nvme/data\n"
		fuser                  = "udevadm settle -t 5\nfuser /dev/zvol/nvme/data\n"
	)
	for name, c := range map[string]struct {
		env   map[string]string
		calls string
		exit  int
		want  string // on stderr
	}{
		"mounted":               {nil, read + list + unmount + destroy, 0, ""},
		"not mounted":           {map[string]string{"STUB_MOUNTED": "no"}, read + list + destroy, 0, ""},
		"a volume":              {map[string]string{"STUB_MOUNTED": "-", "STUB_MOUNTPOINT": "-"}, read + list + fuser + destroy, 0, ""},
		"a volume, open":        {map[string]string{"STUB_MOUNTED": "-", "STUB_MOUNTPOINT": "-", "STUB_OPEN": "812 945"}, read + list + fuser, 2, "REFUSED: nvme/data is open (process 812 945): close it there first"},
		"busy":                  {map[string]string{"STUB_FAIL": "zfs:unmount"}, read + list + unmount, 1, "FAILED: zfs unmount nvme/data: stub: zfs unmount failed; nothing deleted"},
		"the destroy fails":     {map[string]string{"STUB_FAIL": "zfs:destroy"}, read + list + unmount + destroy + list + mount, 1, "FAILED: zfs destroy -r nvme/data: stub: zfs destroy failed; nothing deleted"},
		"held elsewhere":        {map[string]string{"STUB_FAIL": "zfs:destroy", "STUB_HELD": "nvme/data"}, read + list + unmount + destroy + list + mount + mountRO, 1, "FAILED: zfs destroy -r nvme/data: stub: zfs destroy failed; nothing deleted"},
		"nor mounts back":       {map[string]string{"STUB_FAIL": "zfs:destroy zfs:mount"}, read + list + unmount + destroy + list + mount + mountRO, 1, "FAILED: zfs destroy -r nvme/data: stub: zfs destroy failed; nothing deleted; zfs mount nvme/data failed"},
		"a volume, busy":        {map[string]string{"STUB_MOUNTED": "-", "STUB_MOUNTPOINT": "-", "STUB_FAIL": "zfs:destroy"}, read + list + fuser + destroy + list, 1, "FAILED: zfs destroy -r nvme/data: stub: zfs destroy failed; nothing deleted"},
		"its snapshots unknown": {map[string]string{"STUB_FAIL": "zfs:list"}, read + list, 2, "stub: zfs list failed\nREFUSED: could not list the snapshots of nvme/data"},
		"its mounts unknown":    {map[string]string{"STUB_FAIL": "zfs:get"}, read, 2, "stub: zfs get failed\nREFUSED: could not read where nvme/data mounts"},
	} {
		t.Run(name, func(t *testing.T) {
			root, calls := stubRoot(t)
			t.Setenv("STUB_DATASETS", "nvme/data")
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			addMount(t, root, "nvme/data", "/", "mnt/nvme/data")
			addMount(t, root, "nvme/data.v2", "/", "mnt/nvme/data.v2")
			res, err := runner.Local{}.Run(context.Background(), tower.ArgvDestroyRecursive("nvme/data"), nil)
			if err != nil || res.Exit != c.exit || strings.TrimSpace(string(res.Stderr)) != c.want {
				t.Errorf("exit %d err %v stderr %q, want %d %q", res.Exit, err, res.Stderr, c.exit, c.want)
			}
			if got := strings.ReplaceAll(calls(), root, ""); got != c.calls {
				t.Errorf("calls:\n%swant:\n%s", got, c.calls)
			}
		})
	}
}

// zfs unmount takes no legacy mount (nor one of a dataset with mountpoint=none), so umount does it,
// and mount puts it back where it was, with the options it had.
func TestDestroyUnmountsALegacyMount(t *testing.T) {
	const (
		read    = "zfs get -H -o value mountpoint,mounted,canmount nvme/my data\nzfs list -H -o name -t snapshot -d 1 nvme/my data\n"
		umount  = "umount /srv/my films\n"
		destroy = "zfs destroy -r nvme/my data\n"
		back    = "zfs list -H -o name -t snapshot -d 1 nvme/my data\nmount -t zfs -o ro,noatime,xattr,posixacl nvme/my data /srv/my films\n"
		failed  = "FAILED: zfs destroy -r nvme/my data: stub: zfs destroy failed; nothing deleted"
	)
	for name, c := range map[string]struct {
		mountpoint, fail string // fail: as STUB_FAIL, UMOUNT for the umount
		calls            string
		exit             int
		want             string
	}{
		"legacy":            {"legacy", "", read + umount + destroy, 0, ""},
		"none":              {"none", "", read + umount + destroy, 0, ""},
		"busy":              {"legacy", "UMOUNT", read + umount, 1, "FAILED: umount /srv/my films: stub: umount /srv/my films failed; nothing deleted"},
		"the destroy fails": {"legacy", "zfs:destroy", read + umount + destroy + back, 1, failed},
		"nor mounts back":   {"legacy", "zfs:destroy mount:-t", read + umount + destroy + back, 1, failed + "; mount -t zfs nvme/my data /srv/my films failed"},
	} {
		t.Run(name, func(t *testing.T) {
			root, calls := stubRoot(t)
			real, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("STUB_DATASETS", "nvme/my data")
			t.Setenv("STUB_MOUNTPOINT", c.mountpoint)
			t.Setenv("STUB_FAIL", strings.Replace(c.fail, "UMOUNT", "umount:"+real+"/srv/my films", 1))
			addMount(t, root, "nvme/my data", "/", "srv/my films")
			mustWrite(t, filepath.Join(root, "proc/mounts"), "nvme/my /elsewhere zfs rw 0 0\n"+
				`nvme/my\040data `+real+`/srv/my\040films zfs ro,noatime,xattr,posixacl 0 0`+"\nnvme/my\\040data.v2 /v2 zfs rw 0 0\n")
			res, err := runner.Local{}.Run(context.Background(), tower.ArgvDestroyRecursive("nvme/my data"), nil)
			if got := strings.TrimSpace(strings.ReplaceAll(string(res.Stderr), real, "")); err != nil || res.Exit != c.exit || got != c.want {
				t.Errorf("exit %d err %v stderr %q, want %d %q", res.Exit, err, got, c.exit, c.want)
			}
			if got := strings.ReplaceAll(calls(), real, ""); got != c.calls {
				t.Errorf("calls:\n%swant:\n%s", got, c.calls)
			}
		})
	}
}

// Killed between the unmount and the destroy, or in the destroy, it would leave the dataset
// unmounted and say nothing.
func TestDestroyIsNotInterrupted(t *testing.T) {
	for _, sig := range []string{"TERM", "INT"} {
		for _, at := range []string{"zfs:unmount", "zfs:destroy"} {
			_, calls := stubRoot(t)
			t.Setenv("STUB_DATASETS", "nvme/data")
			t.Setenv("STUB_FAIL_ONCE", "zfs:destroy")
			t.Setenv("STUB_HOOK", "zfs:unmount") // the first of the two is where STUB_HOOK runs its command
			if at == "zfs:destroy" {
				t.Setenv("STUB_FAIL_ONCE", "")
				t.Setenv("STUB_HOOK", at)
			}
			t.Setenv("STUB_HOOK_CMD", `kill -`+sig+` "$(cut -d' ' -f4 "/proc/$PPID/stat")"`)
			res, err := runner.Local{}.Run(context.Background(), tower.ArgvDestroyRecursive("nvme/data"), nil)
			switch got := strings.TrimSpace(string(res.Stderr)); {
			case at == "zfs:destroy" && (err != nil || res.Exit != 0 || got != ""):
				t.Errorf("%s at %s: exit %d err %v stderr %q", sig, at, res.Exit, err, got)
			case at == "zfs:unmount" && (err != nil || res.Exit != 1 || !strings.HasSuffix(got, "; nothing deleted") || !strings.HasSuffix(calls(), "zfs mount nvme/data\n")):
				t.Errorf("%s at %s: exit %d err %v stderr %q calls:\n%s", sig, at, res.Exit, err, got, calls())
			}
		}
	}
}

// zfs destroys the snapshots it can and then fails: the message does not say that nothing went.
func TestDestroySaysWhenSnapshotsAreGone(t *testing.T) {
	root, calls := stubRoot(t)
	// zfs in front of the stub: a snapshot goes with the destroy that fails
	list := filepath.Join(root, "snapshots")
	stub, err := filepath.Abs("testdata/stubs/zfs")
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, list, "nvme/data@s1\nnvme/data@s2\n")
	mustWrite(t, filepath.Join(root, "bin/zfs"), `#!/bin/sh
case "$*" in
"list "*" snapshot "*) cat "`+list+`"; exit ;;
"destroy -r nvme/data") echo nvme/data@s2 > "`+list+`" ;;
esac
exec "`+stub+`" "$@"
`)
	if err := os.Chmod(filepath.Join(root, "bin/zfs"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
	t.Setenv("STUB_FAIL", "zfs:destroy")
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvDestroyRecursive("nvme/data"), nil)
	const want = "FAILED: zfs destroy -r nvme/data: stub: zfs destroy failed; snapshots of it are destroyed; the dataset and its files stay"
	if err != nil || res.Exit != 1 || strings.TrimSpace(string(res.Stderr)) != want {
		t.Fatalf("exit %d err %v stderr %q, want %q", res.Exit, err, res.Stderr, want)
	}
	inOrder(t, calls(), "zfs unmount nvme/data\n", "zfs destroy -r nvme/data\n", "zfs mount nvme/data\n")
}

// One mounted in a second place too (a folder of it bound elsewhere) stays mounted there after the
// unmount: zfs would destroy the snapshots and may then find it busy, and mounts none back that is
// still mounted. Both deletes refuse it before they change anything.
func TestDatasetMountedTwiceIsNotDeleted(t *testing.T) {
	for name, argv := range map[string][]string{
		"destroy":        tower.ArgvDestroyRecursive("nvme/data"),
		"keep its files": tower.ArgvDatasetMerge("nvme/data", "/mnt/nvme/data", "/mnt/nvme"),
	} {
		for what, dir := range map[string]string{"a folder of it": "/sub", "all of it": "/"} {
			t.Run(name+", "+what, func(t *testing.T) {
				root, calls := mergeRoot(t)
				addMount(t, root, "nvme/data", "/", "mnt/nvme/data")
				addMount(t, root, "nvme/data", dir, "srv/my films")
				res, err := runner.Local{}.Run(context.Background(), argv, nil)
				real, _ := filepath.EvalSymlinks(root)
				want := "REFUSED: nvme/data is mounted at " + real + "/mnt/nvme/data and at " + real + "/srv/my films: unmount one of them first"
				if err != nil || res.Exit != 2 || strings.TrimSpace(string(res.Stderr)) != want {
					t.Errorf("exit %d err %v stderr %q, want %q", res.Exit, err, res.Stderr, want)
				}
				if c := calls(); strings.Contains(c, "zfs unmount") || strings.Contains(c, "zfs destroy") || strings.Contains(c, "zfs mount") {
					t.Errorf("a refusal changed something:\n%s", c)
				}
			})
		}
	}
}
