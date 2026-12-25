package web

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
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

// With libvirt or zfs not answering, no VM or dataset can be named: an action on one says that the
// list could not be read, in its message and in its audit line, not that there is none by that name.
func TestActionsSayTheListCouldNotBeRead(t *testing.T) {
	for _, c := range []struct {
		argv   []string // the read that fails
		says   string
		path   string
		form   url.Values
		action string // in the audit line
	}{
		{tower.ArgvVirshList, "Tower's vms could not be read completely", "/vm/puck.v2/shutdown", nil, "shutdown puck.v2"},
		{tower.ArgvVirshList, "Tower's vms could not be read completely", "/vm/puck.v2/forceoff", url.Values{"confirm": {"puck.v2"}}, "forceoff puck.v2"},
		{tower.ArgvVirshList, "Tower's vms could not be read completely", "/vm/puck.v2/delete", url.Values{"confirm": {"puck.v2"}}, "vm-delete puck.v2"},
		{tower.ArgvZfsList, "Tower's datasets could not be read completely", "/snapshot/create", url.Values{"dataset": {"nvme/vms/puck.v2"}}, "snapshot nvme/vms/puck.v2"},
	} {
		t.Run(c.path, func(t *testing.T) {
			ts := newTestServer(t)
			ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("no answer")}, c.argv...)
			w := ts.do("POST", c.path, c.form, true)
			if !strings.Contains(errOf(t, w), c.says) || !strings.Contains(errOf(t, w), "no answer") || ranUnderLock(ts) {
				t.Errorf("err %q; ran under the lock: %v", errOf(t, w), ranUnderLock(ts))
			}
			if !slices.ContainsFunc(ts.fake.Calls(), func(a []string) bool {
				return a[0] == "logger" && strings.Contains(a[3], c.action) && strings.Contains(a[3], "refused: "+c.says)
			}) {
				t.Errorf("no audit line with %q for %s", c.says, c.action)
			}
		})
	}
}

// The XML and Copy pages of a VM say that too, rather than 404 as for a name that is no VM's, and
// the editor does not offer Save.
func TestVMPagesSayTheListCouldNotBeRead(t *testing.T) {
	for _, page := range []string{"xml", "copy"} {
		t.Run(page, func(t *testing.T) {
			ts := newTestServer(t)
			setWinXML(ts, t)
			setISOs(ts)
			ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("no answer")}, tower.ArgvVirshList...)
			w := ts.do("GET", "/vm/Desktop%2011/"+page, nil, true)
			if w.Code != 200 || !strings.Contains(errShown(t, w), "Tower's vms could not be read completely") || strings.Contains(w.Body.String(), ">Save<") {
				t.Fatalf("code %d, err %q", w.Code, errShown(t, w))
			}
		})
	}
}
