package runner_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
)

func TestRecorderKeepsWhatCameBack(t *testing.T) {
	src := &runnertest.Fake{}
	src.Set(runner.Result{Stdout: []byte("hdd\tONLINE\n")}, "zpool", "list", "-Hp")
	src.Set(runner.Result{Stderr: []byte("no such domain\n"), Exit: 1}, "virsh", "dominfo", "gone")
	src.SetErr(runner.ErrTransport, "virsh", "list", "--all", "--name")
	rec := &runner.Recorder{R: src}
	ctx := context.Background()

	if res, err := rec.Run(ctx, []string{"zpool", "list", "-Hp"}, nil); err != nil || string(res.Stdout) != "hdd\tONLINE\n" {
		t.Fatalf("passed on: %+v %v", res, err)
	}
	if res, err := rec.Run(ctx, []string{"virsh", "dominfo", "gone"}, nil); err != nil || res.Exit != 1 {
		t.Fatalf("a failed command is passed on: %+v %v", res, err)
	}
	if _, err := rec.Run(ctx, []string{"virsh", "list", "--all", "--name"}, nil); !errors.Is(err, runner.ErrTransport) {
		t.Fatalf("a transport failure is passed on: %v", err)
	}

	got := rec.Calls()
	want := []runner.Call{
		{Argv: []string{"virsh", "dominfo", "gone"}, Exit: 1, Stderr: "no such domain\n"},
		{Argv: []string{"zpool", "list", "-Hp"}, Stdout: "hdd\tONLINE\n"},
	}
	if len(got) != len(want) {
		t.Fatalf("calls %+v, want %+v (sorted by argv, no transport failure)", got, want)
	}
	for i := range want {
		if !slices.Equal(got[i].Argv, want[i].Argv) || got[i].Exit != want[i].Exit || got[i].Stdout != want[i].Stdout || got[i].Stderr != want[i].Stderr {
			t.Fatalf("call %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestRecorderCopiesArgv(t *testing.T) {
	rec := &runner.Recorder{R: &runnertest.Fake{}}
	argv := []string{"ls", "-1", "/mnt/hdd/isos"}
	if _, err := rec.Run(context.Background(), argv, nil); err != nil {
		t.Fatal(err)
	}
	argv[2] = "/elsewhere"
	if got := rec.Calls()[0].Argv; got[2] != "/mnt/hdd/isos" {
		t.Fatalf("recorded argv follows the caller's slice: %q", got)
	}
}

// The file and the replay keep every byte: text as text, anything else (not UTF-8) as base64.
func TestCallsRoundTripThroughFileAndReplay(t *testing.T) {
	src := &runnertest.Fake{}
	xml := "<domain type='kvm'>\n  <name>Desktop 11</name>\n</domain>\n"
	latin1 := []byte("comment = caf\xe9\n")
	src.Set(runner.Result{Stdout: []byte(xml)}, "virsh", "dumpxml", "--inactive", "Desktop 11")
	src.Set(runner.Result{Stdout: latin1, Stderr: []byte("warn \xff\n"), Exit: 2}, "cat", "/etc/samba/smb.conf")
	src.Set(runner.Result{}, "true")
	rec := &runner.Recorder{R: src}
	for _, argv := range [][]string{{"virsh", "dumpxml", "--inactive", "Desktop 11"}, {"cat", "/etc/samba/smb.conf"}, {"true"}} {
		if _, err := rec.Run(context.Background(), argv, nil); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "calls.json")
	if err := runner.WriteCalls(path, rec.Calls()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "<domain type='kvm'>") {
		t.Fatalf("the XML is not kept as readable text:\n%s", b)
	}
	calls, err := runnertest.ReadCalls(path)
	if err != nil {
		t.Fatal(err)
	}
	f := runnertest.Replay(calls)
	for _, c := range []struct {
		argv []string
		want runner.Result
	}{
		{[]string{"virsh", "dumpxml", "--inactive", "Desktop 11"}, runner.Result{Stdout: []byte(xml)}},
		{[]string{"cat", "/etc/samba/smb.conf"}, runner.Result{Stdout: latin1, Stderr: []byte("warn \xff\n"), Exit: 2}},
		{[]string{"true"}, runner.Result{}},
	} {
		res, err := f.Run(context.Background(), c.argv, nil)
		if err != nil || string(res.Stdout) != string(c.want.Stdout) || string(res.Stderr) != string(c.want.Stderr) || res.Exit != c.want.Exit {
			t.Errorf("%q replayed as %+v %v, want %+v", c.argv, res, err, c.want)
		}
	}
	if res, _ := f.Run(context.Background(), []string{"zpool", "list", "-Hp"}, nil); res.Exit != 127 {
		t.Fatalf("an argv the capture does not hold: %+v", res)
	}
}
