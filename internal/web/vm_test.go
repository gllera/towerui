package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// locked is the argv a mutation really runs: wrapped in Tower's lock script.
func locked(argv ...string) []string { return tower.Locked(argv) }

func ran(ts *testServer, argv ...string) bool {
	return slices.ContainsFunc(ts.fake.Calls(), func(c []string) bool { return slices.Equal(c, locked(argv...)) })
}

func errOf(t *testing.T, w interface{ Header() http.Header }) string {
	t.Helper()
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("err")
}

func setDominfo(ts *testServer, vm, state string) { setDominfoOnce(ts, vm, state, "disable") }

// setDominfoOnce is setDominfo with the word of its one-time start: "enable", "disable", or "" for a
// libvirt that has none.
func setDominfoOnce(ts *testServer, vm, state, once string) {
	const line = "Autostart Once: disable\n"
	out := strings.Replace(towertest.Dominfo[vm], "State:          running", "State:          "+state, 1)
	out = strings.Replace(out, "State:          shut off", "State:          "+state, 1)
	if once == "" {
		out = strings.Replace(out, line, "", 1)
	} else {
		out = strings.Replace(out, line, "Autostart Once: "+once+"\n", 1)
	}
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, "virsh", "dominfo", vm)
}

// The VM page is gone: its old links land on the overview, whose rows carry each VM's panel.
func TestVMPageRedirectsToOverview(t *testing.T) {
	ts := newTestServer(t)
	for _, path := range []string{"/vm/Desktop%2011", "/vm/nope"} {
		if w := ts.do("GET", path, nil, true); w.Code != http.StatusSeeOther || location(w) != "/" {
			t.Fatalf("%s: %d %q", path, w.Code, location(w))
		}
	}
}

// A shut-off VM's panel: Start, Copy, Edit XML, the autostart toggle, its QEMU log in Logs and
// Delete, under its hardware.
func TestOverviewVMPanelShutOff(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off") // it holds Desktop 11's card
	body := ts.do("GET", "/", nil, true).Body.String()
	for _, want := range []string{
		`popovertarget="vm-Desktop%2011"`, `<div class="modal narrow vmpanel" id="vm-Desktop%2011" popover>`,
		`action="/vm/Desktop%2011/start"`, `href="/vm/Desktop%2011/copy"`, `href="/vm/Desktop%2011/xml"`, ">Edit XML<",
		`action="/vm/Desktop%2011/autostart"`, `name="on" value="1"`, ">Turn autostart on<",
		`href="/logs?src=qemu&amp;vm=Desktop%2011"`, `action="/vm/Desktop%2011/delete"`,
		"/<wbr>mnt/<wbr>nvme/<wbr>vms/<wbr>Desktop 11/<wbr>vdisk1.img", "0000:01:00.0",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
}

// A running, protected VM's panel: Shut down and Force off, no Copy (it says why), the XML only to
// read, autostart off, and no Delete.
func TestOverviewVMPanelRunningProtected(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/", nil, true).Body.String()
	for _, want := range []string{
		`action="/vm/gateway/shutdown"`, `action="/vm/gateway/forceoff"`, "shut it off first",
		`href="/vm/gateway/xml"`, ">View XML<", `name="on" value="0"`, ">Turn autostart off<",
		"never deleted or redefined from here",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	for _, not := range []string{`action="/vm/gateway/start"`, `href="/vm/gateway/copy"`, `action="/vm/gateway/delete"`} {
		if strings.Contains(body, not) {
			t.Errorf("overview offers %q", not)
		}
	}
}

// A VM on a locked zvol: its padlock opens its panel, which offers the unlock (back to the
// overview) in place of Start, and a Start is refused.
func TestOverviewVMPanelLockedDisk(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/", nil, true).Body.String()
	i := strings.Index(body, `id="vm-puck" popover>`)
	if i < 0 {
		t.Fatalf("no panel for puck: %s", body)
	}
	panel := body[i:]
	panel = panel[:strings.Index(panel, "</li>")]
	for _, want := range []string{
		`<button class="rowic info" popovertarget="vm-puck"`, // the padlock, on the row
	} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	for _, want := range []string{
		"nvme/vms/puck/disk0", `action="/dataset/unlock"`, `name="dataset" value="nvme/vms/puck/disk0"`,
		`name="back" value="/"`, `type="password" name="passphrase"`,
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("puck's panel lacks %q:\n%s", want, panel)
		}
	}
	if strings.Contains(panel, `action="/vm/puck/start"`) {
		t.Error("puck's panel offers Start while its disk is locked")
	}
	w := ts.do("POST", "/vm/puck/start", nil, true)
	if !strings.Contains(errOf(t, w), "unlock nvme/vms/puck/disk0 first") || ran(ts, "virsh", "start", "puck") {
		t.Fatalf("start: %q", errOf(t, w))
	}
}

// Every VM action reports on the overview, where it was started from.
func TestVMActionsReturnToOverview(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{}, locked("virsh", "shutdown", "puck.v2", "--mode", "acpi")...)
	for _, c := range []struct {
		path string
		form url.Values
	}{
		{"/vm/puck.v2/shutdown", nil},                                     // done
		{"/vm/Desktop%2011/start", nil},                                   // refused: puck.v2 holds its devices
		{"/vm/gateway/forceoff", url.Values{"confirm": {"gatewa"}}},       // refused: not confirmed
		{"/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 1"}}}, // refused: not confirmed
		{"/vm/puck/autostart", url.Values{"on": {"1"}}},                   // refused: encrypted disk
	} {
		w := ts.do("POST", c.path, c.form, true)
		if loc := location(w); w.Code != http.StatusSeeOther || loc != "/" && !strings.HasPrefix(loc, "/?") {
			t.Errorf("%s: %d %q", c.path, w.Code, loc)
		}
	}
}

