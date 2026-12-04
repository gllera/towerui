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

// newRebuiltServer is newTestServer on towertest's rebuilt scene: a fresh nvme, the old hdd and
// the nightly copies of the VM disks on it.
func newRebuiltServer(t *testing.T) *testServer {
	t.Helper()
	ts := newTestServer(t)
	ts.fake = towertest.NewRebuiltFake()
	ts.guard.Runner = ts.fake
	return ts
}

// Each nightly copy is offered for a restore, under its VM's name when New VM takes it and under
// that name with a dash for a space when not; nothing else under hdd/backups is.
func TestRebuiltTowerOffersRestore(t *testing.T) {
	ts := newRebuiltServer(t)
	w := ts.do("GET", "/storage", nil, true)
	body := w.Body.String()
	if w.Code != 200 || errShown(t, w) != "" {
		t.Fatalf("code %d err %q", w.Code, errShown(t, w))
	}
	for _, want := range []string{
		`<input type="hidden" name="replica" value="hdd/backups/vms/gw/disk0">`,
		`<input name="name" value="gw"`,
		`<input type="hidden" name="replica" value="hdd/backups/vms/Desktop 11/disk0">`,
		`<input name="name" value="Desktop-11"`,
		"@bk-20261204-013000",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("storage lacks %q", want)
		}
	}
	if n := strings.Count(body, `action="/backup/restore"`); n != 2 {
		t.Fatalf("%d restore forms, want 2", n)
	}
}

// Restore starts the job on the newest copy and goes to the job page; a name New VM would refuse,
// and anything but a nightly copy, are refused before anything runs on Tower.
func TestBackupRestoreStartsJob(t *testing.T) {
	ts := newRebuiltServer(t)
	launch := tower.ArgvStartJob(tower.ArgvRestoreDisk("hdd/backups/vms/gw/disk0", "bk-20261204-013000", "gw"))
	ts.fake.Set(runner.Result{}, launch...)
	w := ts.do("POST", "/backup/restore", url.Values{"replica": {"hdd/backups/vms/gw/disk0"}, "name": {"gw"}}, true)
	if errOf(t, w) != "" || !strings.HasPrefix(location(w), "/job") {
		t.Fatalf("err %q location %q", errOf(t, w), location(w))
	}
	if !slices.ContainsFunc(ts.fake.Calls(), func(c []string) bool { return slices.Equal(c, launch) }) {
		t.Fatalf("job not launched: %q", ts.fake.Calls())
	}
	if !audited(ts, "password disk-restore gw -> started") {
		t.Fatalf("not audited as started: %q", ts.fake.Calls())
	}

	ts = newRebuiltServer(t)
	for _, c := range []struct{ replica, name, want string }{
		{"hdd/backups/vms/Desktop 11/disk0", "Desktop 11", "invalid VM name"},
		{"nvme/sys/log", "x", "nvme/sys/log is not a nightly copy"},
		{"hdd/backups/vms/gw", "x", "hdd/backups/vms/gw is not a VM disk (a zvol)"},
	} {
		w := ts.do("POST", "/backup/restore", url.Values{"replica": {c.replica}, "name": {c.name}}, true)
		if !strings.Contains(errOf(t, w), c.want) {
			t.Errorf("%s as %s: err %q, want %q", c.replica, c.name, errOf(t, w), c.want)
		}
	}
	if ranUnderLock(ts) {
		t.Fatalf("a refused restore ran under Tower's lock: %q", ts.fake.Calls())
	}
}
