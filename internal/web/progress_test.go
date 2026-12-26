package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// clock lets a test move ts's time on.
func clock(ts *testServer) (pass func(time.Duration)) {
	now := ts.opt.Now()
	ts.opt.Now = func() time.Time { return now }
	return func(d time.Duration) { now = now.Add(d) }
}

// overviewOf is the overview as it is now.
func overviewOf(t *testing.T, ts *testServer) string {
	t.Helper()
	w := ts.do(http.MethodGet, "/", nil, true)
	if w.Code != http.StatusOK {
		t.Fatalf("overview: %d", w.Code)
	}
	return w.Body.String()
}

// vmRowOf is a VM's row on the overview, without its panel.
func vmRowOf(t *testing.T, body, vm string) string {
	t.Helper()
	i := strings.Index(body, `<span class="name">`+vm+"\n")
	if i < 0 {
		i = strings.Index(body, `<span class="name">`+vm+"<")
	}
	if i < 0 {
		t.Fatalf("no row for %s", vm)
	}
	row := body[strings.LastIndex(body[:i], "<li>"):]
	return row[:strings.Index(row, `id="vm-`)]
}

const acpi = "/shutdown"

// shutDown asks vm to shut down, which Tower takes.
func shutDown(t *testing.T, ts *testServer, vm string) {
	t.Helper()
	ts.fake.Set(runner.Result{}, locked(tower.ArgvShutdown(vm)...)...)
	if w := ts.do(http.MethodPost, "/vm/"+url.PathEscape(vm)+acpi, nil, true); w.Code != http.StatusSeeOther || location(w) != "/" {
		t.Fatalf("shutdown: %d to %q, want a redirect to / with no message: the row says it", w.Code, location(w))
	}
}

// libvirt says a VM is running until its guest has gone off, so the overview says for it that it
// is shutting down, and for how long, and refreshes itself until it is off.
func TestShutdownShowsProgress(t *testing.T) {
	ts := newTestServer(t)
	pass := clock(ts)
	shutDown(t, ts, "puck.v2")
	pass(20 * time.Second)
	body := overviewOf(t, ts)
	row, panel := vmRowOf(t, body, "puck.v2"), vmPanel(t, ts, "puck.v2")
	for _, want := range []string{"shutting down, 20 s", `class="led stopping`, `aria-label="shutting down"`} {
		if !strings.Contains(row, want) {
			t.Errorf("the row lacks %q:\n%s", want, row)
		}
	}
	if strings.Contains(row, "GiB") || strings.Contains(row, "vCPU") {
		t.Errorf("the row still has its figures:\n%s", row)
	}
	if !strings.Contains(panel, "Asked to shut down 20 s ago") || !strings.Contains(panel, `/forceoff"`) || strings.Contains(panel, acpi+`"`) {
		t.Errorf("the panel wants since when, Force off and no Shut down:\n%s", panel)
	}
	if s, ok := refreshes(body); s != "3" || !ok {
		t.Errorf("the page refreshes every %q s", s)
	}
	if other := vmRowOf(t, body, "gateway"); strings.Contains(other, "shutting down") {
		t.Errorf("gateway's row:\n%s", other)
	}

	setDominfo(ts, "puck.v2", "shut off")
	body = overviewOf(t, ts)
	if s, _ := refreshes(body); s != "" || strings.Contains(body, "shutting down") {
		t.Errorf("off, the page refreshes every %q s; row:\n%s", s, vmRowOf(t, body, "puck.v2"))
	}
	// Started by other means later, it is an ordinary running VM.
	setDominfo(ts, "puck.v2", "running")
	if body = overviewOf(t, ts); strings.Contains(body, "shutting down") {
		t.Errorf("running again, its row:\n%s", vmRowOf(t, body, "puck.v2"))
	}
}

// A guest can ignore the request: after stopPatience the page stops waiting and says so, with Shut
// down offered again; after stopForget the row is an ordinary one.
func TestShutdownTheGuestIgnores(t *testing.T) {
	ts := newTestServer(t)
	pass := clock(ts)
	shutDown(t, ts, "puck.v2")
	pass(stopPatience)
	body := overviewOf(t, ts)
	row, panel := vmRowOf(t, body, "puck.v2"), vmPanel(t, ts, "puck.v2")
	if !strings.Contains(row, "still running") || !strings.Contains(row, `class="led on`) || strings.Contains(row, "shutting down") {
		t.Errorf("the row:\n%s", row)
	}
	if !strings.Contains(panel, "Asked to shut down 3 min ago and still running") || !strings.Contains(panel, acpi+`"`) || !strings.Contains(panel, `/forceoff"`) {
		t.Errorf("the panel wants the fact, Shut down again and Force off:\n%s", panel)
	}
	if s, _ := refreshes(body); s != "" {
		t.Errorf("the page still refreshes every %q s", s)
	}
	pass(stopForget - stopPatience)
	if row = vmRowOf(t, overviewOf(t, ts), "puck.v2"); !strings.Contains(row, "GiB") || strings.Contains(row, "still running") {
		t.Errorf("the row after %s:\n%s", stopForget, row)
	}
}