func TestShutdownRunsUnderLockAndAudits(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{}, locked("virsh", "shutdown", "puck.v2", "--mode", "acpi")...)
	w := ts.do("POST", "/vm/puck.v2/shutdown", nil, true)
	if w.Code != http.StatusSeeOther || errOf(t, w) != "" {
		t.Fatalf("got %d err %q", w.Code, errOf(t, w))
	}
	if !ran(ts, "virsh", "shutdown", "puck.v2", "--mode", "acpi") {
		t.Fatalf("calls %q", ts.fake.Calls())
	}
	if !slices.ContainsFunc(ts.fake.Calls(), func(c []string) bool {
		return c[0] == "logger" && strings.Contains(c[len(c)-1], "password shutdown puck.v2 -> ok")
	}) {
		t.Fatal("no audit line")
	}
}

func TestStartRefusedWhenADeviceIsBusy(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("POST", "/vm/Desktop%2011/start", nil, true)
	if !strings.Contains(errOf(t, w), "puck.v2 holds 0000:01:00.0, which Desktop 11 passes through too") || ran(ts, "virsh", "start", "Desktop 11") {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}

func TestStartRefusedOnFreshStateEvenIfPageWasStale(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	page := ts.do("GET", "/", nil, true).Body.String()
	if !strings.Contains(page, `action="/vm/Desktop%2011/start"`) {
		t.Fatalf("page should offer Start: %s", page)
	}
	setDominfo(ts, "Desktop 11", "running") // started since the page was rendered
	w := ts.do("POST", "/vm/Desktop%2011/start", nil, true)
	if !strings.Contains(errOf(t, w), "Desktop 11 is running") || ran(ts, "virsh", "start", "Desktop 11") {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}

func TestForceOffNeedsTypedName(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("POST", "/vm/gateway/forceoff", url.Values{"confirm": {"gatewa"}}, true)
	if !strings.Contains(errOf(t, w), `type "gateway" to confirm`) || ran(ts, "virsh", "destroy", "gateway") {
		t.Fatalf("err %q", errOf(t, w))
	}
}

func TestForceOffDesktop11WithSpace(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("POST", "/vm/Desktop%2011/forceoff", url.Values{"confirm": {"Desktop 11"}}, true)
	// Desktop 11 is shut off in the scene: refused by policy, but the name made it through intact.
	if !strings.Contains(errOf(t, w), "Desktop 11 is already shut off") || ran(ts, "virsh", "destroy", "Desktop 11") {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
	if loc := w.Header().Get("Location"); !strings.HasPrefix(loc, "/?") {
		t.Fatalf("back link %q", loc)
	}
}

// A pmsuspended VM blocks Restart and Power off while it does not start with Tower, and Shut down
// takes only a running one: Force off can stop it.
func TestForceOffASuspendedVM(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "pmsuspended")
	ts.fake.Set(runner.Result{}, locked("virsh", "destroy", "puck.v2")...)
	w := ts.do("POST", "/vm/puck.v2/forceoff", url.Values{"confirm": {"puck.v2"}}, true)
	if errOf(t, w) != "" || !ran(ts, "virsh", "destroy", "puck.v2") {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}

func TestBusyLockShowsMessage(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Exit: 75}, locked("virsh", "shutdown", "gateway", "--mode", "acpi")...)
	w := ts.do("POST", "/vm/gateway/shutdown", nil, true)
	if !strings.Contains(errOf(t, w), "another action is running") {
		t.Fatalf("err %q", errOf(t, w))
	}
}

// A hostile name runs nothing: the refusal's audit line is all that reaches Tower, the name in it
// one argument of logger, as every argument is quoted.
func TestHostileVMNameRunsNothing(t *testing.T) {
	ts := newTestServer(t)
	before := len(ts.fake.Calls())
	w := ts.do("POST", "/vm/"+url.PathEscape("$(reboot)")+"/start", nil, true)
	want := []string{"logger", "-t", "towerui", `password start $(reboot) -> refused: invalid VM name "$(reboot)"`}
	if c := ts.fake.Calls()[before:]; !strings.Contains(errOf(t, w), "invalid VM name") || len(c) != 1 || !slices.Equal(c[0], want) {
		t.Fatalf("err %q, calls %q", errOf(t, w), c)
	}
}

func TestAutostartOnRunsUnderLock(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{}, locked("virsh", "autostart", "Desktop 11")...)
	w := ts.do("POST", "/vm/Desktop%2011/autostart", url.Values{"on": {"1"}}, true)
	if w.Code != http.StatusSeeOther || errOf(t, w) != "" {
		t.Fatalf("got %d err %q", w.Code, errOf(t, w))
	}
	if !ran(ts, "virsh", "autostart", "Desktop 11") {
		t.Fatalf("calls %q", ts.fake.Calls())
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || loc.Path != "/" || loc.Query().Get("msg") != "autostart on for Desktop 11" {
		t.Fatalf("redirect %q (%v)", w.Header().Get("Location"), err)
	}
}

func TestAutostartOffRunsDisable(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{}, locked("virsh", "autostart", "--disable", "gateway")...)
	w := ts.do("POST", "/vm/gateway/autostart", url.Values{"on": {"0"}}, true)
	if w.Code != http.StatusSeeOther || errOf(t, w) != "" {
		t.Fatalf("got %d err %q", w.Code, errOf(t, w))
	}
	if !ran(ts, "virsh", "autostart", "--disable", "gateway") || ran(ts, "virsh", "autostart", "gateway") {
		t.Fatalf("calls %q", ts.fake.Calls())
	}
	if loc, _ := url.Parse(w.Header().Get("Location")); loc.Query().Get("msg") != "autostart off for gateway" {
		t.Fatalf("redirect %q", w.Header().Get("Location"))
	}
}

func TestAutostartRefusedOnEncryptedDisk(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("POST", "/vm/puck/autostart", url.Values{"on": {"1"}}, true)
	if !strings.Contains(errOf(t, w), "encrypted") || ran(ts, "virsh", "autostart", "puck") {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}
