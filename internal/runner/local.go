package runner

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// Local runs commands on this machine (towerui started on Tower itself). As over SSH, Run returns when
// its ctx ends, whatever the command does then: a read (WithRead) is killed, and any other command runs
// on, under Tower's lock, to end by itself, what it still prints read and dropped. That one outlives a
// towerui that is stopped too: supervise-daemon signals towerui alone.
type Local struct {
	// WaitDelay bounds how long a run whose command has exited or been killed waits for
	// grandchildren still holding its pipes; zero means 2 s.
	WaitDelay time.Duration
}

// leftovers are the reads Run gave up on that have not ended, by command line: killed, but in
// uninterruptible sleep, on a suspended pool say. The same read waits for them, within its own ctx,
// before it starts, so a page that refreshes itself against a stuck pool leaves no more of them than ran
// at once when the pool got stuck.
type leftovers struct {
	mu   sync.Mutex
	gone map[string]chan struct{} // closed once none of the command line is left
}

var unended = leftovers{gone: map[string]chan struct{}{}}

// add records a read given up on, which has ended once ended is closed.
func (l *leftovers) add(cmd string, ended <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	before, gone := l.gone[cmd], make(chan struct{})
	l.gone[cmd] = gone
	go func() {
		<-ended
		if before != nil {
			<-before
		}
		l.mu.Lock()
		if l.gone[cmd] == gone {
			delete(l.gone, cmd)
		}
		l.mu.Unlock()
		close(gone)
	}()
}

// wait returns once none of cmd is left, or with ctx's error when that ends first.
func (l *leftovers) wait(ctx context.Context, cmd string) error {
	for {
		l.mu.Lock()
		gone := l.gone[cmd]
		l.mu.Unlock()
		if gone == nil {
			return ctx.Err()
		}
		select {
		case <-gone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (l Local) Run(ctx context.Context, argv []string, stdin []byte) (Result, error) {
	if len(argv) == 0 {
		return Result{}, errors.New("runner: empty argv")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, transport(err)
	}
	var cmd *exec.Cmd
	kill := func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	if IsRead(ctx) {
		if err := unended.wait(ctx, Join(argv)); err != nil {
			return Result{}, transport(err)
		}
		cmd = exec.CommandContext(ctx, argv[0], argv[1:]...)
		// killed as a group: a child of a script left behind would hold the pipes, and run on
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = kill
	} else { // nothing kills it
		cmd = exec.Command(argv[0], argv[1:]...)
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
	var err error
	started, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		if err = cmd.Start(); err == nil {
			close(started)
			err = cmd.Wait()
		}
	}()
	select {
	case <-ended:
	case <-ctx.Done(): // out, errb and err are the command's until it has ended: not looked at
		if IsRead(ctx) {
			unended.add(Join(argv), ended)
			select { // killed before Run returns, not when cmd gets to it: towerui check exits at once
			case <-started:
				_ = kill()
			case <-ended:
			case <-time.After(100 * time.Millisecond): // the start itself hangs: cmd kills it once it is done
			}
		}
		return Result{}, unseen(ctx, ctx.Err())
	}
	res := Result{Stdout: out.Bytes(), Stderr: errb.Bytes()}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case IsRead(ctx) && ctx.Err() != nil: // killed; nothing kills a changing command, so its end is its own
		return res, transport(ctx.Err())
	case errors.As(err, &ee) && ee.ExitCode() >= 0:
		res.Exit = ee.ExitCode()
	case errors.Is(err, exec.ErrNotFound):
		res.Exit = 127
		res.Stderr = []byte(err.Error())
	case errors.Is(err, exec.ErrWaitDelay): // it exited 0: only a process it left behind still holds its pipes
	case cmd.Process == nil: // it did not start
		return res, transport(err)
	default: // it ran: a signal ended it, most likely
		return res, unseen(ctx, err)
	}
	return res, nil
}
