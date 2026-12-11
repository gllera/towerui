package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

func powerArgv(t *testing.T, action string) []string {
	t.Helper()
	argv, err := tower.ArgvPower(action)
	if err != nil {
		t.Fatal(err)
	}
	return argv
}

func ranPower(ts *testServer, argv []string) bool {
	return slices.ContainsFunc(ts.fake.Calls(), func(c []string) bool { return slices.Equal(c, tower.Locked(argv)) })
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

// puck.v2 runs in the scene and does not start with Tower: the panel says why it offers nothing.
func TestHostPanelRefusesWhileAVMStartedByHandRuns(t *testing.T) {
	ts := newTestServer(t)
	panel := hostPanel(t, ts)
	if !strings.Contains(panel, "puck.v2 is running and does not start with Tower; shut it off first") {
		t.Errorf("panel lacks the refusal:\n%s", panel)
	}
	for _, not := range []string{`action="/tower/restart"`, `action="/tower/poweroff"`} {
		if strings.Contains(panel, not) {
			t.Errorf("panel offers %q", not)
		}
	}
}

func TestHostPanelOffersRestartAndPowerOff(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	panel := hostPanel(t, ts)
	for _, want := range []string{
		`action="/tower/restart"`, `action="/tower/poweroff"`, "Type <b>tower</b> to confirm",
		"Running now, and back after the boot: gateway.", "Running now, and off with it: gateway.",
		"stays off until its power button is pressed",
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel lacks %q:\n%s", want, panel)
		}
	}
}

// The panel names every VM towerOS's shutdown would stop, a suspended one included: gateway,
// pmsuspended, starts with Tower and so lets the actions run. A suspended VM that does not is on
// the list too, beside the refusal it causes.
func TestHostPanelListsASuspendedVM(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	setDominfo(ts, "gateway", "pmsuspended")
	panel := hostPanel(t, ts)
	for _, want := range []string{"Running now, and back after the boot: gateway.", "Running now, and off with it: gateway."} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel lacks %q:\n%s", want, panel)
		}
	}
	v := buildPower(&tower.State{VMs: []tower.VM{{Name: "puck.v2", State: "pmsuspended"}, {Name: "small", State: "shut off"}}})
	if v.Refusal == "" || !slices.Equal(v.Running, []string{"puck.v2"}) {
		t.Errorf("power view %+v, want puck.v2 listed beside a refusal", v)
	}
}

func TestPowerNeedsTypedName(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	w := ts.do("POST", "/tower/restart", url.Values{"confirm": {"Tower"}}, true)
	if !strings.Contains(errOf(t, w), `type "tower" to confirm`) || ranPower(ts, powerArgv(t, "restart")) {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}

func TestPowerRefusedWhileAVMStartedByHandRuns(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("POST", "/tower/poweroff", url.Values{"confirm": {"tower"}}, true)
	if !strings.Contains(errOf(t, w), "puck.v2 is running and does not start with Tower") || ranPower(ts, powerArgv(t, "poweroff")) {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}

func TestRestartRunsUnderLockAndAudits(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	argv := powerArgv(t, "restart")
	ts.fake.Set(runner.Result{}, tower.Locked(argv)...)
	w := ts.do("POST", "/tower/restart", url.Values{"confirm": {"tower"}}, true)
	if w.Code != http.StatusSeeOther || errOf(t, w) != "" || !strings.Contains(location(w), "Tower+is+restarting") {
		t.Fatalf("got %d %q", w.Code, location(w))
	}
	if !ranPower(ts, argv) || argv[len(argv)-1] != "reboot" {
		t.Fatalf("calls %q", ts.fake.Calls())
	}
	if !slices.ContainsFunc(ts.fake.Calls(), func(c []string) bool {
		return c[0] == "logger" && strings.Contains(c[len(c)-1], "password restart tower -> ok")
	}) {
		t.Fatal("no audit line")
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
