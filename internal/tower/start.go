package tower

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/gllera/towerui/internal/runner"
)

// StartError is a virsh start that failed, with the part of its message that says why. QEMU's own
// log of the VM has the rest.
type StartError struct {
	VM, Reason string
	Err        error
}

func (e *StartError) Error() string { return e.VM + " did not start: " + e.Reason }
func (e *StartError) Unwrap() error { return e.Err }

var (
	// startNoise is what virsh and libvirt put before QEMU's words, in the order they come in, and
	// what QEMU puts before its reason: the time, its own name and the option it was reading.
	startNoise = regexp.MustCompile(`^(?:error: )?(?:internal error: )?(?:process exited while connecting to monitor: |[Qq][Ee][Mm][Uu] unexpectedly closed the monitor(?: \([^)]*\))?: )?` +
		`(?:[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z )?(?:qemu-system-[a-z0-9_]+: )?(?:-[a-z]+ (?:\{.*?\}|\S+): )?`)
	startFailed = regexp.MustCompile(`^error: Failed to start domain '.*'$`)
)

// startReason is the reason in what a failed virsh start printed, on one line; "" when it gives none.
func startReason(stderr string) string {
	var out []string
	for l := range strings.Lines(stderr) {
		l = strings.TrimSpace(l)
		if startFailed.MatchString(l) {
			continue
		}
		if l = strings.TrimSpace(startNoise.ReplaceAllString(l, "")); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "; ")
}

// Start starts vm under Tower's lock. zvols are the volumes its disks are on that were unlocked just
// now: it first waits for udev to make their nodes (ArgvStartUnlocked). A failure to start is a
// *StartError.
func Start(ctx context.Context, r runner.Runner, vm string, zvols ...string) error {
	argv := ArgvStart(vm)
	if len(zvols) > 0 {
		argv = ArgvStartUnlocked(vm, zvols)
	}
	_, err := Mutate(ctx, r, argv)
	var ce *CmdError
	if errors.As(err, &ce) {
		reason := startReason(ce.Stderr)
		if reason == "" {
			reason = fmt.Sprintf("virsh start ended with %d and said nothing", ce.Exit)
		}
		return &StartError{VM: vm, Reason: reason, Err: err}
	}
	return err
}

// startUnlockedScript: $1 the VM, then the volumes to wait for.
const startUnlockedScript = scriptPrelude + `vm=$1
shift
for zv do
	dev=$(zdev "$zv")
	wait_dev "$dev" || { echo "no $dev after 30 s" >&2; exit 1; }
done
exec virsh start "$vm"
`

// ArgvStartUnlocked starts vm once the nodes of zvols, whose key was loaded just now, are there.
func ArgvStartUnlocked(vm string, zvols []string) []string {
	return append([]string{"sh", "-c", startUnlockedScript, "towerui-start", vm}, zvols...)
}

// WrongPassphrase is a passphrase zfs refused for DS.
type WrongPassphrase struct {
	DS  string
	Err error
}

func (e *WrongPassphrase) Error() string { return "wrong passphrase for " + e.DS }
func (e *WrongPassphrase) Unwrap() error { return e.Err }
