package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// powerArgv is the power script for action, marking the VMs mark to start again after the boot.
func powerArgv(t *testing.T, action string, mark ...string) []string {
	t.Helper()
	return planArgv(t, tower.PowerPlan{Action: action, Mark: mark})
}

func planArgv(t *testing.T, p tower.PowerPlan) []string {
	t.Helper()
	argv, err := tower.ArgvPower(p)
	if err != nil {
		t.Fatal(err)
	}
	return argv
}

func hostPanel(t *testing.T, ts *testServer) string {
	t.Helper()
	body := ts.do("GET", "/", nil, true).Body.String()
	if !strings.Contains(body, `<button class="ic hostbtn" popovertarget="tower-power"`) {
		t.Fatalf("no power button on the host line: %s", body)
	}
	i := strings.Index(body, `id="tower-power" popover>`)
	if i < 0 {
		t.Fatalf("no Tower panel: %s", body)
	}
	panel := body[i:]
	return panel[:strings.Index(panel, "</section>")]
}

// holds fails for each of want that panel lacks, and each of not that it has.
func holds(t *testing.T, panel string, want, not []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(panel, w) {
			t.Errorf("the panel lacks %q", w)
		}
	}
	for _, n := range not {
		if strings.Contains(panel, n) {
			t.Errorf("the panel has %q", n)
		}
	}
	if t.Failed() {
		t.Logf("%s", panel)
	}
}

// puck.v2 runs in the scene and does not start with Tower. Restart takes it with the tick that has it
// started again after the boot, which the browser asks for; Power off, after which nothing starts,
// says why it cannot run. No other box: gateway starts with Tower anyway, Desktop 11 has puck.v2's
// card and puck's disk is encrypted.
func TestHostPanelRestartsWithAVMStartedByHand(t *testing.T) {
	holds(t, hostPanel(t, newTestServer(t)), []string{
		`action="/tower/restart"`, "Type <b>tower</b> to confirm",
		"gateway goes down and comes back with Tower: no need to shut it down first.",
		`<input type="checkbox" name="start" value="puck.v2" required> <span>Shut down puck.v2 too, and start it again after the boot. If its guest has not gone off within 3 minutes, its power is cut</span>`,
		"Power off: puck.v2 is running and does not start with Tower; shut it off first",
	}, []string{`action="/tower/poweroff"`, `value="gateway"`, `value="Desktop 11"`, `value="puck"`})
}

// With no VM started by hand running, both are offered. A VM already marked shows ticked.
func TestHostPanelOffersRestartAndPowerOff(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	setDominfoOnce(ts, "Desktop 11", "shut off", "enable")
	holds(t, hostPanel(t, ts), []string{
		`action="/tower/restart"`, `action="/tower/poweroff"`,
		"gateway goes down and comes back with Tower: no need to shut it down first.",
		"Running now, and off with it: gateway.", "stays off until its power button is pressed",
		`value="puck.v2"> <span>Start puck.v2 after the boot</span>`,
		`value="Desktop 11" checked> <span>Start Desktop 11 after the boot</span>`,
	}, []string{`value="puck.v2" required`, `value="Desktop 11" required`, "does not start with Tower"})
}

// A VM that cannot be started again after the boot stops both, and the panel says why once when the
// reason is the same.
func TestHostPanelRefuses(t *testing.T) {
	const forms = `action="/tower/`
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "paused")
	panel := hostPanel(t, ts)
	holds(t, panel, []string{"puck.v2 is paused and does not start with Tower; shut it off first"}, []string{forms, "Restart: ", "Power off: "})
	if n := strings.Count(panel, "puck.v2 is paused"); n != 1 {
		t.Errorf("the reason is there %d times", n)
	}
	setDominfoOnce(ts, "puck.v2", "running", "") // a libvirt without the one-time mark
	holds(t, hostPanel(t, ts), []string{
		"Restart: puck.v2 is running and does not start with Tower; shut it off first (it cannot be started again after the boot: Tower&#39;s libvirt",
		"Power off: puck.v2 is running and does not start with Tower; shut it off first",
	}, []string{forms, `name="start"`})
}

