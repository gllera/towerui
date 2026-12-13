package tower

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
)

func TestArgvPowerLiteral(t *testing.T) {
	script := `if [ -e /run/toweros/stick.lock ]; then exec 8</run/toweros/stick.lock && flock -n -s 8 || exit 76; fi; "$@" || exit $?; ` +
		`mkdir -p /run/towerui && echo "$1" >/run/towerui/going-down; ` +
		`setsid sh -c 'trap "kill \$! 2>/dev/null; rm -f \"\$1\"; exit 1" HUP INT TERM; sleep 900 9>&- & wait $!; rm -f "$1"' ` +
		`towerui-down /run/towerui/going-down 8<&- </dev/null >/dev/null 2>&1 &`
	for action, cmd := range map[string]string{"restart": "reboot", "poweroff": "poweroff"} {
		got, err := ArgvPower(action)
		if want := []string{"sh", "-c", script, "towerui-power", cmd}; err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: got %q, %v", action, got, err)
		}
	}
	if _, err := ArgvPower("halt"); err == nil {
		t.Error("halt accepted")
	}
}

func TestPowerRunsUnderLock(t *testing.T) {
	f := &runnertest.Fake{}
	argv, _ := ArgvPower("restart")
	f.Set(runner.Result{}, Locked(argv)...)
	if err := Power(context.Background(), f, "restart"); err != nil {
		t.Fatal(err)
	}
	if err := Power(context.Background(), f, "halt"); err == nil || len(f.Calls()) != 1 {
		t.Fatalf("halt: %v, calls %q", err, f.Calls())
	}
}

func TestPowerExits(t *testing.T) {
	for _, c := range []struct {
		res  runner.Result
		want error
	}{
		{runner.Result{Exit: BusyExit}, ErrBusy},
		{runner.Result{Exit: StickBusyExit}, ErrStickBusy},
		{runner.Result{Exit: BusyExit, Stderr: []byte("reboot\n")}, ErrRestarting},
		{runner.Result{Exit: BusyExit, Stderr: []byte("poweroff\n")}, ErrPoweringOff},
	} {
		f := &runnertest.Fake{Func: func(context.Context, []string) (runner.Result, bool, error) {
			return c.res, true, nil
		}}
		err := Power(context.Background(), f, "poweroff")
		if !errors.Is(err, c.want) || errors.Is(err, ErrBusy) != (c.res.Exit == BusyExit) {
			t.Errorf("%+v: got %v, want %v", c.res, err, c.want)
		}
	}
}

