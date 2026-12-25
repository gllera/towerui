package web

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// rowOnly is a VM's row on the overview without its panel.
func rowOnly(t *testing.T, ts *testServer, vm string) string {
	t.Helper()
	row, _, ok := strings.Cut(vmRowOf(t, overviewOf(t, ts), vm), `<div class="modal`)
	if !ok {
		t.Fatalf("%s's row has no panel: %s", vm, row)
	}
	return row
}

// A VM that can start has Start on its row; one that cannot has its vCPUs there and the reason in
// its panel, where there is no Start either.
func TestRowStart(t *testing.T) {
	ts := newTestServer(t)
	const start = `<form class="go" method="post" action="/vm/Desktop%2011/start">`
	if row, panel := rowOnly(t, ts, "Desktop 11"), vmPanel(t, ts, "Desktop 11"); strings.Contains(row, "<form") || !strings.Contains(row, "8 vCPU") ||
		!strings.Contains(panel, "Start: puck.v2 holds 0000:01:00.0") || strings.Contains(panel, "/start") {
		t.Errorf("a VM whose card is taken:\n%s\n%s", row, panel)
	}
	setDominfo(ts, "puck.v2", "shut off")
	if row := rowOnly(t, ts, "Desktop 11"); !strings.Contains(row, start) || strings.Contains(row, "vCPU") {
		t.Errorf("a VM that can start:\n%s", row)
	}
	if row, panel := rowOnly(t, ts, "puck.v2"), vmPanel(t, ts, "puck.v2"); strings.Contains(row, "<form") || !strings.Contains(panel, "Start: not enough memory") {
		t.Errorf("a VM too big for what is free:\n%s\n%s", row, panel)
	}
	if row := rowOnly(t, ts, "gateway"); strings.Contains(row, "<form") || !strings.Contains(row, "30 vCPU") {
		t.Errorf("a running VM:\n%s", row)
	}
	ts.fake.Set(runner.Result{}, locked(tower.ArgvStart("Desktop 11")...)...)
	w := ts.do("POST", "/vm/Desktop%2011/start", nil, true)
	if errOf(t, w) != "" || !ran(ts, tower.ArgvStart("Desktop 11")...) || !audited(ts, "password start Desktop 11 -> ok") {
		t.Errorf("start: %q %q", errOf(t, w), ts.fake.Calls())
	}
}

// A start that fails says why in a line, without QEMU's command line, and links QEMU's log of the
// VM. The link stays while the page refreshes itself, and goes with the message.
func TestStartFailsWithItsReason(t *testing.T) {
	ts := newTestServer(t)
	setDominfo(ts, "puck.v2", "shut off")
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("error: Failed to start domain 'Desktop 11'\n" +
		"error: internal error: process exited while connecting to monitor: 2026-10-12T15:47:26.184924Z qemu-system-x86_64: -blockdev {\"driver\":\"file\"}: Could not open '/x_VARS.fd': Permission denied\n")},
		locked(tower.ArgvStart("Desktop 11")...)...)
	w := ts.do("POST", "/vm/Desktop%2011/start", nil, true)
	const want = "Desktop 11 did not start: Could not open '/x_VARS.fd': Permission denied"
	if errOf(t, w) != want {
		t.Fatalf("got %q", errOf(t, w))
	}
	page := pageOf(t, ts, location(w))
	if !strings.Contains(page, `Permission denied <a href="/logs?src=qemu&vm=Desktop%2011">Its QEMU log</a></p>`) || !strings.Contains(page, `<a class="refresh" href="/">`) {
		t.Errorf("the banner:\n%s", page)
	}
	for _, path := range []string{"/?log=Desktop+11", "/?err=x&log=" + url.QueryEscape("../x"), "/?err=x"} {
		if strings.Contains(pageOf(t, ts, path), "Its QEMU log") {
			t.Errorf("%s has a link to a log", path)
		}
	}
}

