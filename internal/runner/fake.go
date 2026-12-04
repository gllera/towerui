package runner

import (
	"context"
	"strings"
	"sync"
)

// Fake is a Runner for tests: it answers from canned responses and records every argv.
type Fake struct {
	// Func, when set, is asked first, with the Run's ctx; handled == false falls through to the
	// canned responses.
	Func func(ctx context.Context, argv []string) (res Result, handled bool, err error)

	mu        sync.Mutex
	responses map[string]Result
	errs      map[string]error
	calls     [][]string
	stdins    [][]byte // parallel to calls
}

// Key is how Fake indexes an argv.
func Key(argv ...string) string { return strings.Join(argv, "\x1f") }

func (f *Fake) Set(res Result, argv ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.responses == nil {
		f.responses = map[string]Result{}
	}
	f.responses[Key(argv...)] = res
}

func (f *Fake) SetErr(err error, argv ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errs == nil {
		f.errs = map[string]error{}
	}
	f.errs[Key(argv...)] = err
}

func (f *Fake) Run(ctx context.Context, argv []string, stdin []byte) (Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), argv...))
	f.stdins = append(f.stdins, append([]byte(nil), stdin...))
	fn := f.Func
	res, hasRes := f.responses[Key(argv...)]
	err, hasErr := f.errs[Key(argv...)]
	f.mu.Unlock()
	if fn != nil {
		if r, handled, e := fn(ctx, argv); handled {
			return r, e
		}
	}
	if hasErr {
		return Result{}, err
	}
	if hasRes {
		return res, nil
	}
	return Result{Exit: 127, Stderr: []byte("fake: no response for " + Join(argv))}, nil
}

// Stdin returns what the last run of argv was given on stdin (nil when it never ran).
func (f *Fake) Stdin(argv ...string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if Key(f.calls[i]...) == Key(argv...) {
			return f.stdins[i]
		}
	}
	return nil
}

// Calls returns a copy of every argv run so far, in order.
func (f *Fake) Calls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.calls...)
}
