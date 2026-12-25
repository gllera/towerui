package tower

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
)

// The plan reaches the script as parameters, never as text in it: the command, the version to boot
// ("-" for the stick's own order), then the marks to clear and the marks to make.
func TestArgvPower(t *testing.T) {
	for _, c := range []struct {
		plan PowerPlan
		want []string
	}{
		{PowerPlan{Action: "restart"}, []string{"reboot", "-"}},
		{PowerPlan{Action: "poweroff"}, []string{"poweroff", "-"}},
		{PowerPlan{Action: "restart", Mark: []string{"puck.v2", "Desktop 11"}, Unmark: []string{"small"}}, []string{"reboot", "-", "-small", "+puck.v2", "+Desktop 11"}},
		{PowerPlan{Action: "restart", Boot: "toweros-20261007.2", Mark: []string{"puck.v2"}}, []string{"reboot", "toweros-20261007.2", "+puck.v2"}},
	} {
		got, err := ArgvPower(c.plan)
		if err != nil || len(got) < 4 || !slices.Equal(got[:4], []string{"sh", "-c", powerScript, "towerui-power"}) || !slices.Equal(got[4:], c.want) {
			t.Errorf("%+v: got %q, %v", c.plan, got, err)
		}
	}
	if left := regexp.MustCompile(`@[A-Z]+@`).FindString(powerScript); left != "" {
		t.Errorf("the script still holds %s", left)
	}
	for _, want := range []string{"/run/toweros/stick.lock", "/run/towerui/going-down", "/usr/lib/toweros/lib.sh"} {
		if !strings.Contains(powerScript, want) {
			t.Errorf("the script lacks %s", want)
		}
	}
	for name, p := range map[string]PowerPlan{
		"no action":                       {},
		"a version with a power off":      {Action: "poweroff", Boot: "toweros-20261007.2"},
		"a version that is none":          {Action: "restart", Boot: "toweros-1 -rf"},
		"an action it does not know":      {Action: "halt"},
		"a mark with a power off":         {Action: "poweroff", Mark: []string{"puck.v2"}},
		"an unmark with a power off":      {Action: "poweroff", Unmark: []string{"puck.v2"}},
		"a name that is an option":        {Action: "restart", Mark: []string{"--all"}},
		"a name with a line break":        {Action: "restart", Unmark: []string{"a\nb"}},
		"the same VM marked and unmarked": {Action: "restart", Mark: []string{"puck.v2"}, Unmark: []string{"puck.v2"}},
	} {
		if argv, err := ArgvPower(p); err == nil {
			t.Errorf("%s: accepted as %q", name, argv[4:])
		}
	}
}

