package tower_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

func gather(t *testing.T, f *runnertest.Fake) *tower.State {
	t.Helper()
	st, err := tower.Gather(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestGather(t *testing.T) {
	st := gather(t, towertest.NewFake())
	if len(st.Errors) != 0 {
		t.Fatalf("errors: %v", st.Errors)
	}
	if len(st.VMs) != 4 || len(st.Pools) != 2 || st.Host.TowerOSID != "toweros-20261007.2" {
		t.Fatalf("state: %d VMs, %d pools, host %+v", len(st.VMs), len(st.Pools), st.Host)
	}
	win := st.VM("Desktop 11")
	if win == nil || win.State != "shut off" || win.Name != "Desktop 11" || len(win.Hostdevs) != 3 {
		t.Fatalf("Desktop 11: %+v", win)
	}
	if gw := st.VM("gateway"); gw == nil || !gw.Autostart || !gw.Running() {
		t.Fatalf("gateway: %+v", gw)
	}
	if n := st.Pool("nvme"); n == nil || !n.Scan.Active {
		t.Fatalf("nvme pool: %+v", n)
	}
	if st.Dataset("nvme/vms/puck.v2") == nil || st.Dataset("nope") != nil {
		t.Fatal("Dataset lookup")
	}
	for ds, want := range map[string]string{
		"nvme/sys/libvirt":    "/var/lib/libvirt", // legacy: mounted where towerOS put it
		"nvme/vms/Desktop 11": "/mnt/nvme/vms/Desktop 11",
		"nvme/sys":            "", // not mounted
		"nvme/vms/puck/disk0": "", // a zvol
	} {
		if got := st.Dataset(ds).MountedOn; got != want {
			t.Errorf("%s MountedOn %q, want %q", ds, got, want)
		}
	}
}

// virsh takes a VM named 3 for the VM with ID 3 while one runs: what it then prints is another VM's,
// so the VM named 3 is one that could not be read, not a VM with the other's state and UUID.
func TestGatherRefusesAnotherVMsDefinition(t *testing.T) {
	f := towertest.NewFake()
	f.Set(runner.Result{Stdout: []byte(towertest.VirshListOut + "3\n")}, tower.ArgvVirshList...)
	f.Set(runner.Result{Stdout: []byte(towertest.Dominfo["gateway"])}, tower.ArgvDominfo("3")...)
	f.Set(runner.Result{Stdout: []byte(towertest.DumpXML["gateway"])}, tower.ArgvDumpXML("3")...)
	st := gather(t, f)
	if got := st.Errors[tower.VMKey("3")]; !strings.Contains(got, `virsh answered with the VM "gateway"`) {
		t.Errorf("the error is %q", got)
	} else if !strings.Contains(got, "virsh domrename UUID NEW-NAME") {
		t.Errorf("the error does not say how to reach the VM: %q", got)
	}
	if vm := st.VM("3"); vm == nil || vm.State != "unknown" || vm.UUID != "" || vm.Autostart {
		t.Errorf("read as %+v", vm)
	}
	if len(st.Errors) != 1 {
		t.Errorf("errors: %v", st.Errors)
	}
}

// shortCalls is f's calls as a failure shows them: a script by its $0 and parameters.
func shortCalls(f *runnertest.Fake) [][]string {
	var out [][]string
	for _, c := range f.Calls() {
		if len(c) > 3 && c[0] == "sh" && c[1] == "-c" {
			c = c[3:]
		}
		out = append(out, c)
	}
	return out
}

// A read that names the sections it needs runs only their commands and marks the others unread:
// unknown, not empty. The shares pull in the datasets and the mounts their folders resolve against,
// and the mounts pull in the datasets they are attached to.
func TestGatherWithSections(t *testing.T) {
	for _, c := range []struct {
		name   string
		need   tower.Sections
		runs   int
		unread tower.Sections
	}{
		{"all", tower.All, 17, 0},
		{"overview", tower.SecHost | tower.SecPools | tower.SecDatasets | tower.SecVMs, 13, tower.SecMounts | tower.SecShares},
		{"shares", tower.SecShares, 5, tower.SecHost | tower.SecPools | tower.SecVMs},
		{"mounts", tower.SecMounts, 2, tower.SecHost | tower.SecPools | tower.SecShares | tower.SecVMs},
		{"vms", tower.SecVMs, 9, tower.All &^ tower.SecVMs},
		{"host", tower.SecHost, 1, tower.All &^ tower.SecHost},
		{"nothing", 0, 0, tower.All},
	} {
		f := towertest.NewFake()
		st, err := tower.GatherWith(context.Background(), f, tower.DefaultSharePaths, c.need)
		if err != nil || len(st.Errors) != 0 {
			t.Fatalf("%s: %v %v", c.name, err, st.Errors)
		}
		if n := len(f.Calls()); n != c.runs || st.Unread != c.unread {
			t.Errorf("%s: %d commands, unread %b; want %d, %b: %q", c.name, n, st.Unread, c.runs, c.unread, shortCalls(f))
		}
		read := func(s tower.Sections) bool { return st.Unread&s == 0 }
		lib := st.Dataset("nvme/sys/libvirt")
		for what, got := range map[string][2]bool{
			"host":     {st.Host.TowerOSID != "", read(tower.SecHost)},
			"pools":    {len(st.Pools) == 2, read(tower.SecPools)},
			"datasets": {lib != nil, read(tower.SecDatasets)},
			"mounts":   {lib != nil && lib.MountedOn != "", read(tower.SecMounts)},
			"shares":   {len(st.Shares.Records) == 2 && st.Shares.SMBIncluded, read(tower.SecShares)},
			"vms":      {len(st.VMs) == 4, read(tower.SecVMs)},
		} {
			if got[0] != got[1] || st.HasRead(what) != got[1] {
				t.Errorf("%s: %s present %v, HasRead %v, read %v", c.name, what, got[0], st.HasRead(what), got[1])
			}
		}
		if st.HasRead("vm gateway") != read(tower.SecVMs) {
			t.Errorf("%s: a VM's own key is read with the VMs", c.name)
		}
	}
}

// MergeVMs takes a VMs read into a state that skipped them: the VMs, their errors, and the section
// marked read; the other sections' errors stay.
func TestMergeVMs(t *testing.T) {
	f := towertest.NewFake()
	f.Set(runner.Result{Exit: 1, Stderr: []byte("no domain")}, tower.ArgvDominfo("puck")...)
	f.Set(runner.Result{Exit: 1, Stderr: []byte("no mounts")}, tower.ArgvMounts...)
	st, err := tower.GatherWith(context.Background(), f, tower.DefaultSharePaths, tower.SecShares)
	if err != nil {
		t.Fatal(err)
	}
	vms, err := tower.GatherWith(context.Background(), f, tower.DefaultSharePaths, tower.SecVMs)
	if err != nil {
		t.Fatal(err)
	}
	st.MergeVMs(vms)
	if len(st.VMs) != 4 || !st.HasRead("vms") || st.Unread != tower.SecHost|tower.SecPools ||
		!strings.Contains(st.Errors["vm puck"], "no domain") || !strings.Contains(st.Errors["mounts"], "no mounts") {
		t.Fatalf("merged: %d VMs, unread %b, errors %v", len(st.VMs), st.Unread, st.Errors)
	}
}

// A failed /proc/mounts read is its own section: the datasets are still there, only where each
// is mounted is unknown.
func TestGatherMountsFail(t *testing.T) {
	f := towertest.NewFake()
	f.Set(runner.Result{Exit: 1, Stderr: []byte("cat: /proc/mounts: boom")}, tower.ArgvMounts...)
	st := gather(t, f)
	if !strings.Contains(st.Errors["mounts"], "boom") || len(st.Errors) != 1 {
		t.Fatalf("errors: %v", st.Errors)
	}
	if d := st.Dataset("nvme/sys/libvirt"); d == nil || !d.Mounted || d.MountedOn != "" {
		t.Fatalf("nvme/sys/libvirt: %+v", d)
	}
}

func TestParseMounts(t *testing.T) {
	m, err := tower.ParseMounts([]byte(towertest.MountsOut))
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 10 || m["nvme/vms/Desktop 11"] != "/mnt/nvme/vms/Desktop 11" || m["nvme/sys/libvirt"] != "/var/lib/libvirt" || m["none"] != "" || m["tmpfs"] != "" {
		t.Fatalf("mounts %q", m)
	}
	if _, err := tower.ParseMounts([]byte("nvme /mnt/nvme\n")); err == nil {
		t.Fatal("a short line must be refused")
	}
}

func TestDiskDatasetAndOwners(t *testing.T) {
	st := gather(t, towertest.NewFake())
	if got := st.DiskDataset("/mnt/nvme/vms/Desktop 11/vdisk1.img"); got != "nvme/vms/Desktop 11" {
		t.Fatalf("DiskDataset = %q", got)
	}
	st.Datasets = append(st.Datasets, tower.Dataset{Name: "nvme/vms/Desktop 11/disk0"})
	if got := st.DiskDataset("/dev/zvol/nvme/vms/Desktop+11/disk0"); got != "nvme/vms/Desktop 11/disk0" {
		t.Fatalf("DiskDataset zvol with a space = %q", got)
	}
	if got := st.DiskDataset("/dev/zvol/nvme/vms/nope/disk0"); got != "" {
		t.Fatalf("DiskDataset unknown zvol = %q", got)
	}
	if got := st.DiskDataset("/somewhere/else.img"); got != "" {
		t.Fatalf("DiskDataset outside any mountpoint = %q", got)
	}
	if got := st.DatasetOwners("nvme/vms/puck.v2"); !slices.Equal(got, []string{"puck.v2"}) {
		t.Fatalf("owners puck.v2 = %q", got)
	}
	if got := st.DatasetOwners("nvme/vms"); len(got) != 4 {
		t.Fatalf("owners nvme/vms = %q (every VM lives below it)", got)
	}
}

func TestGatherTransportFailure(t *testing.T) {
	f := towertest.NewFake()
	f.SetErr(runner.ErrTransport, tower.ArgvZpoolList...)
	if _, err := tower.Gather(context.Background(), f); !errors.Is(err, runner.ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
}

// A transport failure in the VM round fails the read, as one in the first round does, though that
// round has its own answers by then.
func TestGatherVMRoundTransportFailure(t *testing.T) {
	f := towertest.NewFake()
	f.SetErr(fmt.Errorf("%w: connection lost", runner.ErrTransport), tower.ArgvDumpXML("gateway")...)
	if _, err := tower.Gather(context.Background(), f); !errors.Is(err, runner.ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
}

func TestGatherOneVMFails(t *testing.T) {
	f := towertest.NewFake()
	f.Set(runner.Result{Exit: 1, Stderr: []byte("error: failed to get domain")}, tower.ArgvDumpXML("gateway")...)
	st := gather(t, f)
	if st.Errors["vm gateway"] == "" {
		t.Fatalf("want an error for gateway, got %v", st.Errors)
	}
	if gw := st.VM("gateway"); gw == nil || gw.State != "running" {
		t.Fatalf("gateway still listed with its dominfo state: %+v", gw)
	}
	if st.VM("puck.v2").MemoryKiB != 31457280 {
		t.Fatal("other VMs unaffected")
	}
}

func TestGatherBadPoolOutput(t *testing.T) {
	f := towertest.NewFake()
	f.Set(runner.Result{Stdout: []byte("garbage\n")}, tower.ArgvZpoolList...)
	st := gather(t, f)
	if st.Errors["pools"] == "" || len(st.VMs) != 4 {
		t.Fatalf("errors %v, %d VMs", st.Errors, len(st.VMs))
	}
}

// hangOn blocks argv until its ctx ends and then fails it the way the runners report a deadline
// (ErrTransport); every other command falls through to the fixtures.
func hangOn(argv []string) func(context.Context, []string) (runner.Result, bool, error) {
	return func(ctx context.Context, a []string) (runner.Result, bool, error) {
		if !slices.Equal(a, argv) {
			return runner.Result{}, false, nil
		}
		<-ctx.Done()
		return runner.Result{}, true, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
	}
}

// One hung command (a suspended pool, a stuck libvirtd) times out on its own deadline, below the
// page budget, and fails only its own section. A hung script is named by its $0 and parameters,
// as a failed one is (CmdError), never by its text.
func TestGatherHungCommandFailsOnlyItsSection(t *testing.T) {
	probe := tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile)
	for _, tc := range []struct {
		argv    []string
		section string
		shown   []string
	}{
		{tower.ArgvZpoolStatus, "pools", tower.ArgvZpoolStatus},
		{tower.ArgvDumpXML("gateway"), "vm gateway", tower.ArgvDumpXML("gateway")},
		{probe, "shares", probe[3:]},
	} {
		f := towertest.NewFake()
		f.Func = hangOn(tc.argv)
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		st, err := tower.Gather(ctx, f)
		cancel()
		if err != nil {
			t.Fatalf("%s: a hung command must not fail Gather: %v", tc.section, err)
		}
		want := strings.Join(tc.shown, " ") + " timed out after "
		if got := st.Errors[tc.section]; !strings.HasPrefix(got, want) || len(st.Errors) != 1 {
			t.Fatalf("%s: errors %v, want only %q...", tc.section, st.Errors, want)
		}
		if st.Host.TowerOSID != "toweros-20261007.2" || len(st.Pools) != 2 || st.Dataset("nvme/vms/puck.v2") == nil ||
			len(st.VMs) != 4 || st.VM("puck.v2").MemoryKiB != 31457280 {
			t.Fatalf("%s: other sections must be intact: %+v", tc.section, st)
		}
	}
}

// In local mode a hung child of a script read (pdbedit, in the shares probe) is one hung command too: it
// is killed with the script, at the script's own deadline, and fails the shares alone.
func TestGatherHungChildOfALocalReadFailsOnlyItsSection(t *testing.T) {
	stubRoot(t)
	t.Setenv("STUB_HOOK", "pdbedit:-L")
	t.Setenv("STUB_HOOK_CMD", "sleep 20")
	probe := tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile)
	f := towertest.NewFake()
	f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if !slices.Equal(argv, probe) {
			return runner.Result{}, false, nil
		}
		res, err := runner.Local{}.Run(ctx, argv, nil)
		return res, true, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st, err := tower.Gather(ctx, f)
	if err != nil {
		t.Fatalf("a hung command must not fail Gather: %v", err)
	}
	if got := st.Errors["shares"]; !strings.HasPrefix(got, "towerui-probe ") || !strings.Contains(got, " timed out after ") || len(st.Errors) != 1 {
		t.Fatalf("errors %v, want only the shares' timeout", st.Errors)
	}
}

// isVMCommand is a VM round's command: a VM's dominfo or dumpxml.
func isVMCommand(argv []string) bool {
	return len(argv) > 1 && argv[0] == "virsh" && (argv[1] == "dominfo" || argv[1] == "dumpxml")
}

// A first-round command hung to its own deadline (zpool list) fails only its section, and the VM
// round, whose commands take a moment each, still reads every VM in what is left of the page. The
// VM round runs straight after the first round, so a folders walk hung as well fails only the
// shares: it does not stand between the first round and the VM commands with a deadline of its own.
func TestGatherVMRoundAfterAHungRead(t *testing.T) {
	hang := func(ctx context.Context) (runner.Result, bool, error) {
		<-ctx.Done()
		return runner.Result{}, true, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
	}
	isFolders := func(argv []string) bool { return len(argv) > 3 && argv[0] == "sh" && argv[3] == "towerui-folders" }
	for _, c := range []struct {
		name    string
		folders bool              // the folders walk hangs too
		want    map[string]string // each failed section, by the start of its error
	}{
		{"zpool list", false, map[string]string{"pools": "zpool list -Hp timed out after "}},
		{"zpool list and the folders walk", true, map[string]string{"pools": "zpool list -Hp timed out after ", "shares": "towerui-folders "}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := towertest.NewFake()
			f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
				switch {
				case slices.Equal(argv, tower.ArgvZpoolList), c.folders && isFolders(argv):
					return hang(ctx)
				case isVMCommand(argv):
					select {
					case <-ctx.Done():
						return runner.Result{}, true, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
					case <-time.After(20 * time.Millisecond):
					}
				}
				return runner.Result{}, false, nil // the fixtures answer
			}
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			st, err := tower.Gather(ctx, f)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range st.Errors {
				if w, ok := c.want[k]; !ok || !strings.HasPrefix(v, w) {
					t.Errorf("errors %v, want only %v", st.Errors, c.want)
					break
				}
			}
			if len(st.Errors) != len(c.want) {
				t.Errorf("errors %v, want %v", st.Errors, c.want)
			}
			if len(st.VMs) != 4 || st.VM("puck.v2").MemoryKiB != 31457280 {
				t.Errorf("VMs: %+v", st.VMs)
			}
		})
	}
}

