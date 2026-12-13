package tower

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/gllera/towerui/internal/runner"
)

// StickLock is towerOS's own. tower-update, tower-config's edit, boot and confirm, and bless hold it
// (exclusive) while they write the boot stick, and tower-config switch from its checks until its
// change is applied to the running host; tower-stick-check holds it shared while it reads the stick.
// A switch waiting to be confirmed holds none: a reboot then undoes it (towerOS R177).
// StickBusyExit is the power script's exit when an exclusive holder has it.
const (
	StickLock     = "/run/toweros/stick.lock"
	StickBusyExit = 76
)

var ErrStickBusy = errors.New("towerOS is writing its boot stick or applying a live switch (tower-update, tower-config or bless); try again when it finishes")

// powerTmpl takes the stick lock shared, so a reader does not stop it and a writer does, then
// runs busybox's reboot or poweroff, which signals init and returns: init runs the ::shutdown:
// actions (the watchdog's deadline, then OpenRC, whose libvirt-guests gives each running VM an ACPI
// shutdown and up to 180 s). No lock file means no writer since boot (/run is a tmpfs). The command
// arrives as "$@", never spliced into the script text.
//
// Once the command has returned 0, the script writes its name to the marker @DIR@/going-down and
// leaves a detached holder of Tower's lock (fd 9, the lock wrapper's; not the stick lock), so
// every later action is refused, worded as Tower going down, instead of running into the shutdown.
// The shutdown ends the holder and /run, a tmpfs, loses both; should init never act, the holder
// lets go after 15 minutes and removes the marker. Its shell alone holds the lock, not its sleep,
// which it waits for in the background (a trap runs only once a foreground command ends): killed
// by hand (TERM or HUP), it removes the marker, ends the sleep and exits, freeing the lock. INT
// reaches it ignored, as every asynchronous command of a non-interactive shell does, and a signal
// ignored on entry cannot be trapped: it neither stops the holder nor leaves the marker behind.
const powerTmpl = `if [ -e @STICK@ ]; then exec 8<@STICK@ && flock -n -s 8 || exit @SBUSY@; fi; "$@" || exit $?; ` +
	`mkdir -p @DIR@ && echo "$1" >@DIR@/going-down; ` +
	`setsid sh -c 'trap "kill \$! 2>/dev/null; rm -f \"\$1\"; exit 1" HUP INT TERM; sleep 900 9>&- & wait $!; rm -f "$1"' ` +
	`towerui-down @DIR@/going-down 8<&- </dev/null >/dev/null 2>&1 &`

func powerScriptFor(stick, dir string) string {
	return strings.NewReplacer("@STICK@", stick, "@DIR@", dir, "@SBUSY@", strconv.Itoa(StickBusyExit)).Replace(powerTmpl)
}

var powerScript = powerScriptFor(StickLock, JobDir)

// ArgvPower is Tower's restart ("restart") or power off ("poweroff").
func ArgvPower(action string) ([]string, error) {
	return argvPowerAt(powerScript, action)
}

func argvPowerAt(script, action string) ([]string, error) {
	var cmd string
	switch action {
	case "restart":
		cmd = "reboot"
	case "poweroff":
		cmd = "poweroff"
	default:
		return nil, fmt.Errorf("unknown power action %q", action)
	}
	return []string{"sh", "-c", script, "towerui-power", cmd}, nil
}

// Power restarts or powers off Tower under Tower's towerui lock. ErrBusy while another action
// (a job included) holds that lock, ErrRestarting or ErrPoweringOff while Tower is already on its
// way down, ErrStickBusy while a stick writer holds towerOS's.
func Power(ctx context.Context, r runner.Runner, action string) error {
	argv, err := ArgvPower(action)
	if err != nil {
		return err
	}
	res, err := r.Run(ctx, Locked(argv), nil)
	return powerResult(res, err, argv)
}

// powerResult is runResult for the power script, which exits StickBusyExit while a stick writer
// holds towerOS's lock.
func powerResult(res runner.Result, err error, argv []string) error {
	if err == nil && res.Exit == StickBusyExit {
		return ErrStickBusy
	}
	return runResult(res, err, argv)
}
