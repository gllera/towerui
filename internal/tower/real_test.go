package tower_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// realOutput reads one file of the per-command captures from before calls.json (2026-10-10 to
// 2026-10-18), which scripts/capture-real.sh no longer writes; zfs-list.txt's last column
// (mounted) was added by hand.
func realOutput(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "real", name))
	if err != nil {
		t.Skipf("no real output %s: %v", name, err)
	}
	return b
}

func TestRealOutputParses(t *testing.T) {
	pools, err := tower.ParseZpoolList(realOutput(t, "zpool-list.txt"))
	if err != nil || len(pools) < 2 {
		t.Fatalf("zpool list: %v, %d pools", err, len(pools))
	}
	status, err := tower.ParseZpoolStatus(realOutput(t, "zpool-status.txt"))
	if err != nil || status["nvme"].State == "" || status["hdd"].State == "" {
		t.Fatalf("zpool status: %v %+v", err, status)
	}
	ds, err := tower.ParseZfsList(realOutput(t, "zfs-list.txt"))
	if err != nil {
		t.Fatalf("zfs list: %v", err)
	}
	if !slices.ContainsFunc(ds, func(d tower.Dataset) bool { return d.Name == "nvme/vms/puck.v2" }) {
		t.Fatal("zfs list: no nvme/vms/puck.v2")
	}
	if names := tower.ParseVirshList(realOutput(t, "virsh-list.txt")); !slices.Contains(names, "puck.v2") {
		t.Fatalf("virsh list: %q", names)
	}
	if h, err := tower.ParseHost(realOutput(t, "host.txt")); err != nil || h.TowerOSID == "" || h.ARCMin == 0 {
		t.Fatalf("host: %v %+v", err, h)
	}
	if _, _, err := tower.ParseDominfo(realOutput(t, "dominfo-puck.v2.txt")); err != nil {
		t.Fatalf("dominfo: %v", err)
	}
	vm, err := tower.ParseDomainXML(realOutput(t, "dumpxml-puck.v2.xml"))
	if err != nil || len(vm.Hostdevs) != 3 || vm.MemoryKiB == 0 {
		t.Fatalf("dumpxml: %v %+v", err, vm)
	}
}

// TestRealCaptureGathers reads the whole state from Tower's real output: calls.json, recorded with
// towerui's own argv by scripts/capture-real.sh.
func TestRealCaptureGathers(t *testing.T) {
	f := towertest.ReplayReal(t, filepath.Join("testdata", "real", "calls.json"))
	st, err := tower.GatherWith(context.Background(), f, tower.DefaultSharePaths, tower.All)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Errors) != 0 {
		t.Fatalf("sections failed on Tower's real output: %v", st.Errors)
	}
	if len(st.VMs) == 0 || len(st.Pools) == 0 || len(st.Datasets) == 0 || len(st.Shares.Accounts) == 0 || len(st.Shares.Records) == 0 {
		t.Fatalf("empty: %d VMs, %d pools, %d datasets, %d accounts, %d share records",
			len(st.VMs), len(st.Pools), len(st.Datasets), len(st.Shares.Accounts), len(st.Shares.Records))
	}
}
