package web

import (
	"context"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// blockFirstList makes the first `virsh list` (the first fresh-state read) wait until the returned
// unblock is called; entered is closed once it is waiting. Later calls fall through to the fixtures.
func blockFirstList(t *testing.T, ts *testServer) (entered <-chan struct{}, unblock func()) {
	in, release := make(chan struct{}), make(chan struct{})
	unblock = sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	var n atomic.Int32
	ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		if slices.Equal(argv, tower.ArgvVirshList) && n.Add(1) == 1 {
			close(in)
			<-release
		}
		return runner.Result{}, false, nil
	}
	return in, unblock
}

// The reviewer's race: a rollback has started reading Desktop 11's state; a Start of Desktop 11 that
// arrives meanwhile must be refused as busy, not run between the rollback's check and its launch.
func TestStartRefusedWhileRollbackChecks(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off") // frees its devices: on its own, this Start would pass
	ds := "nvme/vms/Desktop 11"
	launch := tower.ArgvStartJob(tower.ArgvRollback("Desktop 11", ds, "cutover"))
	ts.fake.Set(runner.Result{}, launch...)
	ts.fake.Set(runner.Result{}, locked("virsh", "start", "Desktop 11")...)
	entered, unblock := blockFirstList(t, ts)

	rollback := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rollback <- ts.do("POST", "/snapshot/rollback", url.Values{"dataset": {ds}, "snap": {"cutover"}, "confirm": {"Desktop 11"}}, true)
	}()
	<-entered
	w := ts.do("POST", "/vm/Desktop%2011/start", nil, true)
	if !strings.Contains(errOf(t, w), "another action is running") || ran(ts, "virsh", "start", "Desktop 11") {
		t.Fatalf("start during the rollback's check: err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
	unblock()
	if w := <-rollback; errOf(t, w) != "" || !strings.HasPrefix(location(w), "/job") || !calledAny(ts, launch) {
		t.Fatalf("rollback: err %q location %q", errOf(t, w), location(w))
	}
}

// Two Starts that each fit in memory, but not together: exactly one may run virsh start.
func TestConcurrentStartsOnlyOneRuns(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "gateway", "shut off")
	setDominfo(ts, "puck.v2", "shut off")
	// Headroom is ~21.5 GiB: gateway needs 20.5 GiB and Desktop 11 16.5 GiB.
	vms := []string{"gateway", "Desktop 11"}
	for _, vm := range vms {
		ts.fake.Set(runner.Result{}, locked("virsh", "start", vm)...)
	}
	entered, unblock := blockFirstList(t, ts)

	results := make(chan *httptest.ResponseRecorder, 2)
	for _, vm := range vms {
		go func() { results <- ts.do("POST", "/vm/"+url.PathEscape(vm)+"/start", nil, true) }()
	}
	<-entered
	loser := <-results // the winner is parked in its fresh-state read
	unblock()
	winner := <-results
	if !strings.Contains(errOf(t, loser), "another action is running") || errOf(t, winner) != "" {
		t.Fatalf("loser err %q, winner err %q", errOf(t, loser), errOf(t, winner))
	}
	starts := 0
	for _, vm := range vms {
		if ran(ts, "virsh", "start", vm) {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("%d virsh starts ran, want 1: %q", starts, ts.fake.Calls())
	}
}