// The page budget itself ending is not one command's fault: Gather fails, as for a dead link.
func TestGatherParentExpiryIsTransport(t *testing.T) {
	f := towertest.NewFake()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hang := hangOn(tower.ArgvZpoolStatus)
	f.Func = func(c context.Context, a []string) (runner.Result, bool, error) {
		if slices.Equal(a, tower.ArgvZpoolStatus) {
			cancel() // the caller's budget runs out while zpool status hangs
		}
		return hang(c, a)
	}
	if _, err := tower.Gather(ctx, f); !errors.Is(err, runner.ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
}

func TestLockedDisks(t *testing.T) {
	st := &tower.State{
		VMs: []tower.VM{{Name: "puck", Disks: []tower.Disk{
			{Device: "disk", Source: "/dev/zvol/nvme/vms/puck/disk0"},
			{Device: "disk", Source: "/dev/zvol/nvme/vms/puck/disk1"},
			{Device: "disk", Source: "/mnt/nvme/vms/gateway/vdisk1.img"},
			{Device: "cdrom", Source: "/dev/zvol/nvme/vms/puck/disk0"},
		}}},
		Datasets: []tower.Dataset{
			{Name: "nvme/vms/puck/disk0", KeyStatus: "unavailable", EncryptionRoot: "nvme/vms/puck/disk0"},
			{Name: "nvme/vms/puck/disk1", KeyStatus: "unavailable", EncryptionRoot: "nvme/vms/puck/disk0"}, // inherits disk0's key
			{Name: "nvme/vms/gateway", Mountpoint: "/mnt/nvme/vms/gateway", KeyStatus: "available", EncryptionRoot: "nvme/vms/gateway"},
		},
	}
	if got := st.LockedDisks(&st.VMs[0]); len(got) != 1 || got[0] != "nvme/vms/puck/disk0" {
		t.Fatalf("locked: %q", got)
	}
	st.Datasets[0].KeyStatus, st.Datasets[1].KeyStatus = "available", "available"
	if got := st.LockedDisks(&st.VMs[0]); len(got) != 0 {
		t.Fatalf("unlocked: %q", got)
	}
}

// EncryptedDisks is LockedDisks without the key test: every encryption root a VM's disks sit on,
// loaded or not, once each; an unencrypted disk and a cdrom do not count.
func TestEncryptedDisks(t *testing.T) {
	st := &tower.State{
		VMs: []tower.VM{
			{Name: "puck", Disks: []tower.Disk{
				{Device: "disk", Source: "/dev/zvol/nvme/vms/puck/disk0"},
				{Device: "disk", Source: "/dev/zvol/nvme/vms/puck/disk1"},
				{Device: "disk", Source: "/mnt/nvme/vms/gateway/vdisk1.img"},
				{Device: "cdrom", Source: "/dev/zvol/nvme/vms/other/disk0"},
			}},
			{Name: "plain", Disks: []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vms/plain/vdisk1.img"}}},
		},
		Datasets: []tower.Dataset{
			{Name: "nvme/vms/puck/disk0", KeyStatus: "unavailable", EncryptionRoot: "nvme/vms/puck/disk0"},
			{Name: "nvme/vms/puck/disk1", KeyStatus: "unavailable", EncryptionRoot: "nvme/vms/puck/disk0"}, // inherits disk0's key
			{Name: "nvme/vms/gateway", Mountpoint: "/mnt/nvme/vms/gateway", KeyStatus: "available", EncryptionRoot: "nvme/vms/gateway"},
			{Name: "nvme/vms/other/disk0", KeyStatus: "available", EncryptionRoot: "nvme/vms/other/disk0"},
			{Name: "nvme/vms/plain", Mountpoint: "/mnt/nvme/vms/plain"},
		},
	}
	want := []string{"nvme/vms/puck/disk0", "nvme/vms/gateway"}
	if got := st.EncryptedDisks(&st.VMs[0]); !slices.Equal(got, want) {
		t.Fatalf("encrypted: %q, want %q", got, want)
	}
	st.Datasets[0].KeyStatus, st.Datasets[1].KeyStatus = "available", "available"
	if got := st.EncryptedDisks(&st.VMs[0]); !slices.Equal(got, want) {
		t.Fatalf("encrypted after unlock: %q, want %q", got, want)
	}
	if got := st.EncryptedDisks(&st.VMs[1]); len(got) != 0 {
		t.Fatalf("plain: %q", got)
	}
}

func TestDatasetOwnersCountsEncryptionRootClients(t *testing.T) {
	st := &tower.State{
		VMs: []tower.VM{
			{Name: "puck", State: "shut off", Disks: []tower.Disk{{Device: "disk", Source: "/dev/zvol/nvme/vms/puck/disk0"}}},
			{Name: "copy", State: "running", Disks: []tower.Disk{{Device: "disk", Source: "/dev/zvol/nvme/vms/copy/disk0"}}},
		},
		Datasets: []tower.Dataset{
			{Name: "nvme/vms/puck/disk0", KeyStatus: "available", EncryptionRoot: "nvme/vms/puck/disk0"},
			{Name: "nvme/vms/copy/disk0", KeyStatus: "available", EncryptionRoot: "nvme/vms/puck/disk0"},
		},
	}
	if got := st.DatasetOwners("nvme/vms/puck/disk0"); !slices.Equal(got, []string{"puck", "copy"}) {
		t.Fatalf("owners %q", got)
	}
	if got := st.DatasetOwners("nvme/vms/copy/disk0"); !slices.Equal(got, []string{"copy"}) {
		t.Fatalf("copy's owners %q", got)
	}
}
