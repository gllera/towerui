package web

import (
	"context"
	"html"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// errShown is the error the operator sees: the redirect's err, or the page's error banner when the
// handler re-rendered the form with the operator's text kept.
func errShown(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	if w.Code == 303 {
		return errOf(t, w)
	}
	m := bannerRe.FindStringSubmatch(w.Body.String())
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}

var bannerRe = regexp.MustCompile(`<p class="banner err">(.*?)</p>`)

func setISOs(ts *testServer) {
	ts.fake.Set(runner.Result{Stdout: []byte("ubuntu-26.04.1-desktop-amd64.iso\nvirtio-win-0.1.266-1.iso\n")}, "ls", "-1", "/mnt/hdd/isos")
}

// scriptCalls returns the locked script runs whose $0 is marker (towerui-create, towerui-copy, …).
func scriptCalls(ts *testServer, marker string) [][]string {
	var out [][]string
	for _, c := range ts.fake.Calls() {
		if len(c) > 7 && c[3] == "towerui-lock" && c[7] == marker {
			out = append(out, c)
		}
	}
	return out
}

// answerScript makes every locked script run with $0 == marker return res, and records its stdin.
func answerScript(ts *testServer, marker string, res runner.Result) {
	prev := ts.fake.Func
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 7 && argv[3] == "towerui-lock" && argv[7] == marker {
			return res, true, nil
		}
		if prev != nil {
			return prev(ctx, argv)
		}
		return runner.Result{}, false, nil
	}
}

// defined makes the status reads for a new, shut-off VM answer with xml.
func defined(ts *testServer, name, xml string) {
	ts.fake.Set(runner.Result{Stdout: []byte(xml)}, tower.ArgvDumpXML(name)...)
	ts.fake.Set(runner.Result{Stdout: []byte("Name:           " + name + "\nState:          shut off\nAutostart:      disable\n")}, tower.ArgvDominfo(name)...)
}

var newForm = url.Values{"name": {"ui-test"}, "memory": {"4"}, "vcpus": {"2"}, "disk": {"20"}, "iso": {"ubuntu-26.04.1-desktop-amd64.iso"}}

func TestNewVMPageListsISOs(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	w := ts.do("GET", "/vm/new", nil, true)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "ubuntu-26.04.1-desktop-amd64.iso") || !strings.Contains(body, "virtio-win-0.1.266-1.iso") || strings.Contains(body, "<textarea") {
		t.Fatalf("code %d body %s", w.Code, body)
	}
}

// An ISO whose name New VM does not take is named, with what is wrong with it: the page does not say
// that there is none.
func TestNewVMPageNamesTheISOsItSkips(t *testing.T) {
	ts := newTestServer(t)
	for _, c := range []struct{ list, want, not string }{
		{"Win11 (1).iso\nBOOT.ISO\n", "BOOT.ISO and Win11 (1).iso in /mnt/hdd/isos are not offered because of their names", "There is no ISO"},
		{"a.iso\nWin11 (1).iso\n", "Win11 (1).iso in /mnt/hdd/isos is not offered because of its name", "There is no ISO"},
		{"a.iso\n", `<option value="a.iso">`, "not offered"},
		{"notes.txt\n", "There is no ISO in /mnt/hdd/isos on Tower to boot from", "not offered"},
	} {
		ts.fake.Set(runner.Result{Stdout: []byte(c.list)}, "ls", "-1", "/mnt/hdd/isos")
		page := ts.do("GET", "/vm/new", nil, true).Body.String()
		preview := ts.do("POST", "/vm/new/preview", url.Values{"name": {"no good"}}, true).Body.String() // the form again
		for where, body := range map[string]string{"page": page, "refused preview": preview} {
			if !strings.Contains(body, c.want) || strings.Contains(body, c.not) {
				t.Errorf("%q, %s: want %q and not %q in\n%s", c.list, where, c.want, c.not, body)
			}
		}
	}
}

func TestNewVMPreviewShowsXML(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	w := ts.do("POST", "/vm/new/preview", newForm, true)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `<textarea name="xml"`) || !strings.Contains(body, "&lt;name&gt;ui-test&lt;/name&gt;") || !strings.Contains(body, "/mnt/hdd/isos/ubuntu-26.04.1-desktop-amd64.iso") {
		t.Fatalf("code %d body %s", w.Code, body)
	}
	for _, h := range []string{`name="name" value="ui-test"`, `name="memory" value="4"`, `name="vcpus" value="2"`, `name="disk" value="20"`, `name="iso" value="ubuntu-26.04.1-desktop-amd64.iso"`} {
		if !strings.Contains(body, h) {
			t.Errorf("missing hidden field %s", h)
		}
	}
	if strings.Contains(body, `name="passphrase"`) {
		t.Fatal("passphrase inputs on an unencrypted preview")
	}
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("encrypt", "on")
	body = ts.do("POST", "/vm/new/preview", f, true).Body.String()
	if strings.Count(body, `type="password"`) != 2 || !strings.Contains(body, `name="encrypt" value="on"`) {
		t.Fatalf("encrypted preview: %s", body)
	}
}

func TestNewVMPreviewRefusesBadForm(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	f := url.Values{"name": {"Desktop 12"}, "memory": {"4"}, "vcpus": {"2"}, "disk": {"20"}}
	w := ts.do("POST", "/vm/new/preview", f, true)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "invalid VM name") || !strings.Contains(body, `value="Desktop 12"`) || strings.Contains(body, "<textarea") {
		t.Fatalf("bad name: code %d body %s", w.Code, body)
	}
	f = url.Values{"name": {"ui-test"}, "memory": {"4"}, "vcpus": {"99"}, "disk": {"20"}}
	if body := ts.do("POST", "/vm/new/preview", f, true).Body.String(); !strings.Contains(body, "vCPUs") {
		t.Fatalf("vcpus: %s", body)
	}
	f = url.Values{"name": {"ui-test"}, "memory": {"4"}, "vcpus": {"2"}, "disk": {"20"}, "iso": {"../etc/passwd"}}
	if body := ts.do("POST", "/vm/new/preview", f, true).Body.String(); !strings.Contains(body, "ISO") {
		t.Fatalf("iso: %s", body)
	}
}

func blank(enc bool) string {
	return tower.BlankXML(tower.BlankSpec{Name: "ui-test", MemoryGiB: 4, VCPUs: 2, ISO: "/mnt/hdd/isos/ubuntu-26.04.1-desktop-amd64.iso"})
}