// Unlock and start is one press and one passphrase, and two actions: each decided, run and audited
// as when done apart.
func TestUnlockAndStart(t *testing.T) {
	const passphrase = "correct horse"
	unlock := locked(tower.ArgvLoadKey(puckDisk)...)
	start := locked(tower.ArgvStartUnlocked("puck", []string{puckDisk})...)
	form := url.Values{"dataset": {puckDisk}, "passphrase": {passphrase}}
	unlocked := func(ts *testServer) *testServer {
		ts.fake.Set(runner.Result{}, unlock...)
		return ts
	}

	t.Run("both", func(t *testing.T) {
		ts := unlocked(newTestServer(t))
		if row := rowOnly(t, ts, "puck"); !strings.Contains(row, `<button class="go" popovertarget="vm-puck"`) {
			t.Errorf("the row does not lead to the unlock:\n%s", row)
		}
		if panel := vmPanel(t, ts, "puck"); !strings.Contains(panel, `action="/vm/puck/unlock-start"`) || !strings.Contains(panel, `<button class="link" formaction="/dataset/unlock">Unlock only</button>`) {
			t.Errorf("the panel:\n%s", panel)
		}
		ts.fake.Set(runner.Result{}, start...)
		w := ts.do("POST", "/vm/puck/unlock-start", form, true)
		if errOf(t, w) != "" || location(w) != "/?msg=puck+started" {
			t.Fatalf("got %s %q", location(w), ts.fake.Calls())
		}
		if runs(ts, unlock) != 1 || runs(ts, start) != 1 || string(ts.fake.Stdin(unlock...)) != passphrase+"\n" {
			t.Errorf("calls %q", ts.fake.Calls())
		}
		if !audited(ts, "password unlock "+puckDisk+" -> ok") || !audited(ts, "password start puck -> ok") {
			t.Errorf("not audited as an unlock and a start: %q", ts.fake.Calls())
		}
		if c := argvMentions(ts, passphrase); c != nil {
			t.Errorf("the passphrase left the stdin: %q", c)
		}
		if _, ok := ts.relock.since[puckDisk]; !ok {
			t.Error("the relock sweep does not know of the unlock")
		}
	})
	t.Run("wrong passphrase", func(t *testing.T) {
		ts := newTestServer(t)
		ts.fake.Set(runner.Result{Exit: 255, Stderr: []byte("Key load error: Incorrect key provided for '" + puckDisk + "'.\n")}, unlock...)
		w := ts.do("POST", "/vm/puck/unlock-start", form, true)
		if errOf(t, w) != "wrong passphrase for "+puckDisk || runs(ts, start) != 0 || audits(ts, "password start puck") != 0 {
			t.Errorf("got %q %q", errOf(t, w), ts.fake.Calls())
		}
	})
	t.Run("the start fails", func(t *testing.T) {
		ts := unlocked(newTestServer(t))
		ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("error: Failed to start domain 'puck'\nerror: no luck\n")}, start...)
		w := ts.do("POST", "/vm/puck/unlock-start", form, true)
		if errOf(t, w) != "unlocked "+puckDisk+", but puck did not start: no luck" || !strings.Contains(location(w), "log=puck") {
			t.Errorf("got %q", location(w))
		}
		if !audited(ts, "password unlock "+puckDisk+" -> ok") || audits(ts, "password start puck -> ") != 1 {
			t.Errorf("audit: %q", ts.fake.Calls())
		}
	})
	t.Run("refused before the key is loaded", func(t *testing.T) {
		ts := unlocked(newTestServer(t))
		for name, f := range map[string]url.Values{
			"no passphrase":     {"dataset": {puckDisk}},
			"a bad dataset":     {"dataset": {"tank/x"}, "passphrase": {"x"}},
			"not the VM's disk": {"dataset": {"nvme/vms/gateway"}, "passphrase": {"x"}},
		} {
			if w := ts.do("POST", "/vm/puck/unlock-start", f, true); errOf(t, w) == "" {
				t.Errorf("%s: accepted", name)
			}
		}
		ts.fake.Set(runner.Result{Stdout: []byte(strings.NewReplacer("15440360 kB", "3000000 kB", "8399689760", "1073741824").Replace(towertest.HostOut))}, tower.ArgvHost...)
		if w := ts.do("POST", "/vm/puck/unlock-start", form, true); !strings.Contains(errOf(t, w), "not enough memory") {
			t.Errorf("no room for it: %q", errOf(t, w))
		}
		panel := vmPanel(t, ts, "puck")
		if strings.Contains(panel, "unlock-start") || !strings.Contains(panel, "Start: not enough memory") || !strings.Contains(panel, `action="/dataset/unlock"`) {
			t.Errorf("the panel of a VM with no room:\n%s", panel)
		}
		if runs(ts, unlock)+runs(ts, start) != 0 {
			t.Errorf("something ran: %q", ts.fake.Calls())
		}
	})
	// Desktop 11's disk is an image on a filesystem, here an encryption root with another below it: the
	// VM starts without that one, but not without the one its disk is on.
	win := func(notMounted string) (ts *testServer, w *httptest.ResponseRecorder) {
		ts = newTestServer(t)
		setDominfo(ts, "puck.v2", "shut off") // it holds Desktop 11's card
		out := strings.Replace(towertest.ZfsListOut, "\t/mnt/nvme/vms/Desktop 11\t-\t-\tyes\n", "\t/mnt/nvme/vms/Desktop 11\tunavailable\t"+winDisk+"\tno\n", 1)
		ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvZfsList...)
		ts.fake.Set(runner.Result{Exit: 3, Stderr: []byte(notMounted + "MOUNT\tcannot mount '/x': no luck\n")}, locked(tower.ArgvLoadMount(winDisk)...)...)
		ts.fake.Set(runner.Result{}, locked(tower.ArgvStart("Desktop 11")...)...)
		return ts, ts.do("POST", "/vm/Desktop%2011/unlock-start", url.Values{"dataset": {winDisk}, "passphrase": {passphrase}}, true)
	}
	t.Run("a filesystem below does not mount", func(t *testing.T) {
		ts, w := win("UNMOUNTED\t" + winDisk + "/media\n")
		u, _ := url.Parse(location(w))
		if want := "Desktop 11 started; " + winDisk + " is unlocked, but " + winDisk + "/media did not mount (cannot mount '/x': no luck)"; errOf(t, w) != "" || u.Query().Get("msg") != want {
			t.Fatalf("got %q err %q, want %q", u.Query().Get("msg"), errOf(t, w), want)
		}
		if !audited(ts, "password unlock "+winDisk+" -> failed: "+winDisk+" is unlocked, but "+winDisk+"/media did not mount (cannot mount '/x': no luck)") || !audited(ts, "password start Desktop 11 -> ok") {
			t.Errorf("audit: %q", ts.fake.Calls())
		}
		if _, ok := ts.relock.since[winDisk]; !ok {
			t.Error("the relock sweep does not know of the unlock")
		}
	})
	t.Run("the VM's own filesystem does not mount", func(t *testing.T) {
		for _, notMounted := range []string{"UNMOUNTED\t" + winDisk + "\n", ""} { // named, or not known
			ts, w := win(notMounted)
			if got := errOf(t, w); !strings.HasPrefix(got, winDisk+" is unlocked, but ") || !strings.HasSuffix(got, "(cannot mount '/x': no luck); Desktop 11 was not started") {
				t.Errorf("err %q", got)
			}
			if runs(ts, locked(tower.ArgvStart("Desktop 11")...)) != 0 {
				t.Error("started without its disk")
			}
			if _, ok := ts.relock.since[winDisk]; !ok {
				t.Error("the relock sweep does not know of the unlock")
			}
		}
	})
	t.Run("a fresh towerOS has no such VM", func(t *testing.T) {
		ts := newSceneServer(t, towertest.NewFreshFake)
		if w := ts.do("POST", "/vm/puck/unlock-start", form, true); !strings.Contains(errOf(t, w), "no VM named") {
			t.Errorf("got %q", errOf(t, w))
		}
	})
}
