package runner

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// Local runs commands on this machine (towerui started on Tower itself). As over SSH, a read (WithRead)
// still running when its ctx ends is killed, and any other command runs on, under Tower's lock: Run
// reports the deadline and leaves it to end by itself, what it still prints read and dropped. It
// outlives a towerui that is stopped too: supervise-daemon signals towerui alone.
type Local struct {
	// WaitDelay bounds how long a run whose command has exited or been killed waits for
	// grandchildren still holding its pipes; zero means 2 s.
	WaitDelay time.Duration
}

func (l Local) Run(ctx context.Context, argv []string, stdin []byte) (Result, error) {
	if len(argv) == 0 {
		return Result{}, errors.New("runner: empty argv")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, transport(err)
	}
	life := ctx // what kills it
	if !IsRead(ctx) {
		life = context.WithoutCancel(ctx)
	}
	cmd := exec.CommandContext(life, argv[0], argv[1:]...)
	if IsRead(ctx) { // killed as a group: a child of a script left behind would hold the pipes, and run on
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	cmd.WaitDelay = 2 * time.Second // grandchildren holding the pipes must not block Wait forever
	if l.WaitDelay > 0 {
		cmd.WaitDelay = l.WaitDelay
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		if !IsRead(ctx) { // still writing out and errb, so they are not looked at
			return Result{}, transport(ctx.Err())
		}
		err = <-done
	}
	res := Result{Stdout: out.Bytes(), Stderr: errb.Bytes()}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return res, transport(ctx.Err())
	case errors.As(err, &ee) && ee.ExitCode() >= 0:
		res.Exit = ee.ExitCode()
	case errors.Is(err, exec.ErrNotFound):
		res.Exit = 127
		res.Stderr = []byte(err.Error())
	default:
		return res, transport(err)
	}
	return res, nil
}
