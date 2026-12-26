// Package runner runs commands on Tower, over SSH or locally.
package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrTransport marks a failure to reach Tower or to run the command at all,
// as opposed to a command that ran and exited non-zero.
var ErrTransport = errors.New("transport")

// transport marks err as a failure to reach Tower or to run the command at all (ErrTransport).
func transport(err error) error { return fmt.Errorf("%w: %v", ErrTransport, err) }

// Unseen is the ErrTransport of a changing command that was sent to Tower and whose end Run did not see.
// It may run on there, or have done all it was asked, so whoever reports it must not call it a failure,
// nor say what it left.
type Unseen struct{ Why string }

func (e *Unseen) Error() string        { return e.Why + "; its result is not known" }
func (e *Unseen) Is(target error) bool { return target == ErrTransport }

// NotRun reports whether err is that of a changing command that never ran: an ErrTransport that is no
// Unseen, since the command was not sent to Tower, or did not start there.
func NotRun(err error) bool {
	var unseen *Unseen
	return errors.Is(err, ErrTransport) && !errors.As(err, &unseen)
}

// ErrStillRunning is the Unseen of a command that had not ended at its deadline: nothing kills it.
var ErrStillRunning error = &Unseen{Why: "the command was still running on Tower when towerui stopped waiting for it"}

// unseen is the error of a command that was sent to Tower and whose end Run did not see, for err: a
// read's is a plain transport failure, since it changes nothing.
func unseen(ctx context.Context, err error) error {
	switch {
	case IsRead(ctx):
		return transport(err)
	case ctx.Err() != nil:
		return ErrStillRunning
	}
	return &Unseen{Why: fmt.Sprintf("the command was sent to Tower, but its end was not seen (%v)", err)}
}

// Result is what a command left behind.
type Result struct {
	Stdout []byte
	Stderr []byte
	Exit   int
}

// Runner runs one argv. err is non-nil only for transport failures (wrapping ErrTransport), an *Unseen
// for a changing command that may have run all the same; a command that ran and failed returns
// err == nil and a non-zero Exit.
type Runner interface {
	Run(ctx context.Context, argv []string, stdin []byte) (Result, error)
}

type readKey struct{}

// WithRead marks the commands run under ctx as status reads: one still running when ctx ends is
// killed on Tower (SSH sends SIGKILL before closing its session) instead of being left to hold an
// sshd session there. Never mark a mutation, a job launch or the share script: past its deadline
// it must keep running, under the lock.
func WithRead(ctx context.Context) context.Context { return context.WithValue(ctx, readKey{}, true) }

// IsRead reports whether ctx was marked by WithRead.
func IsRead(ctx context.Context) bool {
	read, _ := ctx.Value(readKey{}).(bool)
	return read
}

// Quote returns s as one POSIX shell word.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Join quotes every argument: the command line a remote shell splits back into exactly argv.
func Join(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = Quote(a)
	}
	return strings.Join(q, " ")
}
