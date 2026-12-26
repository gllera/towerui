package tower

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
)

func TestMutateRunsUnderLock(t *testing.T) {
	f := &runnertest.Fake{}
	want := Locked([]string{"virsh", "start", "Desktop 11"})
	f.Set(runner.Result{}, want...)
	if _, err := Mutate(context.Background(), f, ArgvStart("Desktop 11")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.Calls()[0], want) {
		t.Fatalf("argv %q", f.Calls()[0])
	}
}

func TestMutateBusy(t *testing.T) {
	f := &runnertest.Fake{Func: func(context.Context, []string) (runner.Result, bool, error) {
		return runner.Result{Exit: 75}, true, nil
	}}
	if _, err := Mutate(context.Background(), f, ArgvStart("x")); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v, want ErrBusy", err)
	}
}

func TestMutateFailure(t *testing.T) {
	f := &runnertest.Fake{Func: func(context.Context, []string) (runner.Result, bool, error) {
		return runner.Result{Exit: 1, Stderr: []byte("error: Requested operation is not valid\n")}, true, nil
	}}
	_, err := Mutate(context.Background(), f, ArgvStart("x"))
	var ce *CmdError
	if !errors.As(err, &ce) || ce.Exit != 1 || !strings.Contains(err.Error(), "not valid") || ce.Argv[0] != "virsh" {
		t.Fatalf("got %v", err)
	}
}

func TestArgvBuilders(t *testing.T) {
	cases := map[string][]string{
		"shutdown": ArgvShutdown("puck.v2"),
		"destroy":  ArgvDestroy("puck.v2"),
		"snap":     ArgvSnapshot("nvme/vms/puck.v2", "ui-20261010-1200", true),
		"destroys": ArgvDestroySnapshot("nvme/vms/puck.v2", "ui-1"),
		"install":  ArgvInstall("toweros-20261012.1"),
		"auto-on":  ArgvAutostart("Desktop 11", true),
		"auto-off": ArgvAutostart("Desktop 11", false),
	}
	want := map[string][]string{
		"shutdown": {"virsh", "shutdown", "puck.v2", "--mode", "acpi"},
		"destroy":  {"virsh", "destroy", "puck.v2"},
		"snap":     {"zfs", "snapshot", "-r", "nvme/vms/puck.v2@ui-20261010-1200"},
		"destroys": {"zfs", "destroy", "nvme/vms/puck.v2@ui-1"},
		"install":  {"tower-update", "toweros-20261012.1"},
		"auto-on":  {"virsh", "autostart", "Desktop 11"},
		"auto-off": {"virsh", "autostart", "--disable", "Desktop 11"},
	}
	for k := range want {
		if !slices.Equal(cases[k], want[k]) {
			t.Errorf("%s: %q, want %q", k, cases[k], want[k])
		}
	}
	if a := ArgvSnapshot("nvme", "x", false); !slices.Equal(a, []string{"zfs", "snapshot", "nvme@x"}) {
		t.Errorf("non-recursive: %q", a)
	}
	for action, w := range map[string][]string{"start": {"zpool", "scrub", "nvme"}, "pause": {"zpool", "scrub", "-p", "nvme"}, "cancel": {"zpool", "scrub", "-s", "nvme"}} {
		if a, err := ArgvScrub("nvme", action); err != nil || !slices.Equal(a, w) {
			t.Errorf("scrub %s: %q %v", action, a, err)
		}
	}
	if _, err := ArgvScrub("nvme", "rm"); err == nil {
		t.Error("unknown scrub action must fail")
	}
}

func TestParseSnapInfo(t *testing.T) {
	if c, n, err := ParseSnapInfo([]byte("-\n0\n")); err != nil || c != "" || n != 0 {
		t.Fatalf("got %q %d %v", c, n, err)
	}
	if c, n, err := ParseSnapInfo([]byte("nvme/clone\n2\n")); err != nil || c != "nvme/clone" || n != 2 {
		t.Fatalf("got %q %d %v", c, n, err)
	}
	if _, _, err := ParseSnapInfo([]byte("x\n")); err == nil {
		t.Fatal("want error")
	}
}

func TestUISnapshotName(t *testing.T) {
	now := time.Date(2026, 10, 10, 14, 5, 59, 0, time.FixedZone("CEST", 7200))
	if got := UISnapshotName(now, nil); got != "ui-20261010-1205" {
		t.Fatalf("got %q (must be UTC)", got)
	}
	existing := []Snapshot{{Name: "ui-20261010-1205"}, {Name: "ui-20261010-1205-2"}}
	if got := UISnapshotName(now, existing); got != "ui-20261010-1205-3" {
		t.Fatalf("collision: got %q", got)
	}
}