// Asked again, the count starts again.
func TestShutdownAskedAgain(t *testing.T) {
	ts := newTestServer(t)
	pass := clock(ts)
	shutDown(t, ts, "puck.v2")
	pass(stopPatience)
	shutDown(t, ts, "puck.v2")
	pass(5 * time.Second)
	if row := vmRowOf(t, overviewOf(t, ts), "puck.v2"); !strings.Contains(row, "shutting down, 5 s") {
		t.Errorf("the row:\n%s", row)
	}
}

// Only a request Tower took is under way, and a Start or a Force off ends it.
func TestProgressIsOnlyOfWhatTowerTook(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("no")}, locked(tower.ArgvShutdown("puck.v2")...)...)
	if w := ts.do(http.MethodPost, "/vm/puck.v2/shutdown", nil, true); errOf(t, w) == "" {
		t.Fatalf("a failed shutdown: %q", location(w))
	}
	if strings.Contains(overviewOf(t, ts), "shutting down") {
		t.Error("a failed shutdown shows as under way")
	}
	shutDown(t, ts, "puck.v2")
	ts.fake.Set(runner.Result{}, locked(tower.ArgvDestroy("puck.v2")...)...)
	if w := ts.do(http.MethodPost, "/vm/puck.v2/forceoff", url.Values{"confirm": {"puck.v2"}}, true); errOf(t, w) != "" {
		t.Fatalf("force off: %q", location(w))
	}
	if strings.Contains(overviewOf(t, ts), "shutting down") {
		t.Error("forced off, it still shows as shutting down")
	}
	shutDown(t, ts, "gateway")
	setDominfo(ts, "gateway", "shut off")
	ts.fake.Set(runner.Result{}, locked(tower.ArgvStart("gateway")...)...)
	if w := ts.do(http.MethodPost, "/vm/gateway/start", nil, true); errOf(t, w) != "" {
		t.Fatalf("start: %q", location(w))
	}
	setDominfo(ts, "gateway", "running")
	if strings.Contains(overviewOf(t, ts), "shutting down") {
		t.Error("started again, it still shows as shutting down")
	}
}

// A VM whose state could not be read keeps its request: one blip must not end the count.
func TestProgressSurvivesAnUnreadVM(t *testing.T) {
	ts := newTestServer(t)
	pass := clock(ts)
	shutDown(t, ts, "puck.v2")
	setVMState(ts, "puck.v2", "unknown")
	overviewOf(t, ts)
	setDominfo(ts, "puck.v2", "running")
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("libvirt down")}, tower.ArgvVirshList...)
	overviewOf(t, ts)
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.VirshListOut)}, tower.ArgvVirshList...)
	pass(40 * time.Second)
	if row := vmRowOf(t, overviewOf(t, ts), "puck.v2"); !strings.Contains(row, "shutting down, 40 s") {
		t.Errorf("the row:\n%s", row)
	}
}

// powerDownTower posts action, which Tower takes, and returns the page that answers it.
func powerDownTower(t *testing.T, ts *testServer, action string) string {
	t.Helper()
	setDominfo(ts, "puck.v2", "shut off")
	ts.fake.Set(runner.Result{}, tower.Locked(powerArgv(t, action))...)
	w := ts.do(http.MethodPost, "/tower/"+action, url.Values{"confirm": {"tower"}}, true)
	if w.Code != http.StatusOK {
		t.Fatalf("%s: %d to %q, want a page", action, w.Code, location(w))
	}
	return w.Body.String()
}

// Tower stops a towerui of its own as soon as it goes down, before its VMs, so no redirect would
// be answered: the action's own answer is the page that says what is happening, and it asks for
// the overview until that answers.
func TestPowerAnswersWithItsPage(t *testing.T) {
	for action, want := range map[string]string{"restart": "Tower is restarting", "poweroff": "Tower is powering off"} {
		t.Run(action, func(t *testing.T) {
			ts := newTestServer(t)
			before := len(ts.fake.Calls())
			body := powerDownTower(t, ts, action)
			if s, ok := refreshes(body); !strings.Contains(body, want) || s != "3" || !ok || !strings.Contains(body, `data-url="/"`) {
				t.Errorf("the page refreshes every %q s, from / %v; it says so: %v", s, strings.Contains(body, `data-url="/"`), strings.Contains(body, want))
			}
			if refreshLink(body) != "/" || strings.Contains(body, "<form") && strings.Contains(body, "/tower/") {
				t.Errorf("Refresh leads to %q, or the page offers the action again", refreshLink(body))
			}
			// Nothing is read once the command ran: by then Tower's services are stopping.
			calls := ts.fake.Calls()[before:]
			power := slices.IndexFunc(calls, func(c []string) bool { return slices.Contains(c, "towerui-power") })
			for _, c := range calls[power+1:] {
				if c[0] != "logger" {
					t.Errorf("after the command it ran %q", c)
				}
			}
		})
	}
}