func TestNewVMCreate(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	answerScript(ts, "towerui-create", runner.Result{Stdout: []byte("DONE\n")})
	defined(ts, "ui-test", blank(false))
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", blank(false))
	w := ts.do("POST", "/vm/new", f, true)
	if w.Code != 303 || errOf(t, w) != "" || !strings.HasPrefix(w.Header().Get("Location"), "/?") {
		t.Fatalf("code %d loc %q err %q", w.Code, w.Header().Get("Location"), errShown(t, w))
	}
	calls := scriptCalls(ts, "towerui-create")
	if len(calls) != 1 || !slices.Equal(calls[0][8:], []string{"ui-test", "21474836480", "0", "/mnt/hdd/isos/ubuntu-26.04.1-desktop-amd64.iso", "new"}) {
		t.Fatalf("create calls %q", calls)
	}
	if got := string(ts.fake.Stdin(calls[0]...)); got != blank(false) {
		t.Fatalf("stdin %q", got)
	}
	if !audited(ts, "password vm-create ui-test -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
}

// A new VM keeps the <uuid> its XML gives (a VM brought back with its vTPM state) when no VM on
// Tower has it; one that another VM has is refused before anything runs under Tower's lock.
func TestNewVMCreateKeepsAFreeUUID(t *testing.T) {
	withUUID := func(u string) string {
		return strings.Replace(blank(false), "<name>ui-test</name>", "<name>ui-test</name>\n  <uuid>"+u+"</uuid>", 1)
	}
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	ts := newTestServer(t)
	setISOs(ts)
	answerScript(ts, "towerui-create", runner.Result{Stdout: []byte("DONE\n")})
	x := withUUID("0e6bd1b1-5a7c-4f27-9a3c-6c0e9d1f2a10")
	defined(ts, "ui-test", x)
	f.Set("xml", x)
	if w := ts.do("POST", "/vm/new", f, true); w.Code != 303 || errOf(t, w) != "" {
		t.Fatalf("a free UUID: code %d err %q", w.Code, errShown(t, w))
	}
	calls := scriptCalls(ts, "towerui-create")
	if len(calls) != 1 || string(ts.fake.Stdin(calls[0]...)) != x {
		t.Fatalf("create calls %q", calls)
	}
	ts = newTestServer(t)
	setISOs(ts)
	answerScript(ts, "towerui-create", runner.Result{Stdout: []byte("DONE\n")})
	gw := tower.DomainUUID(towertest.DumpXML["gateway"])
	f.Set("xml", withUUID(gw))
	if w := ts.do("POST", "/vm/new", f, true); !strings.Contains(errShown(t, w), "gateway has the UUID "+gw+" already") || ranUnderLock(ts) {
		t.Fatalf("gateway's UUID: err %q calls %q", errShown(t, w), ts.fake.Calls())
	}
}

func TestNewVMCreateEncryptedPassphraseOnStdinOnly(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	answerScript(ts, "towerui-create", runner.Result{})
	defined(ts, "ui-test", blank(true))
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", blank(true))
	f.Set("encrypt", "on")
	f.Set("passphrase", "pw-secret")
	f.Set("passphrase2", "pw-secret")
	w := ts.do("POST", "/vm/new", f, true)
	if errShown(t, w) != "" {
		t.Fatalf("err %q", errShown(t, w))
	}
	calls := scriptCalls(ts, "towerui-create")
	if len(calls) != 1 || calls[0][10] != "1" {
		t.Fatalf("calls %q", calls)
	}
	if got := string(ts.fake.Stdin(calls[0]...)); !strings.HasPrefix(got, "pw-secret\n<domain") {
		t.Fatalf("stdin %q", got)
	}
	if c := argvMentions(ts, "pw-secret"); c != nil {
		t.Fatalf("passphrase in argv: %q", c)
	}
	before := len(scriptCalls(ts, "towerui-create"))
	f.Set("passphrase2", "other")
	if w := ts.do("POST", "/vm/new", f, true); !strings.Contains(errShown(t, w), "passphrases differ") {
		t.Fatalf("mismatch: %q", errShown(t, w))
	}
	f.Set("passphrase", "")
	f.Set("passphrase2", "")
	if w := ts.do("POST", "/vm/new", f, true); !strings.Contains(errShown(t, w), "passphrase") {
		t.Fatalf("empty: %q", errShown(t, w))
	}
	if len(scriptCalls(ts, "towerui-create")) != before {
		t.Fatal("a refused create ran the script")
	}
}

func TestNewVMCreateRefusesEditedName(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	answerScript(ts, "towerui-create", runner.Result{})
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", strings.Replace(blank(false), "<name>ui-test</name>", "<name>other</name>", 1))
	w := ts.do("POST", "/vm/new", f, true)
	if !strings.Contains(errShown(t, w), `the XML names "other"`) || len(scriptCalls(ts, "towerui-create")) != 0 {
		t.Fatalf("err %q calls %q", errShown(t, w), scriptCalls(ts, "towerui-create"))
	}
	f.Set("xml", strings.Replace(blank(false), "/dev/zvol/nvme/vms/ui-test/disk0", "/dev/zvol/nvme/vms/puck/disk0", 1))
	if w := ts.do("POST", "/vm/new", f, true); !strings.Contains(errShown(t, w), "disk") || len(scriptCalls(ts, "towerui-create")) != 0 {
		t.Fatalf("other disk: %q", errShown(t, w))
	}
}

func TestNewVMCreateScriptFailure(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	answerScript(ts, "towerui-create", runner.Result{Exit: 1, Stderr: []byte("FAILED: virsh define: error: bad; undone: nothing defined, nvme/vms/ui-test destroyed\n")})
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", blank(false))
	w := ts.do("POST", "/vm/new", f, true)
	if !strings.Contains(errShown(t, w), "undone: nothing defined") {
		t.Fatalf("code %d err %q", w.Code, errShown(t, w))
	}
	if audits(ts, "password vm-create ui-test -> failed:") == 0 {
		t.Fatalf("not audited as failed: %q", ts.fake.Calls())
	}
}

func TestCreateVMUndefinesUnparseable(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	answerScript(ts, "towerui-create", runner.Result{})
	defined(ts, "ui-test", "<domain type='kvm'>\n  <name>ui-test</name>\n  <devices><emulator>/usr/bin/qemu-system-x86_64</emulator></devices>\n</domain>\n") // no memory: unparseable
	prev := ts.fake.Func
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 4 && argv[3] == "towerui-lock" && (argv[4] == "zfs" || argv[4] == "sh") {
			return runner.Result{}, true, nil
		}
		return prev(ctx, argv)
	}
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", blank(false))
	w := ts.do("POST", "/vm/new", f, true)
	if e := errShown(t, w); !strings.Contains(e, "could not be parsed") || !strings.Contains(e, "removed again") {
		t.Fatalf("err %q", e)
	}
	if !ran(ts, tower.ArgvUndoCreate("ui-test", false)...) {
		t.Fatalf("not undone: %q", ts.fake.Calls())
	}
}

