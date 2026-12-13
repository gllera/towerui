package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

const testISOs = "/mnt/hdd/isos"

// towerFake is towertest's Tower, which also answers the job status and the ISO listing.
func towerFake() *runnertest.Fake {
	f := towertest.NewFake()
	f.Set(runner.Result{Stdout: []byte("tower-update toweros-20261015.1\n--towerui--\nok\n--towerui--\n0\n")}, tower.ArgvJobStatus...)
	f.Set(runner.Result{Stdout: []byte("ubuntu-26.04.1-desktop-amd64.iso\n")}, tower.ArgvListISOs(testISOs)...)
	return f
}

// The capture of towertest's Tower, replayed, reads back as the same state: what the replay tests
// do with the real one.
func TestCaptureRoundTrip(t *testing.T) {
	src := towerFake()
	path := filepath.Join(t.TempDir(), "calls.json")
	var out bytes.Buffer
	if err := capture(context.Background(), src, path, tower.DefaultSharePaths, testISOs, &out); err != nil {
		t.Fatalf("capture: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "runs recorded in "+path) {
		t.Fatalf("output %q", out.String())
	}

	calls, err := runnertest.ReadCalls(path)
	if err != nil {
		t.Fatal(err)
	}
	var recorded []string
	for _, c := range calls {
		recorded = append(recorded, runnertest.Key(c.Argv...))
		if slices.Contains(c.Argv, "--security-info") {
			t.Errorf("a VNC password could be captured: %q", c.Argv)
		}
	}
	for _, argv := range src.Calls() {
		if !slices.Contains(recorded, runnertest.Key(argv...)) {
			t.Errorf("ran but not recorded: %q", argv)
		}
	}
	for _, argv := range [][]string{tower.ArgvJobStatus, tower.ArgvUpdates, tower.ArgvListISOs(testISOs), tower.ArgvDumpXML("puck"), tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile)} {
		if !slices.Contains(recorded, runnertest.Key(argv...)) {
			t.Errorf("not captured: %q", argv)
		}
	}

	ctx := context.Background()
	want, err := tower.GatherWith(ctx, towerFake(), tower.DefaultSharePaths, tower.All)
	if err != nil {
		t.Fatal(err)
	}
	replay := towertest.ReplayReal(t, path)
	got, err := tower.GatherWith(ctx, replay, tower.DefaultSharePaths, tower.All)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Errors) != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("replayed state differs:\n got %+v\nwant %+v", got, want)
	}
	if j, err := tower.JobStatus(ctx, replay); err != nil || j.Cmd != "tower-update toweros-20261015.1" || !j.Done {
		t.Fatalf("job %+v %v", j, err)
	}
	if ups, err := tower.ListUpdates(ctx, replay, got.Host.TowerOSID); err != nil || len(ups) != 3 {
		t.Fatalf("updates %+v %v", ups, err)
	}
}

// A read Tower failed is still written, since its output is what the parser has to learn, and
// the capture says which.
func TestCaptureReportsAFailedReadAndStillWrites(t *testing.T) {
	src := towerFake()
	src.Set(runner.Result{Stderr: []byte("no pools available\n"), Exit: 1}, tower.ArgvZpoolList...)
	src.Set(runner.Result{Stderr: []byte("ls: /mnt/hdd/backups/toweros: Permission denied\n"), Exit: 1}, tower.ArgvUpdates...)
	path := filepath.Join(t.TempDir(), "calls.json")
	var out bytes.Buffer
	err := capture(context.Background(), src, path, tower.DefaultSharePaths, testISOs, &out)
	if err == nil || !strings.Contains(err.Error(), "2 section(s) failed") {
		t.Fatalf("err %v", err)
	}
	for _, want := range []string{"ERROR pools: zpool list -Hp: exit 1: no pools available\n", "ERROR updates: towerui-updates /mnt/hdd/backups/toweros: exit 1: "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	calls, rerr := runnertest.ReadCalls(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if !slices.ContainsFunc(calls, func(c runner.Call) bool { return slices.Equal(c.Argv, tower.ArgvZpoolList) && c.Exit == 1 }) {
		t.Fatalf("the failed read is not in calls.json: %+v", calls)
	}
}

func TestCaptureWritesNothingWhenTowerIsUnreachable(t *testing.T) {
	src := towerFake()
	src.SetErr(fmt.Errorf("%w: dial tcp 192.0.2.2:22: connection refused", runner.ErrTransport), tower.ArgvZpoolList...)
	path := filepath.Join(t.TempDir(), "calls.json")
	err := capture(context.Background(), src, path, tower.DefaultSharePaths, testISOs, &bytes.Buffer{})
	if !errors.Is(err, runner.ErrTransport) {
		t.Fatalf("err %v", err)
	}
	if _, serr := os.Stat(path); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("calls.json written: %v", serr)
	}
}
