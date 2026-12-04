package web

import (
	"context"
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

// newRestoredServer is the rebuilt Tower once Restore has made nvme/vms/gw/disk0.
func newRestoredServer(t *testing.T) *testServer {
	t.Helper()
	ts := newTestServer(t)
	ts.fake = towertest.NewRestoredFake()
	ts.guard.Runner = ts.fake
	return ts
}

// onDisk is New VM's form for gw on the disk Restore made.
func onDisk(set ...string) url.Values {
	f := url.Values{"name": {"gw"}, "memory": {"4"}, "vcpus": {"2"}, "disk": {"40"}, "iso": {""}, "existing": {"on"}}
	for i := 0; i+1 < len(set); i += 2 {
		f.Set(set[i], set[i+1])
	}
	return f
}

// New VM offers the disk Restore made and makes gw on it: the preview says the disk is the one
// already there and asks no passphrase, and the create script is told to make no disk.
func TestNewVMOnTheRestoredDisk(t *testing.T) {
	ts := newRestoredServer(t)
	if page := ts.do("GET", "/vm/new", nil, true).Body.String(); !strings.Contains(page, `<input type="checkbox" name="existing">`) {
		t.Fatalf("New VM does not offer a disk already there:\n%s", page)
	}
	w := ts.do("POST", "/vm/new/preview", onDisk(), true)
	body := w.Body.String()
	if errShown(t, w) != "" || !strings.Contains(body, `<input type="hidden" name="existing" value="on">`) ||
		!strings.Contains(body, "on its disk nvme/vms/gw/disk0") || strings.Contains(body, `name="passphrase"`) {
		t.Fatalf("preview: err %q\n%s", errShown(t, w), body)
	}
	xml := tower.BlankXML(tower.BlankSpec{Name: "gw", MemoryGiB: 4, VCPUs: 2})
	answerScript(ts, "towerui-create", runner.Result{Stdout: []byte("DONE\n")})
	defined(ts, "gw", xml)
	w = ts.do("POST", "/vm/new", onDisk("xml", xml), true)
	if w.Code != 303 || errOf(t, w) != "" {
		t.Fatalf("create: code %d err %q", w.Code, errShown(t, w))
	}
	if calls := scriptCalls(ts, "towerui-create"); len(calls) != 1 || !slices.Equal(calls[0][8:], []string{"gw", "0", "0", "", "existing"}) {
		t.Fatalf("create calls %q", calls)
	}
	if !audited(ts, "password vm-create gw -> ok") {
		t.Fatal("not audited")
	}
}

// Encrypt with the disk already there is refused (it keeps its own), as is a name with no such
// disk; without the box, the name's tree is taken as for any New VM.
func TestNewVMOnADiskRefuses(t *testing.T) {
	ts := newRestoredServer(t)
	for _, c := range []struct {
		f    url.Values
		want string
	}{
		{onDisk("encrypt", "on"), "an existing disk keeps its own encryption: leave Encrypt unticked"},
		{onDisk("name", "nope"), "there is no disk nvme/vms/nope/disk0: Restore makes one from a nightly copy"},
		{url.Values{"name": {"gw"}, "memory": {"4"}, "vcpus": {"2"}, "disk": {"40"}}, "dataset nvme/vms/gw exists"},
	} {
		for _, path := range []string{"/vm/new/preview", "/vm/new"} {
			if e := errShown(t, ts.do("POST", path, c.f, true)); !strings.Contains(e, c.want) {
				t.Errorf("%s %v: err %q, want %q", path, c.f, e, c.want)
			}
		}
	}
	if calls := scriptCalls(ts, "towerui-create"); len(calls) != 0 {
		t.Fatalf("a refused create ran: %q", calls)
	}
}

// A create on the restored disk that towerui cannot read back is undone by the create's own undo,
// which keeps the disk, never by Delete, which would destroy it.
func TestNewVMOnTheRestoredDiskUndoKeepsIt(t *testing.T) {
	ts := newRestoredServer(t)
	answerScript(ts, "towerui-create", runner.Result{})
	defined(ts, "gw", "<domain type='kvm'>\n  <name>gw</name>\n  <devices><emulator>/usr/bin/qemu-system-x86_64</emulator></devices>\n</domain>\n") // no memory: unparseable
	prev := ts.fake.Func
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 7 && argv[3] == "towerui-lock" && argv[7] == "towerui-undo-create" {
			return runner.Result{}, true, nil
		}
		return prev(ctx, argv)
	}
	w := ts.do("POST", "/vm/new", onDisk("xml", tower.BlankXML(tower.BlankSpec{Name: "gw", MemoryGiB: 4, VCPUs: 2})), true)
	if e := errShown(t, w); !strings.Contains(e, "could not be parsed") || !strings.Contains(e, "gw was removed again") {
		t.Fatalf("err %q", e)
	}
	if !ran(ts, tower.ArgvUndoCreate("gw", true)...) || len(scriptCalls(ts, "towerui-delete")) != 0 {
		t.Fatalf("calls %q", ts.fake.Calls())
	}
}
