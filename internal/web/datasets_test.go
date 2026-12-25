package web

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// addDataset rewrites the fixture with a plain filesystem nvme/data (one ui- snapshot) after nvme.
func addDataset(ts *testServer) {
	out := strings.Replace(towertest.ZfsListOut, "nvme/vms\t",
		"nvme/data\t1024\t2557431614496\t1024\t1791733958\t/mnt/nvme/data\t-\t-\tyes\n"+
			"nvme/data@ui-20261010-1100\t0\t-\t1024\t1791733959\t-\t-\t-\t-\n"+
			"nvme/vms\t", 1)
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvZfsList...)
}

func TestStorageOffersNewDataset(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	for _, want := range []string{
		`<button class="link aside" popovertarget="ds-new">New dataset</button>`,
		`<div class="modal narrow" id="ds-new" popover>`, `<h3>New dataset</h3>`,
		`action="/dataset/create"`, `<option>nvme</option>`, `<option>hdd</option>`,
		`name="passphrase"`, `name="passphrase2"`, `<select name="compression">`, `<option value="lz4">lz4</option>`, `<select name="recordsize">`, `<option value="1M">1M</option>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("storage lacks %q", want)
		}
	}
	for _, gone := range []string{`<option>nvme/vms`, `<option>hdd/backups`, `<option>nvme/vms/puck/disk0`} {
		if strings.Contains(body, gone) {
			t.Errorf("storage offers %q as a parent", gone)
		}
	}
}

func TestDatasetCreate(t *testing.T) {
	ts := newTestServer(t)
	plain := locked(tower.ArgvCreateDataset("nvme/media", false, tower.DatasetProps{})...)
	ts.fake.Set(runner.Result{}, plain...)
	w := ts.do("POST", "/dataset/create", url.Values{"parent": {"nvme"}, "name": {"media"}}, true)
	if errOf(t, w) != "" || runs(ts, plain) == 0 {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
	if u, _ := url.Parse(location(w)); u.Path != "/storage" || u.Query().Get("msg") != "created nvme/media" {
		t.Fatalf("redirect %q", location(w))
	}
	if !audited(ts, "password dataset-create nvme/media -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}

	enc := locked(tower.ArgvCreateDataset("nvme/vault", true, tower.DatasetProps{})...)
	ts.fake.Set(runner.Result{}, enc...)
	w = ts.do("POST", "/dataset/create", url.Values{"parent": {"nvme"}, "name": {"vault"}, "passphrase": {"s3cret-s3cret"}, "passphrase2": {"s3cret-s3cret"}}, true)
	if errOf(t, w) != "" || string(ts.fake.Stdin(enc...)) != "s3cret-s3cret\n" {
		t.Fatalf("encrypted: err %q stdin %q", errOf(t, w), ts.fake.Stdin(enc...))
	}
	if c := argvMentions(ts, "s3cret"); c != nil {
		t.Fatalf("passphrase left the stdin: %q", c)
	}

	tuned := locked(tower.ArgvCreateDataset("nvme/photos", false, tower.DatasetProps{Compression: "lz4", RecordSize: "1M"})...)
	ts.fake.Set(runner.Result{}, tuned...)
	w = ts.do("POST", "/dataset/create", url.Values{"parent": {"nvme"}, "name": {"photos"}, "compression": {"lz4"}, "recordsize": {"1M"}}, true)
	if errOf(t, w) != "" || runs(ts, tuned) == 0 {
		t.Fatalf("tuned: err %q calls %q", errOf(t, w), ts.fake.Calls())
	}

	before := len(ts.fake.Calls())
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"parent": {"nvme"}, "name": {"x"}, "compression": {"gzip-9"}}, `compression "gzip-9" is not one towerui offers`},
		{url.Values{"parent": {"nvme"}, "name": {"x"}, "recordsize": {"2M"}}, `record size "2M" is not one towerui offers`},
		{url.Values{"parent": {"nvme"}, "name": {"vault"}, "passphrase": {"one-two-three"}, "passphrase2": {"one-two-four"}}, "differ"},
		{url.Values{"parent": {"nvme"}, "name": {"vault"}, "passphrase": {"short"}, "passphrase2": {"short"}}, "8 characters"},
		{url.Values{"parent": {"nvme"}, "name": {"vms"}}, "already exists"},
		{url.Values{"parent": {"nvme/vms"}, "name": {"x"}}, "VMs' tree"},
		{url.Values{"parent": {"hdd/backups"}, "name": {"x"}}, "replica"},
		{url.Values{"parent": {"nvme"}, "name": {"bad name"}}, "invalid dataset name"},
	} {
		w := ts.do("POST", "/dataset/create", c.form, true)
		if !strings.Contains(errShown(t, w), c.want) {
			t.Errorf("%v: err %q, want %q", c.form, errShown(t, w), c.want)
		}
	}
	for _, c := range ts.fake.Calls()[before:] {
		if slices.Contains(c, "create") {
			t.Fatalf("zfs create ran on a refused form: %q", c)
		}
	}
}

// Where the new dataset would mount, and whether a share's folder is under or over that path, come
// from the mounts: without them a create is refused before anything runs under Tower's lock.
func TestDatasetCreateRefusedWithoutTheMounts(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("no mounts")}, tower.ArgvMounts...)
	w := ts.do("POST", "/dataset/create", url.Values{"parent": {"nvme"}, "name": {"media"}}, true)
	if !strings.Contains(errShown(t, w), "Tower's mounts could not be read completely") || ranUnderLock(ts) {
		t.Fatalf("err %q calls %q", errShown(t, w), ts.fake.Calls())
	}
}

// A New dataset form that Tower's state or zfs refused comes back filled in at the top of Storage,
// but for its passphrase, which is asked for again.
func TestDatasetCreateRefusedKeepsTheForm(t *testing.T) {
	const pass = "correct horse"
	form := func(extra url.Values) url.Values {
		f := url.Values{"parent": {"hdd"}, "name": {"films"}, "compression": {"zstd"}, "recordsize": {"1M"}}
		maps.Copy(f, extra)
		return f
	}
	card := func(t *testing.T, ts *testServer, f url.Values, wantErr string) string {
		t.Helper()
		w := ts.do("POST", "/dataset/create", f, true)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(errShown(t, w), wantErr) || !strings.Contains(body, `<a class="refresh" href="/storage">`) {
			t.Fatalf("%d %q", w.Code, errShown(t, w))
		}
		if strings.Contains(body, pass) {
			t.Error("the passphrase is on the page")
		}
		_, c, ok := strings.Cut(body, `<section class="card retry">`)
		if c, _, _ = strings.Cut(c, "</section>"); !ok {
			t.Fatalf("no form again:\n%s", body)
		}
		for _, want := range []string{`<option selected>hdd</option>`, `value="films"`, `<option value="zstd" selected>`, `<option value="1M" selected>`} {
			if !strings.Contains(c, want) {
				t.Errorf("the form lost %q:\n%s", want, c)
			}
		}
		return c
	}
	ts := newTestServer(t)
	c := card(t, ts, form(url.Values{"passphrase": {pass}, "passphrase2": {"correct hose"}}), "differ")
	if strings.Count(c, " required>") != 2 || !strings.Contains(c, "Passphrase (type it again)") || ranUnderLock(ts) {
		t.Errorf("the passphrase is not asked for again:\n%s", c)
	}
	argv := locked(tower.ArgvCreateDataset("hdd/films", false, tower.DatasetProps{Compression: "zstd", RecordSize: "1M"})...)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("cannot create 'hdd/films': out of space")}, argv...)
	if c := card(t, ts, form(nil), "out of space"); !strings.Contains(c, "Passphrase (optional)") {
		t.Errorf("a plain dataset now needs a passphrase:\n%s", c)
	}
	// A parent that is not offered any more stays chosen, so that the form does not turn to another.
	f := form(nil)
	f.Set("parent", "hdd/gone")
	if body := ts.do("POST", "/dataset/create", f, true).Body.String(); !strings.Contains(body, `<option selected>hdd/gone</option>`) {
		t.Errorf("the form lost its parent:\n%s", body)
	}
	if body := pageOf(t, ts, "/storage"); strings.Contains(body, `class="card retry"`) || strings.Contains(body, " selected>") {
		t.Error("Storage itself shows the refused form")
	}
}

func TestStorageShowsDeleteOnlyWhereAllowed(t *testing.T) {
	ts := newTestServer(t)
	addDataset(ts)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	id := "del-nvme%2Fdata"
	for _, want := range []string{
		`<button class="link ic del" popovertarget="` + id + `" title="Delete" aria-label="Delete nvme/data">`,
		`<div class="modal narrow" id="` + id + `" popover>`, `<h3>Delete nvme/data</h3>`,
		`Type <b>nvme/data</b> to confirm`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("storage lacks %q", want)
		}
	}
	if n := strings.Count(body, `action="/dataset/delete"`); n != 1 {
		t.Errorf("%d delete forms; only nvme/data may go (not the pools, the VMs' datasets, the replica, towerOS's nvme/sys, the shared hdd/tank or hdd/studio, which holds the folder share Frames)", n)
	}
}

// A typed-back confirmation is one field everywhere: the browser neither fills it in nor
// capitalises it, an empty one is not sent, and it takes the focus only where its panel opens on
// it (a dataset's delete), not in Tower's power panel, which opens on its two folds.
func TestConfirmField(t *testing.T) {
	ts := newTestServer(t)
	addDataset(ts)
	setDominfo(ts, "puck.v2", "shut off") // so Tower's panel offers its forms
	const field = `<input name="confirm" autocomplete="off" autocapitalize="off" required`
	for _, c := range []struct{ path, panel, want string }{
		{"/storage", `id="del-nvme%2Fdata" popover>`, field + ` autofocus>`},
		{"/", `id="tower-power" popover>`, field + `>`},
	} {
		body := ts.do("GET", c.path, nil, true).Body.String()
		_, panel, ok := strings.Cut(body, c.panel)
		form, _, _ := strings.Cut(panel, "</form>")
		if !ok || !strings.Contains(form, c.want) {
			t.Errorf("%s: the panel's confirm field is not %q:\n%s", c.path, c.want, form)
		}
	}
}

func TestDatasetDelete(t *testing.T) {
	ts := newTestServer(t)
	addDataset(ts)
	ds := "nvme/data"
	ts.fake.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo(ds, "ui-20261010-1100")...)
	argv := locked(tower.ArgvDestroyRecursive(ds)...)
	ts.fake.Set(runner.Result{}, argv...)

	w := ts.do("POST", "/dataset/delete", url.Values{"dataset": {ds}, "confirm": {"nvme/dat"}}, true)
	if !strings.Contains(errOf(t, w), "to confirm") || runs(ts, argv) > 0 {
		t.Fatalf("near miss: %q", errOf(t, w))
	}
	w = ts.do("POST", "/dataset/delete", url.Values{"dataset": {"nvme/vms/gateway"}, "confirm": {"nvme/vms/gateway"}}, true)
	if !strings.Contains(errOf(t, w), "gateway boots from") || runs(ts, locked(tower.ArgvDestroyRecursive("nvme/vms/gateway")...)) > 0 {
		t.Fatalf("vm dataset: %q", errOf(t, w))
	}

	// A snapshot with a clone pins the dataset.
	ts.fake.Set(runner.Result{Stdout: []byte("nvme/copy\n0\n")}, tower.ArgvSnapInfo(ds, "ui-20261010-1100")...)
	w = ts.do("POST", "/dataset/delete", url.Values{"dataset": {ds}, "confirm": {ds}}, true)
	if !strings.Contains(errOf(t, w), "clone") || runs(ts, argv) > 0 {
		t.Fatalf("clone: %q", errOf(t, w))
	}
	ts.fake.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo(ds, "ui-20261010-1100")...)

	w = ts.do("POST", "/dataset/delete", url.Values{"dataset": {ds}, "confirm": {ds}}, true)
	if errOf(t, w) != "" || runs(ts, argv) == 0 {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
	if u, _ := url.Parse(location(w)); u.Path != "/storage" || u.Query().Get("msg") != "deleted nvme/data" {
		t.Fatalf("redirect %q", location(w))
	}
	if !audited(ts, "password dataset-delete nvme/data -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
}

// zfs destroys the snapshots before the held one and then fails: a hold is refused before anything
// goes, whether the files are kept or not.
func TestDatasetDeleteRefusesAHeldSnapshot(t *testing.T) {
	ds := "nvme/data"
	for keep, argv := range map[string][]string{
		"":   locked(tower.ArgvDestroyRecursive(ds)...),
		"on": tower.ArgvStartJob(tower.ArgvDatasetMerge(ds, "/mnt/nvme/data", "/mnt/nvme")),
	} {
		ts := newTestServer(t)
		addDataset(ts)
		ts.fake.Set(runner.Result{Stdout: []byte("-\n1\n")}, tower.ArgvSnapInfo(ds, "ui-20261010-1100")...)
		ts.fake.Set(runner.Result{}, argv...)
		w := ts.do("POST", "/dataset/delete", url.Values{"dataset": {ds}, "confirm": {ds}, "keep": {keep}}, true)
		if got, want := errOf(t, w), "nvme/data@ui-20261010-1100 has 1 hold(s); release them first"; got != want || runs(ts, argv) > 0 {
			t.Errorf("keep %q: err %q, want %q; the delete ran %d times", keep, got, want, runs(ts, argv))
		}
	}
}

func TestDeletePanelOffersKeepingFiles(t *testing.T) {
	ts := newTestServer(t)
	addDataset(ts)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	for _, want := range []string{
		`<label class="check"><input type="checkbox" name="keep"> Keep its files: they are moved into nvme (/mnt/nvme/data stays a plain directory) before the dataset goes, and can be read but not changed meanwhile</label>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("storage lacks %q", want)
		}
	}
}

