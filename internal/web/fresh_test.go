package web

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// newFreshServer is newTestServer on towertest's fresh scene: towerOS as it first boots, with the
// pool nvme and its nvme/sys datasets alone.
func newFreshServer(t *testing.T) *testServer {
	t.Helper()
	ts := newTestServer(t)
	ts.fake = towertest.NewFreshFake()
	ts.guard.Runner = ts.fake
	return ts
}

// Every tab of a fresh towerOS renders whole, without an error banner, and says what is not there
// yet instead: no VM, nothing shared, nothing staged, no ISO to boot from.
func TestFreshTowerPages(t *testing.T) {
	ts := newFreshServer(t)
	for path, want := range map[string]string{
		"/":        "No VMs yet: New VM makes one.",
		"/storage": "nvme/sys/samba",
		"/shares":  "Nothing is shared yet",
		"/updates": "Nothing staged in /mnt/hdd/backups/toweros.",
		"/vm/new":  "There is no ISO in /mnt/hdd/isos on Tower to boot from",
	} {
		w := ts.do("GET", path, nil, true)
		body := w.Body.String()
		if w.Code != 200 || errShown(t, w) != "" || strings.Contains(body, "could not be read") || strings.Contains(body, "were not read") {
			t.Errorf("%s: code %d error %q", path, w.Code, errShown(t, w))
		}
		if !strings.Contains(body, want) {
			t.Errorf("%s lacks %q", path, want)
		}
	}
}

// A Tower whose VMs could not be read does not claim it has none.
func TestNoVMsLineOnlyWhenRead(t *testing.T) {
	ts := newFreshServer(t)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("error: failed to connect to the hypervisor")}, "virsh", "list", "--all", "--name")
	if body := ts.do("GET", "/", nil, true).Body.String(); strings.Contains(body, "No VMs yet") {
		t.Fatal("no VMs claimed with the list unread")
	}
}

// The first VM of a fresh towerOS goes through New VM like any other: preview, then the create
// script (which makes nvme/vms; see tower's TestCreateScriptMakesTheVMsTree), with no ISO.
func TestFreshTowerCreatesTheFirstVM(t *testing.T) {
	ts := newFreshServer(t)
	form := url.Values{"name": {"first"}, "memory": {"4"}, "vcpus": {"2"}, "disk": {"20"}}
	if w := ts.do("POST", "/vm/new/preview", form, true); w.Code != 200 || errShown(t, w) != "" || !strings.Contains(w.Body.String(), "&lt;name&gt;first&lt;/name&gt;") {
		t.Fatalf("preview: code %d error %q", w.Code, errShown(t, w))
	}
	xml := tower.BlankXML(tower.BlankSpec{Name: "first", MemoryGiB: 4, VCPUs: 2})
	answerScript(ts, "towerui-create", runner.Result{Stdout: []byte("DONE\n")})
	defined(ts, "first", xml)
	form.Set("xml", xml)
	w := ts.do("POST", "/vm/new", form, true)
	if w.Code != 303 || errOf(t, w) != "" {
		t.Fatalf("create: code %d error %q", w.Code, errShown(t, w))
	}
	calls := scriptCalls(ts, "towerui-create")
	if len(calls) != 1 || !slices.Equal(calls[0][8:], []string{"first", "21474836480", "0", "", "new"}) {
		t.Fatalf("create calls %q", calls)
	}
}

// On a fresh towerOS the share sweep writes Samba's file once, the header alone, since smb.conf
// includes it and it is absent; NFS, not served before hdd imports, is left alone. Once the file
// is there the sweep has nothing to do.
func TestFreshTowerShareSweep(t *testing.T) {
	ts := newFreshServer(t)
	ts.opt.ShareRepair = true
	answerScript(ts, "towerui-share", runner.Result{})
	ts.repairOnce(t.Context())
	got := shareScripts(ts)
	if len(got) != 1 || got[0][8] != "smb" || !audited(ts, "sweep share-repair smb -> ok") {
		t.Fatalf("share scripts %q", got)
	}
	written := string(ts.fake.Stdin(got[0]...))
	if !strings.HasPrefix(written, "# towerui writes this file") || strings.Contains(written, "[") {
		t.Fatalf("written %q", written)
	}
	probe := strings.Replace(towertest.FreshShareProbeOut, "== smb\n", "== smb\n"+written, 1)
	ts.fake.Set(runner.Result{Stdout: []byte(probe)}, tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile)...)
	ts.repairOnce(t.Context())
	if got := shareScripts(ts); len(got) != 1 {
		t.Fatalf("a second sweep wrote again: %q", got)
	}
}
