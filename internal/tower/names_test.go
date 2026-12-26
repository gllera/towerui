package tower

import (
	"fmt"
	"strings"
	"testing"
)

func TestValidNames(t *testing.T) {
	cases := []struct {
		name  string
		check func(string) error
		in    string
		ok    bool
	}{
		{"vm", ValidVM, "puck.v2", true},
		{"vm", ValidVM, "Desktop 11", true},
		{"vm", ValidVM, "gateway", true},
		{"vm", ValidVM, "", false},
		{"vm", ValidVM, "-x", false},
		{"vm", ValidVM, "Desktop 11 ", false},
		{"vm", ValidVM, "$(id)", false},
		{"vm", ValidVM, "a;b", false},
		{"vm", ValidVM, "a/b", false},
		{"vm", ValidVM, "a\nb", false},
		{"dataset", ValidDataset, "nvme", true},
		{"dataset", ValidDataset, "nvme/vms/Desktop 11", true},
		{"dataset", ValidDataset, "hdd/backups/nvme", true},
		{"dataset", ValidDataset, "tank/x", false},
		{"dataset", ValidDataset, "nvme/", false},
		{"dataset", ValidDataset, "nvme/../hdd", false},
		{"dataset", ValidDataset, "nvme/vms@x", false},
		{"dataset", ValidDataset, "nvme/$(id)", false},
		{"snapshot", ValidSnapshot, "ui-20261010-1200", true},
		{"snapshot", ValidSnapshot, "cutover-prev", true},
		{"snapshot", ValidSnapshot, "", false},
		{"snapshot", ValidSnapshot, "a b", false},
		{"snapshot", ValidSnapshot, "a@b", false},
		{"pool", ValidPool, "nvme", true},
		{"pool", ValidPool, "Nvme", false},
		{"pool", ValidPool, "-x", false},
		{"update", ValidUpdateID, "toweros-20261007.2", true},
		{"update", ValidUpdateID, "toweros-2026107.2", false},
		{"update", ValidUpdateID, "toweros-20261007.2/../x", false},
	}
	for _, c := range cases {
		if err := c.check(c.in); (err == nil) != c.ok {
			t.Errorf("%s %q: err=%v, want ok=%v", c.name, c.in, err, c.ok)
		}
	}
}

// virsh takes a name for the ID of a running VM, then for a UUID, and only then for a name: libvirt
// 12.3 finds the VM with ID 1 under "1" and "01", and one by its UUID in either case, or with spaces
// for the dashes. A VM so named is one no command can be trusted to reach.
func TestVirshNameIsNoIDOrUUID(t *testing.T) {
	const uuid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	for _, bad := range []string{"1", "007", "4294967297", uuid, strings.ToUpper(uuid), strings.ReplaceAll(uuid, "-", " ")} {
		if err := VirshName(bad, ""); err == nil {
			t.Errorf("%q is taken for a name", bad)
		}
		if err := ValidVM(bad); err != nil {
			t.Errorf("a VM made elsewhere may be named %q: %v", bad, err)
		}
		if err := ValidNewVM(bad); err == nil {
			t.Errorf("a new VM may be named %q", bad)
		}
	}
	for _, ok := range []string{"gateway", "Desktop 11", "1a", "7.2", "0x1", strings.ReplaceAll(uuid, "-", ""), uuid + "0", "g" + uuid[1:]} {
		if err := VirshName(ok, ""); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

// The refusal is no dead end: it gives the commands that reach the VM on Tower, by its UUID, or where
// the UUID is when the VM could not be read. Seen on libvirt 12.3: domrename wants the VM shut off, and
// a paused one takes no shutdown.
func TestVirshNameSaysHowToReachTheVM(t *testing.T) {
	const uuid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	got := fmt.Sprint(VirshName("3", uuid))
	for _, want := range []string{"virsh shutdown " + uuid, "virsh destroy " + uuid, "once it is shut off, virsh domrename " + uuid + " NEW-NAME",
		"Its disk stays where it is, so towerui will start the renamed VM but not delete or copy it"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not say %q", got, want)
		}
	}
	got = fmt.Sprint(VirshName("3", ""))
	for _, want := range []string{"virsh list --all --uuid --name", "virsh shutdown UUID", "virsh domrename UUID NEW-NAME"} {
		if !strings.Contains(got, want) {
			t.Errorf("without its UUID, %q does not say %q", got, want)
		}
	}
}

func TestHumanBytes(t *testing.T) {
	for in, want := range map[uint64]string{0: "0 B", 1023: "1023 B", 1536: "1.5 KiB", 31457280 * 1024: "30.0 GiB", 23983097380864: "21.8 TiB"} {
		if got := HumanBytes(in); got != want {
			t.Errorf("HumanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestValidNewDatasetPart(t *testing.T) {
	for _, ok := range []string{"data", "a.b_c-d", "X1"} {
		if err := ValidNewDatasetPart(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "with space", "a/b", ".", "..", "-lead", "a@b", strings.Repeat("x", 65)} {
		if err := ValidNewDatasetPart(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
