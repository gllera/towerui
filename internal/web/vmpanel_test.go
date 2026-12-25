package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/policy"
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// vmPanel is a VM's panel on the overview, from its popover to the end of its row.
func vmPanel(t *testing.T, ts *testServer, vm string) string {
	t.Helper()
	body := ts.do("GET", "/", nil, true).Body.String()
	i := strings.Index(body, `id="vm-`+url.PathEscape(vm)+`" popover>`)
	if i < 0 {
		t.Fatalf("no panel for %s: %s", vm, body)
	}
	panel := body[i:]
	return panel[:strings.Index(panel, "</div></li>")]
}

// setVMState gives a VM a state; "unknown" is a VM whose dominfo failed.
func setVMState(ts *testServer, vm, state string) {
	if state == "unknown" {
		ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("libvirt down")}, "virsh", "dominfo", vm)
		return
	}
	setDominfo(ts, vm, state)
}

// panelActions are the actions a VM's panel can offer: what the panel shows when it offers one
// ({vm} for the VM's escaped name), and the policy its route decides by on a fresh state (Copy and
// Edit XML lead to a page whose POST does).
var panelActions = []struct {
	name, mark string
	accepts    func(st *tower.State, vm string, protected []string) error
}{
	{"start", `action="/vm/{vm}/start"`, func(st *tower.State, vm string, _ []string) error { return policy.CanStart(st, vm) }},
	{"shutdown", `action="/vm/{vm}/shutdown"`, func(st *tower.State, vm string, _ []string) error { return policy.CanShutdown(st, vm) }},
	{"forceoff", `action="/vm/{vm}/forceoff"`, func(st *tower.State, vm string, _ []string) error { return policy.CanForceOff(st, vm) }},
	{"autostart", `action="/vm/{vm}/autostart"`, func(st *tower.State, vm string, _ []string) error {
		return policy.CanAutostart(st, vm, !st.VM(vm).Autostart)
	}},
	{"copy", `href="/vm/{vm}/copy"`, func(st *tower.State, vm string, _ []string) error { return policy.CanCopy(st, vm, "copy") }},
	{"edit", ">Edit XML<", policy.CanEdit},
	{"delete", `action="/vm/{vm}/delete"`, policy.CanDelete},
	{"unlock", `action="/dataset/unlock"`, func(st *tower.State, vm string, _ []string) error {
		locked := st.LockedDisks(st.VM(vm))
		if len(locked) == 0 {
			return errors.New("no locked disk")
		}
		for _, ds := range locked {
			if err := policy.CanUnlock(st, ds); err != nil {
				return err
			}
		}
		return nil
	}},
}

// offersMatchPolicy renders vm's panel and checks each action it offers against its route's
// policy on the state Tower shows now: offered when the policy accepts it, and only then. It
// returns the panel and the actions offered, in panelActions' order.
func offersMatchPolicy(t *testing.T, ts *testServer, vm string) (string, string) {
	t.Helper()
	panel := vmPanel(t, ts, vm)
	st, err := tower.Gather(context.Background(), ts.fake)
	if err != nil {
		t.Fatal(err)
	}
	var offered []string
	for _, a := range panelActions {
		on, err := strings.Contains(panel, strings.ReplaceAll(a.mark, "{vm}", url.PathEscape(vm))), a.accepts(st, vm, ts.opt.Protected)
		if on {
			offered = append(offered, a.name)
		}
		if on != (err == nil) {
			t.Errorf("%s: offered %v, policy says %v", a.name, on, err)
		}
	}
	return panel, strings.Join(offered, " ")
}