// A VM whose CD-ROM is on Tower's root, which is new at every boot, has no box, and an old page that
// ticks it is refused: the panel says to shut it off first.
func TestRestartOfAVMThatABootWouldNotFindWhole(t *testing.T) {
	ts := newTestServer(t)
	withDevices(ts, "puck.v2", "<disk type='file' device='cdrom'><source file='/root/a.iso'/><target dev='sdb' bus='sata'/></disk>")
	w := ts.do("POST", "/tower/restart", url.Values{"confirm": {"tower"}, "start": {"puck.v2"}}, true)
	if !strings.Contains(errOf(t, w), "puck.v2's CD-ROM /root/a.iso is not on a known dataset") || ranUnderLock(ts) {
		t.Errorf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
	holds(t, hostPanel(t, ts), []string{
		"Restart: puck.v2 is running and does not start with Tower; shut it off first (it cannot be started again after the boot: puck.v2&#39;s CD-ROM /root/a.iso is not on a known dataset, so towerui cannot tell whether it is there when Tower starts its VMs)",
	}, []string{`action="/tower/restart"`, `name="start"`})
}

// The panel names every VM a power off would stop, a suspended one included.
func TestHostPanelListsASuspendedVM(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	setDominfo(ts, "gateway", "pmsuspended")
	holds(t, hostPanel(t, ts), []string{"gateway goes down and comes back with Tower", "Running now, and off with it: gateway."}, nil)
}

func TestPowerNeedsTypedName(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	w := ts.do("POST", "/tower/restart", url.Values{"confirm": {"Tower"}}, true)
	if !strings.Contains(errOf(t, w), `type "tower" to confirm`) || ran(ts, powerArgv(t, "restart")...) {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}

func TestPowerRefusedWhileAVMStartedByHandRuns(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("POST", "/tower/poweroff", url.Values{"confirm": {"tower"}}, true)
	if !strings.Contains(errOf(t, w), "puck.v2 is running and does not start with Tower") || ran(ts, powerArgv(t, "poweroff")...) {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}

// restart posts Restart, with what the next boot starts, on a Tower that takes plan.
func restart(t *testing.T, ts *testServer, plan tower.PowerPlan, start ...string) *httptest.ResponseRecorder {
	t.Helper()
	plan.Action = "restart"
	ts.fake.Set(runner.Result{}, tower.Locked(planArgv(t, plan))...)
	return ts.do("POST", "/tower/restart", url.Values{"confirm": {"tower"}, "start": start}, true)
}

func TestRestartRunsUnderLockAndAudits(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	w := restart(t, ts, tower.PowerPlan{})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Tower is restarting. Its VMs shut down first, up to 3 minutes; then it boots and starts gateway.") {
		t.Fatalf("got %d %q %s", w.Code, location(w), w.Body)
	}
	if argv := powerArgv(t, "restart"); !ran(ts, argv...) || argv[4] != "reboot" {
		t.Fatalf("calls %q", ts.fake.Calls())
	}
	if !audited(ts, "password restart tower -> ok") {
		t.Fatal("no audit line")
	}
}

// A ticked VM is shut down with Tower and marked to start once after the boot; the page that answers
// and the audit line name it.
func TestRestartStartsAVMAgain(t *testing.T) {
	ts := newTestServer(t)
	w := restart(t, ts, tower.PowerPlan{Mark: []string{"puck.v2"}}, "puck.v2", "puck.v2")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "then it boots and starts gateway and puck.v2.") {
		t.Fatalf("got %d %q %s", w.Code, location(w), w.Body)
	}
	if !ran(ts, powerArgv(t, "restart", "puck.v2")...) || !audited(ts, "password restart tower [start=puck.v2] -> ok") {
		t.Fatalf("calls %q", ts.fake.Calls())
	}
}

// What the next boot starts is what was ticked: any other VM loses the mark it had, one with no box
// (puck, whose disk is encrypted) included, and one ticked that has the mark keeps it.
func TestRestartSetsTheMarksItShows(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	setDominfoOnce(ts, "Desktop 11", "shut off", "enable")
	setDominfoOnce(ts, "puck", "shut off", "enable")
	if w := restart(t, ts, tower.PowerPlan{Unmark: []string{"Desktop 11", "puck"}}); w.Code != http.StatusOK {
		t.Errorf("not ticked: %q", errOf(t, w))
	}
	if w := restart(t, ts, tower.PowerPlan{Unmark: []string{"puck"}}, "Desktop 11"); w.Code != http.StatusOK {
		t.Errorf("ticked: %q", errOf(t, w))
	}
}

func TestRestartRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		start []string
		says  string
	}{
		// the page is old, or the browser let the form through without its box
		"puck.v2 runs, not ticked":  {nil, "puck.v2 is running and does not start with Tower; tick it to be started again after the boot"},
		"two VMs with one card":     {[]string{"puck.v2", "Desktop 11"}, "start only one of them after the boot"},
		"an encrypted disk":         {[]string{"puck.v2", "puck"}, "puck's disk is encrypted"},
		"no such VM":                {[]string{"puck.v2", "nope"}, `no VM named "nope"`},
		"a name that is not a VM's": {[]string{"puck.v2", "--all"}, `invalid VM name "--all"`},
	} {
		t.Run(name, func(t *testing.T) {
			ts := newTestServer(t)
			w := ts.do("POST", "/tower/restart", url.Values{"confirm": {"tower"}, "start": c.start}, true)
			if !strings.Contains(errOf(t, w), c.says) || ranUnderLock(ts) {
				t.Errorf("err %q, want %q; ran under the lock: %v", errOf(t, w), c.says, ranUnderLock(ts))
			}
			if !slices.ContainsFunc(ts.fake.Calls(), func(a []string) bool {
				return a[0] == "logger" && strings.Contains(a[3], "password restart tower") && strings.Contains(a[3], "-> refused: ")
			}) {
				t.Error("no audit line")
			}
		})
	}
}

