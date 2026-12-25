package tower_test

import (
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/gllera/towerui/internal/tower"
)

func TestValidNewVM(t *testing.T) {
	for _, ok := range []string{"ui-test", "puck-next", "A", "a.b_c-d"} {
		if err := tower.ValidNewVM(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Desktop 11", ".hidden", "-x", "a/b", "a'b", string(make([]byte, 65))} {
		if err := tower.ValidNewVM(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestVMPaths(t *testing.T) {
	if got := tower.VMDataset("puck"); got != "nvme/vms/puck" {
		t.Errorf("VMDataset %q", got)
	}
	if got := tower.VMZvol("puck"); got != "nvme/vms/puck/disk0" {
		t.Errorf("VMZvol %q", got)
	}
	if got := tower.VMZvolDev("Desktop 11"); got != "/dev/zvol/nvme/vms/Desktop+11/disk0" {
		t.Errorf("VMZvolDev %q", got)
	}
	if got := tower.VMDir("puck"); got != "/mnt/nvme/vms/puck" {
		t.Errorf("VMDir %q", got)
	}
	if got := tower.NVRAMPath("puck"); got != "/etc/libvirt/qemu/nvram/puck_VARS.fd" {
		t.Errorf("NVRAMPath %q", got)
	}
}

func TestParseISOs(t *testing.T) {
	got, skipped := tower.ParseISOs([]byte("virtio-win-0.1.266-1.iso\nnotes.txt\nubuntu-26.04.1-desktop-amd64.iso\nWin11 (1).iso\nBOOT.ISO\n\n"))
	want := []string{"ubuntu-26.04.1-desktop-amd64.iso", "virtio-win-0.1.266-1.iso"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
	if want := []string{"BOOT.ISO", "Win11 (1).iso"}; !slices.Equal(skipped, want) {
		t.Fatalf("skipped %q want %q", skipped, want)
	}
	if got, _ := tower.ParseISOs([]byte("../x.iso\n.hidden.iso\n-x.iso\n")); len(got) != 0 {
		t.Fatalf("offered %q", got)
	}
	if argv := tower.ArgvListISOs("/mnt/hdd/isos"); !slices.Equal(argv, []string{"ls", "-1", "/mnt/hdd/isos"}) {
		t.Fatalf("argv %q", argv)
	}
}

func TestNewUUID(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	a, b := tower.NewUUID(), tower.NewUUID()
	if !re.MatchString(a) || !re.MatchString(b) || a == b {
		t.Fatalf("%q %q", a, b)
	}
}

func TestDomainUUIDAndSecureArgv(t *testing.T) {
	b, err := os.ReadFile("testdata/real/dumpxml-puck.v2.xml")
	if err != nil {
		t.Fatal(err)
	}
	if got := tower.DomainUUID(string(b)); got != "c3babe45-e935-538a-c19c-b6502fd810c3" {
		t.Fatalf("uuid %q", got)
	}
	if got := tower.DomainUUID("<domain><name>x</name></domain>"); got != "" {
		t.Fatalf("no uuid: %q", got)
	}
	if argv := tower.ArgvDumpXMLSecure("Desktop 11"); !slices.Equal(argv, []string{"virsh", "dumpxml", "--inactive", "--security-info", "Desktop 11"}) {
		t.Fatalf("argv %q", argv)
	}
}

func TestValidNewVMReservesNew(t *testing.T) {
	if err := tower.ValidNewVM("new"); err == nil {
		t.Fatal("a VM named new would be hidden behind /vm/new")
	}
}
