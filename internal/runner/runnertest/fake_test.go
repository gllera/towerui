package runnertest

import (
	"context"
	"errors"
	"testing"

	"github.com/gllera/towerui/internal/runner"
)

func TestFake(t *testing.T) {
	t.Parallel()
	f := &Fake{}
	f.Set(runner.Result{Stdout: []byte("ok")}, "virsh", "list")
	f.SetErr(runner.ErrTransport, "zpool", "list")
	if r, _ := f.Run(context.Background(), []string{"virsh", "list"}, nil); string(r.Stdout) != "ok" {
		t.Fatalf("canned response: %+v", r)
	}
	if _, err := f.Run(context.Background(), []string{"zpool", "list"}, nil); !errors.Is(err, runner.ErrTransport) {
		t.Fatalf("canned error: %v", err)
	}
	if r, _ := f.Run(context.Background(), []string{"nope"}, nil); r.Exit != 127 {
		t.Fatalf("unknown argv: %+v", r)
	}
	f.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		return runner.Result{Stdout: []byte("func")}, argv[0] == "virsh", nil
	}
	if r, _ := f.Run(context.Background(), []string{"virsh", "list"}, nil); string(r.Stdout) != "func" {
		t.Fatalf("Func first: %+v", r)
	}
	if len(f.Calls()) != 4 || f.Calls()[0][0] != "virsh" {
		t.Fatalf("calls: %q", f.Calls())
	}
}
