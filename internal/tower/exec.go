package tower

import (
	"context"
	"fmt"
	"strings"

	"github.com/gllera/towerui/internal/runner"
)

// CmdError is a command that ran on Tower and exited non-zero.
type CmdError struct {
	Argv   []string
	Exit   int
	Stderr string
}

func (e *CmdError) Error() string {
	msg := e.Stderr
	if msg == "" {
		msg = "no output"
	}
	return fmt.Sprintf("%s: exit %d: %s", shown(e.Argv), e.Exit, msg)
}

// shown is argv as an error names it: a script by its $0 and parameters, never by its text.
func shown(argv []string) string {
	if len(argv) > 3 && argv[0] == "sh" && argv[1] == "-c" {
		argv = argv[3:]
	}
	return strings.Join(argv, " ")
}

// read is output for a command that only reads Tower, marked as a read (runner.WithRead): one
// still running when ctx ends is killed on Tower rather than left holding an sshd session there.
func read(ctx context.Context, r runner.Runner, argv ...string) ([]byte, error) {
	return output(runner.WithRead(ctx), r, argv...)
}

// output runs argv and returns stdout; a non-zero exit becomes a *CmdError,
// a transport failure is returned as is (it wraps runner.ErrTransport).
func output(ctx context.Context, r runner.Runner, argv ...string) ([]byte, error) {
	res, err := r.Run(ctx, argv, nil)
	if err != nil {
		return nil, err
	}
	if res.Exit != 0 {
		return nil, cmdError(argv, res)
	}
	return res.Stdout, nil
}

// cmdError is the *CmdError of argv's run res, which exited non-zero.
func cmdError(argv []string, res runner.Result) *CmdError {
	return &CmdError{Argv: argv, Exit: res.Exit, Stderr: strings.TrimSpace(string(res.Stderr))}
}