// A create undone after an unparseable definition is undone by the create's own undo, never by
// Delete: the VM never ran, and Delete would remove the vTPM state the operator restored under a
// kept <uuid> (tower.UndoCreate removes the NVRAM file the create made, whatever names it).
func TestCreateUndoIsNotDelete(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	defined(ts, "ui-test", "<domain type='kvm'>\n  <name>ui-test</name>\n  <devices><emulator>/usr/bin/qemu-system-x86_64</emulator></devices>\n</domain>\n") // no memory: unparseable
	var created atomic.Bool
	ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		switch {
		case len(argv) > 7 && argv[3] == "towerui-lock" && argv[7] == "towerui-create":
			created.Store(true)
			return runner.Result{}, true, nil
		case created.Load() && slices.Equal(argv, tower.ArgvVirshList):
			return runner.Result{Stdout: []byte(towertest.VirshListOut + "ui-test\n")}, true, nil
		case len(argv) > 4 && argv[3] == "towerui-lock" && (argv[4] == "zfs" || argv[4] == "sh"):
			return runner.Result{}, true, nil
		}
		return runner.Result{}, false, nil
	}
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", strings.Replace(blank(false), "<name>ui-test</name>", "<name>ui-test</name>\n  <uuid>6f1c1a52-2d1e-4c39-9a51-0c6b0d7e9f10</uuid>", 1))
	if e := errShown(t, ts.do("POST", "/vm/new", f, true)); !strings.Contains(e, "could not be parsed") || !strings.Contains(e, "was removed again") {
		t.Fatalf("err %q", e)
	}
	undo := scriptCalls(ts, "towerui-undo-create")
	if len(undo) != 1 || !slices.Equal(undo[0][8:], []string{"ui-test", "new"}) || len(scriptCalls(ts, "towerui-delete")) != 0 {
		t.Fatalf("undo %q, calls %q", undo, ts.fake.Calls())
	}
}

func TestNewVMCreateHoldsMutex(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	answerScript(ts, "towerui-create", runner.Result{})
	ts.actMu.Lock()
	defer ts.actMu.Unlock()
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", blank(false))
	w := ts.do("POST", "/vm/new", f, true)
	if !strings.Contains(errShown(t, w), "another action is running") || len(scriptCalls(ts, "towerui-create")) != 0 {
		t.Fatalf("err %q", errShown(t, w))
	}
}

// winXML is a full definition for Desktop 11 (puck's real one renamed onto Desktop 11's file disk).
func winXML(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../tower/testdata/dumpxml-puck-full.xml")
	if err != nil {
		t.Fatal(err)
	}
	x := strings.Replace(string(b), "<name>puck</name>", "<name>Desktop 11</name>", 1)
	x = strings.Replace(x, "<disk type='block' device='disk'>", "<disk type='file' device='disk'>", 1)
	x = strings.Replace(x, "<source dev='/dev/zvol/nvme/vms/puck/disk0'/>", "<source file='/mnt/nvme/vms/Desktop 11/vdisk1.img'/>", 1)
	return strings.Replace(x, "puck_VARS.fd", "Desktop 11_VARS.fd", 1)
}

func setWinXML(ts *testServer, t *testing.T) string {
	x := winXML(t)
	ts.fake.Set(runner.Result{Stdout: []byte(x)}, tower.ArgvDumpXMLSecure("Desktop 11")...)
	return x
}

func TestCopyPage(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	setWinXML(ts, t)
	w := ts.do("GET", "/vm/Desktop%2011/copy", nil, true)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `<select name="iso"`) || !strings.Contains(body, "virtio-win-0.1.266-1.iso") ||
		!strings.Contains(body, "Desktop 11 passes through 0000:01:00.0, 0000:01:00.1, 0000:00:14.0, so the copy will too") {
		t.Fatalf("code %d body %s", w.Code, body)
	}
	if w := ts.do("GET", "/vm/nope/copy", nil, true); w.Code != 404 {
		t.Fatalf("unknown VM: %d", w.Code)
	}
}

func TestCopyPreview(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	setWinXML(ts, t)
	w := ts.do("POST", "/vm/Desktop%2011/copy/preview", url.Values{"name": {"win-next"}}, true)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `<textarea name="xml"`) || !strings.Contains(body, "&lt;name&gt;win-next&lt;/name&gt;") || !strings.Contains(body, "&lt;uuid&gt;") || strings.Contains(body, "&lt;mac ") {
		t.Fatalf("code %d body %s", w.Code, body)
	}
	if !strings.Contains(body, `name="uuid" value="`) || !strings.Contains(body, "slot=&#39;0x14&#39;") {
		t.Fatalf("uuid hidden field or hostdev missing: %s", body)
	}
	if body := ts.do("POST", "/vm/Desktop%2011/copy/preview", url.Values{"name": {"puck"}}, true).Body.String(); !strings.Contains(body, "exists") {
		t.Fatalf("taken name: %s", body)
	}
}

func copyForm(t *testing.T, ts *testServer, name, uuid, iso string) (url.Values, string) {
	t.Helper()
	x, _, err := tower.CopyXML(tower.CopySpec{Name: name, UUID: uuid, ISO: iso, SourceXML: winXML(t)})
	if err != nil {
		t.Fatal(err)
	}
	return url.Values{"name": {name}, "uuid": {uuid}, "xml": {x}}, x
}

const testUUID = "11111111-2222-4333-8444-555555555555"

