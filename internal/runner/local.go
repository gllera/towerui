package runner

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"time"
)

// Local runs commands on this machine (towerui started on Tower itself).
type Local struct {
	// WaitDelay bounds how long a run whose command has exited or been killed waits for
	// grandchildren still holding its pipes; zero means 2 s.
	WaitDelay time.Duration
}

func (l Local) Run(ctx context.Context, argv []string, stdin []byte) (Result, error) {
	if len(argv) == 0 {
		return Result{}, errors.New("runner: empty argv")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = 2 * time.Second // grandchildren holding the pipes must not block Wait forever
	if l.WaitDelay > 0 {
		cmd.WaitDelay = l.WaitDelay
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	err := cmd.Run()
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
