package tower_test

import (
	"context"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

func TestArgvRollbackShape(t *testing.T) {
	argv := tower.ArgvRollback("Desktop 11", "nvme/vms/Desktop 11", "ui-1")
	if len(argv) != 6 || argv[0] != "sh" || argv[1] != "-c" || argv[3] != "towerui-rollback" || argv[4] != "Desktop 11" || argv[5] != "nvme/vms/Desktop 11@ui-1" {
		t.Fatalf("argv %q", argv)
	}
	if !strings.Contains(argv[2], `virsh domstate "$VM"`) || !strings.Contains(argv[2], `zfs rollback -r "$SNAP"`) {
		t.Fatalf("script %q", argv[2])
	}
}

func runRollback(t *testing.T) runner.Result {
	t.Helper()
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvRollback("Desktop 11", "nvme/vms/Desktop 11", "cutover"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// The rollback checks on Tower, as the job that holds Tower's lock, that its VM is shut off,
// then rolls back.
func TestRollbackScriptLocally(t *testing.T) {
	_, calls := stubRoot(t)
	if res := runRollback(t); res.Exit != 0 {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "virsh domstate Desktop 11\n", "zfs rollback -r nvme/vms/Desktop 11@cutover\n")
}

// A VM started since the policy's check (by hand, or by another towerui instance) is refused:
// its disk is never rolled back under it.
func TestRollbackScriptRefusesARunningVM(t *testing.T) {
	_, calls := stubRoot(t)
	for _, state := range []string{"running", "paused", "in shutdown"} {
		t.Setenv("STUB_DOMSTATE", state)
		res := runRollback(t)
		if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: Desktop 11 is not shut off") {
			t.Fatalf("%q: exit %d stderr %s", state, res.Exit, res.Stderr)
		}
	}
	if strings.Contains(calls(), "zfs") {
		t.Fatalf("calls %s", calls())
	}
	t.Setenv("STUB_FAIL", "virsh:domstate") // no such domain, or libvirt down: no state at all
	if res := runRollback(t); res.Exit != 2 || strings.Contains(calls(), "zfs") {
		t.Fatalf("domstate failed: exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
}