func TestCopyCreate(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	setWinXML(ts, t)
	answerScript(ts, "towerui-copy", runner.Result{})
	f, x := copyForm(t, ts, "win-next", testUUID, "")
	defined(ts, "win-next", x)
	w := ts.do("POST", "/vm/Desktop%2011/copy", f, true)
	if w.Code != 303 || errOf(t, w) != "" || !strings.HasPrefix(w.Header().Get("Location"), "/?") {
		t.Fatalf("code %d loc %q err %q", w.Code, w.Header().Get("Location"), errShown(t, w))
	}
	calls := scriptCalls(ts, "towerui-copy")
	want := []string{"Desktop 11", "win-next", "nvme/vms/Desktop 11", "file", "ui-20261010-1200-2", "81efe34f-ffc2-47b3-acab-d6e3a5ab0430", testUUID}
	if len(calls) != 1 || !slices.Equal(calls[0][8:], want) {
		t.Fatalf("copy calls %q", calls)
	}
	if got := string(ts.fake.Stdin(calls[0]...)); got != x {
		t.Fatalf("stdin differs from the posted XML")
	}
	if !audited(ts, "password vm-copy win-next -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
	if u, _ := url.Parse(w.Header().Get("Location")); u.Query().Get("msg") != "win-next copied from Desktop 11" {
		t.Fatalf("no success message: %q", w.Header().Get("Location"))
	}
}

// The snapshot a copy is made from takes a name that no other VM's dataset has either: the source may
// be a copy itself, to be promoted when the VM it came from is deleted.
func TestCopySnapshotNameIsFreeOnEveryVM(t *testing.T) {
	ts := newTestServer(t)
	setWinXML(ts, t)
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.ZfsListOut + "nvme/vms/puck.v2@ui-20261010-1200-2\t0\t-\t0\t1791633600\t-\t-\t-\t-\n")}, tower.ArgvZfsList...)
	answerScript(ts, "towerui-copy", runner.Result{})
	f, x := copyForm(t, ts, "win-next", testUUID, "")
	defined(ts, "win-next", x)
	if w := ts.do("POST", "/vm/Desktop%2011/copy", f, true); errOf(t, w) != "" {
		t.Fatal(errShown(t, w))
	}
	if calls := scriptCalls(ts, "towerui-copy"); len(calls) != 1 || calls[0][12] != "ui-20261010-1200-3" {
		t.Fatalf("copy calls %q", calls)
	}
}

func TestCopyCreateRefusals(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	setWinXML(ts, t)
	answerScript(ts, "towerui-copy", runner.Result{})
	if w := ts.do("POST", "/vm/gateway/copy", url.Values{"name": {"gw-next"}, "uuid": {testUUID}, "xml": {"<domain/>"}}, true); !strings.Contains(errShown(t, w), "gateway is running") {
		t.Fatalf("running source: %q", errShown(t, w))
	}
	if w := ts.do("POST", "/vm/puck/copy", url.Values{"name": {"puck-next"}, "uuid": {testUUID}, "xml": {"<domain/>"}}, true); !strings.Contains(errShown(t, w), "locked") {
		t.Fatalf("locked source: %q", errShown(t, w))
	}
	f, _ := copyForm(t, ts, "win-next", testUUID, "")
	f.Set("uuid", "../../etc")
	if w := ts.do("POST", "/vm/Desktop%2011/copy", f, true); !strings.Contains(errShown(t, w), "UUID") {
		t.Fatalf("bad uuid: %q", errShown(t, w))
	}
	f, _ = copyForm(t, ts, "win-next", testUUID, "")
	f.Set("xml", strings.Replace(f.Get("xml"), "<name>win-next</name>", "<name>other</name>", 1))
	if w := ts.do("POST", "/vm/Desktop%2011/copy", f, true); !strings.Contains(errShown(t, w), `the XML names "other"`) {
		t.Fatalf("renamed: %q", errShown(t, w))
	}
	if len(scriptCalls(ts, "towerui-copy")) != 0 {
		t.Fatal("a refused copy ran the script")
	}
}

func TestCopyUnparseableIsDeleted(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	setWinXML(ts, t)
	answerScript(ts, "towerui-copy", runner.Result{})
	prev := ts.fake.Func
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 4 && argv[3] == "towerui-lock" && (argv[4] == "zfs" || argv[4] == "sh") {
			return runner.Result{}, true, nil
		}
		return prev(ctx, argv)
	}
	f, _ := copyForm(t, ts, "win-next", testUUID, "")
	defined(ts, "win-next", "<domain type='kvm'>\n  <name>win-next</name>\n  <devices><emulator>/usr/bin/qemu-system-x86_64</emulator></devices>\n</domain>\n")
	w := ts.do("POST", "/vm/Desktop%2011/copy", f, true)
	if e := errShown(t, w); !strings.Contains(e, "could not be parsed") || !strings.Contains(e, "removed again") {
		t.Fatalf("err %q", e)
	}
	if len(scriptCalls(ts, "towerui-delete")) != 1 || scriptCalls(ts, "towerui-delete")[0][8] != "win-next" {
		t.Fatalf("not deleted again: %q", ts.fake.Calls())
	}
}

// XML editor

func TestXMLPageShowsSecureDump(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	w := ts.do("GET", "/vm/Desktop%2011/xml", nil, true)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `<textarea name="xml"`) || !strings.Contains(body, "&lt;name&gt;Desktop 11&lt;/name&gt;") || !strings.Contains(body, ">Save<") {
		t.Fatalf("code %d body %s", w.Code, body)
	}
	if !ran(ts, tower.ArgvDumpXMLSecure("Desktop 11")...) && runs(ts, tower.ArgvDumpXMLSecure("Desktop 11")) == 0 {
		t.Fatalf("the secure dump was not read: %q (xml %d bytes)", ts.fake.Calls(), len(x))
	}
	if w := ts.do("GET", "/vm/nope/xml", nil, true); w.Code != 404 {
		t.Fatalf("unknown VM: %d", w.Code)
	}
}

func TestXMLPageReadOnlyForRunningAndProtected(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Stdout: []byte("<domain><name>gateway</name></domain>")}, tower.ArgvDumpXMLSecure("gateway")...)
	body := ts.do("GET", "/vm/gateway/xml", nil, true).Body.String()
	if !strings.Contains(body, "protected") || strings.Contains(body, ">Save<") {
		t.Fatalf("gateway: %s", body)
	}
	ts.fake.Set(runner.Result{Stdout: []byte("<domain><name>puck.v2</name></domain>")}, tower.ArgvDumpXMLSecure("puck.v2")...)
	body = ts.do("GET", "/vm/puck.v2/xml", nil, true).Body.String()
	if !strings.Contains(body, "shut it off") || strings.Contains(body, ">Save<") {
		t.Fatalf("running: %s", body)
	}
	if !strings.Contains(body, `<a class="btn" href="/">Back</a>`) {
		t.Fatalf("Back should lead to the overview: %s", body)
	}
}

