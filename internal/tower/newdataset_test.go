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

func runNewDataset(t *testing.T, ds, passphrase string) runner.Result {
	t.Helper()
	var stdin []byte
	if passphrase != "" {
		stdin = []byte(passphrase + "\n")
	}
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvCreateDataset(ds, passphrase != "", tower.DatasetProps{}), stdin)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// zfs mounts a new dataset over whatever its path holds, which hides it: a path that holds anything
// is refused before the create, plain or encrypted, and what it held is untouched.
func TestNewDatasetRefusesAPathInUse(t *testing.T) {
	root, calls := stubRoot(t)
	mustWrite(t, filepath.Join(root, "mnt/nvme/media/film.mkv"), "x")
	mustWrite(t, filepath.Join(root, "mnt/nvme/dot/.hidden"), "x")
	mustWrite(t, filepath.Join(root, "mnt/nvme/file"), "x")
	if err := os.Symlink("media", filepath.Join(root, "mnt/nvme/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere", filepath.Join(root, "mnt/nvme/dangling")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"media", "dot", "file", "link", "dangling"} {
		for _, pass := range []string{"", "s3cret-s3cret"} {
			res := runNewDataset(t, "nvme/"+name, pass)
			if want := "REFUSED: /mnt/nvme/" + name + " exists and is not an empty folder"; res.Exit != 2 || !strings.Contains(string(res.Stderr), want) {
				t.Errorf("%s (passphrase %q): exit %d stderr %s", name, pass, res.Exit, res.Stderr)
			}
		}
	}
	if strings.Contains(calls(), "zfs create") {
		t.Fatalf("created all the same:\n%s", calls())
	}
}

// A free path, an empty folder, and a dataset that is not mounted at all (its parent's mountpoint is
// legacy or none) are created, and the passphrase reaches zfs create whole, on stdin alone.
func TestNewDatasetCreates(t *testing.T) {
	root, calls := stubRoot(t)
	stdin := filepath.Join(root, "stdin")
	t.Setenv("STUB_STDIN", stdin)
	if err := os.MkdirAll(filepath.Join(root, "mnt/nvme/empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, ds := range []string{"nvme/free", "nvme/empty"} {
		if res := runNewDataset(t, ds, "s3cret-s3cret"); res.Exit != 0 || !strings.Contains(calls(), "zfs create -o encryption=on -o keyformat=passphrase -o keylocation=prompt "+ds+"\n") {
			t.Fatalf("%s: exit %d stderr %s calls %s", ds, res.Exit, res.Stderr, calls())
		}
		if got, _ := readFile(t, stdin+".create"); got != "s3cret-s3cret\n" {
			t.Fatalf("%s: zfs create read %q", ds, got)
		}
		if got, _ := readFile(t, stdin+".umask"); got != "0022\n" && got != "022\n" { // dash's and ash's
			t.Fatalf("%s: umask %q: the folder zfs makes to mount on would be closed to all but root", ds, got)
		}
	}
	if strings.Contains(calls(), "s3cret") {
		t.Fatalf("passphrase in argv:\n%s", calls())
	}
	for _, mp := range []string{"legacy", "none"} {
		t.Setenv("STUB_MOUNTPOINT", mp)
		if res := runNewDataset(t, "nvme/"+mp, ""); res.Exit != 0 || !strings.Contains(calls(), "zfs create nvme/"+mp+"\n") {
			t.Fatalf("%s: exit %d stderr %s", mp, res.Exit, res.Stderr)
		}
	}
}

// The folder of a parent that is not mounted shows nothing of what the parent holds: a dataset made
// there would hide it once the parent is mounted again. A parent with canmount=off never is, and has
// nothing to hide; neither has one whose children mount nowhere.
func TestNewDatasetBelowAParentNotMounted(t *testing.T) {
	_, calls := stubRoot(t)
	t.Setenv("STUB_MOUNTED", "no")
	for _, can := range []string{"on", "noauto"} {
		t.Setenv("STUB_CANMOUNT", can)
		res := runNewDataset(t, "nvme/media", "")
		if want := "REFUSED: nvme is not mounted, and the new dataset could hide files it holds at /mnt/nvme/media: mount nvme first"; res.Exit != 2 || !strings.Contains(string(res.Stderr), want) || strings.Contains(calls(), "zfs create") {
			t.Fatalf("canmount=%s: exit %d stderr %s", can, res.Exit, res.Stderr)
		}
	}
	t.Setenv("STUB_CANMOUNT", "off")
	if res := runNewDataset(t, "nvme/media", ""); res.Exit != 0 || !strings.Contains(calls(), "zfs create nvme/media\n") {
		t.Fatalf("canmount=off: exit %d stderr %s", res.Exit, res.Stderr)
	}
	t.Setenv("STUB_CANMOUNT", "on")
	t.Setenv("STUB_MOUNTPOINT", "legacy")
	if res := runNewDataset(t, "nvme/leg", ""); res.Exit != 0 || !strings.Contains(calls(), "zfs create nvme/leg\n") {
		t.Fatalf("legacy: exit %d stderr %s", res.Exit, res.Stderr)
	}
}

// Where the dataset would mount is not guessed: a parent whose mountpoint cannot be read, or a path
// that cannot be listed, refuses the create.
func TestNewDatasetRefusesWhatItCannotRead(t *testing.T) {
	_, calls := stubRoot(t)
	t.Setenv("STUB_FAIL", "zfs:get")
	res := runNewDataset(t, "nvme/media", "")
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: could not read where nvme mounts") || strings.Contains(calls(), "zfs create") {
		t.Fatalf("exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
}
