package tower

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
)

// What virsh start prints, and the reason in it.
func TestStartReason(t *testing.T) {
	const failed = "error: Failed to start domain 'puck.v2'\n"
	for in, want := range map[string]string{
		failed + "error: internal error: process exited while connecting to monitor: 2026-10-12T15:47:26.184924Z qemu-system-x86_64: " +
			`-blockdev {"driver":"file","filename":"/etc/libvirt/qemu/nvram/puck.v2_VARS.fd","cache":{"direct":true},"node-name":"libvirt-pflash1-storage","read-only":false}: ` +
			"Could not open '/etc/libvirt/qemu/nvram/puck.v2_VARS.fd': Permission denied": "Could not open '/etc/libvirt/qemu/nvram/puck.v2_VARS.fd': Permission denied",
		failed + "error: internal error: QEMU unexpectedly closed the monitor (vm='puck.v2'): 2026-10-12T15:47:26.184924Z qemu-system-x86_64: " +
			"-device vfio-pci,host=0000:01:00.0,id=hostdev0: vfio 0000:01:00.0: group 14 is not viable\n" +
			"Please ensure all devices within the iommu_group are bound to their vfio bus driver.\n": "vfio 0000:01:00.0: group 14 is not viable; Please ensure all devices within the iommu_group are bound to their vfio bus driver.",
		failed + "error: Cannot access storage file '/dev/zvol/nvme/vms/puck/disk0': No such file or directory\n\n": "Cannot access storage file '/dev/zvol/nvme/vms/puck/disk0': No such file or directory",
		failed + "error: Requested operation is not valid: network 'default' is not active":                         "Requested operation is not valid: network 'default' is not active",
		"no /dev/zvol/nvme/vms/puck/disk0 after 30 s\n":                                                             "no /dev/zvol/nvme/vms/puck/disk0 after 30 s",
		failed: "",
		"":     "",
	} {
		if got := startReason(in); got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
}

func TestStart(t *testing.T) {
	f := &runnertest.Fake{}
	set := func(r runner.Result) { f.Set(r, Locked(ArgvStart("puck"))...) }
	ctx := context.Background()
	set(runner.Result{})
	if err := Start(ctx, f, "puck"); err != nil {
		t.Error(err)
	}
	set(runner.Result{Exit: 1, Stderr: []byte("error: Failed to start domain 'puck'\nerror: no luck\n")})
	var se *StartError
	if err := Start(ctx, f, "puck"); !errors.As(err, &se) || se.VM != "puck" || err.Error() != "puck did not start: no luck" {
		t.Errorf("got %v", err)
	}
	set(runner.Result{Exit: 1})
	if err := Start(ctx, f, "puck"); err == nil || !strings.Contains(err.Error(), "said nothing") {
		t.Errorf("got %v", err)
	}
	set(runner.Result{Exit: BusyExit})
	if err := Start(ctx, f, "puck"); !errors.Is(err, ErrBusy) || errors.As(err, &se) && se.VM == "" {
		t.Errorf("Tower busy: %v", err)
	}
	argv := ArgvStartUnlocked("puck", []string{"nvme/vms/puck/disk0"})
	f.Set(runner.Result{}, Locked(argv)...)
	if err := Start(ctx, f, "puck", "nvme/vms/puck/disk0"); err != nil {
		t.Errorf("unlocked just now: %v", err)
	}
}

// The start waits for the node that udev makes for a volume whose key has just been loaded.
func TestStartUnlockedWaitsForTheNode(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	node := filepath.Join(dir, "dev/zvol/nvme/vms/Desktop+11/disk0")
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// udev makes the node at the second look
	stub("udevadm", `[ -e "$TOWERUI_R/once" ] && mkdir -p "$TOWERUI_R/dev/zvol/nvme/vms/Desktop+11" && : >"$TOWERUI_R/dev/zvol/nvme/vms/Desktop+11/disk0"
: >"$TOWERUI_R/once"
`)
	stub("sleep", "exit 0\n")
	stub("virsh", `[ -e "$TOWERUI_R/dev/zvol/nvme/vms/Desktop+11/disk0" ] && printf '%s\n' "$*"
`)
	t.Setenv("TOWERUI_R", dir)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	run := func(argv []string) runner.Result {
		t.Helper()
		res, err := runner.Local{}.Run(context.Background(), argv, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	argv := ArgvStartUnlocked("Desktop 11", []string{"nvme/vms/Desktop 11/disk0"})
	if res := run(argv); res.Exit != 0 || string(res.Stdout) != "start Desktop 11\n" {
		t.Errorf("exit %d %q %q", res.Exit, res.Stdout, res.Stderr)
	}
	if err := os.Remove(node); err != nil {
		t.Fatal(err)
	}
	stub("udevadm", "exit 0\n")
	if res := run(argv); res.Exit != 1 || len(res.Stdout) != 0 || !strings.Contains(string(res.Stderr), "disk0 after 30 s") {
		t.Errorf("no node: exit %d %q %q", res.Exit, res.Stdout, res.Stderr)
	}
}

func TestUnlockSaysTheWrongPassphrase(t *testing.T) {
	f := &runnertest.Fake{}
	d := Dataset{Name: "nvme/vms/puck/disk0", Volume: true}
	f.Set(runner.Result{Exit: 255, Stderr: []byte("Key load error: Incorrect key provided for 'nvme/vms/puck/disk0'.")}, Locked(ArgvUnlock(d))...)
	err := Unlock(context.Background(), f, d, "nope")
	var wp *WrongPassphrase
	if !errors.As(err, &wp) || err.Error() != "wrong passphrase for nvme/vms/puck/disk0" {
		t.Errorf("got %v", err)
	}
	f.Set(runner.Result{Exit: 255, Stderr: []byte("Key load error: Key already loaded for 'nvme/vms/puck/disk0'.")}, Locked(ArgvUnlock(d))...)
	if err := Unlock(context.Background(), f, d, "nope"); err == nil || errors.As(err, &wp) && wp.Err == err {
		t.Errorf("another failure: %v", err)
	}
}