func TestXMLSave(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	edited := strings.Replace(x, "<memory unit='KiB'>31457280</memory>", "<memory unit='KiB'>8388608</memory>", 1)
	answerScript(ts, "towerui-define", runner.Result{Stdout: []byte("/mnt/nvme/vms/Desktop 11/towerui-20261010-120000.xml\n")})
	ts.fake.Set(runner.Result{Stdout: []byte(edited)}, tower.ArgvDumpXML("Desktop 11")...)
	w := ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {edited}}, true)
	if w.Code != 303 || errOf(t, w) != "" || !strings.HasPrefix(w.Header().Get("Location"), "/?") {
		t.Fatalf("code %d loc %q err %q", w.Code, w.Header().Get("Location"), errShown(t, w))
	}
	calls := scriptCalls(ts, "towerui-define")
	if len(calls) != 1 || !slices.Equal(calls[0][8:], []string{"Desktop 11", "20261010-120000"}) {
		t.Fatalf("define calls %q", calls)
	}
	if got := string(ts.fake.Stdin(calls[0]...)); got != edited {
		t.Fatal("stdin differs from the posted XML")
	}
	if u, _ := url.Parse(w.Header().Get("Location")); !strings.Contains(u.Query().Get("msg"), "previous definition kept as /mnt/nvme/vms/Desktop 11/towerui-20261010-120000.xml") {
		t.Fatalf("msg %q", u.Query().Get("msg"))
	}
	if !audited(ts, "password vm-define Desktop 11 -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
}

func TestXMLSaveRefusals(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	answerScript(ts, "towerui-define", runner.Result{})
	cases := map[string]struct{ vm, xml, want string }{
		"renamed":   {"Desktop 11", strings.Replace(x, "<name>Desktop 11</name>", "<name>Desktop 12</name>", 1), `the XML names "Desktop 12"`},
		"0.0.0.0":   {"Desktop 11", strings.Replace(x, "</devices>", "<graphics type='vnc' listen='0.0.0.0'/></devices>", 1), "0.0.0.0"},
		"protected": {"gateway", strings.Replace(x, "<name>Desktop 11</name>", "<name>gateway</name>", 1), "protected"},
		"running":   {"puck.v2", strings.Replace(x, "<name>Desktop 11</name>", "<name>puck.v2</name>", 1), "shut it off"},
	}
	for k, c := range cases {
		w := ts.do("POST", "/vm/"+url.PathEscape(c.vm)+"/xml", url.Values{"xml": {c.xml}}, true)
		if !strings.Contains(errShown(t, w), c.want) {
			t.Errorf("%s: err %q", k, errShown(t, w))
		}
	}
	if len(scriptCalls(ts, "towerui-define")) != 0 {
		t.Fatal("a refused save ran the script")
	}
}

func TestXMLSaveRestoresWhenRereadFails(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	backup := "/mnt/nvme/vms/Desktop 11/towerui-20261010-120000.xml"
	// the definition turns unparseable only once the define has run: the fresh read before it is fine
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 7 && argv[3] == "towerui-lock" && argv[7] == "towerui-define" {
			ts.fake.Set(runner.Result{Stdout: []byte("<domain type='kvm'><name>Desktop 11</name><devices><emulator>/usr/bin/qemu-system-x86_64</emulator></devices></domain>")}, tower.ArgvDumpXML("Desktop 11")...)
			return runner.Result{Stdout: []byte(backup + "\n")}, true, nil
		}
		return runner.Result{}, false, nil
	}
	restore := tower.ArgvRestoreVM("Desktop 11", "20261010-120000", "an unparseable read-back")
	ts.fake.Set(runner.Result{}, locked(restore...)...)
	w := ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {x}}, true)
	if e := errShown(t, w); !strings.Contains(e, "could not be parsed") || !strings.Contains(e, "restored from "+backup) {
		t.Fatalf("err %q", e)
	}
	if !ran(ts, restore...) {
		t.Fatalf("backup not redefined: %q", ts.fake.Calls())
	}
}

// A restore runs as its own script under Tower's lock, which logs it in vm-zvol.log with why: here
// a read-back that failed (the VM may be fine, but the editor cannot tell). A restore Tower
// refuses says the previous definition was not restored and names the copy to define by hand.
func TestXMLSaveRestoreIsLoggedOnTower(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	backup := "/mnt/nvme/vms/Desktop 11/towerui-20261010-120000.xml"
	// the read-back right after each define fails; every other read of the definition answers
	var reread atomic.Bool
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		switch {
		case len(argv) > 7 && argv[3] == "towerui-lock" && argv[7] == "towerui-define":
			reread.Store(true)
			return runner.Result{Stdout: []byte(backup + "\n")}, true, nil
		case slices.Equal(argv, tower.ArgvDumpXML("Desktop 11")) && reread.CompareAndSwap(true, false):
			return runner.Result{Exit: 1, Stderr: []byte("error: failed to get domain 'Desktop 11'\n")}, true, nil
		}
		return runner.Result{}, false, nil
	}
	restore := tower.ArgvRestoreVM("Desktop 11", "20261010-120000", "a failed read-back")
	ts.fake.Set(runner.Result{}, locked(restore...)...)
	w := ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {x}}, true)
	if e := errShown(t, w); !strings.Contains(e, "could not be verified") || !strings.Contains(e, "the previous definition was restored from "+backup) {
		t.Fatalf("err %q", e)
	}
	if calls := scriptCalls(ts, "towerui-restore"); len(calls) != 1 || !slices.Equal(calls[0][8:], []string{"Desktop 11", "20261010-120000", "a failed read-back"}) {
		t.Fatalf("restore calls %q", calls)
	}
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("FAILED: virsh define: error: no such file\n")}, locked(restore...)...)
	w = ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {x}}, true)
	if e := errShown(t, w); !strings.Contains(e, "the previous definition could NOT be restored") || !strings.Contains(e, "FAILED: virsh define: error: no such file") || !strings.Contains(e, "define "+backup+" by hand") {
		t.Fatalf("failed restore: err %q", e)
	}
	if audits(ts, "password vm-define Desktop 11 -> failed: could not be verified") == 0 {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
}