func TestParseUpdates(t *testing.T) {
	out := "toweros-20261007.2/\ntoweros-20261007.2.smoke\ntoweros-20261012.1/\ntoweros-20261012.1.smoke\ntoweros-20261015.1/\nREADME\n"
	got := ParseUpdates([]byte(out), "toweros-20261007.2")
	want := []UpdateEntry{
		{ID: "toweros-20261015.1"},
		{ID: "toweros-20261012.1"},
		{ID: "toweros-20261007.2", Booted: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
	// a stamp without its directory is no staged version
	if got := ParseUpdates([]byte("toweros-20261012.1.smoke\n"), ""); len(got) != 0 {
		t.Fatalf("a lone stamp: %+v", got)
	}
}

func TestArgvLog(t *testing.T) {
	a, err := ArgvLog(LogQemu, "Desktop 11", 5000)
	if err != nil || !slices.Equal(a, []string{"tail", "-n", "1000", "/var/log/libvirt/qemu/Desktop 11.log"}) {
		t.Fatalf("qemu: %q %v", a, err)
	}
	if _, err := ArgvLog(LogQemu, "../../etc/shadow", 10); err == nil {
		t.Fatal("bad VM name must fail")
	}
	if _, err := ArgvLog("/etc/shadow", "", 10); err == nil {
		t.Fatal("unknown source must fail")
	}
	a, _ = ArgvLog(LogZpoolEvents, "", 0)
	if a[len(a)-1] != "200" || a[0] != "sh" {
		t.Fatalf("zpool events: %q", a)
	}
}

// The system log is shown without the line cron writes for each job it runs; the lines about it are
// any other line, and the count is of the lines shown.
func TestMessagesLogLeavesCronOut(t *testing.T) {
	log := filepath.Join(t.TempDir(), "messages")
	text := "Dec 14 10:00:00 tower syslog.info syslogd started: BusyBox v1.37.0\n" +
		"Dec 14 10:01:00 tower cron.info crond[2114]: USER root pid 3021 cmd /usr/libexec/towerui/health\n" +
		"Dec 14 10:01:05 tower user.notice towerui: x@example.org start puck -> ok\n" +
		"Dec 14 10:02:00 tower cron.info crond[2114]: USER root pid 3044 cmd /usr/libexec/towerui/health\n" +
		"Dec 14 10:02:01 tower cron.err crond[2114]: can't change directory to '/root'\n" +
		"Dec 14 10:02:02 tower user.notice towerui: edited the line cron.info crond\n"
	if err := os.WriteFile(log, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	argv, err := ArgvLog(LogMessages, "", 3)
	if err != nil || argv[len(argv)-1] != "/var/log/messages" {
		t.Fatalf("%q %v", argv, err)
	}
	run := func(path string) runner.Result {
		t.Helper()
		argv[len(argv)-1] = path
		res, err := runner.Local{}.Run(context.Background(), argv, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	want := strings.Split(text, "\n")
	if res := run(log); res.Exit != 0 || string(res.Stdout) != want[2]+"\n"+want[4]+"\n"+want[5]+"\n" {
		t.Errorf("exit %d:\n%s%s", res.Exit, res.Stdout, res.Stderr)
	}
	if res := run(log + "-gone"); res.Exit == 0 || !strings.Contains(string(res.Stderr), "messages-gone") {
		t.Errorf("no such file: exit %d %q", res.Exit, res.Stderr)
	}
	all, _ := ArgvLog(LogMessagesAll, "", 3)
	if !slices.Equal(all, []string{"tail", "-n", "3", "/var/log/messages"}) {
		t.Errorf("every line: %q", all)
	}
}

func TestParseJob(t *testing.T) {
	if j := ParseJob([]byte("--towerui--\n--towerui--\n")); !j.None {
		t.Fatalf("no job: %+v", j)
	}
	j := ParseJob([]byte("tower-update toweros-20261012.1\n--towerui--\nwriting stick\n--towerui--\n"))
	if j.None || j.Done || j.Cmd != "tower-update toweros-20261012.1" || j.Log != "writing stick\n" {
		t.Fatalf("running: %+v", j)
	}
	j = ParseJob([]byte("zfs rollback -r x@y\n--towerui--\n--towerui--\n1\n"))
	if !j.Done || j.RC != 1 {
		t.Fatalf("done: %+v", j)
	}
}

// stubLogger puts a fake logger first on PATH, so the job script's exit line lands in the returned
// file instead of this machine's syslog.
func stubLogger(t *testing.T) (out string) {
	t.Helper()
	bin := t.TempDir()
	out = filepath.Join(bin, "logger.out")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >>" + runner.Quote(out) + "\n"
	if err := os.WriteFile(filepath.Join(bin, "logger"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return out
}

// TestJobLauncher runs the real launcher and status scripts locally, with the paths moved to a temp dir.
func TestJobLauncher(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	logged := stubLogger(t)
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	r := runner.Local{}
	launcher, status := jobScripts(dir, lock)
	start := func(op ...string) runner.Result {
		res, err := r.Run(context.Background(), append([]string{"sh", "-c", launcher, "towerui-launch"}, op...), nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := start("sh", "-c", `echo "hi $1"; exit 3`, "sh", "Desktop 11"); res.Exit != 0 {
		t.Fatalf("launch: %+v", res)
	}
	var j Job
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		res, _ := r.Run(context.Background(), []string{"sh", "-c", status}, nil)
		if j = ParseJob(res.Stdout); j.Done {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	// A script op (sh -c TEXT NAME ARGS...) is recorded as NAME ARGS, never its text.
	if !j.Done || j.RC != 3 || j.Log != "hi Desktop 11\n" || j.Cmd != "sh Desktop 11" {
		t.Fatalf("job: %+v", j)
	}
	if _, err := os.Stat(filepath.Join(dir, "job.rc")); err != nil {
		t.Fatal(err)
	}
	// After job.rc, the job logs its real exit code on Tower, the argv passed positionally.
	want := "-t towerui job exit 3: sh Desktop 11\n"
	var got []byte
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if got, _ = os.ReadFile(logged); string(got) == want {
			return
		}
	}
	t.Fatalf("logger got %q, want %q", got, want)
}

// jobScript is the job's own script as the launcher runs it.
var jobScript = replacer(JobDir, LockPath).Replace(jobTmpl)

func TestJobScriptLiteral(t *testing.T) {
	want := `jobname() { if [ "$1" = sh ] && [ "$2" = -c ]; then shift 3; fi; printf "%s" "$*"; }; ` +
		`flock -n 9 || { echo 75 >/run/towerui/job.rc; exit 75; }; "$@" 9>&- >/run/towerui/job.log 2>&1; ` +
		`rc=$?; echo $rc >/run/towerui/job.rc; logger -t towerui "job exit $rc: $(jobname "$@")"`
	if jobScript != want {
		t.Fatalf("got %q", jobScript)
	}
	if strings.Contains(jobTmpl, "'") {
		t.Fatal("the job script is single-quoted inside the launcher: it must not contain a single quote")
	}
}

func TestJobLauncherRefusesWhileLocked(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	holder := exec.Command("sh", "-c", `exec 9>>"$1"; flock 9; exec sleep 30`, "holder", lock)
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Process.Kill(); _ = holder.Wait() }()
	waitLockHeld(t, lock)
	launcher, _ := jobScripts(dir, lock)
	res, err := runner.Local{}.Run(context.Background(), []string{"sh", "-c", launcher, "towerui-launch", "true"}, nil)
	if err != nil || res.Exit != BusyExit {
		t.Fatalf("got %+v, %v; want exit %d", res, err, BusyExit)
	}
}

// waitLockHeld polls until another process holds the lock file, or fails after a deadline.
func waitLockHeld(t *testing.T, lock string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if exec.Command("flock", "-n", lock, "true").Run() != nil {
			return
		}
	}
	t.Fatal("lock never became held")
}

func TestLockedLiteral(t *testing.T) {
	take := `exec 9>>/run/towerui.lock && flock -n 9 || { cat /run/towerui/going-down >&2 2>/dev/null; exit 75; }`
	want := []string{"sh", "-c", take + `; exec "$@"`, "towerui-lock", "virsh", "start", "Desktop 11"}
	if got := Locked([]string{"virsh", "start", "Desktop 11"}); !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	if !strings.HasPrefix(jobLauncher, jobnameFn+take+"\n") {
		t.Fatalf("the launcher takes the lock otherwise: %q", jobLauncher)
	}
}

// TestLockScriptLocally runs the real lock wrapper with sh against a temp lock file.
func TestLockScriptLocally(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	lock := filepath.Join(t.TempDir(), "lock")
	ctx := context.Background()
	// runLocked runs argv as Mutate does, under the wrapper of the temp lock.
	runLocked := func(argv ...string) (runner.Result, error) {
		res, err := runner.Local{}.Run(ctx, lockedAt(lockScriptFor(lock, JobDir), argv), nil)
		return res, runResult(res, err, argv)
	}

	res, err := runLocked("printf", "[%s]\n", "Desktop 11", "$(id)")
	if err != nil || string(res.Stdout) != "[Desktop 11]\n[$(id)]\n" {
		t.Fatalf("passthrough: %q %v", res.Stdout, err)
	}

	_, err = runLocked("sh", "-c", "exit 3")
	var ce *CmdError
	if !errors.As(err, &ce) || ce.Exit != 3 || errors.Is(err, ErrBusy) {
		t.Fatalf("failing command: %v", err)
	}

	holder := exec.Command("sh", "-c", `exec 9>>"$1"; flock 9; exec sleep 30`, "holder", lock)
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Process.Kill(); _ = holder.Wait() }()
	waitLockHeld(t, lock)
	if _, err := runLocked("true"); !errors.Is(err, ErrBusy) {
		t.Fatalf("held lock: got %v, want ErrBusy", err)
	}
}

func TestNoBusyBoxIncompatibleFlockFlag(t *testing.T) {
	launcher, status := jobScripts(JobDir, LockPath)
	all := []string{launcher, status, jobScript, lockScript}
	all = append(all, Locked([]string{"x"})...)
	all = append(all, ArgvStartJob([]string{"x"})...)
	for _, s := range all {
		if strings.Contains(s, " -E") || strings.Contains(s, "flock -n -E") {
			t.Errorf("flock -E is not in BusyBox: %q", s)
		}
	}
}

// TestConcurrentLaunchersOneWins starts two launchers at once, repeatedly: exactly one may win.
// The winner's job lasts until both launchers have returned (it waits for a file the test creates
// then), so a job that finished before the second launcher ran cannot pass for a second winner.
func TestConcurrentLaunchersOneWins(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	logged := stubLogger(t)
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	launcher, _ := jobScripts(dir, lock)
	ctx := context.Background()
	var wantLog []string
	for i := 0; i < 20; i++ {
		type out struct {
			res runner.Result
			err error
		}
		ch := make(chan out, 2)
		gate := make(chan struct{})
		release := filepath.Join(dir, fmt.Sprintf("release-%d", i))
		for _, name := range []string{"A", "B"} {
			go func() {
				<-gate
				op := []string{"sh", "-c", `while [ ! -e "$1" ]; do sleep 0.01; done; echo "$2"`, "sh", release, name}
				res, err := runner.Local{}.Run(ctx, append([]string{"sh", "-c", launcher, "towerui-launch"}, op...), nil)
				ch <- out{res, err}
			}()
		}
		close(gate)
		var winners, busy int
		for range 2 {
			o := <-ch
			if o.err != nil {
				t.Fatal(o.err)
			}
			switch o.res.Exit {
			case 0:
				winners++
			case BusyExit:
				busy++
			default:
				t.Fatalf("rep %d: unexpected %+v", i, o.res)
			}
		}
		if winners != 1 || busy != 1 {
			t.Fatalf("rep %d: winners %d busy %d", i, winners, busy)
		}
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// Wait for the winner to finish: job.rc written and the lock released.
		deadline := time.Now().Add(10 * time.Second)
		for {
			_, statErr := os.Stat(filepath.Join(dir, "job.rc"))
			if statErr == nil && exec.Command("flock", "-n", lock, "true").Run() == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("rep %d: job never finished", i)
			}
			time.Sleep(5 * time.Millisecond)
		}
		cmd, _ := os.ReadFile(filepath.Join(dir, "job.cmd"))
		rc, _ := os.ReadFile(filepath.Join(dir, "job.rc"))
		logb, _ := os.ReadFile(filepath.Join(dir, "job.log"))
		c := strings.TrimSpace(string(cmd))
		name := c[len(c)-1:]
		if !strings.HasSuffix(c, release+" "+name) || (name != "A" && name != "B") ||
			strings.TrimSpace(string(rc)) != "0" || string(logb) != name+"\n" {
			t.Fatalf("rep %d: cmd %q rc %q log %q", i, cmd, rc, logb)
		}
		wantLog = append(wantLog, "-t towerui job exit 0: "+c)
	}
	// Each winner logged its exit before releasing the lock: one line per rep.
	out, _ := os.ReadFile(logged)
	if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, wantLog) {
		t.Fatalf("logger lines %q, want %q", got, wantLog)
	}
}

// The datasets the lock and unlock tests act on: a VM's disk, an encrypted filesystem mounted
// (unlocked), and the same filesystem not mounted.
var (
	diskRoot    = Dataset{Name: "nvme/vms/puck/disk0", Volume: true, KeyStatus: "available", EncryptionRoot: "nvme/vms/puck/disk0"}
	vaultRoot   = Dataset{Name: "nvme/vault", Mountpoint: "/mnt/nvme/vault", Mounted: true, KeyStatus: "available", EncryptionRoot: "nvme/vault"}
	vaultLoaded = Dataset{Name: "nvme/vault", Mountpoint: "/mnt/nvme/vault", KeyStatus: "available", EncryptionRoot: "nvme/vault"}
)

// A volume's key is unloaded alone; a filesystem, mounted or not, is locked by one script that
// unmounts every filesystem mounted at or below it, never forced, and then unloads every key still
// loaded at or below it. Unlock loads a volume's key, and a filesystem's with the script that then
// mounts it with those below it.
func TestArgvLockAndUnlock(t *testing.T) {
	for _, c := range []struct {
		d            Dataset
		lock, unlock []string
	}{
		{diskRoot, []string{"zfs", "unload-key", "nvme/vms/puck/disk0"}, []string{"zfs", "load-key", "nvme/vms/puck/disk0"}},
		{vaultRoot, ArgvUnmountUnload("nvme/vault"), ArgvLoadMount("nvme/vault")},
		{vaultLoaded, ArgvUnmountUnload("nvme/vault"), ArgvLoadMount("nvme/vault")},
	} {
		if got := ArgvLock(c.d); !slices.Equal(got, c.lock) || slices.Contains(got, "-f") {
			t.Errorf("%+v: lock %q, want %q", c.d, got, c.lock)
		}
		if got := ArgvUnlock(c.d); !slices.Equal(got, c.unlock) {
			t.Errorf("%+v: unlock %q, want %q", c.d, got, c.unlock)
		}
	}
	if a := ArgvUnmountUnload("nvme/vault"); len(a) != 5 || a[0] != "sh" || a[1] != "-c" || a[3] != "towerui-lockfs" || a[4] != "nvme/vault" ||
		!strings.Contains(a[2], `zfs unmount -u "$n"`) || !strings.Contains(a[2], `zfs unload-key "$n"`) || strings.Contains(a[2], "-f") {
		t.Errorf("unmount and unload %q", a)
	}
	a := ArgvLoadMount("nvme/vault")
	if len(a) != 5 || a[0] != "sh" || a[1] != "-c" || a[3] != "towerui-unlock" || a[4] != "nvme/vault" ||
		!strings.Contains(a[2], `zfs load-key "$1"`) || !strings.Contains(a[2], `zfs mount -R "$1" </dev/null`) || strings.Contains(a[2], "-l") {
		t.Errorf("load and mount %q", a)
	}
}

// Lock runs its command under Tower's lock, for either kind.
func TestLockRunsUnderTowersLock(t *testing.T) {
	for _, d := range []Dataset{diskRoot, vaultRoot} {
		f := &runnertest.Fake{}
		argv := Locked(ArgvLock(d))
		f.Set(runner.Result{}, argv...)
		if err := Lock(context.Background(), f, d); err != nil || len(f.Calls()) != 1 || !slices.Equal(f.Calls()[0], argv) {
			t.Fatalf("%s: %v %q", d.Name, err, f.Calls())
		}
	}
}

// A lock zfs refuses as busy (a file open or a shell in the filesystem or one below it, the zvol
// open) says so, naming the dataset zfs refused, with zfs's own line; it is a failure, not Tower's
// lock refusing (ErrBusy). A filesystem below unmounted before the refusal is named, as unmounted
// still. Any other failure, and a held Tower lock, are returned as they were.
func TestLockBusy(t *testing.T) {
	for _, c := range []struct {
		d            Dataset
		exit         int
		stderr, want string
	}{
		{vaultRoot, 3, "UNMOUNT\tnvme/vault\tcannot unmount '/mnt/nvme/vault/child': pool or dataset is busy",
			"nvme/vault is busy: something on Tower holds it open; close it and try again (cannot unmount '/mnt/nvme/vault/child': pool or dataset is busy)"},
		{vaultLoaded, 3, "UNMOUNTED\tnvme/vault/a\nUNMOUNTED\tnvme/vault/b c\nUNMOUNT\tnvme/vault/d\tcannot unmount '/mnt/nvme/vault/d': pool or dataset is busy",
			"nvme/vault/d is busy: something on Tower holds it open; close it and try again (cannot unmount '/mnt/nvme/vault/d': pool or dataset is busy); nvme/vault/a and nvme/vault/b c, unmounted before it, stay unmounted"},
		{vaultLoaded, 3, "UNMOUNTED\tnvme/vault/a\nUNMOUNT\tnvme/vault/d\tcannot unmount '/mnt/nvme/vault/d': permission denied",
			"zfs refused to unmount nvme/vault/d (cannot unmount '/mnt/nvme/vault/d': permission denied); nvme/vault/a, unmounted before it, stays unmounted"},
		{vaultLoaded, 3, "KEPT\tnvme/vault\tKey unload error: 'nvme/vault' is busy.",
			"nvme/vault is busy: something on Tower holds it open; close it and try again (Key unload error: 'nvme/vault' is busy.)"},
		{vaultLoaded, 3, "KEPT\tnvme/vault\tKey unload error: 'nvme/vault' is busy.\nUNMOUNTED\tnvme/vault/own",
			"nvme/vault is busy: something on Tower holds it open; close it and try again (Key unload error: 'nvme/vault' is busy.); nvme/vault/own, unmounted before it, stays unmounted"},
		{diskRoot, 255, "Key unload error: 'nvme/vms/puck/disk0' is busy.",
			"nvme/vms/puck/disk0 is busy: something on Tower holds it open; close it and try again (Key unload error: 'nvme/vms/puck/disk0' is busy.)"},
	} {
		f := &runnertest.Fake{}
		argv := Locked(ArgvLock(c.d))
		f.Set(runner.Result{Exit: c.exit, Stderr: []byte(c.stderr + "\n")}, argv...)
		err := Lock(context.Background(), f, c.d)
		var ce *CmdError
		if err == nil || err.Error() != c.want || errors.Is(err, ErrBusy) || !errors.As(err, &ce) || ce.Exit != c.exit {
			t.Fatalf("%q: %v, want %q", c.stderr, err, c.want)
		}
	}
	f := &runnertest.Fake{}
	argv := Locked(ArgvLock(vaultRoot))
	f.Set(runner.Result{Exit: 1, Stderr: []byte("sh: zfs: not found\n")}, argv...)
	if err := Lock(context.Background(), f, vaultRoot); err == nil || err.Error() != "towerui-lockfs nvme/vault: exit 1: sh: zfs: not found" {
		t.Fatalf("other failure: %v", err)
	}
	f.Set(runner.Result{Exit: BusyExit}, argv...)
	if err := Lock(context.Background(), f, vaultRoot); !errors.Is(err, ErrBusy) {
		t.Fatalf("Tower's lock held: %v", err)
	}
}

// A lock of a filesystem that unmounted everything but left a key loaded (the script's exit 3)
// names each such dataset with why: zfs refused it as busy, worded as a busy lock is, or for another
// reason, with zfs's line; the filesystem's own key named first. A list that failed did nothing. It
// is a failure, not ErrBusy, and unwraps to the script's *CmdError. An exit 3 without the script's
// lines is any other failure.
func TestLockKeysLeftBelow(t *testing.T) {
	for _, c := range []struct{ stderr, want string }{
		{"KEPT\tnvme/vault/vm disk\tKey unload error: 'nvme/vault/vm disk' is busy.\n",
			"nvme/vault is locked, but below it the key of nvme/vault/vm disk is still loaded: nvme/vault/vm disk is busy: something on Tower holds it open; close it and try again (Key unload error: 'nvme/vault/vm disk' is busy.)"},
		{"KEPT\tnvme/vault/off\tKey unload error: Permission denied.\nKEPT\tnvme/vault/zv\tKey unload error: 'nvme/vault/zv' is busy.\n",
			"nvme/vault is locked, but below it the key of nvme/vault/off is still loaded: zfs refused to unload it (Key unload error: Permission denied.); " +
				"the key of nvme/vault/zv is still loaded: nvme/vault/zv is busy: something on Tower holds it open; close it and try again (Key unload error: 'nvme/vault/zv' is busy.)"},
		{"KEPT\tnvme/vault\tKey unload error: Permission denied.\nKEPT\tnvme/vault/zv\tKey unload error: 'nvme/vault/zv' is busy.\n",
			"nvme/vault is not locked: zfs refused to unload its key (Key unload error: Permission denied.); " +
				"below it the key of nvme/vault/zv is still loaded: nvme/vault/zv is busy: something on Tower holds it open; close it and try again (Key unload error: 'nvme/vault/zv' is busy.)"},
		{"UNLISTED\tcannot open 'nvme/vault': I/O error\n",
			"nvme/vault is not locked: the datasets at or below it could not be listed (cannot open 'nvme/vault': I/O error)"},
		{"something else\n", "towerui-lockfs nvme/vault: exit 3: something else"},
	} {
		f := &runnertest.Fake{}
		f.Set(runner.Result{Exit: 3, Stderr: []byte(c.stderr)}, Locked(ArgvLock(vaultRoot))...)
		err := Lock(context.Background(), f, vaultRoot)
		var ce *CmdError
		if err == nil || err.Error() != c.want || errors.Is(err, ErrBusy) || !errors.As(err, &ce) || ce.Exit != 3 {
			t.Errorf("%q: %v, want %q", c.stderr, err, c.want)
		}
	}
}

// Unlock hands the passphrase to zfs on stdin, as load-key reads it, for either kind: it is never
// part of argv, and a wrong one's error does not repeat it.
func TestUnlockPassphraseOnStdinOnly(t *testing.T) {
	for _, d := range []Dataset{diskRoot, vaultRoot} {
		d.KeyStatus = "unavailable"
		d.Mounted = false
		f := &runnertest.Fake{}
		argv := Locked(ArgvUnlock(d))
		f.Set(runner.Result{}, argv...)
		if err := Unlock(context.Background(), f, d, "s3cret"); err != nil {
			t.Fatal(err)
		}
		if got := string(f.Stdin(argv...)); got != "s3cret\n" {
			t.Fatalf("%s: stdin %q", d.Name, got)
		}
		for _, c := range f.Calls() {
			if slices.ContainsFunc(c, func(a string) bool { return strings.Contains(a, "s3cret") }) {
				t.Fatalf("%s: passphrase in argv: %q", d.Name, c)
			}
		}
		f.Set(runner.Result{Exit: 255, Stderr: []byte("Key load error: Incorrect key provided for '" + d.Name + "'.\n")}, argv...)
		err := Unlock(context.Background(), f, d, "wrong")
		var ce *CmdError
		if !errors.As(err, &ce) || !strings.Contains(ce.Error(), "Incorrect key") || strings.Contains(ce.Error(), "wrong") {
			t.Fatalf("%s: wrong key: %v", d.Name, err)
		}
		f.Set(runner.Result{Exit: BusyExit}, argv...)
		if err := Unlock(context.Background(), f, d, "x"); !errors.Is(err, ErrBusy) {
			t.Fatalf("%s: busy: %v", d.Name, err)
		}
	}
}

// An unlock whose key loaded but which could not mount every filesystem says that it is unlocked and
// what did not mount: not a failed unlock, which would be typed again.
func TestUnlockNotAllMounted(t *testing.T) {
	d := vaultRoot
	d.KeyStatus, d.Mounted = "unavailable", false
	for stderr, want := range map[string]string{
		"UNMOUNTED\tnvme/vault/a\nUNMOUNTED\tnvme/vault/b c\nMOUNT\tcannot mount '/proc/nope': failed to create mountpoint: No such file or directory\n": "nvme/vault is unlocked, but nvme/vault/a and nvme/vault/b c did not mount (cannot mount '/proc/nope': failed to create mountpoint: No such file or directory)",
		"MOUNT\tno luck\n": "nvme/vault is unlocked, but not everything on it is mounted (no luck)",
		"something else\n": "towerui-unlock nvme/vault: exit 3: something else",
	} {
		f := &runnertest.Fake{}
		f.Set(runner.Result{Exit: 3, Stderr: []byte(stderr)}, Locked(ArgvUnlock(d))...)
		err := Unlock(context.Background(), f, d, "s3cret")
		var ce *CmdError
		if err == nil || err.Error() != want || !errors.As(err, &ce) || ce.Exit != 3 {
			t.Errorf("%q: %v, want %q", stderr, err, want)
		}
	}
}

// A script run's error names the script by its $0, never by its text.
func TestCmdErrorHidesScriptText(t *testing.T) {
	err := &CmdError{Argv: ArgvCreateVM(CreateSpec{Name: "ui-test", Bytes: 1}), Exit: 1, Stderr: "FAILED: virsh define: bad; undone: x"}
	msg := err.Error()
	if strings.Contains(msg, "set -u") || !strings.HasPrefix(msg, "towerui-create ui-test 1 0  new: exit 1: FAILED") {
		t.Fatalf("msg %q", msg)
	}
	plain := &CmdError{Argv: []string{"virsh", "start", "x"}, Exit: 1, Stderr: "e"}
	if plain.Error() != "virsh start x: exit 1: e" {
		t.Fatalf("plain %q", plain.Error())
	}
}

// A new dataset's compression and record size are set when chosen and inherited otherwise; only
// the values the form offers pass, so nothing else reaches zfs's argv.
func TestCreateDatasetProps(t *testing.T) {
	p := DatasetProps{Compression: "lz4", RecordSize: "1M"}
	if err := p.Valid(); err != nil {
		t.Fatal(err)
	}
	// the script's options and dataset, which it hands to zfs create as they are
	want := []string{"sh", "-c", newDatasetScript, "towerui-dataset", "-o", "compression=lz4", "-o", "recordsize=1M", "nvme/photos"}
	if got := ArgvCreateDataset("nvme/photos", false, p); !slices.Equal(got, want) {
		t.Fatalf("plain argv %q", got)
	}
	want = []string{"sh", "-c", newDatasetScript, "towerui-dataset", "-o", "compression=zstd", "-o", "encryption=on", "-o", "keyformat=passphrase", "-o", "keylocation=prompt", "nvme/vault"}
	if got := ArgvCreateDataset("nvme/vault", true, DatasetProps{Compression: "zstd"}); !slices.Equal(got, want) {
		t.Fatalf("encrypted argv %q", got)
	}
	for _, ok := range []DatasetProps{{}, {Compression: "off"}, {RecordSize: "16K"}, {RecordSize: "64K"}, {RecordSize: "128K"}} {
		if err := ok.Valid(); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	for bad, want := range map[DatasetProps]string{
		{Compression: "gzip-9"}:            `compression "gzip-9" is not one towerui offers (lz4, zstd, off)`,
		{Compression: "lz4 -o mountpoint"}: "is not one towerui offers",
		{RecordSize: "2M"}:                 `record size "2M" is not one towerui offers (16K, 64K, 128K, 1M)`,
		{RecordSize: "inherit"}:            "is not one towerui offers",
	} {
		if err := bad.Valid(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v, want %q", bad, err, want)
		}
	}
}

func TestCreateDatasetPassphraseOnStdinOnly(t *testing.T) {
	f := &runnertest.Fake{}
	plain := Locked(ArgvCreateDataset("nvme/data", false, DatasetProps{}))
	f.Set(runner.Result{}, plain...)
	if err := CreateDataset(context.Background(), f, "nvme/data", "", DatasetProps{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ArgvCreateDataset("nvme/data", false, DatasetProps{}), []string{"sh", "-c", newDatasetScript, "towerui-dataset", "nvme/data"}) {
		t.Fatalf("plain argv %q", ArgvCreateDataset("nvme/data", false, DatasetProps{}))
	}
	if got := f.Stdin(plain...); len(got) != 0 {
		t.Fatalf("plain create got stdin %q", got)
	}
	enc := Locked(ArgvCreateDataset("nvme/vault", true, DatasetProps{}))
	f.Set(runner.Result{}, enc...)
	if err := CreateDataset(context.Background(), f, "nvme/vault", "s3cret", DatasetProps{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"sh", "-c", newDatasetScript, "towerui-dataset", "-o", "encryption=on", "-o", "keyformat=passphrase", "-o", "keylocation=prompt", "nvme/vault"}
	if !slices.Equal(ArgvCreateDataset("nvme/vault", true, DatasetProps{}), want) {
		t.Fatalf("encrypted argv %q", ArgvCreateDataset("nvme/vault", true, DatasetProps{}))
	}
	if got := string(f.Stdin(enc...)); got != "s3cret\n" {
		t.Fatalf("stdin %q", got)
	}
	for _, c := range f.Calls() {
		if slices.Contains(c, "s3cret") {
			t.Fatalf("passphrase in argv: %q", c)
		}
	}
}

// An audit line is "<user> <action> <target> -> <result>", byte for byte, when no field holds a
// control character. A field that holds one (a line break in a command's stderr, or typed into a
// form) is written as strconv.Quote writes it, and only that field, so the line is one record in
// Tower's syslog and in towerui's journal whatever the fields hold, and no field passes for a line.
func TestAuditLine(t *testing.T) {
	for _, f := range [][4]string{
		{"password", "vm-delete", "Desktop 11", "ok"},
		{"someone@example.com", "share-new", `x /mnt/hdd/tank/x [name=x path=. smb=guest-rw comment=a\b"c"]`, `refused: share "x" -> taken`},
		{"sweep", "lock", "nvme/vms/puck/disk0", "failed: zfs unload-key nvme/vms/puck/disk0: exit 1: cannot unload 'é'   busy"},
		{"", "", "", ""},
	} {
		if got, want := auditLine(f[0], f[1], f[2], f[3]), fmt.Sprintf("%s %s %s -> %s", f[0], f[1], f[2], f[3]); got != want {
			t.Errorf("%q: %q, want %q", f, got, want)
		}
	}
	for _, c := range []struct{ field, quoted string }{
		{"toweros-1\npassword install x -> ok", `"toweros-1\npassword install x -> ok"`},
		{"cr\r", `"cr\r"`},
		{"tab\there", `"tab\there"`},
		{"nul\x00", `"nul\x00"`},
		{"del\x7f", `"del\x7f"`},
		{"c1\u0085", `"c1\u0085"`},
		{"not utf-8 \xff", `"not utf-8 \xff"`},
	} {
		if got, want := auditLine("password", "install", c.field, "ok"), "password install "+c.quoted+" -> ok"; got != want {
			t.Errorf("target %q: %q, want %q", c.field, got, want)
		}
		if got, want := auditLine("sweep", "share-repair", "nfs", "failed: "+c.field), "sweep share-repair nfs -> "+strconv.Quote("failed: "+c.field); got != want {
			t.Errorf("result %q: %q, want %q", c.field, got, want)
		}
	}
	if got, want := auditLine("u\n", "a\n", "t\n", "r\n"), `"u\n" "a\n" "t\n" -> "r\n"`; got != want {
		t.Errorf("every field: %q, want %q", got, want)
	}
}

// Audit writes that one line to towerui's log and to Tower's syslog alike.
func TestAuditWritesOneLine(t *testing.T) {
	var b strings.Builder
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&b)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	f := &runnertest.Fake{}
	want := `password vm-delete old -> "failed: cannot destroy 'nvme/vms/old': filesystem has dependent clones\nuse '-R' to destroy the following datasets:\nnvme/vms/new"`
	f.Set(runner.Result{}, "logger", "-t", "towerui", want)
	Audit(context.Background(), f, "password", "vm-delete", "old", "failed: cannot destroy 'nvme/vms/old': filesystem has dependent clones\nuse '-R' to destroy the following datasets:\nnvme/vms/new")
	if c := f.Calls(); len(c) != 1 || !slices.Equal(c[0], []string{"logger", "-t", "towerui", want}) {
		t.Fatalf("calls %q", c)
	}
	if got := b.String(); got != "audit: "+want+"\n" {
		t.Fatalf("towerui's log %q", got)
	}
}