// powerStubs puts a reboot and a poweroff that only exit 0 first on PATH, and a sleep that records
// its pid when it is the holder's (sleep 900), so the holder the power script leaves can be ended:
// the returned func ends every holder (the test's cleanup does too) and waits until lock is free.
func powerStubs(t *testing.T, lock string) (endHolders func()) {
	t.Helper()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	bin := t.TempDir()
	pids := filepath.Join(bin, "sleep.pids")
	shells := filepath.Join(bin, "holder.pids") // the holder's shell, the sleep's parent
	for name, body := range map[string]string{
		"reboot":   "exit 0",
		"poweroff": "exit 0",
		"sleep":    `[ "$*" != 900 ] || { echo $$ >>` + runner.Quote(pids) + `; echo $PPID >>` + runner.Quote(shells) + "; }\nexec " + runner.Quote(sleep) + ` "$@"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	endHolders = func() {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			b, _ := os.ReadFile(pids)
			for _, f := range strings.Fields(string(b)) {
				if pid, err := strconv.Atoi(f); err == nil {
					_ = syscall.Kill(pid, syscall.SIGTERM)
				}
			}
			if !lockHeld(lock) {
				_ = os.Remove(pids) // ended: never signal those pids again
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("the holder never let the lock go")
			}
		}
	}
	t.Cleanup(endHolders)
	return endHolders
}

func lockHeld(lock string) bool { return exec.Command("flock", "-n", lock, "true").Run() != nil }

// powerAt is Power with a test's own lock wrapper and power script.
func powerAt(ctx context.Context, r runner.Runner, wrapper, script, action string) error {
	argv, err := argvPowerAt(script, action)
	if err != nil {
		return err
	}
	res, err := r.Run(ctx, lockedAt(wrapper, argv), nil)
	return powerResult(res, err, argv)
}

// TestPowerScriptLocally runs the real script with sh, stub reboot and poweroff commands that exit
// 0: no stick lock file, a free one, one a reader holds shared, one a writer holds; and towerui's
// own lock held.
func TestPowerScriptLocally(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	dir := t.TempDir()
	lock, stick := filepath.Join(dir, "lock"), filepath.Join(dir, "stick.lock")
	endHolders := powerStubs(t, lock)
	lockScript, script := lockScriptFor(lock, dir), powerScriptFor(stick, dir)
	ctx := context.Background()
	restart := func() error { return powerAt(ctx, runner.Local{}, lockScript, script, "restart") }
	hold := func(path, script string) func() {
		h := exec.Command("sh", "-c", script, "holder", path)
		if err := h.Start(); err != nil {
			t.Fatal(err)
		}
		waitLockHeld(t, path)
		return func() { _ = h.Process.Kill(); _ = h.Wait() }
	}

	if err := restart(); err != nil {
		t.Fatalf("no stick lock file: %v", err)
	}
	endHolders()
	if err := os.WriteFile(stick, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := restart(); err != nil {
		t.Fatalf("free stick lock: %v", err)
	}
	endHolders()

	stop := hold(stick, `exec 9>"$1"; flock -s 9; exec sleep 30`)
	err := restart()
	stop()
	if err != nil {
		t.Fatalf("a reader holds the stick lock: %v", err)
	}
	// The holder keeps towerui's lock, not towerOS's: a stick writer is not held up by it.
	if !lockHeld(lock) || exec.Command("flock", "-n", stick, "true").Run() != nil {
		t.Fatalf("after the restart: towerui's lock held %v, the stick lock taken too", lockHeld(lock))
	}
	endHolders()

	stop = hold(stick, `exec 9>"$1"; flock 9; exec sleep 30`)
	err = restart()
	stop()
	if !errors.Is(err, ErrStickBusy) || lockHeld(lock) {
		t.Fatalf("a writer holds the stick lock: %v (lock held %v), want ErrStickBusy", err, lockHeld(lock))
	}
	if _, err := os.Stat(filepath.Join(dir, "going-down")); !os.IsNotExist(err) {
		t.Fatalf("a refused restart left the marker: %v", err)
	}

	stop = hold(lock, `exec 9>>"$1"; flock 9; exec sleep 30`)
	defer stop()
	if err := restart(); !errors.Is(err, ErrBusy) || errors.Is(err, ErrRestarting) {
		t.Fatalf("towerui's lock held: got %v, want ErrBusy", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "going-down")); !os.IsNotExist(err) {
		t.Fatalf("a refused restart left the marker: %v", err)
	}
}

// After reboot or poweroff returns 0, a detached holder keeps Tower's lock and the marker names the
// command, so every later action, a job launch included, is refused as Tower going down until it is
// down; when the holder ends (on Tower, the shutdown ends it) the lock is free and the marker gone.
func TestPowerKeepsTheLockUntilTowerIsDown(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	dir := t.TempDir()
	lock, down := filepath.Join(dir, "lock"), filepath.Join(dir, "going-down")
	endHolders := powerStubs(t, lock)
	lockScript, script := lockScriptFor(lock, dir), powerScriptFor(filepath.Join(dir, "stick.lock"), dir)
	launcher, _ := jobScripts(dir, lock)
	ctx := context.Background()
	for action, want := range map[string]error{"restart": ErrRestarting, "poweroff": ErrPoweringOff} {
		if err := powerAt(ctx, runner.Local{}, lockScript, script, action); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		argv, _ := argvPowerAt(script, action)
		if b, err := os.ReadFile(down); err != nil || string(b) != argv[len(argv)-1]+"\n" || !lockHeld(lock) {
			t.Fatalf("%s: marker %q %v, lock held %v", action, b, err, lockHeld(lock))
		}
		res, err := runner.Local{}.Run(ctx, lockedAt(lockScript, []string{"true"}), nil)
		if err := runResult(res, err, []string{"true"}); !errors.Is(err, want) || !errors.Is(err, ErrBusy) {
			t.Fatalf("%s: an action meanwhile got %v, want %v", action, err, want)
		}
		res, err = runner.Local{}.Run(ctx, []string{"sh", "-c", launcher, "towerui-launch", "true"}, nil)
		if err := runResult(res, err, []string{"true"}); !errors.Is(err, want) {
			t.Fatalf("%s: a job launch meanwhile got %v, want %v", action, err, want)
		}
		if err := powerAt(ctx, runner.Local{}, lockScript, script, action); !errors.Is(err, want) {
			t.Fatalf("%s: a second %s got %v, want %v", action, action, err, want)
		}
		endHolders()
		if _, err := os.Stat(down); !os.IsNotExist(err) {
			t.Fatalf("%s: the holder ended and left the marker: %v", action, err)
		}
	}
	if !strings.HasPrefix(ErrRestarting.Error(), "Tower is restarting") || !strings.HasPrefix(ErrPoweringOff.Error(), "Tower is powering off") {
		t.Fatalf("wording: %q, %q", ErrRestarting, ErrPoweringOff)
	}
}

// The holder's escape when init never acts is to kill it by hand: its shell alone holds the lock
// (the sleep does not), so the lock is free at once, and it removes the marker on TERM or HUP, so
// later refusals no longer read as Tower going down. INT reaches it ignored, as it reaches every
// asynchronous command of a non-interactive shell, and a signal ignored on entry cannot be trapped:
// the holder goes on holding both, with no lock freed under a marker left behind.
func TestPowerHolderKilledByHandLetsGo(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	dir := t.TempDir()
	lock, down := filepath.Join(dir, "lock"), filepath.Join(dir, "going-down")
	endHolders := powerStubs(t, lock)
	shells := filepath.Join(filepath.SplitList(os.Getenv("PATH"))[0], "holder.pids")
	lockScript, script := lockScriptFor(lock, dir), powerScriptFor(filepath.Join(dir, "stick.lock"), dir)
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT} {
		_ = os.Remove(shells)
		if err := powerAt(context.Background(), runner.Local{}, lockScript, script, "restart"); err != nil {
			t.Fatalf("%v: %v", sig, err)
		}
		var shell int
		for deadline := time.Now().Add(5 * time.Second); shell == 0; time.Sleep(10 * time.Millisecond) {
			b, _ := os.ReadFile(shells)
			shell, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			if shell == 0 && time.Now().After(deadline) {
				t.Fatalf("%v: no holder shell recorded", sig)
			}
		}
		if err := syscall.Kill(shell, sig); err != nil {
			t.Fatalf("%v: %v", sig, err)
		}
		if sig == syscall.SIGINT {
			time.Sleep(200 * time.Millisecond) // a shell it killed would have let go by now
			if _, err := os.Stat(down); !lockHeld(lock) || err != nil {
				t.Fatalf("INT: lock held %v, marker %v: want the holder going on, ignoring it", lockHeld(lock), err)
			}
			if err := syscall.Kill(shell, syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
		}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			_, err := os.Stat(down)
			if !lockHeld(lock) && os.IsNotExist(err) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%v: 5 s after the holder's shell was killed, lock held %v, marker %v", sig, lockHeld(lock), err)
			}
		}
		endHolders() // the sleep, which holds nothing now
	}
}

// A reboot that fails is reported as it is, and leaves neither the marker nor a holder.
func TestPowerFailureLeavesNoHolder(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	powerStubs(t, lock)
	if err := os.WriteFile(filepath.Join(dir, "reboot"), []byte("#!/bin/sh\necho 'reboot: no init' >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	err := powerAt(context.Background(), runner.Local{}, lockScriptFor(lock, dir), powerScriptFor(filepath.Join(dir, "stick.lock"), dir), "restart")
	var ce *CmdError
	if !errors.As(err, &ce) || ce.Exit != 3 || !strings.Contains(ce.Stderr, "no init") || lockHeld(lock) {
		t.Fatalf("got %v, lock held %v", err, lockHeld(lock))
	}
	if _, err := os.Stat(filepath.Join(dir, "going-down")); !os.IsNotExist(err) {
		t.Fatalf("marker: %v", err)
	}
}
