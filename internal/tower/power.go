package tower

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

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

// PowerPlan is what the power script does: Action, and for a restart what the next boot does once.
type PowerPlan struct {
	Action string   // "restart" or "poweroff"
	Mark   []string // VMs to start once after the boot (virsh autostart --once: the ordinary autostart stays as it is)
	Unmark []string // VMs whose mark from before goes
	Boot   string   // the version on the stick that boots, once; "" for the stick's own order
}

// powerTmpl takes the stick lock shared, so a reader does not stop it and a writer does; sets what
// the next boot does once; then runs busybox's reboot or poweroff, which signals init and returns:
// init runs the ::shutdown: actions (the watchdog's deadline, then OpenRC, whose libvirt-guests
// gives each running VM an ACPI shutdown and up to 180 s). No lock file means no writer since boot
// (/run is a tmpfs). Everything arrives as parameters, never spliced into the script text: $1 the
// command, $2 the version to boot once or "-", then each mark, "+VM" to make and "-VM" to clear.
//
// The command gets -n, as in towerOS's tower-reboot: without it busybox syncs before it signals init,
// and a sync never ends on a pool whose disk is gone, which is when a restart is wanted: the script
// would hang, with Tower's lock held and nothing undone. Nothing is lost by it. The shutdown is the
// same for both commands and syncs on its own, inside the watchdog's bound: OpenRC unmounts the
// pools and the stick (towerOS never exports a pool) and its mount-ro syncs, then init does, twice.
// Nothing else here waits on a pool but libvirtd, for the marks, and virsh has its @WAIT@ s.
//
// The version is sd-boot's one-shot entry (the EFI variable LoaderEntryOneShot, which it deletes as
// it takes it), written by towerOS's own functions as its bless writes it, and read back.
//
// Whatever fails before Tower goes down is undone, so that a restart that did not happen changes
// nothing about a later one: the marks made are cleared, the ones cleared are made again and the
// one-shot entry is deleted. A step that fails is exit @STEP@, its message on stderr; the command's
// own failure keeps its exit; what could not be undone is named on stderr, with exit @LEFT@. A virsh
// that a stuck libvirtd does not answer is ended after @WAIT@ s (exit 124 from GNU's timeout, 143 from
// busybox's), and its mark, which libvirtd may still make, is undone with the others.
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
const powerTmpl = `if [ -e @STICK@ ]; then exec 8<@STICK@ && flock -n -s 8 || exit @SBUSY@; fi
cmd=$1 boot=$2 made=0 shot=
shift 2
mark() {
	case $1 in
	+*) timeout @WAIT@ virsh autostart --once "${1#+}" ;;
	*) timeout @WAIT@ virsh autostart --once --disable "${1#-}" ;;
	esac
}
oneshot() ( . @LIB@ && "efivar_$1" LoaderEntryOneShot ${2:+"$2"} )
undo() {
	left=
	if [ -n "$shot" ]; then
		oneshot del
		[ -z "$(oneshot get)" ] || left="; the next restart boots $boot"
	fi
	for m do
		[ "$made" -gt 0 ] || break
		made=$((made - 1))
		case $m in
		+*) mark "-${m#+}" || left="$left; ${m#+} still starts once at the next boot" ;;
		*) mark "+${m#-}" || left="$left; ${m#-} no longer starts once at the next boot" ;;
		esac
	done
} >/dev/null 2>&1
fail() {
	rc=$1 why=$2
	shift 2
	undo "$@"
	[ -z "$why" ] || printf '%s\n' "$why" >&2
	[ -z "$left" ] || { printf 'not undone: %s\n' "${left#; }" >&2; rc=@LEFT@; }
	exit $rc
}
for m do
	out=$(mark "$m" 2>&1)
	rc=$?
	case $rc in
	0) made=$((made + 1)) ;;
	124 | 143)
		made=$((made + 1))
		fail @STEP@ "virsh did not answer within @WAIT@ s for ${m#?}" "$@"
		;;
	*) fail @STEP@ "$out" "$@" ;;
	esac
done
if [ "$boot" != - ]; then
	shot=1
	out=$(oneshot set "$boot.conf" 2>&1)
	[ "$(oneshot get 2>/dev/null)" = "$boot.conf" ] || fail @STEP@ "the next boot could not be set to $boot: $out" "$@"
fi
"$cmd" -n || fail $? '' "$@"
mkdir -p @DIR@ && echo "$cmd" >@DIR@/going-down
setsid sh -c 'trap "kill \$! 2>/dev/null; rm -f \"\$1\"; exit 1" HUP INT TERM; sleep 900 9>&- & wait $!; rm -f "$1"' ` +
	`towerui-down @DIR@/going-down 8<&- </dev/null >/dev/null 2>&1 &
`