func TestXMLSaveLibvirtErrorShown(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	answerScript(ts, "towerui-define", runner.Result{Exit: 1, Stderr: []byte("FAILED: virsh define: error: XML document failed to validate against schema; restored\n")})
	w := ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {x}}, true)
	if e := errShown(t, w); !strings.Contains(e, "failed to validate") || !strings.Contains(e, "restored") {
		t.Fatalf("err %q", e)
	}
	if audits(ts, "password vm-define Desktop 11 -> failed:") == 0 {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
}

// Delete

func deleteReady(ts *testServer, t *testing.T) {
	t.Helper()
	setWinXML(ts, t)
	ts.fake.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo("nvme/vms/Desktop 11", "cutover")...)
	ts.fake.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo("nvme/vms/Desktop 11", "ui-20261010-1200")...)
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 4 && argv[3] == "towerui-lock" && (argv[4] == "zfs" || argv[4] == "sh") {
			return runner.Result{}, true, nil
		}
		return runner.Result{}, false, nil
	}
}

func TestDeleteVM(t *testing.T) {
	ts := newTestServer(t)
	deleteReady(ts, t)
	w := ts.do("POST", "/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, true)
	if w.Code != 303 || errOf(t, w) != "" || !strings.HasPrefix(w.Header().Get("Location"), "/?") {
		t.Fatalf("code %d loc %q err %q", w.Code, w.Header().Get("Location"), errShown(t, w))
	}
	if u, _ := url.Parse(w.Header().Get("Location")); u.Query().Get("msg") != "Desktop 11 deleted" {
		t.Fatalf("msg %q", u.Query().Get("msg"))
	}
	if !ran(ts, tower.ArgvDeleteTail("Desktop 11", "81efe34f-ffc2-47b3-acab-d6e3a5ab0430", false)...) {
		t.Fatalf("calls %q", ts.fake.Calls())
	}
	saved, err := filepath.Glob(filepath.Join(ts.opt.StateDir, "deleted", "Desktop 11-*.xml"))
	if err != nil || len(saved) != 1 {
		t.Fatalf("saved definition: %v %v", saved, err)
	}
	b, _ := os.ReadFile(saved[0])
	fi, _ := os.Stat(saved[0])
	if !strings.Contains(string(b), "<name>Desktop 11</name>") || fi.Mode().Perm() != 0o600 {
		t.Fatalf("saved %q mode %o", saved[0], fi.Mode().Perm())
	}
	if !audited(ts, "password vm-delete Desktop 11 -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
}

// zfs destroys no snapshot that is held, and by then the definition, the NVRAM and the TPM state would
// be gone: a hold on any dataset of the VM is refused before anything goes, a clone's promote included.
func TestDeleteVMRefusesAHeldSnapshot(t *testing.T) {
	const ds = "nvme/vms/Desktop 11"
	for _, c := range []struct{ ds, snap string }{{ds, "ui-20261010-1200"}, {ds + "/disk0", "bk-20261010-013000"}} {
		ts := newTestServer(t)
		deleteReady(ts, t)
		ts.fake.Set(runner.Result{Stdout: []byte(towertest.ZfsListOut + ds + "/disk0\t0\t-\t0\t1791633600\t-\t-\t-\t-\n" + ds + "/disk0@bk-20261010-013000\t0\t-\t0\t1791633600\t-\t-\t-\t-\n")}, tower.ArgvZfsList...)
		ts.fake.Set(runner.Result{Stdout: []byte("nvme/vms/win-copy\n0\n")}, tower.ArgvSnapInfo(ds, "cutover")...)
		ts.fake.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo(ds+"/disk0", "bk-20261010-013000")...)
		ts.fake.Set(runner.Result{Stdout: []byte("-\n1\n")}, tower.ArgvSnapInfo(c.ds, c.snap)...)
		w := ts.do("POST", "/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, true)
		if e, want := errShown(t, w), c.ds+"@"+c.snap+" has 1 hold(s)"; !strings.HasPrefix(e, want) || strings.Contains(e, "by hand") {
			t.Errorf("err %q, want %q", e, want)
		}
		if ranUnderLock(ts) {
			t.Errorf("%s@%s is held and something ran on Tower: %q", c.ds, c.snap, ts.fake.Calls())
		}
		if saved, _ := filepath.Glob(filepath.Join(ts.opt.StateDir, "deleted", "*")); len(saved) != 0 {
			t.Errorf("nothing was deleted, and %q is kept", saved)
		}
	}
}

// A held snapshot that a clone was made from is not destroyed: the promote moves it to the clone, hold
// and all. One with no clone is, on the clone or with the VM, and so is one whose clone is the VM's own.
func TestDeleteVMKeepsAHeldOriginOnItsClone(t *testing.T) {
	const ds = "nvme/vms/Desktop 11"
	for name, c := range map[string]struct{ cutover, ui, held string }{
		"the origin":            {"-\n0\n", "nvme/vms/win-copy\n2\n", ""},
		"one older, pruned":     {"-\n1\n", "nvme/vms/win-copy\n0\n", "cutover"},
		"the clone is the VM's": {"-\n0\n", ds + "/data\n1\n", "ui-20261010-1200"},
		"one of the two is":     {"-\n0\n", "nvme/vms/win-copy," + ds + "/data\n1\n", "ui-20261010-1200"},
		"two clones, both kept": {"-\n0\n", "nvme/vms/win-copy,nvme/vms/win-two\n1\n", ""},
		"a name that starts so": {"-\n0\n", ds + " b\n1\n", ""},
	} {
		ts := newTestServer(t)
		deleteReady(ts, t)
		ts.fake.Set(runner.Result{Stdout: []byte(c.cutover)}, tower.ArgvSnapInfo(ds, "cutover")...)
		ts.fake.Set(runner.Result{Stdout: []byte(c.ui)}, tower.ArgvSnapInfo(ds, "ui-20261010-1200")...)
		for _, clone := range []string{"nvme/vms/win-copy", "nvme/vms/win-two", ds + " b"} {
			ts.fake.Set(runner.Result{Stdout: []byte(clone + "@cutover\t50\n" + clone + "@ui-20261010-1200\t100\n")}, tower.ArgvListSnapTxg(clone)...)
		}
		w := ts.do("POST", "/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, true)
		e := errShown(t, w)
		if c.held == "" && (errOf(t, w) != "" || len(scriptCalls(ts, "towerui-delete")) != 1) {
			t.Errorf("%s: err %q", name, e)
		}
		if c.held != "" && (!strings.HasPrefix(e, ds+"@"+c.held+" has 1 hold(s)") || ranUnderLock(ts)) {
			t.Errorf("%s: err %q", name, e)
		}
	}
}

func TestDeleteNearMissConfirmation(t *testing.T) {
	ts := newTestServer(t)
	deleteReady(ts, t)
	w := ts.do("POST", "/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 1"}}, true)
	if !strings.Contains(errShown(t, w), `type "Desktop 11" to confirm`) || len(scriptCalls(ts, "towerui-delete")) != 0 {
		t.Fatalf("err %q", errShown(t, w))
	}
}

func TestDeleteProtectedAndRunning(t *testing.T) {
	ts := newTestServer(t)
	deleteReady(ts, t)
	setDominfo(ts, "gateway", "shut off")
	if w := ts.do("POST", "/vm/gateway/delete", url.Values{"confirm": {"gateway"}}, true); !strings.Contains(errShown(t, w), "protected") {
		t.Fatalf("gateway: %q", errShown(t, w))
	}
	if w := ts.do("POST", "/vm/puck.v2/delete", url.Values{"confirm": {"puck.v2"}}, true); !strings.Contains(errShown(t, w), "shut it off") {
		t.Fatalf("puck.v2: %q", errShown(t, w))
	}
	if c := scriptCalls(ts, "towerui-delete"); len(c) != 0 {
		t.Fatalf("the delete ran: %q", c)
	}
}

func TestDeleteReportsPartialFailure(t *testing.T) {
	ts := newTestServer(t)
	deleteReady(ts, t)
	answerScript(ts, "towerui-delete", runner.Result{Exit: 1, Stdout: []byte("virsh undefine Desktop 11\nzfs destroy -r nvme/vms/Desktop 11\n"),
		Stderr: []byte("FAILED at zfs destroy -r nvme/vms/Desktop 11: cannot destroy 'nvme/vms/Desktop 11': dataset is busy\n")})
	w := ts.do("POST", "/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, true)
	e := errShown(t, w)
	if !strings.Contains(e, "FAILED at zfs destroy -r nvme/vms/Desktop 11") || !strings.Contains(e, "dataset is busy") ||
		!strings.Contains(e, "done so far: virsh undefine Desktop 11, zfs destroy -r nvme/vms/Desktop 11;") || !strings.Contains(e, "remains") {
		t.Fatalf("err %q", e)
	}
	if audits(ts, "password vm-delete Desktop 11 -> failed:") == 0 {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
}

// The tail's own refusal (the VM was started since the policy's check, or the nightly backup runs)
// touched nothing of the VM, so the operator is told what to do and delete it again, not to remove
// anything by hand: with no clone nothing ran before it, and a clone already promoted is not
// promoted again.
func TestDeleteRefusedOnTower(t *testing.T) {
	for _, c := range []struct {
		refusal string
		clone   bool
	}{
		{"REFUSED: Desktop 11 is not shut off (running); shut it off and delete it again", false},
		{"REFUSED: Desktop 11 is not shut off (running); shut it off and delete it again", true},
		{"REFUSED: the nightly VM backup (tower-vm-backup) is running; try again when it ends", false},
	} {
		clone := c.clone
		ts := newTestServer(t)
		deleteReady(ts, t)
		done := ""
		if clone {
			ts.fake.Set(runner.Result{Stdout: []byte("nvme/vms/win-copy\n0\n")}, tower.ArgvSnapInfo("nvme/vms/Desktop 11", "ui-20261010-1200")...)
			ts.fake.Set(runner.Result{Stdout: []byte("nvme/vms/win-copy@ui-20261010-1200\t100\n")}, tower.ArgvListSnapTxg("nvme/vms/win-copy")...)
			done = "; done so far: zfs promote nvme/vms/win-copy"
		}
		answerScript(ts, "towerui-delete", runner.Result{Exit: 2, Stderr: []byte(c.refusal + "\n")})
		w := ts.do("POST", "/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, true)
		if e := errShown(t, w); !strings.HasSuffix(e, "exit 2: "+c.refusal+done) || strings.Contains(e, "by hand") {
			t.Fatalf("clone %v: err %q", clone, e)
		}
		if audits(ts, "password vm-delete Desktop 11 -> failed:") == 0 {
			t.Fatalf("clone %v: not audited: %q", clone, ts.fake.Calls())
		}
	}
}

// A delete whose last step, the rmdir of the VM's folder, leaves files that are not the VM's says to look
// at them: it does not say, as after any other step, that what remains is to be removed.
func TestDeleteThatLeavesOthersFiles(t *testing.T) {
	const left = "the folder holds files that are not the VM's: look before you remove them"
	for last, byHand := range map[string]bool{"rmdir /mnt/nvme/vms/Desktop 11": false, "zfs destroy -r nvme/vms/Desktop 11": true} {
		ts := newTestServer(t)
		deleteReady(ts, t)
		answerScript(ts, "towerui-delete", runner.Result{Exit: 1, Stdout: []byte("virsh undefine Desktop 11\n" + last + "\n"),
			Stderr: []byte("FAILED at " + last + ": " + left + "\n")})
		e := errShown(t, ts.do("POST", "/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, true))
		if !strings.Contains(e, left) || !strings.Contains(e, "the definition is kept on this box") || strings.Contains(e, "must be removed by hand") != byHand {
			t.Errorf("after %q: err %q", last, e)
		}
	}
}

// Another action on Tower stops the delete before its next command, and so does a link that fails before
// it is sent: what the clones took is said, and nothing of the VM is gone, to be removed by hand.
func TestDeleteStoppedBeforeACommand(t *testing.T) {
	for at, done := range map[string]string{"towerui-promote": "", "towerui-delete": "; done so far: zfs promote nvme/vms/win-copy"} {
		for _, stopped := range []error{tower.ErrBusy, errNotSent} {
			ts := newTestServer(t)
			deleteReady(ts, t)
			ts.fake.Set(runner.Result{Stdout: []byte("nvme/vms/win-copy\n0\n")}, tower.ArgvSnapInfo("nvme/vms/Desktop 11", "ui-20261010-1200")...)
			ts.fake.Set(runner.Result{Stdout: []byte("nvme/vms/win-copy@ui-20261010-1200\t100\n")}, tower.ArgvListSnapTxg("nvme/vms/win-copy")...)
			answerScript(ts, at, runner.Result{Exit: tower.BusyExit})
			if stopped == errNotSent {
				unseen(ts, errNotSent, script(at))
			}
			w := ts.do("POST", "/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, true)
			if e, want := errShown(t, w), stopped.Error()+done; e != want {
				t.Errorf("%s: err %q, want %q", at, e, want)
			}
		}
	}
}

func TestDeleteSavesXMLBeforeTouchingTower(t *testing.T) {
	ts := newTestServer(t)
	deleteReady(ts, t)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("error: libvirt down")}, tower.ArgvDumpXMLSecure("Desktop 11")...)
	w := ts.do("POST", "/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, true)
	if !strings.Contains(errShown(t, w), "libvirt down") {
		t.Fatalf("err %q", errShown(t, w))
	}
	if ranUnderLock(ts) {
		t.Fatalf("a locked command ran: %q", ts.fake.Calls())
	}
}

func TestVMPanelOffersDelete(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/", nil, true).Body.String()
	if !strings.Contains(body, `action="/vm/Desktop%2011/delete"`) || !strings.Contains(body, "snapshots, protected ones included") {
		t.Fatalf("no delete form: %s", body)
	}
	if strings.Contains(body, `action="/vm/gateway/delete"`) {
		t.Fatal("gateway offers delete")
	}
}

// A copy's posted XML must carry the form's <uuid>, under which its TPM state is copied.
func TestCopyCreateRefusesUUIDMismatch(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	setWinXML(ts, t)
	answerScript(ts, "towerui-copy", runner.Result{})
	f, x := copyForm(t, ts, "win-next", testUUID, "")
	f.Set("xml", strings.Replace(x, "<uuid>"+testUUID+"</uuid>\n", "", 1))
	w := ts.do("POST", "/vm/Desktop%2011/copy", f, true)
	if !strings.Contains(errShown(t, w), "<uuid>") || len(scriptCalls(ts, "towerui-copy")) != 0 {
		t.Fatalf("err %q", errShown(t, w))
	}
}

func TestXMLSaveRefusesOtherUUID(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	answerScript(ts, "towerui-define", runner.Result{})
	w := ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {strings.Replace(x, "81efe34f-ffc2-47b3-acab-d6e3a5ab0430", testUUID, 1)}}, true)
	if !strings.Contains(errShown(t, w), "<uuid> must stay 81efe34f-ffc2-47b3-acab-d6e3a5ab0430") || len(scriptCalls(ts, "towerui-define")) != 0 {
		t.Fatalf("err %q", errShown(t, w))
	}
}

// A refusal or failure keeps the operator's text on the page instead of discarding it.
func TestXMLSaveKeepsTextOnRefusal(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	edited := strings.Replace(x, "</devices>", "<graphics type='vnc' listen='0.0.0.0'/>\n  </devices>", 1)
	w := ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {edited}}, true)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "0.0.0.0 is not allowed") || !strings.Contains(body, "listen=&#39;0.0.0.0&#39;") || !strings.Contains(body, ">Save<") {
		t.Fatalf("code %d body %s", w.Code, body)
	}
	if !audited(ts, "password vm-define Desktop 11 -> refused: 0.0.0.0 is not allowed: VNC must listen on 127.0.0.1") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
	// a libvirt rejection too
	answerScript(ts, "towerui-define", runner.Result{Exit: 1, Stderr: []byte("FAILED: virsh define: error: XML document failed to validate against schema; restored\n")})
	w = ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {x}}, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "failed to validate") || !strings.Contains(w.Body.String(), "&lt;name&gt;Desktop 11&lt;/name&gt;") {
		t.Fatalf("code %d body %s", w.Code, w.Body.String())
	}
}