func TestDatasetDeleteKeepingFilesStartsJob(t *testing.T) {
	ts := newTestServer(t)
	addDataset(ts)
	ds := "nvme/data"
	ts.fake.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo(ds, "ui-20261010-1100")...)
	launch := tower.ArgvStartJob(tower.ArgvDatasetMerge(ds, "/mnt/nvme/data", "/mnt/nvme"))
	ts.fake.Set(runner.Result{}, launch...)
	w := ts.do("POST", "/dataset/delete", url.Values{"dataset": {ds}, "confirm": {ds}, "keep": {"on"}}, true)
	if errOf(t, w) != "" || !strings.HasPrefix(location(w), "/job") || runs(ts, launch) == 0 {
		t.Fatalf("err %q location %q calls %q", errOf(t, w), location(w), ts.fake.Calls())
	}
	if runs(ts, locked(tower.ArgvDestroyRecursive(ds)...)) > 0 {
		t.Fatal("the plain destroy ran as well")
	}
	if !audited(ts, "password dataset-delete nvme/data -> started") {
		t.Fatalf("not audited as started: %q", ts.fake.Calls())
	}
	// A VM's dataset is refused before any job starts.
	w = ts.do("POST", "/dataset/delete", url.Values{"dataset": {"nvme/vms/gateway"}, "confirm": {"nvme/vms/gateway"}, "keep": {"on"}}, true)
	if !strings.Contains(errOf(t, w), "gateway boots from") {
		t.Fatalf("vm dataset: %q", errOf(t, w))
	}
}

