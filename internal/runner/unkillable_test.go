package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary is also a command that SIGKILL does not end, as far as its parent can see, until
// $TOWERUI_UNKILLABLE/release exists: what a command in uninterruptible sleep on a suspended pool is to
// Local. It has itself traced by a process of its own, and the kernel hides a dead tracee from its
// parent's wait until the tracer lets go.
func TestMain(m *testing.M) {
	if dir := os.Getenv("TOWERUI_UNKILLABLE"); dir != "" {
		if err := unkillable(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func unkillable(dir string) error {
	if pid := os.Getenv("TOWERUI_TRACE"); pid != "" {
		return trace(dir, pid)
	}
	f, err := os.OpenFile(filepath.Join(dir, "started"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	fmt.Fprintln(f, os.Getpid())
	f.Close()
	const prSetPtracer, anyProcess = 0x59616d61, ^uintptr(0)
	_, _, _ = syscall.Syscall(syscall.SYS_PRCTL, prSetPtracer, anyProcess, 0) // refused without Yama, which alone asks for it
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	tracer := exec.Command(exe)
	tracer.Env = append(os.Environ(), "TOWERUI_TRACE="+strconv.Itoa(os.Getpid()))
	tracer.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // out of the group that is killed
	if err := tracer.Start(); err != nil {
		return err
	}
	return tracer.Wait() // SIGKILL comes first
}

func trace(dir, pid string) error {
	n, err := strconv.Atoi(pid)
	if err != nil {
		return err
	}
	runtime.LockOSThread() // the tracer is a thread
	const ptraceSeize = 0x4206
	if _, _, errno := syscall.Syscall6(syscall.SYS_PTRACE, ptraceSeize, uintptr(n), 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("ptrace: %w", errno)
	}
	if err := os.WriteFile(filepath.Join(dir, "begun"), nil, 0o600); err != nil {
		return err
	}
	for exists(dir) && !exists(filepath.Join(dir, "release")) { // the test's directory goes with it
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}

// A read that SIGKILL does not end (uninterruptible sleep, on a suspended pool) is given up on at its
// deadline like any other. While it lasts the same read waits for it instead of starting another, so a
// page that refreshes itself leaves no more of them each time; once it has ended the read runs again.
func TestLocalGivesUpOnAReadThatCannotBeKilled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	release := func() { os.WriteFile(filepath.Join(dir, "release"), nil, 0o600) }
	t.Cleanup(release)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := `TOWERUI_UNKILLABLE="$1" exec ` + Quote(exe)
	started := func() int {
		b, _ := os.ReadFile(filepath.Join(dir, "started"))
		return strings.Count(string(b), "\n")
	}
	read := WithRead(context.Background())
	if _, err := localGivenUp(t, read, dir, script); !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
	for range 3 {
		ctx, cancel := context.WithTimeout(read, 100*time.Millisecond)
		_, err := Local{}.Run(ctx, []string{"sh", "-c", script, "sh", dir}, nil)
		cancel()
		if !errors.Is(err, ErrTransport) {
			t.Fatalf("got %v, want ErrTransport", err)
		}
	}
	if n := started(); n != 1 {
		t.Fatalf("%d of the same read were started while the first had not ended, want 1", n)
	}
	ctx, cancel := context.WithTimeout(read, 10*time.Second) // another read is not held up
	defer cancel()
	if res, err := (Local{}).Run(ctx, []string{"echo", "up"}, nil); err != nil || string(res.Stdout) != "up\n" {
		t.Fatalf("another read: %+v, %v", res, err)
	}
	pid, err := os.ReadFile(filepath.Join(dir, "started"))
	if err != nil {
		t.Fatal(err)
	}
	release()
	within(t, 10*time.Second, "the first to end", func() bool { return !exists(filepath.Join("/proc", strings.TrimSpace(string(pid)))) })
	for _, f := range []string{"release", "begun"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := localGivenUp(t, read, dir, script); !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
	if n := started(); n != 2 {
		t.Fatalf("the read was started %d times, want 2: again once the first had ended", n)
	}
}