// powerStepExit is the power script's exit when a step before the restart failed and was undone,
// powerLeftExit when not all of it could be; virshWait is how many seconds one of its virsh calls may
// take; towerOSLib is towerOS's shell library.
const (
	powerStepExit = 77
	powerLeftExit = 78
	virshWait     = 10
	towerOSLib    = "/usr/lib/toweros/lib.sh"
)

func powerScriptFor(stick, dir, lib string) string {
	return strings.NewReplacer("@STICK@", stick, "@DIR@", dir, "@LIB@", lib, "@SBUSY@", strconv.Itoa(StickBusyExit),
		"@STEP@", strconv.Itoa(powerStepExit), "@LEFT@", strconv.Itoa(powerLeftExit), "@WAIT@", strconv.Itoa(virshWait)).Replace(powerTmpl)
}

var powerScript = powerScriptFor(StickLock, JobDir, towerOSLib)

// Budget is how long the power script may take: each mark and its undo end on their own, and the
// script must not be cut before it has undone them.
func (p PowerPlan) Budget() time.Duration {
	return time.Minute + time.Duration(len(p.Mark)+len(p.Unmark))*2*virshWait*time.Second
}

// ArgvPower is the power script for p.
func ArgvPower(p PowerPlan) ([]string, error) { return argvPowerAt(powerScript, p) }

func argvPowerAt(script string, p PowerPlan) ([]string, error) {
	var cmd string
	boot := cmp.Or(p.Boot, "-")
	switch p.Action {
	case "restart":
		cmd = "reboot"
	case "poweroff":
		cmd = "poweroff"
		if boot != "-" || len(p.Mark)+len(p.Unmark) > 0 {
			return nil, errors.New("a power off says nothing about the next boot")
		}
	default:
		return nil, fmt.Errorf("unknown power action %q", p.Action)
	}
	if boot != "-" {
		if err := ValidUpdateID(boot); err != nil {
			return nil, err
		}
	}
	argv := []string{"sh", "-c", script, "towerui-power", cmd, boot}
	seen := map[string]bool{}
	add := func(sign string, vms []string) error {
		for _, vm := range vms {
			if err := ValidVM(vm); err != nil {
				return err
			}
			if seen[vm] {
				return fmt.Errorf("%s is marked twice", vm)
			}
			seen[vm] = true
			argv = append(argv, sign+vm)
		}
		return nil
	}
	if err := errors.Join(add("-", p.Unmark), add("+", p.Mark)); err != nil {
		return nil, err
	}
	return argv, nil
}

// Power restarts or powers off Tower under Tower's towerui lock. ErrBusy while another action
// (a job included) holds that lock, ErrRestarting or ErrPoweringOff while Tower is already on its
// way down, ErrStickBusy while a stick writer holds towerOS's.
func Power(ctx context.Context, r runner.Runner, p PowerPlan) error {
	argv, err := ArgvPower(p)
	if err != nil {
		return err
	}
	res, err := r.Run(ctx, Locked(argv), nil)
	return powerResult(res, err, argv)
}

// powerResult is runResult for the power script's own exits.
func powerResult(res runner.Result, err error, argv []string) error {
	if err == nil {
		switch res.Exit {
		case StickBusyExit:
			return ErrStickBusy
		case powerStepExit:
			return fmt.Errorf("not restarted, and nothing is changed: %s", strings.TrimSpace(string(res.Stderr)))
		case powerLeftExit:
			return fmt.Errorf("not restarted, and not all of it could be undone: %s", strings.TrimSpace(string(res.Stderr)))
		}
	}
	return runResult(res, err, argv)
}