// Tower answers for up to 3 minutes after a restart was asked for, while its VMs shut down: the
// overview says it is on its way down and refreshes itself, whether Tower answers or not.
func TestRestartShowsProgress(t *testing.T) {
	for action, want := range map[string]string{"restart": "Tower is restarting, 24 s", "poweroff": "Tower is powering off, 24 s"} {
		t.Run(action, func(t *testing.T) {
			ts := newTestServer(t)
			pass := clock(ts)
			powerDownTower(t, ts, action)
			pass(24 * time.Second)
			body := overviewOf(t, ts)
			if s, ok := refreshes(body); !strings.Contains(body, want) || s != "3" || !ok {
				t.Errorf("(%v) the page refreshes every %q s and lacks %q: %v", ok, s, want, !strings.Contains(body, want))
			}
			ts.fake.Func = func(context.Context, []string) (runner.Result, bool, error) {
				return runner.Result{}, true, runner.ErrTransport
			}
			body = overviewOf(t, ts)
			if s, _ := refreshes(body); !strings.Contains(body, want) || s != "3" {
				t.Errorf("Tower down: the page refreshes every %q s and lacks %q: %v", s, want, !strings.Contains(body, want))
			}
			ts.fake.Func = nil
			pass(stopForget)
			if body = overviewOf(t, ts); strings.Contains(body, "Tower is "+map[string]string{"restart": "restarting", "poweroff": "powering"}[action]) {
				t.Error("it still says so after stopForget")
			}
		})
	}
}

// uptime sets how long Tower has been up.
func uptime(ts *testServer, seconds string) {
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.HostOut, "173865.41 ", seconds+" ", 1))}, tower.ArgvHost...)
}

// Tower up for less time than has passed since the restart has restarted: a towerui on another host
// sees it so (one on Tower itself starts anew with it).
func TestRestartIsOverOnceTowerHasBooted(t *testing.T) {
	ts := newTestServer(t)
	pass := clock(ts)
	powerDownTower(t, ts, "restart")
	pass(4 * time.Minute)
	uptime(ts, "400.10") // up for longer than 4 minutes: not yet
	if !strings.Contains(overviewOf(t, ts), "Tower is restarting, 4 min") {
		t.Error("still going down, the page does not say so")
	}
	uptime(ts, "35.10")
	if strings.Contains(overviewOf(t, ts), "Tower is restarting") {
		t.Error("back, the page still says it is restarting")
	}
	uptime(ts, "400.10")
	if strings.Contains(overviewOf(t, ts), "Tower is restarting") {
		t.Error("the restart came back")
	}
}

// Just after a boot, a VM that starts with Tower, or was marked to start once, and is not running
// yet is on its way or failed to start: the overview says which. It refreshes itself through the
// first minutes whatever runs, since the one-time mark is gone once libvirt has tried the VM.
func TestOverviewAfterABoot(t *testing.T) {
	const gateway, both = "Tower started 40 s ago; gateway, which starts with it, is still off.",
		"Tower started 40 s ago; gateway and puck.v2, which start with it, are still off."
	for name, c := range map[string]struct {
		up             string
		gateway, puck2 string // puck.v2 is marked to start once while it is off
		says           string
		refreshes      bool
	}{
		"gateway is not up yet":       {"40.10", "shut off", "running", gateway, true},
		"nor is a VM marked once":     {"40.10", "shut off", "shut off", both, true},
		"all run":                     {"40.10", "running", "running", "", true},
		"all run, and minutes passed": {"190.10", "running", "running", "", false},
		"gateway failed to start":     {"290.10", "shut off", "running", "Tower started 4 min ago; gateway, which starts with it, is still off.", true},
		"it has been a while":         {"360.10", "shut off", "running", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			ts := newTestServer(t)
			uptime(ts, c.up)
			setDominfo(ts, "gateway", c.gateway)
			setDominfoOnce(ts, "puck.v2", c.puck2, map[string]string{"running": "disable", "shut off": "enable"}[c.puck2])
			body := overviewOf(t, ts)
			if s, _ := refreshes(body); (s != "") != c.refreshes {
				t.Errorf("the page refreshes every %q s", s)
			}
			if c.says != "" && !strings.Contains(body, c.says) || c.says == "" && strings.Contains(body, "Tower started") {
				t.Errorf("want %q in:\n%s", c.says, body[strings.Index(body, "<main"):][:300])
			}
		})
	}
}

