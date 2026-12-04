package towertest

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gllera/towerui/internal/runner"
)

// errorsTB keeps what is reported through Errorf instead of failing the test it wraps.
type errorsTB struct {
	testing.TB
	mu   sync.Mutex
	errs []string
}

func (e *errorsTB) Errorf(format string, args ...any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.errs = append(e.errs, fmt.Sprintf(format, args...))
}

func TestReplayRealSkipsWithoutACapture(t *testing.T) {
	var sub *testing.T
	t.Run("absent", func(t *testing.T) {
		sub = t
		ReplayReal(t, filepath.Join(t.TempDir(), "calls.json"))
		t.Fatal("ReplayReal returned without a capture")
	})
	if !sub.Skipped() {
		t.Fatal("no capture: the test must skip")
	}
}

func TestReplayRealNamesAnArgvTheCaptureLacks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.json")
	if err := runner.WriteCalls(path, []runner.Call{{Argv: []string{"zpool", "list", "-Hp"}, Stdout: "hdd\n"}}); err != nil {
		t.Fatal(err)
	}
	tb := &errorsTB{TB: t}
	f := ReplayReal(tb, path, runner.Call{Argv: []string{"tail", "-n", "200", "/var/log/messages"}, Stdout: "boot\n"})
	ctx := context.Background()
	if res, _ := f.Run(ctx, []string{"zpool", "list", "-Hp"}, nil); string(res.Stdout) != "hdd\n" {
		t.Fatalf("recorded argv: %+v", res)
	}
	if res, _ := f.Run(ctx, []string{"tail", "-n", "200", "/var/log/messages"}, nil); string(res.Stdout) != "boot\n" {
		t.Fatalf("extra argv: %+v", res)
	}
	if len(tb.errs) != 0 {
		t.Fatalf("answered argvs reported: %q", tb.errs)
	}
	if res, _ := f.Run(ctx, []string{"zfs", "list", "-Hp", "-o", "name,mounted"}, nil); res.Exit != 127 {
		t.Fatalf("missing argv answered: %+v", res)
	}
	if len(tb.errs) != 1 || !strings.Contains(tb.errs[0], "'zfs' 'list' '-Hp' '-o' 'name,mounted'") || !strings.Contains(tb.errs[0], Recapture) {
		t.Fatalf("missing argv reported as %q", tb.errs)
	}
}
