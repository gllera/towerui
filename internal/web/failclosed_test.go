package web

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
)

// ranUnderLock is true once any command has run under Tower's towerui lock.
func ranUnderLock(ts *testServer) bool {
	return slices.ContainsFunc(ts.fake.Calls(), func(c []string) bool { return len(c) > 3 && c[3] == "towerui-lock" })
}

// puck.v2 passes through the fixtures' GPU: with its dominfo failed it reads as "unknown" and not
// autostarting, yet it may autostart, so Desktop 11 (on that GPU too) is not switched on.
func TestAutostartRefusedWhileADeviceVMIsUnread(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("libvirt down")}, "virsh", "dominfo", "puck.v2")
	w := ts.do("POST", "/vm/Desktop%2011/autostart", url.Values{"on": {"1"}}, true)
	if !strings.Contains(errOf(t, w), "puck.v2 could not be read, so it may hold a device Desktop 11 passes through") || ranUnderLock(ts) {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}

// A pmsuspended guest keeps its work in memory: one that does not start with Tower blocks a restart
// as a running one does.
func TestRestartRefusedWhileAVMStartedByHandIsSuspended(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "pmsuspended")
	w := ts.do("POST", "/tower/restart", url.Values{"confirm": {"tower"}}, true)
	if !strings.Contains(errOf(t, w), "puck.v2 is pmsuspended and does not start with Tower; shut it off first") || ranUnderLock(ts) {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}