// Desktop 11's panel in each state offers what policy accepts in it and nothing it refuses, in a
// scene where only its state stands in the way: puck.v2 is shut off, so its devices are free and
// there is memory to start it. Shut down only while it runs; Force off, with its name typed back,
// whenever it is not shut off (an unread VM may be in use too), and Start, Copy, Edit XML and
// Delete only once it is. Autostart cannot be switched on an incomplete read: the VM's own (an
// unread VM), or the datasets', whatever the VM's autostart reads; the hint says Tower was not
// fully read.
func TestVMPanelOffersWhatPolicyAccepts(t *testing.T) {
	const vm = "Desktop 11"
	const copyOff = `<span class="words">Copy</span><span class="hint">shut it off first</span>`
	const while, until = `<span class="hint">read-only while running</span>`, `<span class="hint">read-only until shut off</span>`
	const unread = `<span class="words">Autostart</span><span class="hint">Tower not fully read; try again</span>`
	for _, c := range []struct {
		state, offers string
		want          []string
		noDatasets    bool // the datasets listing fails
	}{
		{"running", "shutdown forceoff autostart", []string{copyOff, while}, false},
		{"paused", "forceoff autostart", []string{copyOff, while}, false},
		{"in shutdown", "forceoff autostart", []string{copyOff, while}, false},
		{"pmsuspended", "forceoff autostart", []string{copyOff, until}, false},
		{"crashed", "forceoff autostart", []string{copyOff, until}, false},
		{"unknown", "forceoff", []string{copyOff, until, unread}, false},
		{"shut off", "start autostart copy edit delete", nil, false},
		{"running", "shutdown forceoff", []string{copyOff, while, unread}, true},
	} {
		name := c.state
		if c.noDatasets {
			name += ", datasets unread"
		}
		t.Run(name, func(t *testing.T) {
			ts := newTestServer(t)
			setDominfo(ts, "puck.v2", "shut off")
			setVMState(ts, vm, c.state)
			if c.noDatasets {
				ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("zfs down")}, tower.ArgvZfsList...)
			}
			panel, offers := offersMatchPolicy(t, ts, vm)
			if offers != c.offers {
				t.Errorf("offers %q, want %q", offers, c.offers)
			}
			for _, want := range c.want {
				if !strings.Contains(panel, want) {
					t.Errorf("panel lacks %q:\n%s", want, panel)
				}
			}
			if _, form, ok := strings.Cut(panel, `action="/vm/Desktop%2011/forceoff">`); ok {
				if form, _, _ = strings.Cut(form, "</form>"); !strings.Contains(form, "Type <b>Desktop 11</b> to confirm") {
					t.Errorf("Force off is not confirmed by typing the name:\n%s", form)
				}
			}
		})
	}
}

// An unread VM whose disk is locked may be in use: its panel offers Force off and, for the
// padlock on its row, the unlock, but no Start.
func TestVMPanelUnreadWithALockedDisk(t *testing.T) {
	ts := newTestServer(t)
	setVMState(ts, "puck", "unknown")
	panel, offers := offersMatchPolicy(t, ts, "puck")
	if offers != "forceoff unlock" {
		t.Errorf("offers %q, want Force off and the unlock", offers)
	}
	if !strings.Contains(panel, `name="dataset" value="nvme/vms/puck/disk0"`) {
		t.Errorf("the unlock is not for puck's disk:\n%s", panel)
	}
}

// addVM3 adds a shut-off VM named 3, a name virsh takes for the ID of a running VM, with the mark to
// start once set by hand.
func addVM3(ts *testServer) {
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.VirshListOut + "3\n")}, tower.ArgvVirshList...)
	defined(ts, "3", tower.BlankXML(tower.BlankSpec{Name: "3", MemoryGiB: 1, VCPUs: 1}))
	ts.fake.Set(runner.Result{Stdout: []byte("Name:           3\nState:          shut off\nAutostart:      disable\nAutostart Once: enable\n")}, tower.ArgvDominfo("3")...)
}

// A VM whose name virsh takes for another VM's ID gets no action, and its panel says why: here virsh
// still answers with the VM itself, since no VM runs with that ID now.
func TestVMPanelOfANameVirshTakesForAnID(t *testing.T) {
	ts := newTestServer(t)
	addVM3(ts)
	panel, offers := offersMatchPolicy(t, ts, "3")
	if offers != "" {
		t.Errorf("offers %q", offers)
	}
	if !strings.Contains(panel, `virsh takes the name &#34;3&#34; for the ID or the UUID of a VM`) || strings.Contains(panel, "Tower is on its way down") {
		t.Errorf("the panel does not say why:\n%s", panel)
	}
	if strings.Contains(panel, "try again") || strings.Contains(panel, "shut it off first") {
		t.Errorf("the panel gives a reason that is not so:\n%s", panel)
	}
}

// Nothing is sent to Tower for a VM so named: not the action, not the restart's mark, and not the
// read of its definition with its secrets, which would be another VM's.
func TestNoCommandForANameVirshTakesForAnID(t *testing.T) {
	ts := newTestServer(t)
	addVM3(ts)
	for _, action := range []string{"start", "shutdown", "forceoff", "autostart", "delete", "copy/preview", "copy", "xml"} {
		w := ts.do("POST", "/vm/3/"+action, url.Values{"confirm": {"3"}, "name": {"cp"}, "xml": {"<domain/>"}, "on": {"1"}}, true)
		if ranUnderLock(ts) {
			t.Fatalf("%s: ran on Tower", action)
		}
		if w.Code == 404 {
			t.Errorf("%s: no such route", action)
		}
	}
	if w := ts.do("GET", "/vm/3/xml", nil, true); !strings.Contains(w.Body.String(), "virsh takes the name") {
		t.Errorf("the XML page does not say why: %s", w.Body)
	}
	if runs(ts, tower.ArgvDumpXMLSecure("3")) != 0 {
		t.Error("read a definition with its secrets")
	}
	setDominfo(ts, "puck.v2", "shut off")
	if w := restart(t, ts, tower.PowerPlan{}); w.Code != 200 {
		t.Errorf("restart: %q", errOf(t, w))
	}
}
