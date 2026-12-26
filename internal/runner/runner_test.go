package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestJoinRoundTripsThroughSh(t *testing.T) {
	t.Parallel()
	args := []string{"plain", "Desktop 11", "it's", "$(touch /nonexistent)", "`id`", "a\nb", "", "*", "--", `back\slash`, `"dq"`}
	script := `for a in "$@"; do printf '%s\0' "$a"; done`
	cmdline := Join(append([]string{"sh", "-c", script, "sh"}, args...))
	res, err := Local{}.Run(context.Background(), []string{"sh", "-c", cmdline}, nil)
	if err != nil || res.Exit != 0 {
		t.Fatalf("run: %v exit %d stderr %s", err, res.Exit, res.Stderr)
	}
	got := strings.Split(strings.TrimSuffix(string(res.Stdout), "\x00"), "\x00")
	if !slices.Equal(got, args) {
		t.Fatalf("got %q, want %q", got, args)
	}
}

func TestLocalExitCode(t *testing.T) {
	t.Parallel()
	res, err := Local{}.Run(context.Background(), []string{"sh", "-c", "echo out; echo err >&2; exit 3"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Exit != 3 || string(res.Stdout) != "out\n" || string(res.Stderr) != "err\n" {
		t.Fatalf("got %+v", res)
	}
}

func TestLocalStdin(t *testing.T) {
	t.Parallel()
	res, err := Local{}.Run(context.Background(), []string{"cat"}, []byte("hello"))
	if err != nil || string(res.Stdout) != "hello" {
		t.Fatalf("got %q, %v", res.Stdout, err)
	}
}

func TestLocalNotFoundIs127(t *testing.T) {
	t.Parallel()
	res, err := Local{}.Run(context.Background(), []string{"towerui-no-such-binary"}, nil)
	if err != nil || res.Exit != 127 {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestLocalTimeoutIsTransport(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := Local{}.Run(ctx, []string{"sleep", "5"}, nil)
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
}

func TestLocalTimeoutWithOrphanHoldingPipe(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(WithRead(context.Background()), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	// sh is killed at the deadline, but its background sleep keeps stdout open.
	_, err := Local{WaitDelay: 200 * time.Millisecond}.Run(ctx, []string{"sh", "-c", "sleep 30 & sleep 30"}, nil)
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Run blocked %v on an orphan holding the pipe, with a 200ms WaitDelay", d)
	}
}

// A changing command that a signal ended did run, in part or whole: its error leaves open what it did
// (Unseen), as one whose answer the link lost. One that could not be started did nothing, and a read
// changes nothing: theirs is a plain ErrTransport.
func TestLocalSaysWhenACommandMayHaveRun(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "not-executable")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	killed, change := []string{"sh", "-c", "echo early; kill -9 $$"}, context.Background()
	for name, c := range map[string]struct {
		ctx    context.Context
		argv   []string
		unseen bool
	}{"killed": {change, killed, true}, "a read killed": {WithRead(change), killed, false}, "not started": {change, []string{file}, false}} {
		if _, err := (Local{}).Run(c.ctx, c.argv, nil); !errors.Is(err, ErrTransport) || isUnseen(err) != c.unseen || NotRun(err) == c.unseen {
			t.Errorf("%s: got %v, want an ErrTransport, Unseen: %v", name, err, c.unseen)
		}
	}
}

// A command that exited 0 did what it was asked, though a process it left behind holds its pipes.
func TestLocalSuccessWithAChildHoldingThePipes(t *testing.T) {
	t.Parallel()
	res, err := Local{WaitDelay: 100 * time.Millisecond}.Run(context.Background(), []string{"sh", "-c", "sleep 2 & echo done"}, nil)
	if err != nil || res.Exit != 0 || string(res.Stdout) != "done\n" {
		t.Fatalf("got %+v, %v, want exit 0 and its output", res, err)
	}
}

// A run whose ctx has ended before it begins starts nothing, whatever it is.
func TestLocalStartsNothingOnceItsCtxHasEnded(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, ctx := range map[string]context.Context{"changing": ctx, "read": WithRead(ctx)} {
		file := filepath.Join(t.TempDir(), "ran")
		if _, err := (Local{}).Run(ctx, []string{"touch", file}, nil); !errors.Is(err, ErrTransport) {
			t.Errorf("%s: got %v, want ErrTransport", name, err)
		}
		time.Sleep(50 * time.Millisecond) // had it started, it would not have been waited for
		if exists(file) {
			t.Errorf("%s: the command ran", name)
		}
	}
}

// localGivenUp runs script on Local, dir its $1, with a ctx, from parent, that ends once the script has
// made $1/begun: a deadline that falls while it runs. It returns what Run did.
func localGivenUp(t *testing.T, parent context.Context, dir, script string) (Result, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	type ran struct {
		res Result
		err error
	}
	c := make(chan ran, 1)
	go func() {
		res, err := Local{}.Run(ctx, []string{"sh", "-c", script, "sh", dir}, nil)
		c <- ran{res, err}
	}()
	within(t, 10*time.Second, "the script to begin", func() bool { return exists(filepath.Join(dir, "begun")) })
	cancel()
	select {
	case r := <-c:
		return r.res, r.err
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return once its ctx had ended")
		return Result{}, nil
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// A command not marked as a read runs on past its deadline, as over SSH: Run reports the deadline and
// leaves it to end by itself, with what it still prints read (more than a pipe holds, here) and its
// process reaped. The output is left out of the result, since the command is still writing it.
func TestLocalChangingCommandRunsOnPastItsDeadline(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const script = `echo $$ >"$1/pid"; : >"$1/begun"; echo early
while [ ! -e "$1/go" ]; do sleep 0.05; done
head -c 200000 /dev/zero && head -c 200000 /dev/zero >&2 && : >"$1/ended"`
	res, err := localGivenUp(t, context.Background(), dir, script)
	if !errors.Is(err, ErrStillRunning) || !errors.Is(err, ErrTransport) || len(res.Stdout)+len(res.Stderr) != 0 {
		t.Errorf("got %+v, %v, want ErrStillRunning, an ErrTransport, and no output", res, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	within(t, 10*time.Second, "the command to run to its end", func() bool { return exists(filepath.Join(dir, "ended")) })
	pid, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	within(t, 10*time.Second, "its process to be reaped", func() bool { return !exists(filepath.Join("/proc", strings.TrimSpace(string(pid)))) })
}

// A read given up on is killed with every process it started, as sshd's signal kills a session's: a
// child left behind would run on for each read of a page that refreshes itself.
func TestLocalKillsAReadWithItsChildren(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const script = `sleep 20 & echo $! >"$1/child"; : >"$1/begun"; wait`
	if _, err := localGivenUp(t, WithRead(context.Background()), dir, script); !errors.Is(err, ErrTransport) || isUnseen(err) {
		t.Fatalf("got %v, want a plain ErrTransport", err)
	}
	child, err := os.ReadFile(filepath.Join(dir, "child"))
	if err != nil {
		t.Fatal(err)
	}
	within(t, 10*time.Second, "the read's child to end", func() bool { return !running(strings.TrimSpace(string(child))) })
}

// isUnseen reports whether err leaves open what the command did.
func isUnseen(err error) bool {
	var u *Unseen
	return errors.As(err, &u)
}

// running reports whether the process pid runs: one that has ended and is not reaped yet does not.
func running(pid string) bool {
	stat, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
	return err == nil && !strings.Contains(string(stat), ") Z ")
}
