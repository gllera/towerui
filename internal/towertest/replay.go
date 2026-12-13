package towertest

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
)

// Recapture is how calls.json is made: towerui's own read commands run against the real Tower,
// from gateway.
const Recapture = "scripts/capture-real.sh"

// ReplayReal returns a Fake that answers every argv recorded in path (a calls.json Recapture
// wrote) as Tower answered it, plus extra; the test skips when there is no capture. An argv the
// capture does not hold fails the test, named with the recapture command: a changed command needs
// a real capture, never a hand edit of the old one.
func ReplayReal(t testing.TB, path string, extra ...runner.Call) *runnertest.Fake {
	t.Helper()
	calls, err := runnertest.ReadCalls(path)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skipf("no real capture at %s: run %s from gateway", path, Recapture)
	}
	if err != nil {
		t.Fatal(err)
	}
	calls = append(calls, extra...)
	held := map[string]bool{}
	for _, c := range calls {
		held[runnertest.Key(c.Argv...)] = true
	}
	f := runnertest.Replay(calls)
	f.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		if !held[runnertest.Key(argv...)] {
			t.Errorf("the capture %s has no answer for %s: recapture with %s", path, runner.Join(argv), Recapture)
		}
		return runner.Result{}, false, nil
	}
	return f
}