// A malformed name is refused before anything runs and audited like any other refusal: whatever was
// typed, line breaks included, is escaped, so the audit stays one line.
func TestDatasetCreateAuditsAMalformedName(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("POST", "/dataset/create", url.Values{"parent": {"nvme"}, "name": {"bad\nname"}}, true)
	if !strings.Contains(errOf(t, w), "invalid dataset name") {
		t.Fatalf("err %q", errOf(t, w))
	}
	want := `password dataset-create "nvme/bad\nname" -> refused: invalid dataset name "bad\nname" (letters, digits, . _ -; no spaces; 64 at most)`
	if c := ts.fake.Calls(); len(c) != 1 || !audited(ts, want) {
		t.Fatalf("calls %q, want only %q", c, want)
	}
}

// The kind icon reads the mounted state, not the mountpoint property: nvme/vms has one and is not
// mounted, so its folder is dashed; nvme/data is mounted and its folder names where.
func TestMountedTagIsTheMountedState(t *testing.T) {
	ts := newTestServer(t)
	addDataset(ts)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	if !strings.Contains(body, `<h3>`+fsAt("/mnt/nvme/data")+`nvme/data`) {
		t.Error("nvme/data's folder does not say where it is mounted")
	}
	if !strings.Contains(body, `<h3>`+fsOff+`nvme/vms</h3>`) {
		t.Error("nvme/vms is not mounted (canmount=off) but its folder says it is")
	}
	if strings.Contains(body, `>mounted<`) {
		t.Error("a heading still spells out mounted")
	}
}
