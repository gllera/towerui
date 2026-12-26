package web

import (
	"context"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// Each read asks Tower for what its page or sweep uses, counted on the towertest scene (4 VMs, two
// folder shares): the idle sweep reads the datasets, the mounts and the shares, and adds the VMs
// (virsh list and 2 per VM) only while some encryption root's key is loaded; the overview reads the
// host, the pools, the datasets, the mounts, the VMs and the boot stick; the Shares tab the shares, with the
// datasets and the mounts their folders need; Updates the host line, the listing and the boot stick; New VM the ISO directory
// alone; Storage everything.
func TestReadsPerPageAndSweep(t *testing.T) {
	all := towertest.NewFake()
	if _, err := tower.Gather(context.Background(), all); err != nil {
		t.Fatal(err)
	}
	get := func(path string) func(*testServer) {
		return func(ts *testServer) { ts.do("GET", path, nil, true) }
	}
	sweep := func(ts *testServer) { ts.opt.ShareRepair = true; ts.Sweep(context.Background()) }
	for _, c := range []struct {
		name string
		key  bool // puck's disk key is loaded
		run  func(*testServer)
		want int
	}{
		{"idle sweep", false, sweep, 5},
		{"sweep, a key loaded", true, sweep, 5 + 1 + 2*4},
		{"overview", false, get("/"), 15},
		{"shares", false, get("/shares"), 5},
		{"storage", false, get("/storage"), len(all.Calls())},
		{"updates", false, get("/updates"), 3},
		{"new VM", false, get("/vm/new"), 1},
	} {
		ts := newTestServer(t)
		if c.key {
			setKey(ts, "available")
		}
		before := len(ts.fake.Calls())
		c.run(ts)
		if got := ts.fake.Calls()[before:]; len(got) != c.want {
			t.Errorf("%s: %d commands, want %d: %q", c.name, len(got), c.want, shownCalls(got))
		}
	}
}

// shownCalls is calls as a failure names them: a script by its $0 and parameters.
func shownCalls(calls [][]string) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = strings.Join(unscripted(c), " ")
	}
	return out
}

// Updates and New VM read Tower outside a state gather, and keep the down banner as one does: it
// shows while Tower cannot be reached and clears once it answers.
func TestPageReadsKeepTheDownBanner(t *testing.T) {
	for _, path := range []string{"/updates", "/vm/new"} {
		ts := newTestServer(t)
		ts.fake.Func = func(context.Context, []string) (runner.Result, bool, error) {
			return runner.Result{}, true, runner.ErrTransport
		}
		if w := ts.do("GET", path, nil, true); w.Code != 200 || !strings.Contains(w.Body.String(), "Tower unreachable since") {
			t.Errorf("%s: code %d, no down banner", path, w.Code)
		}
		ts.fake.Func = nil
		if w := ts.do("GET", path, nil, true); strings.Contains(w.Body.String(), "unreachable") {
			t.Errorf("%s: the banner stays once Tower answers", path)
		}
	}
}