// One read that fails while a VM shuts down (Tower not answering, or libvirt) leaves no row to show,
// but the page goes on asking.
func TestShutdownOutlastsAFailedRead(t *testing.T) {
	ts := newTestServer(t)
	pass := clock(ts)
	shutDown(t, ts, "puck.v2")
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("libvirt down")}, tower.ArgvVirshList...)
	if s, _ := refreshes(overviewOf(t, ts)); s != "3" {
		t.Errorf("virsh list failed: the page refreshes every %q s", s)
	}
	ts.fake.Func = func(context.Context, []string) (runner.Result, bool, error) {
		return runner.Result{}, true, runner.ErrTransport
	}
	if s, _ := refreshes(overviewOf(t, ts)); s != "3" {
		t.Errorf("no answer: the page refreshes every %q s", s)
	}
	pass(stopPatience)
	if s, _ := refreshes(overviewOf(t, ts)); s != "" {
		t.Errorf("after stopPatience the page still refreshes every %q s", s)
	}
}

// A guest that pauses, crashes or suspends once it was asked is not on its way down any more: the
// row says what it is.
func TestShutdownThatEndsOtherwise(t *testing.T) {
	for _, state := range []string{"paused", "crashed", "pmsuspended"} {
		ts := newTestServer(t)
		shutDown(t, ts, "puck.v2")
		setDominfo(ts, "puck.v2", state)
		row := vmRowOf(t, overviewOf(t, ts), "puck.v2")
		if strings.Contains(row, "shutting down") || !strings.Contains(row, `class="led bad`) || !strings.Contains(row, `aria-label="`+state+`"`) {
			t.Errorf("%s: the row:\n%s", state, row)
		}
	}
}

// Tower's own restart takes every VM down, so what one was asked before it is over: a VM that comes
// back with Tower is an ordinary running one. So it is when Tower restarted by other means.
func TestShutdownIsOverOnceTowerRestarts(t *testing.T) {
	ts := newTestServer(t)
	pass := clock(ts)
	shutDown(t, ts, "gateway")
	powerDownTower(t, ts, "restart")
	pass(2 * time.Minute)
	uptime(ts, "35.10")
	if row := vmRowOf(t, overviewOf(t, ts), "gateway"); strings.Contains(row, "shutting down") {
		t.Errorf("after towerui's restart, gateway's row:\n%s", row)
	}
	ts = newTestServer(t)
	pass = clock(ts)
	shutDown(t, ts, "gateway")
	pass(2 * time.Minute)
	uptime(ts, "35.10")
	if row := vmRowOf(t, overviewOf(t, ts), "gateway"); strings.Contains(row, "shutting down") {
		t.Errorf("after another restart, gateway's row:\n%s", row)
	}
}

// A VM turned off from here just after the boot is off on purpose, not late.
func TestOverviewAfterABootLeavesOutWhatWasTurnedOff(t *testing.T) {
	ts := newTestServer(t)
	pass := clock(ts)
	uptime(ts, "40.10")
	shutDown(t, ts, "gateway")
	pass(20 * time.Second)
	uptime(ts, "60.10")
	setDominfo(ts, "gateway", "shut off")
	if body := overviewOf(t, ts); strings.Contains(body, "Tower started") {
		t.Error("it says that gateway is still off")
	}
	uptime(ts, "5.10") // a boot since: off now is late
	if body := overviewOf(t, ts); !strings.Contains(body, "gateway, which starts with it, is still off") {
		t.Error("after the next boot it does not say that gateway is still off")
	}
}

// Every action is refused while Tower goes down (PWR-5), so the overview offers none.
func TestOverviewOffersNothingWhileTowerGoesDown(t *testing.T) {
	ts := newTestServer(t)
	pass := clock(ts)
	powerDownTower(t, ts, "restart")
	pass(10 * time.Second)
	body := overviewOf(t, ts)
	_, body, _ = strings.Cut(body, "<main")
	for _, not := range []string{`action="/vm/`, `action="/tower/`, `action="/dataset/unlock"`, "/copy\"", ">Unlock</button>"} {
		if strings.Contains(body, not) {
			t.Errorf("the page still offers %q", not)
		}
	}
	if !strings.Contains(vmPanel(t, ts, "gateway"), "Tower is on its way down") || !strings.Contains(hostPanel(t, ts), "Tower is on its way down") {
		t.Error("the panels do not say why")
	}
}