// A mark that fails restarts nothing, and the message says so.
func TestRestartWhoseMarkFails(t *testing.T) {
	ts := newTestServer(t)
	argv := powerArgv(t, "restart", "puck.v2")
	ts.fake.Set(runner.Result{Exit: 77, Stderr: []byte("error: Failed to mark domain 'puck.v2' as autostarted\n")}, tower.Locked(argv)...)
	w := ts.do("POST", "/tower/restart", url.Values{"confirm": {"tower"}, "start": {"puck.v2"}}, true)
	if e := errOf(t, w); !strings.Contains(e, "not restarted, and nothing is changed: error: Failed to mark domain 'puck.v2'") {
		t.Fatalf("err %q", e)
	}
	if strings.Contains(overviewOf(t, ts), "Tower is restarting") {
		t.Error("the overview says Tower is restarting")
	}
}

// While Tower goes down after a restart, an action's refused lock prints the power script's marker:
// the refusal says Tower is restarting, not that another action is running.
func TestActionRefusedWhileTowerRestarts(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Exit: tower.BusyExit, Stderr: []byte("reboot\n")}, locked("virsh", "shutdown", "gateway", "--mode", "acpi")...)
	w := ts.do("POST", "/vm/gateway/shutdown", nil, true)
	if !strings.Contains(errOf(t, w), "Tower is restarting") || strings.Contains(errOf(t, w), "another action") {
		t.Fatalf("err %q", errOf(t, w))
	}
}

func TestPowerOffRefusedWhileTheStickIsWritten(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	ts.fake.Set(runner.Result{Exit: tower.StickBusyExit}, tower.Locked(powerArgv(t, "poweroff"))...)
	w := ts.do("POST", "/tower/poweroff", url.Values{"confirm": {"tower"}}, true)
	if !strings.Contains(errOf(t, w), "writing its boot stick or applying a live switch (tower-update, tower-config or bless)") {
		t.Fatalf("err %q", errOf(t, w))
	}
}

func TestPowerUnknownAction(t *testing.T) {
	ts := newTestServer(t)
	if w := ts.do("POST", "/tower/halt", url.Values{"confirm": {"tower"}}, true); w.Code != http.StatusNotFound {
		t.Fatalf("got %d", w.Code)
	}
}
