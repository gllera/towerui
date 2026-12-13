package runner

import (
	"context"
	"errors"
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
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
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