func TestPowerRunsUnderLock(t *testing.T) {
	f := &runnertest.Fake{}
	argv, _ := ArgvPower(PowerPlan{Action: "restart"})
	f.Set(runner.Result{}, Locked(argv)...)
	if err := Power(context.Background(), f, PowerPlan{Action: "restart"}); err != nil {
		t.Fatal(err)
	}
	if err := Power(context.Background(), f, PowerPlan{Action: "halt"}); err == nil || len(f.Calls()) != 1 {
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
		err := Power(context.Background(), f, PowerPlan{Action: "poweroff"})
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

// noLib is towerOS's lib.sh in a test whose plan boots no version: it must not be read.
const noLib = "/nonexistent/lib.sh"

func lockHeld(lock string) bool { return exec.Command("flock", "-n", lock, "true").Run() != nil }

// powerAt is Power with a test's own lock wrapper and power script.
func powerAt(ctx context.Context, r runner.Runner, wrapper, script, action string) error {
	return powerPlanAt(ctx, r, wrapper, script, PowerPlan{Action: action})
}

func powerPlanAt(ctx context.Context, r runner.Runner, wrapper, script string, p PowerPlan) error {
	argv, err := argvPowerAt(script, p)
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
	lockScript, script := lockScriptFor(lock, dir), powerScriptFor(stick, dir, noLib)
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
	lockScript, script := lockScriptFor(lock, dir), powerScriptFor(filepath.Join(dir, "stick.lock"), dir, noLib)
	launcher, _ := jobScripts(dir, lock)
	ctx := context.Background()
	for action, want := range map[string]error{"restart": ErrRestarting, "poweroff": ErrPoweringOff} {
		if err := powerAt(ctx, runner.Local{}, lockScript, script, action); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		argv, _ := argvPowerAt(script, PowerPlan{Action: action})
		if b, err := os.ReadFile(down); err != nil || string(b) != argv[4]+"\n" || !lockHeld(lock) {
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
	lockScript, script := lockScriptFor(lock, dir), powerScriptFor(filepath.Join(dir, "stick.lock"), dir, noLib)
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
	err := powerAt(context.Background(), runner.Local{}, lockScriptFor(lock, dir), powerScriptFor(filepath.Join(dir, "stick.lock"), dir, noLib), "restart")
	var ce *CmdError
	if !errors.As(err, &ce) || ce.Exit != 3 || !strings.Contains(ce.Stderr, "no init") || lockHeld(lock) {
		t.Fatalf("got %v, lock held %v", err, lockHeld(lock))
	}
	if _, err := os.Stat(filepath.Join(dir, "going-down")); !os.IsNotExist(err) {
		t.Fatalf("marker: %v", err)
	}
}

// A pool whose disk is gone blocks a sync for good, and that is when a restart is wanted: busybox's
// reboot and poweroff sync before they signal init unless told not to, and the script would hang
// there with Tower's lock held and the marks made.
func TestPowerDoesNotSyncFirst(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	for _, action := range []string{"restart", "poweroff"} {
		dir, bin := t.TempDir(), t.TempDir()
		lock := filepath.Join(dir, "lock")
		powerStubs(t, lock)
		for _, name := range []string{"reboot", "poweroff"} {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n[ \"$*\" = -n ] || exec sleep 5\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := powerAt(ctx, runner.Local{}, lockScriptFor(lock, dir), powerScriptFor(filepath.Join(dir, "stick.lock"), dir, noLib), action)
		cancel()
		if err != nil {
			t.Errorf("%s on a pool that blocks a sync: %v", action, err)
		}
	}
}

// powerLog puts a virsh and a reboot on PATH before powerStubs' own, which write each call to a
// log; the ones that fail names (a VM for virsh, "reboot") exit 1 with a message. It returns the
// calls so far.
func powerLog(t *testing.T, fail ...string) (calls func() []string) {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	for _, name := range []string{"virsh", "reboot"} {
		body := "#!/bin/sh\necho \"${0##*/}${1:+ $*}\" >>" + runner.Quote(log) + "\n"
		for _, f := range fail {
			if f == name {
				body += "echo 'no init' >&2; exit 3\n"
			} else if name == "virsh" {
				body += "for a do [ \"$a\" != " + runner.Quote(f) + " ] || { echo \"error: Failed to mark domain '$a'\" >&2; exit 1; }; done\n"
			}
		}
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body+"exit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		b, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

// The marks are made before Tower goes down, and only then does it: libvirt starts the marked VMs
// once, at the next boot.
func TestPowerMarksBeforeItRestarts(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	powerStubs(t, lock)
	calls := powerLog(t)
	plan := PowerPlan{Action: "restart", Mark: []string{"puck.v2", "Desktop 11"}, Unmark: []string{"small"}}
	if err := powerPlanAt(context.Background(), runner.Local{}, lockScriptFor(lock, dir), powerScriptFor(filepath.Join(dir, "stick.lock"), dir, noLib), plan); err != nil {
		t.Fatal(err)
	}
	want := []string{"virsh autostart --once --disable small", "virsh autostart --once puck.v2", "virsh autostart --once Desktop 11", "reboot -n"}
	if got := calls(); !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A step that fails before Tower goes down leaves everything as it was: the marks made are cleared
// and the ones cleared are made again, Tower is not restarted, and neither marker nor holder stays.
func TestPowerUndoesItsMarks(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	const (
		clear, marked = "virsh autostart --once --disable ", "virsh autostart --once "
	)
	plan := PowerPlan{Action: "restart", Mark: []string{"puck.v2", "Desktop 11"}, Unmark: []string{"small"}}
	for name, c := range map[string]struct {
		fail  string
		calls []string
		says  []string
	}{
		"a mark fails": {"Desktop 11", []string{clear + "small", marked + "puck.v2", marked + "Desktop 11", marked + "small", clear + "puck.v2"},
			[]string{"not restarted, and nothing is changed", "Failed to mark domain 'Desktop 11'"}},
		"the first step fails": {"small", []string{clear + "small"}, []string{"not restarted, and nothing is changed", "Failed to mark domain 'small'"}},
		"reboot fails": {"reboot", []string{clear + "small", marked + "puck.v2", marked + "Desktop 11", "reboot -n", marked + "small", clear + "puck.v2", clear + "Desktop 11"},
			[]string{"no init", "exit 3"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			lock := filepath.Join(dir, "lock")
			powerStubs(t, lock)
			calls := powerLog(t, c.fail)
			err := powerPlanAt(context.Background(), runner.Local{}, lockScriptFor(lock, dir), powerScriptFor(filepath.Join(dir, "stick.lock"), dir, noLib), plan)
			if err == nil || errors.Is(err, ErrBusy) || errors.Is(err, ErrStickBusy) {
				t.Fatalf("got %v", err)
			}
			for _, s := range c.says {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("%q lacks %q", err, s)
				}
			}
			if got := calls(); !slices.Equal(got, c.calls) {
				t.Errorf("got  %q\nwant %q", got, c.calls)
			}
			if _, err := os.Stat(filepath.Join(dir, "going-down")); !os.IsNotExist(err) || lockHeld(lock) {
				t.Errorf("marker %v, lock held %v", err, lockHeld(lock))
			}
		})
	}
}

// bootLib writes a lib.sh with towerOS's three efivar functions, over plain files in the directory
// it returns; broken is a line that replaces the last one of efivar_set ("" for none).
func bootLib(t *testing.T, broken string) (lib, vars string) {
	t.Helper()
	dir := t.TempDir()
	lib, vars = filepath.Join(dir, "lib.sh"), filepath.Join(dir, "vars")
	if err := os.Mkdir(vars, 0o755); err != nil {
		t.Fatal(err)
	}
	write := `printf %s "$2" >"$V/$1"`
	if broken != "" {
		write = broken
	}
	text := "V=" + runner.Quote(vars) + "\nefivar_get() ( [ -e \"$V/$1\" ] && cat \"$V/$1\" )\nefivar_set() (\n" + write + "\n)\nefivar_del() ( rm -f \"$V/$1\" )\n"
	if err := os.WriteFile(lib, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return lib, vars
}

// A plan's version boots once: towerOS's own functions write sd-boot's one-shot entry, after the
// marks and before Tower goes down. It is read back, and it goes with the marks when a step fails or
// Tower does not go down, or a later restart would boot that version unasked.
func TestPowerBootsAVersionOnce(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	const marked, clear = "virsh autostart --once puck.v2", "virsh autostart --once --disable puck.v2"
	plan := PowerPlan{Action: "restart", Boot: "toweros-20261007.2", Mark: []string{"puck.v2"}}
	for name, c := range map[string]struct {
		broken, fail string
		noLib        bool
		calls        []string
		entry        string // what is left in the variable
		says         string // "" when it restarts
	}{
		"it restarts":             {calls: []string{marked, "reboot -n"}, entry: "toweros-20261007.2.conf"},
		"the write fails":         {broken: "echo 'read-only file system' >&2; return 1", calls: []string{marked, clear}, says: "could not be set to toweros-20261007.2: read-only file system"},
		"the write does not hold": {broken: `printf other >"$V/$1"`, calls: []string{marked, clear}, says: "could not be set to toweros-20261007.2"},
		"no lib.sh":               {noLib: true, calls: []string{marked, clear}, says: "could not be set to toweros-20261007.2"},
		"a mark fails":            {fail: "puck.v2", calls: []string{marked}, says: "Failed to mark domain 'puck.v2'"},
		"reboot fails":            {fail: "reboot", calls: []string{marked, "reboot -n", clear}, says: "no init"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			lock := filepath.Join(dir, "lock")
			powerStubs(t, lock)
			var fail []string
			if c.fail != "" {
				fail = []string{c.fail}
			}
			calls := powerLog(t, fail...)
			lib, vars := bootLib(t, c.broken)
			if c.noLib {
				lib = noLib
			}
			err := powerPlanAt(context.Background(), runner.Local{}, lockScriptFor(lock, dir), powerScriptFor(filepath.Join(dir, "stick.lock"), dir, lib), plan)
			if c.says == "" && err != nil || c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)) {
				t.Errorf("got %v, want %q", err, c.says)
			}
			if got := calls(); !slices.Equal(got, c.calls) {
				t.Errorf("got %q, want %q", got, c.calls)
			}
			b, _ := os.ReadFile(filepath.Join(vars, "LoaderEntryOneShot"))
			if string(b) != c.entry {
				t.Errorf("LoaderEntryOneShot is %q, want %q", b, c.entry)
			}
		})
	}
}

// libvirtd can hang or die on the way. A virsh that does not answer is ended, and its mark, which
// libvirtd may still make, is undone too; what could not be undone is named, never called unchanged.
func TestPowerSaysWhatItCouldNotUndo(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	const marked, clear = "virsh autostart --once ", "virsh autostart --once --disable "
	plan := PowerPlan{Action: "restart", Mark: []string{"puck.v2", "Desktop 11"}, Unmark: []string{"small"}}
	for name, c := range map[string]struct {
		virsh string // what virsh does once it is asked for Desktop 11, and on every later call
		calls []string
		says  []string
	}{
		"it hangs once": {`[ "$n" != 3 ] || exec sleep 5`,
			[]string{clear + "small", marked + "puck.v2", marked + "Desktop 11", marked + "small", clear + "puck.v2", clear + "Desktop 11"},
			[]string{"not restarted, and nothing is changed", "virsh did not answer within 1 s for Desktop 11"}},
		"it dies": {`[ "$n" -lt 3 ] || { echo "error: failed to connect" >&2; exit 1; }`,
			[]string{clear + "small", marked + "puck.v2", marked + "Desktop 11", marked + "small", clear + "puck.v2"},
			[]string{"not all of it could be undone", "failed to connect", "small no longer starts once at the next boot; puck.v2 still starts once at the next boot"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir, bin := t.TempDir(), t.TempDir()
			lock, log := filepath.Join(dir, "lock"), filepath.Join(bin, "log")
			powerStubs(t, lock)
			body := "#!/bin/sh\necho \"virsh $*\" >>" + runner.Quote(log) + "\nn=$(wc -l <" + runner.Quote(log) + ")\n" + c.virsh + "\nexit 0\n"
			if err := os.WriteFile(filepath.Join(bin, "virsh"), []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			script := strings.NewReplacer("timeout 10 ", "timeout 1 ", "within 10 s", "within 1 s").Replace(powerScriptFor(filepath.Join(dir, "stick.lock"), dir, noLib))
			err := powerPlanAt(context.Background(), runner.Local{}, lockScriptFor(lock, dir), script, plan)
			if err == nil {
				t.Fatal("it restarted")
			}
			for _, s := range c.says {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("%q lacks %q", err, s)
				}
			}
			b, _ := os.ReadFile(log)
			if got := strings.Split(strings.TrimSpace(string(b)), "\n"); !slices.Equal(got, c.calls) {
				t.Errorf("got  %q\nwant %q", got, c.calls)
			}
			if _, err := os.Stat(filepath.Join(dir, "going-down")); !os.IsNotExist(err) || lockHeld(lock) {
				t.Errorf("marker %v, lock held %v", err, lockHeld(lock))
			}
		})
	}
	if got := plan.Budget(); got != 2*time.Minute {
		t.Errorf("a plan of three marks may take %s", got)
	}
}