func TestNewVMCreateKeepsPreviewOnRefusal(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", strings.Replace(blank(false), "<name>ui-test</name>", "<name>other</name>", 1))
	w := ts.do("POST", "/vm/new", f, true)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `the XML names &#34;other&#34;`) || !strings.Contains(body, "&lt;name&gt;other&lt;/name&gt;") || !strings.Contains(body, `name="name" value="ui-test"`) {
		t.Fatalf("code %d body %s", w.Code, body)
	}
}

// A re-read that fails for a transport reason is not a parse failure: the VM is kept and the
// operator told to check it, instead of a good VM being deleted.
func TestNewVMCreateUnverifiedIsKept(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	answerScript(ts, "towerui-create", runner.Result{})
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("error: failed to connect to the hypervisor")}, tower.ArgvDumpXML("ui-test")...)
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", blank(false))
	w := ts.do("POST", "/vm/new", f, true)
	e := errShown(t, w)
	if !strings.Contains(e, "could not be verified") || strings.Contains(e, "removed") {
		t.Fatalf("err %q", e)
	}
	for _, c := range ts.fake.Calls() {
		if slices.Contains(c, "undefine") {
			t.Fatalf("a good VM was deleted: %q", c)
		}
	}
}

// Tower unreachable at the fresh read: Create, Copy and Save re-render the form with the
// operator's text kept instead of redirecting it away, and nothing runs under Tower's lock.
func TestVMFormsKeepTextWhenTowerUnreachable(t *testing.T) {
	create := url.Values{}
	for k, v := range newForm {
		create[k] = v
	}
	create.Set("xml", strings.Replace(blank(false), "</domain>", "<!-- kept edit --></domain>", 1))
	for path, form := range map[string]url.Values{
		"/vm/new":               create,
		"/vm/Desktop%2011/copy": {"name": {"win-next"}, "uuid": {testUUID}, "xml": {"<domain><name>win-next</name><!-- kept edit --></domain>"}},
		"/vm/Desktop%2011/xml":  {"xml": {"<domain><name>Desktop 11</name><!-- kept edit --></domain>"}},
	} {
		ts := newTestServer(t)
		ts.fake.Func = func(context.Context, []string) (runner.Result, bool, error) {
			return runner.Result{}, true, runner.ErrTransport
		}
		w := ts.do("POST", path, form, true)
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, `<p class="banner err">Tower unreachable: `) || !strings.Contains(body, "&lt;!-- kept edit --&gt;") {
			t.Errorf("%s: code %d loc %q body %s", path, w.Code, location(w), body)
		}
		for _, c := range ts.fake.Calls() {
			if underTowerLock(c) {
				t.Errorf("%s ran %q", path, c)
			}
			if c[0] == "logger" { // nothing was decided or run, so nothing is audited
				t.Errorf("%s audited %q", path, c)
			}
		}
	}
}
