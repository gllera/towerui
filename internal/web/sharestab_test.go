package web

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// The Shares tab's icons as the template renders them: a window for SMB, a prompt for NFS, a pencil
// for a share's Edit panel, the share glyph struck through for a flagged share's Unshare panel.
const (
	smbSVG     = `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false"><rect x="3.5" y="4.5" width="17" height="15" rx="1.5"/><path d="M12 4.5v15M3.5 12h17"/></svg>`
	nfsSVG     = `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false"><rect x="3" y="4.5" width="18" height="15" rx="1.5"/><path d="M7 10l3 2.5L7 15M12.5 15H17"/></svg>`
	editSVG    = `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="M4 20h4L19 9l-4-4L4 16z"/><path d="M13.5 6.5l4 4"/></svg>`
	unshareSVG = `<svg viewBox="0 0 24 24" aria-hidden="true" focusable="false"><circle cx="18" cy="5" r="2.5"/><circle cx="6" cy="12" r="2.5"/><circle cx="18" cy="19" r="2.5"/><path d="M8.2 10.8l7.6-4.6M8.2 13.2l7.6 4.6M3 3l18 18"/></svg>`
)

// boundary is decision 3a's line, on the tab and in the New share form.
const boundary = `Shares on the same dataset are not walled off from each other: a share's access holds at its own entrance.`

// folderArgv is the locked folder share script call a share change or the sweep makes.
func folderArgv(proto, holder, key, value, folder, base, mode string, create bool, owner string) []string {
	file := tower.DefaultSMBFile
	if proto == "nfs" {
		file = tower.DefaultNFSFile
	}
	return locked(tower.ArgvShareFolder(proto, holder, key, value, file, folder, base, mode, create, owner, "", false)...)
}

// cuttingOff is argv, a folderArgv, as a change that also cuts off the clients share has.
func cuttingOff(argv []string, share string) []string {
	argv = slices.Clone(argv)
	argv[len(argv)-2] = share
	return argv
}

// takingBack is argv, a folderArgv, as a run that puts the previous file back when Tower rejects its.
func takingBack(argv []string) []string {
	argv = slices.Clone(argv)
	argv[len(argv)-1] = "1"
	return argv
}

// nfsFileOnly is the second run of a share change: the exports file, no record.
var nfsFileOnly = folderArgv("nfs", "", "", "", "", "", tower.ModeKeep, false, "")

// shareScripts lists the share script's runs so far, in order.
func shareScripts(ts *testServer) [][]string {
	var out [][]string
	for _, c := range ts.fake.Calls() {
		if slices.Contains(c, "towerui-share") {
			out = append(out, c)
		}
	}
	return out
}

// setFolders makes the folders round answer out for the fixture's two folders.
func setFolders(ts *testServer, out string) {
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvFolders(towertest.ShareFolders)...)
}

// unmountStudio makes hdd/studio a dataset that is not mounted (zfs list says no, /proc/mounts lacks it).
func unmountStudio(ts *testServer) {
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ZfsListOut,
		"hdd/studio\t2000000000000\t16306034241536\t2000000000000\t1791159950\t/mnt/hdd/studio\t-\t-\tyes\n",
		"hdd/studio\t2000000000000\t16306034241536\t2000000000000\t1791159950\t/mnt/hdd/studio\t-\t-\tno\n", 1))}, tower.ArgvZfsList...)
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.MountsOut,
		"hdd/studio /mnt/hdd/studio zfs rw,noatime,xattr,posixacl,casesensitive 0 0\n", "", 1))}, tower.ArgvMounts...)
}

func TestSharesInNav(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/", nil, true).Body.String()
	nav := body[strings.Index(body, `<nav class="tabs">`):strings.Index(body, `</nav>`)]
	last := -1
	for _, tab := range []string{`<a href="/" aria-current="page">Overview</a>`, `<a href="/storage">Storage</a>`, `<a href="/shares">Shares</a>`, `<a href="/logs">Logs</a>`, `<a href="/updates">Updates</a>`} {
		i := strings.Index(nav, tab)
		if i <= last {
			t.Fatalf("%q missing or out of order in %s", tab, nav)
		}
		last = i
	}
	if body := ts.do("GET", "/shares", nil, true).Body.String(); !strings.Contains(body, `<a href="/shares" aria-current="page">Shares</a>`) {
		t.Fatal("the Shares tab is not marked current on /shares")
	}
}

func TestSharesTab(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do("GET", "/shares", nil, true)
	body := w.Body.String()
	if w.Code != 200 {
		t.Fatalf("code %d: %s", w.Code, body)
	}
	for _, want := range []string{
		`<title>Shares · Tower</title>`,
		`<b>SMB</b> served`, `<b>NFS</b> not installed on Tower (nfs-utils): no NFS server`,
		// towerOS's own share: marked, its folder from the probe, SMB only, no actions.
		`<span class="name">studio <span class="tag">towerOS's</span></span><span class="folder">/mnt/hdd/studio</span><span class="protos">` +
			`<span class="ic proto smb info" tabindex="0" role="img" aria-label="SMB \\tower\studio: towerOS&#39;s own share">` + smbSVG +
			`<span class="tip"><span><b>SMB</b> \\tower\studio</span><span>towerOS&#39;s own share</span></span></span></span></section>`,
		// towerui's: the folder, an icon per protocol on, each with its connection string and
		// access in a tip (NFS faded: Tower serves no NFS), and the Edit panel's button.
		`<span class="led on info" tabindex="0" role="img" aria-label="served"><span class="tip"><span>served</span></span></span>` +
			`<span class="name">tank</span><span class="folder">/mnt/hdd/tank</span><span class="protos">` +
			`<span class="ic proto smb info" tabindex="0" role="img" aria-label="SMB \\tower\tank: anyone reads; studio writes">` + smbSVG +
			`<span class="tip"><span><b>SMB</b> \\tower\tank</span><span>anyone reads; studio writes</span></span></span>` +
			`<span class="ic proto nfs off info" tabindex="0" role="img" aria-label="NFS tower:/mnt/hdd/tank: for 192.0.2.0/24, read-write">` + nfsSVG +
			`<span class="tip"><span><b>NFS</b> tower:/mnt/hdd/tank</span><span>for 192.0.2.0/24, read-write</span><span>not served: NFS is not installed on Tower (nfs-utils): no NFS server</span></span></span></span>` +
			`<button class="link ic act" popovertarget="edit-tank" title="Edit tank" aria-label="Edit tank">` + editSVG + `</button>`,
		`<span class="name">Frames</span><span class="folder">/mnt/hdd/studio/Gallery Frames</span>`,
		`<span class="tip"><span><b>SMB</b> \\tower\Frames</span><span>anyone reads and writes</span></span>`,
		`<button class="link ic act" popovertarget="edit-frames" title="Edit Frames" aria-label="Edit Frames">` + editSVG + `</button>`,
		// The Edit panel: everything but the name and the folder, then Unshare.
		`<div class="modal narrow" id="edit-tank" popover>`, `<h3>Edit tank</h3>`,
		`<p class="muted">/mnt/hdd/tank, on hdd/tank</p>`,
		`<form method="post" action="/shares/edit" class="form">`, `<input type="hidden" name="holder" value="hdd/tank"><input type="hidden" name="key" value="tank">`,
		`<input type="checkbox" name="smb_on" value="1" checked>`, `<option value="guest-ro" selected>`, `name="users" value="studio"`,
		`<input type="checkbox" name="nfs_on" value="1" checked>`, `name="clients" value="192.0.2.0/24"`, `<option value="rw" selected>`,
		`<form method="post" action="/shares/unshare" class="form">`,
		// The Samba users line and its panel, as Storage had them.
		`<p class="readout samba"><span><b>Samba users</b></span><span>studio: password set (towerOS's)</span><button class="link" popovertarget="smbpasswd">Samba passwords</button></p>`,
		`<div class="modal narrow" id="smbpasswd" popover>`, `action="/shares/smbpasswd"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/shares lacks %q", want)
		}
	}
	if n := strings.Count(body, boundary); n != 2 {
		t.Errorf("the boundary line shows %d times, want 2 (the tab and the New share form)", n)
	}
	for _, gone := range []string{`popovertarget="edit-studio"`, `id="edit-studio"`, `class="tag bad"`, `/dataset/share`} {
		if strings.Contains(body, gone) {
			t.Errorf("/shares has %q", gone)
		}
	}
	if n := strings.Count(body, `action="/shares/edit"`); n != 2 {
		t.Errorf("%d edit forms, want 2 (tank, Frames)", n)
	}
	// a share with an owner says, in both protocols' access, whose the files written there are
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ShareRecordsOut, "name=tank path=. ", "name=tank path=. owner=studio ", 1))}, tower.ArgvShareRecords...)
	body = ts.do("GET", "/shares", nil, true).Body.String()
	for _, want := range []string{
		`<span class="tip"><span><b>SMB</b> \\tower\tank</span><span>anyone reads; studio writes; files belong to studio</span></span>`,
		`<span class="tip"><span><b>NFS</b> tower:/mnt/hdd/tank</span><span>for 192.0.2.0/24, read-write; files belong to studio</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/shares with tank owned by studio lacks %q", want)
		}
	}
}

func TestSharesNewPanel(t *testing.T) {
	ts := newTestServer(t)
	body := ts.do("GET", "/shares", nil, true).Body.String()
	i := strings.Index(body, `<div class="modal narrow" id="share-new" popover>`)
	if i < 0 || !strings.Contains(body, `<button class="link aside" popovertarget="share-new">New share</button>`) {
		t.Fatal("no New share panel, or nothing opens it")
	}
	panel := body[i:]
	panel = panel[:strings.Index(panel, "</form>")]
	for _, want := range []string{
		`<h3>New share</h3>`, `<form method="post" action="/shares/new" class="form">`,
		`<input name="name" autocomplete="off" autocapitalize="off" pattern="[A-Za-z0-9][A-Za-z0-9._\-]{0,79}" required autofocus>`,
		`<input name="path" list="share-folders"`, `created if it does not exist`,
		`<datalist id="share-folders"><option value="/mnt/hdd/studio"></datalist>`,
		`<select name="owner"><option value="" selected>nobody:users (default)</option><option value="studio">studio:users</option></select>`,
		`<input type="checkbox" name="smb_on" value="1" checked>`, `<option value="guest-ro" selected>`,
		`<input type="checkbox" name="browseable" value="1" checked>`,
		`<input type="checkbox" name="nfs_on" value="1">`, `<input name="clients" value="*"`,
		`<option value="ro" selected>`, boundary,
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("the New share panel lacks %q", want)
		}
	}
}

// zfsListWith is the fixture's zfs list with line added after hdd/studio's.
func zfsListWith(line string) string {
	const studio = "hdd/studio\t2000000000000\t16306034241536\t2000000000000\t1791159950\t/mnt/hdd/studio\t-\t-\tyes\n"
	return strings.Replace(towertest.ZfsListOut, studio, studio+line, 1)
}

// A share Tower does not serve shows its flag. Its panel offers Edit only when the folder is
// missing, which saving recreates (design §6); any other flag allows only Unshare, and the server
// refuses an edit posted anyway.
func TestSharesTabFlagged(t *testing.T) {
	value := "name=Frames path=Gallery%20Frames smb=guest-rw"
	for _, c := range []struct {
		flag     string
		set      func(*testServer)
		editable bool
	}{
		{"folder missing", func(ts *testServer) { setFolders(ts, "missing /mnt/hdd/studio/Gallery Frames\ndir /mnt/hdd/tank\n") }, true},
		{"dataset not mounted", unmountStudio, false},
		{"on another dataset now", func(ts *testServer) {
			ts.fake.Set(runner.Result{Stdout: []byte(zfsListWith("hdd/frames\t1\t16306034241536\t1\t1791159952\t/mnt/hdd/studio/Gallery Frames\t-\t-\tyes\n"))}, tower.ArgvZfsList...)
			ts.fake.Set(runner.Result{Stdout: []byte(towertest.MountsOut + "hdd/frames /mnt/hdd/studio/Gallery\\040Frames zfs rw 0 0\n")}, tower.ArgvMounts...)
		}, false},
		{"contains another dataset", func(ts *testServer) {
			ts.fake.Set(runner.Result{Stdout: []byte(zfsListWith("hdd/studio/sub\t1\t16306034241536\t1\t1791159952\t/mnt/hdd/studio/Gallery Frames/sub\t-\t-\tno\n"))}, tower.ArgvZfsList...)
		}, false},
	} {
		ts := newTestServer(t)
		c.set(ts)
		body := ts.do("GET", "/shares", nil, true).Body.String()
		verb, icon := "Unshare", unshareSVG
		if c.editable {
			verb, icon = "Edit", editSVG
		}
		for _, want := range []string{
			`<span class="led bad info" tabindex="0" role="img" aria-label="not served: ` + c.flag + `"><span class="tip"><span>not served: ` + c.flag + `</span></span></span>` +
				`<span class="name">Frames <span class="tag bad">` + c.flag + `</span></span><span class="folder">/mnt/hdd/studio/Gallery Frames</span>`,
			`<span class="ic proto smb off info" tabindex="0" role="img" aria-label="SMB \\tower\Frames: anyone reads and writes">`,
			`<button class="link ic act" popovertarget="edit-frames" title="` + verb + ` Frames" aria-label="` + verb + ` Frames">` + icon + `</button>`,
			`<div class="modal narrow" id="edit-frames" popover>`, `<h3>` + verb + ` Frames</h3>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: /shares lacks %q", c.flag, want)
			}
		}
		panel := body[strings.Index(body, `id="edit-frames"`):]
		panel = panel[:strings.Index(panel, "</section>")]
		banner := `<p class="banner err">Not served: ` + c.flag + `. It can only be unshared here.</p>`
		names := 1
		if c.editable {
			banner, names = `<p class="banner err">Not served: folder missing. Save makes the folder again, as the owner; Unshare takes the share away.</p>`, 2
		}
		if strings.Contains(panel, `action="/shares/edit"`) != c.editable || !strings.Contains(panel, `action="/shares/unshare"`) ||
			!strings.Contains(panel, banner) || strings.Count(panel, `name="holder" value="hdd/studio"><input type="hidden" name="key" value="frames"`) != names {
			t.Errorf("%s: Frames's panel: %s", c.flag, panel)
		}

		smb := folderArgv("smb", "hdd/studio", "frames", value, "/mnt/hdd/studio/Gallery Frames", "/mnt/hdd/studio", tower.ModeWritable, true, "65534:100")
		ts.fake.Set(runner.Result{}, smb...)
		ts.fake.Set(runner.Result{}, nfsFileOnly...)
		w := ts.do("POST", "/shares/edit", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "access": {"guest-rw"}, "browseable": {"1"}}, true)
		if c.editable {
			// Saved: the SMB run carries create 1, so the script makes the folder again.
			if errOf(t, w) != "" || runs(ts, smb) == 0 || !strings.Contains(string(ts.fake.Stdin(smb...)), "[Frames]\n\tpath = /mnt/hdd/studio/Gallery Frames\n") {
				t.Errorf("%s: edit: err %q runs %q", c.flag, errOf(t, w), shareScripts(ts))
			}
		} else if !strings.Contains(errShown(t, w), "Frames is flagged "+c.flag+": it can only be unshared") || len(shareScripts(ts)) != 0 {
			t.Errorf("%s: edit: err %q runs %q", c.flag, errShown(t, w), shareScripts(ts))
		}
	}

	// An unreadable record: its key and raw text, and only Unshare.
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + "hdd/tank\ttowerui:share:junk\tgarbage here\n")}, tower.ArgvShareRecords...)
	body := ts.do("GET", "/shares", nil, true).Body.String()
	for _, want := range []string{
		`<span class="name">junk <span class="tag bad">unreadable</span></span><span class="folder">garbage here</span>`,
		`<button class="link ic act" popovertarget="edit-junk" title="Unshare junk" aria-label="Unshare junk">` + unshareSVG + `</button>`,
		`<p class="banner err">Not served: unreadable (towerui:share:junk on hdd/tank reads garbage here). It can only be unshared here.</p>`,
		`<input type="hidden" name="holder" value="hdd/tank"><input type="hidden" name="key" value="junk">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/shares lacks %q", want)
		}
	}
	if w := ts.do("POST", "/shares/edit", url.Values{"holder": {"hdd/tank"}, "key": {"junk"}, "smb_on": {"1"}, "access": {"guest-rw"}}, true); !strings.Contains(errShown(t, w), "junk is flagged unreadable") {
		t.Errorf("unreadable: edit: %q", errShown(t, w))
	}
}

func TestSharesNew(t *testing.T) {
	ts := newTestServer(t)
	value := "name=New path=New smb=guest-rw"
	smb := folderArgv("smb", "hdd/tank", "new", value, "/mnt/hdd/tank/New", "/mnt/hdd/tank", tower.ModeWritable, true, "65534:100")
	ts.fake.Set(runner.Result{}, smb...)
	w := ts.do("POST", "/shares/new", url.Values{"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "smb_on": {"1"}, "access": {"guest-rw"}, "browseable": {"1"}}, true)
	if errOf(t, w) != "" {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
	if got := shareScripts(ts); len(got) != 1 || !slices.Equal(got[0], smb) {
		t.Fatalf("share scripts %q, want the SMB run with the record alone: the share has no NFS", got)
	}
	if text := string(ts.fake.Stdin(smb...)); !strings.Contains(text, "[Frames]\n") || !strings.Contains(text, "[tank]\n") ||
		!strings.Contains(text, "[New]\n\tpath = /mnt/hdd/tank/New\n\tforce user = nobody\n\tforce group = users\n\tguest ok = yes\n\tread only = no\n") {
		t.Fatalf("smb text:\n%s", text)
	}
	if u, _ := url.Parse(location(w)); u.Path != "/shares" || u.Query().Get("msg") != "New shared: /mnt/hdd/tank/New" {
		t.Fatalf("redirect %q", location(w))
	}
	if !audited(ts, "password share-new New /mnt/hdd/tank/New [name=New path=New smb=guest-rw] -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}

	// A read-only share with an owner, NFS on (Tower serving it): the mode is left, the folder made as the owner.
	setProbe(ts, strings.Replace(withAna, "nfs-tools=0\nnfs=0", "nfs-tools=1\nnfs=1", 1))
	value = "name=Music path=Music owner=anne smb=guest-ro nfs=ro clients=*"
	smb = folderArgv("smb", "hdd/tank", "music", value, "/mnt/hdd/tank/Music", "/mnt/hdd/tank", tower.ModeKeep, true, "1004:100")
	ts.fake.Set(runner.Result{}, smb...)
	ts.fake.Set(runner.Result{}, takingBack(nfsFileOnly)...)
	w = ts.do("POST", "/shares/new", url.Values{"name": {"Music"}, "path": {"/mnt/hdd/tank/Music/"}, "owner": {"anne"}, "smb_on": {"1"}, "access": {"guest-ro"},
		"browseable": {"1"}, "nfs_on": {"1"}, "clients": {"*"}, "nfs_access": {"ro"}}, true)
	if errOf(t, w) != "" || runs(ts, smb) == 0 {
		t.Fatalf("read-only: err %q calls %q", errOf(t, w), shareScripts(ts))
	}
	if text := string(ts.fake.Stdin(takingBack(nfsFileOnly)...)); !strings.Contains(text, "\n\"/mnt/hdd/tank/Music\" *(ro,sync,no_subtree_check,all_squash,anonuid=1004,anongid=100)\n") {
		t.Fatalf("nfs text:\n%s", text)
	}
}

// A client typed twice is recorded once.
func TestSharesNewClientTwice(t *testing.T) {
	ts := newTestServer(t)
	setProbe(ts, strings.Replace(towertest.ShareProbeOut, "nfs-tools=0\nnfs=0", "nfs-tools=1\nnfs=1", 1))
	answerScript(ts, "towerui-share", runner.Result{})
	w := ts.do("POST", "/shares/new", url.Values{"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "nfs_on": {"1"}, "clients": {"192.0.2.4, nas.lan 192.0.2.4 NAS.LAN"}}, true)
	if errOf(t, w) != "" {
		t.Fatal(errShown(t, w))
	}
	if got := shareScripts(ts)[0]; !slices.Contains(got, "name=New path=New nfs=ro clients=192.0.2.4;nas.lan") {
		t.Fatalf("recorded %q", got[8:])
	}
}

// A refused share runs nothing and says why; a malformed name or folder is answered before
// anything is audited (the line would carry whatever was typed).
func TestSharesNewRefused(t *testing.T) {
	ts := newTestServer(t)
	smbOn := func(name, path string, more ...string) url.Values {
		v := url.Values{"name": {name}, "path": {path}, "smb_on": {"1"}, "access": {"guest-rw"}}
		for i := 0; i+1 < len(more); i += 2 {
			v.Set(more[i], more[i+1])
		}
		return v
	}
	for _, c := range []struct {
		form    url.Values
		want    string
		audited bool
	}{
		{smbOn("New", "/mnt/hdd"), "contains another dataset", true},
		{smbOn("x", "/mnt/nvme/vms/x"), "VMs' tree", true},
		{smbOn("x", "/mnt/hdd/backups/x"), "replica", true},
		{smbOn("x", "/mnt/hdd/tank"), "already shared", true},
		{smbOn("studio", "/mnt/hdd/tank/x"), "towerOS's own", true},
		{smbOn("TANK", "/mnt/hdd/tank/x"), "already taken", true},
		{smbOn("-x", "/mnt/hdd/tank/x"), "share name", true},
		{smbOn("x", "/mnt/hdd/tank/x", "owner", "ghost"), `no account "ghost" on Tower`, true},
		{smbOn("x", "/mnt/hdd/tank/x", "owner", "studio smb=guest-rw"), "no spaces", true},
		{smbOn("x", "/mnt/hdd/tank/x", "access", "users"), "users", true},
		{url.Values{"name": {"x"}, "path": {"/mnt/hdd/tank/x"}, "nfs_on": {"1"}, "clients": {"*"}}, "NFS is not installed", true},
		{url.Values{"name": {"x"}, "path": {"/mnt/hdd/tank/x"}}, "SMB, NFS or both", true},
		{smbOn("a b", "/mnt/hdd/tank/x"), "no spaces", true},
		{smbOn("", "/mnt/hdd/tank/x"), "a name", true},
		{smbOn("x", "tank/x"), "absolute path under", true},
		{smbOn("x", "/mnt/hdd/tank/x\nforged"), "letters, digits", true},
	} {
		before := len(ts.fake.Calls())
		w := ts.do("POST", "/shares/new", c.form, true)
		if !strings.Contains(errShown(t, w), c.want) {
			t.Errorf("%v: err %q, want %q", c.form, errShown(t, w), c.want)
		}
		if got := landing(w); got != "/shares" {
			t.Errorf("%v: back to %q", c.form, got)
		}
		logged := slices.ContainsFunc(ts.fake.Calls()[before:], func(c []string) bool { return c[0] == "logger" })
		if logged != c.audited {
			t.Errorf("%v: audited %v, want %v", c.form, logged, c.audited)
		}
	}
	if n := len(shareScripts(ts)); n != 0 {
		t.Fatalf("the share script ran on a refused form: %q", shareScripts(ts))
	}
}

func TestSharesEdit(t *testing.T) {
	ts := newTestServer(t)
	value := "name=Frames path=Gallery%20Frames smb=guest-rw comment=Family+photos"
	smb := folderArgv("smb", "hdd/studio", "frames", value, "/mnt/hdd/studio/Gallery Frames", "/mnt/hdd/studio", tower.ModeWritable, true, "65534:100")
	ts.fake.Set(runner.Result{}, smb...)
	// The name is the share's as recorded.
	w := ts.do("POST", "/shares/edit", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "access": {"guest-rw"}, "comment": {" Family photos "}, "browseable": {"1"}}, true)
	if errOf(t, w) != "" {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
	if got := shareScripts(ts); len(got) != 1 || !slices.Equal(got[0], smb) {
		t.Fatalf("share scripts %q", got)
	}
	if text := string(ts.fake.Stdin(smb...)); !strings.Contains(text, "[Frames]\n\tpath = /mnt/hdd/studio/Gallery Frames\n\tcomment = Family photos\n") {
		t.Fatalf("smb text:\n%s", text)
	}
	if u, _ := url.Parse(location(w)); u.Path != "/shares" || u.Query().Get("msg") != "Frames saved" {
		t.Fatalf("redirect %q", location(w))
	}
	if !audited(ts, "password share-edit frames on hdd/studio ["+value+"] -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
	// Made read-only (and hidden): the kept mode goes back.
	value = "name=Frames path=Gallery%20Frames smb=guest-ro browseable=no"
	smb = cuttingOff(folderArgv("smb", "hdd/studio", "frames", value, "/mnt/hdd/studio/Gallery Frames", "/mnt/hdd/studio", tower.ModeRestore, true, "65534:100"), "Frames")
	ts.fake.Set(runner.Result{}, smb...)
	if w := ts.do("POST", "/shares/edit", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "access": {"guest-ro"}}, true); errOf(t, w) != "" || runs(ts, smb) == 0 {
		t.Fatalf("read-only: err %q calls %q", errOf(t, w), shareScripts(ts))
	}
	// Refusals run nothing.
	before := len(shareScripts(ts))
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"holder": {"hdd/tank"}, "key": {"nope"}, "smb_on": {"1"}, "access": {"guest-rw"}}, `no share "nope" on hdd/tank`},
		{url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "nfs_on": {"1"}, "clients": {"*"}}, "NFS is not installed"},
		{url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "access": {"users"}, "users": {"bob"}}, `no Samba user "bob"`},
		{url.Values{"holder": {"hdd/studio"}, "key": {"frames"}}, "SMB, NFS or both"},
	} {
		if w := ts.do("POST", "/shares/edit", c.form, true); !strings.Contains(errShown(t, w), c.want) {
			t.Errorf("%v: err %q, want %q", c.form, errShown(t, w), c.want)
		}
	}
	if n := len(shareScripts(ts)); n != before {
		t.Fatalf("the share script ran on a refused edit: %q", shareScripts(ts)[before:])
	}
}

func TestSharesUnshare(t *testing.T) {
	ts := newTestServer(t)
	smb := cuttingOff(folderArgv("smb", "hdd/tank", "tank", "", "/mnt/hdd/tank", "/mnt/hdd/tank", tower.ModeRestore, false, ""), "tank")
	ts.fake.Set(runner.Result{}, smb...)
	ts.fake.Set(runner.Result{}, nfsFileOnly...)
	w := ts.do("POST", "/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}}, true)
	if errOf(t, w) != "" {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
	if got := shareScripts(ts); len(got) != 2 || !slices.Equal(got[0], smb) || !slices.Equal(got[1], nfsFileOnly) {
		t.Fatalf("share scripts %q", got)
	}
	if text := string(ts.fake.Stdin(smb...)); strings.Contains(text, "[tank]") || !strings.Contains(text, "[Frames]") {
		t.Fatalf("smb text:\n%s", text)
	}
	if text := string(ts.fake.Stdin(nfsFileOnly...)); strings.Contains(text, "tank") || !strings.HasPrefix(text, "# towerui") {
		t.Fatalf("nfs text:\n%s", text)
	}
	if u, _ := url.Parse(location(w)); u.Path != "/shares" || u.Query().Get("msg") != "tank unshared; /mnt/hdd/tank and its files stay" {
		t.Fatalf("redirect %q", location(w))
	}
	if !audited(ts, "password unshare tank on hdd/tank -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
	if w := ts.do("POST", "/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"nope"}}, true); !strings.Contains(errOf(t, w), `no share "nope" on hdd/tank`) {
		t.Fatalf("nope: %q", errOf(t, w))
	}
	if w := ts.do("POST", "/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"a\nb"}}, true); !strings.Contains(errOf(t, w), "invalid share key") || audits(ts, "password unshare a") > 0 {
		t.Fatalf("a malformed key: %q", errOf(t, w))
	}
	// An unreadable record goes too: nothing is known of its folder, so its holder's top is passed
	// and the mode is left alone.
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + "hdd/tank\ttowerui:share:junk\tgarbage here\n")}, tower.ArgvShareRecords...)
	junk := cuttingOff(folderArgv("smb", "hdd/tank", "junk", "", "/mnt/hdd/tank", "/mnt/hdd/tank", tower.ModeKeep, false, ""), "junk")
	ts.fake.Set(runner.Result{}, junk...)
	if w := ts.do("POST", "/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"junk"}}, true); errOf(t, w) != "" || runs(ts, junk) == 0 {
		t.Fatalf("unreadable: %q calls %q", errOf(t, w), shareScripts(ts))
	}
	// Its kept mode goes with it (the script inherits it), and the panel, the message and the
	// audit line say so (final review M2).
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + "hdd/tank\ttowerui:share:junk\tgarbage here\nhdd/tank\ttowerui:sharemode:junk\t755\n")}, tower.ArgvShareRecords...)
	body := ts.do("GET", "/shares", nil, true).Body.String()
	if !strings.Contains(body, "the folder and its files stay; its mode from before (755) is dropped, not put back: the record is unreadable.") {
		t.Fatalf("junk's panel does not say the kept mode is dropped")
	}
	w = ts.do("POST", "/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"junk"}}, true)
	if u, _ := url.Parse(location(w)); errOf(t, w) != "" || u.Query().Get("msg") != "junk unshared; its mode from before (755) is not put back: the record is unreadable" {
		t.Fatalf("unreadable with a kept mode: %q %q", errOf(t, w), location(w))
	}
	if !audited(ts, "password unshare junk on hdd/tank (kept mode 755 dropped: the record is unreadable) -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
}

// panelForm is what a browser posts from the panel's form for action, its hidden fields.
func panelForm(t *testing.T, body, panel, action string) url.Values {
	t.Helper()
	_, p, ok := strings.Cut(body, `id="`+panel+`" popover>`)
	if !ok {
		t.Fatalf("no panel %s", panel)
	}
	p, _, _ = strings.Cut(p, "</section>")
	_, p, ok = strings.Cut(p, `action="`+action+`"`)
	if !ok {
		t.Fatalf("panel %s has no form for %s", panel, action)
	}
	p, _, _ = strings.Cut(p, "</form>")
	form := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([a-z]+)" value="([^"]*)">`).FindAllStringSubmatch(p, -1) {
		form.Set(m[1], html.UnescapeString(m[2]))
	}
	return form
}

// allFoldersThere makes the folders round find every folder it asks for.
func allFoldersThere(ts *testServer) {
	prev := ts.fake.Func
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 3 && argv[3] == "towerui-folders" {
			var out strings.Builder
			for i := 5; i < len(argv); i += 2 {
				out.WriteString("dir " + argv[i] + "\n")
			}
			return runner.Result{Stdout: []byte(out.String())}, true, nil
		}
		if prev != nil {
			return prev(ctx, argv)
		}
		return runner.Result{}, false, nil
	}
}

// The panel pressed is the share that goes, or is changed, whatever a person set by hand: the same
// key on a second dataset, a key that is not the share's name, one with a colon.
func TestSharesPanelActsOnItsOwnShare(t *testing.T) {
	for name, c := range map[string]struct {
		record, panel string
		holder, key   string
		share         string // the name in the record
	}{
		"a key on two datasets, the first":  {"nvme\ttowerui:share:tank\tname=tank path=other smb=guest-ro\n", "edit-tank", "hdd/tank", "tank", "tank"},
		"a key on two datasets, the second": {"nvme\ttowerui:share:tank\tname=tank path=other smb=guest-ro\n", "edit-tank/2", "nvme", "tank", "tank"},
		"a key like a numbered one":         {"nvme\ttowerui:share:tank\tname=tank path=other smb=guest-ro\nnvme\ttowerui:share:tank-2\tname=tank-2 path=third smb=guest-ro\n", "edit-tank-2", "nvme", "tank-2", "tank-2"},
		"a key that is not the name":        {"nvme\ttowerui:share:old\tname=Other path=other smb=guest-ro\n", "edit-old", "nvme", "old", "Other"},
		"a key that is another's name":      {"nvme\ttowerui:share:zz\tname=tank path=other smb=guest-ro\n", "edit-zz", "nvme", "zz", "tank"},
		"a key with a colon":                {"nvme\ttowerui:share:a:b\tname=Other path=other smb=guest-ro\n", "edit-a:b", "nvme", "a:b", "Other"},
	} {
		t.Run(name, func(t *testing.T) {
			ts := newTestServer(t)
			ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + c.record)}, tower.ArgvShareRecords...)
			allFoldersThere(ts)
			answerScript(ts, "towerui-share", runner.Result{})
			body := ts.do("GET", "/shares", nil, true).Body.String()
			if n := strings.Count(body, `id="`+c.panel+`" popover`); n != 1 {
				t.Fatalf("%d panels %s", n, c.panel)
			}

			edit := panelForm(t, body, c.panel, "/shares/edit")
			edit.Set("smb_on", "1")
			edit.Set("access", "guest-ro")
			w := ts.do("POST", "/shares/edit", edit, true)
			got := shareScripts(ts)
			if len(got) == 0 || !slices.Equal(got[0][9:11], []string{c.holder, c.key}) || !strings.HasPrefix(got[0][11], "name="+c.share+" path=") {
				t.Errorf("edit: %q ran %q", errShown(t, w), shownCalls(got))
			}
			if len(got) > 0 && !audited(ts, "password share-edit "+c.key+" on "+c.holder+" ["+got[0][11]+"] -> ok") {
				t.Errorf("edit: not audited as %s on %s", c.key, c.holder)
			}

			w = ts.do("POST", "/shares/unshare", panelForm(t, body, c.panel, "/shares/unshare"), true)
			got = shareScripts(ts)[len(got):]
			if len(got) == 0 || !slices.Equal(got[0][9:12], []string{c.holder, c.key, ""}) {
				t.Errorf("unshare: %q ran %q", errOf(t, w), shownCalls(got))
			}
			if !audited(ts, "password unshare "+c.key+" on "+c.holder+" -> ok") {
				t.Errorf("unshare: not audited as %s on %s", c.key, c.holder)
			}
		})
	}
}

// A share whose holder has no mount point has no folder to name.
func TestSharesUnshareNoMountPoint(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ZfsListOut, "\t/mnt/hdd/tank\t-\t-\tyes", "\tnone\t-\t-\tno", 1))}, tower.ArgvZfsList...)
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.MountsOut, "hdd/tank /mnt/hdd/tank ", "hdd/x /mnt/x ", 1))}, tower.ArgvMounts...)
	ts.fake.Set(runner.Result{Stdout: []byte("dir /mnt/hdd/studio/Gallery Frames\n")}, tower.ArgvFolders(towertest.ShareFolders[:1])...)
	answerScript(ts, "towerui-share", runner.Result{})
	body := ts.do("GET", "/shares", nil, true).Body.String()
	if !strings.Contains(body, `<span class="name">tank <span class="tag bad">dataset not mounted</span></span>`) {
		t.Fatal("tank is not flagged as not mounted")
	}
	w := ts.do("POST", "/shares/unshare", panelForm(t, body, "edit-tank", "/shares/unshare"), true)
	want := cuttingOff(folderArgv("smb", "hdd/tank", "tank", "", "", "", tower.ModeRestore, false, ""), "tank")
	if got := shareScripts(ts); len(got) != 2 || !slices.Equal(got[0], want) {
		t.Fatalf("%q ran %q", errOf(t, w), shownCalls(got))
	}
	if u, _ := url.Parse(location(w)); u.Query().Get("msg") != "tank unshared; its folder and files stay" {
		t.Errorf("redirect %q", location(w))
	}
}

// While Tower serves no SMB share of towerui's (no Samba, or no include) the SMB run writes the
// file all the same, or a share unshared then would be served again once it does, and the NFS part
// goes on.
func TestSharesNFSWithoutSamba(t *testing.T) {
	for path, form := range map[string]url.Values{
		"/shares/new":     {"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "nfs_on": {"1"}, "clients": {"192.0.2.4"}},
		"/shares/edit":    {"holder": {"hdd/tank"}, "key": {"tank"}, "nfs_on": {"1"}, "clients": {"192.0.2.4"}},
		"/shares/unshare": {"holder": {"hdd/tank"}, "key": {"tank"}},
	} {
		for _, rejected := range []bool{false, true} {
			ts := newTestServer(t)
			setProbe(ts, strings.Replace(nfsUp, "smb-include=1", "smb-include=0", 1))
			exit, undo := 0, 0
			if rejected {
				exit = 1
				if path != "/shares/unshare" {
					undo = 1
				}
			}
			answerExports(ts, runner.Result{Exit: exit})
			ts.do("POST", path, form, true)
			got := shareScripts(ts)
			if len(got) != 2+undo {
				t.Fatalf("%s: runs %q, want %d", path, shownCalls(got), 2+undo)
			}
			for i, argv := range got {
				if file := argv[12]; argv[8] == "smb" && file != tower.DefaultSMBFile || argv[8] == "nfs" && file != tower.DefaultNFSFile {
					t.Errorf("%s: run %d writes the %s file %q", path, i, argv[8], file)
				}
			}
			if text := string(ts.fake.Stdin(got[0]...)); strings.Contains(text, "[tank]") != (path == "/shares/new") {
				t.Errorf("%s: the SMB file:\n%s", path, text)
			}
		}
	}
}

// A rejected export is told from another share's by what the previous file draws, so that file must
// have the other share: one the file lacks (an earlier towerui put the file back and left the
// record) is written first, as the sweep would, and then the change is judged alone.
func TestSharesWriteTheRecordedExportsFirst(t *testing.T) {
	const bad = `"/mnt/nvme/bad" nas.lan(ro,sync,no_subtree_check,all_squash,anonuid=65534,anongid=100) 192.0.2.4(ro,sync,no_subtree_check,all_squash,anonuid=65534,anongid=100)` + "\n"
	forms := map[string]url.Values{
		"/shares/new":     {"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "nfs_on": {"1"}, "clients": {"192.0.2.9"}},
		"/shares/edit":    {"holder": {"hdd/tank"}, "key": {"tank"}, "nfs_on": {"1"}, "clients": {"192.0.2.9"}},
		"/shares/unshare": {"holder": {"hdd/tank"}, "key": {"tank"}},
	}
	for path, form := range forms {
		for _, lacks := range []bool{true, false} {
			for _, fails := range []bool{true, false} {
				ts := newTestServer(t)
				ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + "nvme\ttowerui:share:bad\tname=bad path=bad nfs=ro clients=nas.lan;192.0.2.4\n")}, tower.ArgvShareRecords...)
				allFoldersThere(ts)
				probe := nfsUp
				if !lacks {
					probe = strings.Replace(probe, "== nfs\n"+towertest.NFSFileText, "== nfs\n"+strings.Replace(towertest.NFSFileText, `"/mnt`, bad+`"/mnt`, 1), 1)
				}
				setProbe(ts, probe)
				answerScript(ts, "towerui-share", runner.Result{})
				prev := ts.fake.Func
				ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
					if fails && path != "/shares/unshare" && slices.Equal(argv, nfsFileOnly) {
						return runner.Result{Exit: 1, Stderr: []byte("FAILED: exportfs died")}, true, nil
					}
					return prev(ctx, argv)
				}
				w := ts.do("POST", path, form, true)
				if e := errShown(t, w); e != "" {
					t.Fatalf("%s: %q", path, e)
				}
				want := [][]string{nfsFileOnly, takingBack(nfsFileOnly)}
				switch {
				case path == "/shares/unshare":
					want = want[:1]
				case !lacks:
					want = want[1:]
				}
				got := shareScripts(ts)[1:]
				if !slices.EqualFunc(got, want, slices.Equal) {
					t.Errorf("%s, the file lacks the bad share: %v: runs %q, want %q", path, lacks, shownCalls(got), shownCalls(want))
					continue
				}
				if first := string(ts.fake.Stdin(nfsFileOnly...)); len(want) == 2 && (!strings.Contains(first, bad+`"/mnt/hdd/tank" 192.0.2.0/24(`) || strings.Contains(first, "New")) {
					t.Errorf("%s: written first:\n%s", path, first)
				}
			}
		}
	}
}

// An unshare ends the share on both protocols: its record may be gone when the SMB run fails, and
// with it the row to try again from, so the exports are written all the same. Only a run that
// changed nothing (refused, Tower busy, or never sent) stops there.
func TestSharesUnshareEndsNFSWhenSMBFails(t *testing.T) {
	for name, c := range map[string]struct {
		smb, nfs runner.Result
		runs     int
		errs     []string
		lost     error // the SMB run's, when it has no result
	}{
		"the SMB file is not written": {runner.Result{Exit: 1, Stderr: []byte("FAILED: cannot write shares.conf.tmp")}, runner.Result{}, 2, []string{"cannot write shares.conf.tmp"}, nil},
		"neither file is":             {runner.Result{Exit: 1, Stderr: []byte("FAILED: no space on smb")}, runner.Result{Exit: 1, Stderr: []byte("FAILED: no space on nfs")}, 2, []string{"no space on smb", "no space on nfs"}, nil},
		"the record stays":            {runner.Result{Exit: 2, Stderr: []byte("REFUSED: zfs inherit: pool is suspended")}, runner.Result{}, 1, []string{"pool is suspended"}, nil},
		"Tower is busy":               {runner.Result{Exit: tower.BusyExit}, runner.Result{}, 1, []string{"another action is running"}, nil},
		"it is never sent":            {runner.Result{}, runner.Result{}, 1, []string{"no route to host"}, errNotSent},
	} {
		ts := newTestServer(t)
		setProbe(ts, nfsUp)
		answerExports(ts, c.nfs)
		prev := ts.fake.Func
		ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
			if len(argv) > 8 && argv[7] == "towerui-share" && argv[8] == "smb" {
				return c.smb, true, c.lost
			}
			return prev(ctx, argv)
		}
		w := ts.do("POST", "/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}}, true)
		got := shareScripts(ts)
		if len(got) != c.runs || c.runs == 2 && !slices.Equal(got[1], nfsFileOnly) {
			t.Errorf("%s: runs %q", name, shownCalls(got))
		}
		if text := string(ts.fake.Stdin(nfsFileOnly...)); c.runs == 2 && strings.Contains(text, "tank") {
			t.Errorf("%s: the exports still have the share:\n%s", name, text)
		}
		for _, want := range c.errs {
			if e := errOf(t, w); !strings.Contains(e, want) {
				t.Errorf("%s: %q, want %q in it", name, e, want)
			}
		}
		if audits(ts, "password unshare tank on hdd/tank -> failed: ") != 1 {
			t.Errorf("%s: not audited as failed", name)
		}
	}
}

// An unshare that could not write one of the files says what stands: the row that would is gone with
// the record. What did not get its file still serves the folder, until who writes it; an SMB run
// that warned of the folder's mode is on the page as well, and once on the audit line.
func TestSharesUnshareSaysWhatStillServes(t *testing.T) {
	const (
		mode     = "/mnt/hdd/tank does not get back its mode from before: chmod 755: Read-only file system"
		smbStays = "SMB still serves it until the repair sweep writes the SMB file"
		nfsStays = "NFS still exports /mnt/hdd/tank until the repair sweep writes the exports file"
	)
	ok, warned := runner.Result{}, runner.Result{Stderr: []byte("WARN: " + mode + "\n")}
	noFile := runner.Result{Exit: 1, Stderr: []byte("FAILED: cannot write it")}
	both := towertest.ShareRecordsOut
	smbOnly := strings.Replace(both, " nfs=rw clients=192.0.2.0/24", "", 1)
	nfsOnly := strings.Replace(both, " smb=guest-ro users=studio", "", 1)
	noNFS := strings.Replace(nfsUp, towertest.NFSFileText, "", 1)
	noSMB := strings.Replace(nfsUp, towertest.SMBFileText[strings.Index(towertest.SMBFileText, "[tank]"):], "", 1)
	for name, c := range map[string]struct {
		records, probe string
		smb, nfs       runner.Result
		smbErr, nfsErr error // in the result's place
		noSweep        bool
		says           string
	}{
		"no exports file":                       {both, nfsUp, ok, noFile, nil, nil, false, "; tank is unshared: SMB has ended; " + nfsStays},
		"no exports file, no sweep":             {both, nfsUp, ok, noFile, nil, nil, true, "; tank is unshared: SMB has ended; NFS still exports /mnt/hdd/tank until a share change writes the exports file"},
		"no exports file, nor the mode back":    {both, nfsUp, warned, noFile, nil, nil, false, "; tank is unshared: SMB has ended; " + nfsStays + "; " + mode},
		"no exports file, never SMB":            {nfsOnly, noSMB, ok, noFile, nil, nil, false, "; tank is unshared: " + nfsStays},
		"no exports file, which had nothing":    {smbOnly, noNFS, ok, noFile, nil, nil, false, "; tank is unshared: SMB has ended"},
		"Tower busy for the exports":            {both, nfsUp, ok, runner.Result{Exit: tower.BusyExit}, nil, nil, false, "; tank is unshared: SMB has ended; " + nfsStays},
		"the end of the exports write not seen": {both, nfsUp, ok, ok, nil, linkLost, false, "; tank is unshared: SMB has ended; NFS may still export /mnt/hdd/tank until the repair sweep writes the exports file"},
		"no SMB file":                           {both, nfsUp, noFile, ok, nil, nil, false, "; tank is unshared: " + smbStays + "; NFS has ended"},
		"no SMB file, never NFS":                {smbOnly, noNFS, noFile, ok, nil, nil, false, "; tank is unshared: " + smbStays},
		"neither file":                          {both, nfsUp, noFile, noFile, nil, nil, false, "; tank is unshared: " + smbStays + "; " + nfsStays},
		"unreadable, its folder another's too": {"hdd/tank\ttowerui:share:tank\tgarbage\nhdd/tank\ttowerui:share:zz\tname=zz path=. nfs=rw clients=192.0.2.0/24\n", nfsUp + "# by hand\n", ok, noFile, nil, nil, false,
			"; tank is unshared: SMB has ended"},
		"the end of the SMB run not seen": {both, nfsUp, ok, ok, linkLost, nil, false, "; tank may be unshared: SMB may still serve it until the repair sweep writes the SMB file; NFS has ended"},
	} {
		ts := newTestServer(t)
		ts.opt.ShareRepair = !c.noSweep
		ts.fake.Set(runner.Result{Stdout: []byte(c.records)}, tower.ArgvShareRecords...)
		setProbe(ts, c.probe)
		allFoldersThere(ts)
		prev := ts.fake.Func
		ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
			switch {
			case len(argv) < 9 || argv[7] != "towerui-share":
				return prev(ctx, argv)
			case argv[8] == "smb":
				return c.smb, true, c.smbErr
			}
			return c.nfs, true, c.nfsErr
		}
		e := errOf(t, ts.do("POST", "/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}}, true))
		if !strings.HasSuffix(e, c.says) {
			t.Errorf("%s: the page says\n%q, want at its end\n%q", name, e, c.says)
		}
		result := cond(c.smbErr != nil || c.nfsErr != nil, "unknown: ", "failed: ")
		if audits(ts, "password unshare tank on hdd/tank -> "+result+e) != 1 {
			t.Errorf("%s: not audited so: %q", name, shownCalls(ts.fake.Calls()))
		}
	}
}

// An edit whose SMB run fails stops there: its record is written, or not, and the sweep writes both
// files from it. When Tower rejects its exports and the way back cannot put the folder's mode back,
// that is said, not that the mode is as it was.
func TestSharesEditWhoseSMBRunHasTrouble(t *testing.T) {
	edit := url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "nfs_on": {"1"}, "clients": {"192.0.2.4"}}
	const warn = "/mnt/hdd/tank does not get back its mode from before: chmod 755: Read-only file system"
	for name, c := range map[string]struct {
		form   url.Values
		path   string
		smb    runner.Result
		runs   int
		has    string
		hasNot string
	}{
		"the SMB run fails": {edit, "/shares/edit", runner.Result{Exit: 1, Stderr: []byte("FAILED: no space")}, 1, "no space", "as it was"},
		"taken back, with a warning": {edit, "/shares/edit", runner.Result{Stderr: []byte("WARN: " + warn)}, 3,
			"; tank is as it was before; " + warn, "mode too"},
		"a new one taken back, with a warning": {url.Values{"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "nfs_on": {"1"}, "clients": {"192.0.2.4"}}, "/shares/new",
			runner.Result{Stderr: []byte("WARN: " + warn)}, 3, "; New is not shared: its record is taken back, and /mnt/hdd/tank/New stays; " + warn, "mode it had"},
	} {
		ts := newTestServer(t)
		setProbe(ts, nfsUp)
		answerExports(ts, runner.Result{Exit: 1, Stderr: []byte("FAILED: exportfs -ra rejected the new exports")})
		prev := ts.fake.Func
		ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
			if len(argv) > 8 && argv[7] == "towerui-share" && argv[8] == "smb" {
				return c.smb, true, nil
			}
			return prev(ctx, argv)
		}
		e := errShown(t, ts.do("POST", c.path, c.form, true))
		if got := shareScripts(ts); len(got) != c.runs {
			t.Errorf("%s: runs %q", name, shownCalls(got))
		}
		if !strings.Contains(e, c.has) || strings.Contains(e, c.hasNot) {
			t.Errorf("%s: %q", name, e)
		}
	}
}

// What a share script warns of goes on the page and on the audit line, for each of its runs.
func TestSharesWarningsAreShownAndAudited(t *testing.T) {
	const (
		mode = "/mnt/hdd/tank does not get back its mode from before: chmod 755: Read-only file system"
		note = "; " + mode + "; the clients of tank are not cut off (smbd not running?)"
	)
	ts := newTestServer(t)
	setProbe(ts, nfsUp)
	answerExports(ts, runner.Result{Stderr: []byte("WARN: exportfs said this\n")})
	prev := ts.fake.Func
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 8 && argv[7] == "towerui-share" && argv[8] == "smb" {
			return runner.Result{Stderr: []byte("WARN: " + mode + "\nWARN: the clients of tank are not cut off (smbd not running?)\n")}, true, nil
		}
		return prev(ctx, argv)
	}
	w := ts.do("POST", "/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}}, true)
	if u, _ := url.Parse(location(w)); u.Query().Get("msg") != "tank unshared; /mnt/hdd/tank and its files stay"+note+"; exportfs said this" {
		t.Errorf("page: %q", u.Query().Get("msg"))
	}
	if !audited(ts, "password unshare tank on hdd/tank"+note+"; exportfs said this -> ok") {
		t.Errorf("not audited: %q", shownCalls(ts.fake.Calls()))
	}
}

// The holder and the key a form posts are checked for their shape before anything is decided on
// them, and must name a share.
func TestSharesHolderAndKeyAreChecked(t *testing.T) {
	ts := newTestServer(t)
	for _, c := range []struct{ holder, key, want string }{
		{"", "tank", "invalid dataset"},
		{"hdd/tank\nx", "tank", "invalid dataset"},
		{"-r", "tank", "invalid dataset"},
		{"hdd/../tank", "tank", "invalid dataset"},
		{"hdd/tank@s", "tank", "invalid dataset"},
		{"hdd/tank", "", "invalid share key"},
		{"hdd/tank", "Tank", "invalid share key"},
		{"hdd/tank", "a b", "invalid share key"},
		{"hdd/tank", "a\nb", "invalid share key"},
		{"hdd/tank", "a=b", "invalid share key"},
		{"hdd/tank", strings.Repeat("a", 243), "invalid share key"},
		{"hdd/tank", "nope", `no share "nope" on hdd/tank`},
		{"hdd/studio", "tank", `no share "tank" on hdd/studio`},
		{"usb/films", "tank", `no share "tank" on usb/films`}, // a pool of another name may carry a record
	} {
		for _, path := range []string{"/shares/edit", "/shares/unshare"} {
			w := ts.do("POST", path, url.Values{"holder": {c.holder}, "key": {c.key}, "smb_on": {"1"}, "access": {"guest-ro"}}, true)
			if e := errShown(t, w); !strings.Contains(e, c.want) {
				t.Errorf("%s of %q on %q: %q, want %q", path, c.key, c.holder, e, c.want)
			}
		}
	}
	if got := shareScripts(ts); len(got) != 0 {
		t.Errorf("ran %q", shownCalls(got))
	}
}

// A change that takes access away cuts off the clients that have the share open, since smbd goes on
// serving them under the old rules, and so does a change of owner, whose name their new files would
// not get; one that takes nothing away, and the sweep, leave them alone: it would break off a copy in
// progress.
func TestSharesCutOffWhoLosesAccess(t *testing.T) {
	const value = "name=tank path=. smb=guest-ro users=studio"
	edit := func(form url.Values) url.Values {
		form.Set("holder", "hdd/tank")
		form.Set("key", "tank")
		form.Set("smb_on", "1")
		form.Set("browseable", "1")
		return form
	}
	for name, c := range map[string]struct {
		path   string
		form   url.Values
		cutOff string
	}{
		"unshare":            {"/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}}, "tank"},
		"a writer taken out": {"/shares/edit", edit(url.Values{"access": {"guest-ro"}}), "tank"},
		"guests taken out":   {"/shares/edit", edit(url.Values{"access": {"users"}, "users": {"studio"}}), "tank"},
		"SMB off":            {"/shares/edit", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "nfs_on": {"1"}, "clients": {"192.0.2.0/24"}}, "tank"},
		"a comment":          {"/shares/edit", edit(url.Values{"access": {"guest-ro"}, "users": {"studio"}, "comment": {"x"}}), ""},
		"one more user":      {"/shares/edit", edit(url.Values{"access": {"guest-ro"}, "users": {"studio anne"}}), ""},
		"anyone writes":      {"/shares/edit", edit(url.Values{"access": {"guest-rw"}}), ""},
		"another owner":      {"/shares/edit", edit(url.Values{"access": {"guest-ro"}, "users": {"studio"}, "owner": {"studio"}}), "tank"},
		"a new share":        {"/shares/new", edit(url.Values{"path": {"/mnt/hdd/tank/New"}, "access": {"guest-ro"}}), ""},
	} {
		ts := newTestServer(t)
		ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ShareRecordsOut, "nfs=rw clients=192.0.2.0/24", "", 1))}, tower.ArgvShareRecords...)
		if c.path == "/shares/new" {
			c.form.Set("name", "New")
		}
		setProbe(ts, strings.Replace(nfsUp, towertest.NFSFileText[strings.Index(towertest.NFSFileText, `"/mnt`):], "", 1)) // the exports as recorded
		answerScript(ts, "towerui-share", runner.Result{})
		if w := ts.do("POST", c.path, c.form, true); errOf(t, w) != "" {
			t.Fatalf("%s of %s: %q", name, value, errShown(t, w))
		}
		got := shareScripts(ts)
		if len(got) == 0 {
			t.Fatalf("%s: runs %q", name, got)
		}
		if cut := got[0][len(got[0])-2]; cut != c.cutOff {
			t.Errorf("%s: cuts off the clients of %q, want %q", name, cut, c.cutOff)
		}
		if len(got) == 2 && got[1][len(got[1])-2] != "" {
			t.Errorf("%s: the NFS run cuts off the clients of %q", name, got[1][len(got[1])-2])
		}
	}
}

// A change whose SMB file could not be written leaves the file, and the clients, as they were, with
// the record changed already. The write that brings the file up to the records cuts them off then:
// the same change saved again, a change of another share, or the sweep. A file that only gives less
// than the records cuts nobody off.
func TestSharesCutOffWhomTheFileStillServes(t *testing.T) {
	const (
		rw   = "\tguest ok = yes\n\tread only = no\n"
		tank = "[tank]\n\tpath = /mnt/hdd/tank\n\tforce user = nobody\n\tforce group = users\n"
	)
	served := strings.Replace(nfsUp, tank+"\tguest ok = yes\n\tread only = yes\n\twrite list = studio\n", tank+rw, 1)
	fewer := strings.Replace(nfsUp, "\twrite list = studio\n", "", 1)
	again := url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "smb_on": {"1"}, "access": {"guest-ro"}, "users": {"studio"}, "browseable": {"1"},
		"nfs_on": {"1"}, "nfs_access": {"rw"}, "clients": {"192.0.2.0/24"}}
	other := url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "access": {"guest-rw"}, "browseable": {"1"}, "comment": {"x"}}
	unshared := strings.Replace(towertest.ShareRecordsOut, strings.SplitAfter(towertest.ShareRecordsOut, "\n")[0], "", 1)
	for name, c := range map[string]struct {
		probe, records, path string // no path: the sweep
		form                 url.Values
		cutOff               string
	}{
		"made read-only, saved again":            {served, towertest.ShareRecordsOut, "/shares/edit", again, "tank"},
		"made read-only, another share changed":  {served, towertest.ShareRecordsOut, "/shares/edit", other, "tank"},
		"made read-only, both cut off":           {served, towertest.ShareRecordsOut, "/shares/unshare", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}}, "Frames/tank"},
		"made read-only, then the sweep":         {served, towertest.ShareRecordsOut, "", nil, "tank"},
		"unshared, another share changed":        {nfsUp, unshared, "/shares/edit", other, "tank"},
		"unshared, then the sweep":               {nfsUp, unshared, "", nil, "tank"},
		"one more writer, saved again":           {fewer, towertest.ShareRecordsOut, "/shares/edit", again, ""},
		"one more writer, then the sweep":        {fewer, towertest.ShareRecordsOut, "", nil, ""},
		"the file has what the records have now": {nfsUp, towertest.ShareRecordsOut, "/shares/edit", again, ""},
	} {
		ts := newTestServer(t)
		ts.fake.Set(runner.Result{Stdout: []byte(c.records)}, tower.ArgvShareRecords...)
		allFoldersThere(ts)
		setProbe(ts, c.probe)
		answerScript(ts, "towerui-share", runner.Result{})
		if c.path == "" {
			ts.repairOnce(context.Background())
		} else if w := ts.do("POST", c.path, c.form, true); errOf(t, w) != "" {
			t.Fatalf("%s: %q", name, errShown(t, w))
		}
		got := shareScripts(ts)
		if len(got) == 0 || got[0][8] != "smb" {
			t.Fatalf("%s: runs %q", name, shownCalls(got))
		}
		if cut := got[0][len(got[0])-2]; cut != c.cutOff {
			t.Errorf("%s: cuts off the clients of %q, want %q", name, cut, c.cutOff)
		}
		for _, argv := range got[1:] {
			if argv[8] == "nfs" && argv[len(argv)-2] != "" {
				t.Errorf("%s: an NFS run cuts off the clients of %q", name, argv[len(argv)-2])
			}
		}
	}
}

// A record may have the name of a share that is served by another record, or by towerOS's own
// smb.conf: nobody is connected to it, and a change of it leaves the clients of that name alone. The
// record that is served still cuts them off, though the other takes the name over.
func TestSharesCutOffOnlyTheirOwnClients(t *testing.T) {
	const (
		tank   = "nvme\ttowerui:share:zz\tname=tank path=other smb=guest-rw\n"
		studio = "nvme\ttowerui:share:zz\tname=Studio path=other smb=guest-rw\n"
	)
	zz := func(form url.Values) url.Values {
		form.Set("holder", "nvme")
		form.Set("key", "zz")
		return form
	}
	for name, c := range map[string]struct {
		record, path string
		form         url.Values
		cutOff       string
	}{
		"unshare, another's name":             {tank, "/shares/unshare", zz(url.Values{}), ""},
		"unshare, another's name and folder":  {"hdd/tank\ttowerui:share:zz\tname=TANK path=. smb=guest-rw\n", "/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"zz"}}, ""},
		"unshare, towerOS's name":             {studio, "/shares/unshare", zz(url.Values{}), ""},
		"made read-only, another's name":      {tank, "/shares/edit", zz(url.Values{"smb_on": {"1"}, "access": {"guest-ro"}}), ""},
		"unshare, the one served":             {tank, "/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}}, "tank"},
		"unshare, left out for its owner":     {"nvme\ttowerui:share:zz\tname=zz path=other owner=gone smb=guest-rw\n", "/shares/unshare", zz(url.Values{}), "zz"},
		"unshare, unreadable, another's name": {"nvme\ttowerui:share:tank\tgarbage\n", "/shares/unshare", url.Values{"holder": {"nvme"}, "key": {"tank"}}, ""},
	} {
		ts := newTestServer(t)
		ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + c.record)}, tower.ArgvShareRecords...)
		allFoldersThere(ts)
		answerScript(ts, "towerui-share", runner.Result{})
		w := ts.do("POST", c.path, c.form, true)
		got := shareScripts(ts)
		if len(got) == 0 {
			t.Fatalf("%s: %q ran %q", name, errShown(t, w), shownCalls(got))
		}
		if cut := got[0][len(got[0])-2]; cut != c.cutOff {
			t.Errorf("%s: cuts off the clients of %q, want %q", name, cut, c.cutOff)
		}
	}

	// an edit of the unserved record that is taken back leaves them alone too
	ts := newTestServer(t)
	setProbe(ts, nfsUp)
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + strings.Replace(tank, "guest-rw", "guest-ro", 1))}, tower.ArgvShareRecords...)
	allFoldersThere(ts)
	answerExports(ts, runner.Result{Exit: 1, Stderr: []byte("FAILED: exportfs -ra rejected the new exports")})
	ts.do("POST", "/shares/edit", zz(url.Values{"smb_on": {"1"}, "access": {"guest-rw"}, "browseable": {"1"}, "nfs_on": {"1"}, "clients": {"192.0.2.4"}}), true)
	if got := shareScripts(ts); len(got) != 3 || got[2][len(got[2])-2] != "" {
		t.Errorf("taken back: ran %q", shownCalls(got))
	}
}

// answerExports answers the share script: its SMB runs pass, and its NFS runs give res.
func answerExports(ts *testServer, res runner.Result) {
	answerScript(ts, "towerui-share", runner.Result{})
	prev := ts.fake.Func
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 8 && argv[7] == "towerui-share" && argv[8] == "nfs" {
			return res, true, nil
		}
		return prev(ctx, argv)
	}
}

// nfsUp is the fixture's probe on a Tower that serves NFS.
var nfsUp = strings.Replace(withAna, "nfs-tools=0\nnfs=0", "nfs-tools=1\nnfs=1", 1)

// A new or edited share whose exports Tower rejects is taken back whole, since every later render
// would carry it and be rejected too: the record as it was, the folder's mode with it, the SMB file
// and the clients that gained something, and the message says so.
func TestSharesRejectedExportsTakeTheChangeBack(t *testing.T) {
	const tank, dir = "name=tank path=. smb=guest-ro users=studio nfs=rw clients=192.0.2.0/24", "/mnt/hdd/tank"
	rejected := runner.Result{Exit: 1, Stderr: []byte("FAILED: exportfs -ra rejected the new exports: exportfs: duplicated export entries:")}
	for name, c := range map[string]struct {
		path string
		form url.Values
		back []string
		msg  string
	}{
		"new, writable": {"/shares/new", url.Values{"name": {"New"}, "path": {dir + "/New"}, "smb_on": {"1"}, "access": {"guest-rw"}, "nfs_on": {"1"}, "clients": {"nas.lan 192.0.2.4"}},
			cuttingOff(folderArgv("smb", "hdd/tank", "new", "", dir+"/New", dir, tower.ModeRestore, false, ""), "New"),
			"; New is not shared: its record is taken back, and /mnt/hdd/tank/New stays, with the mode it had"},
		"edited, made read-only": {"/shares/edit", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "nfs_on": {"1"}, "clients": {"nas.lan 192.0.2.4"}},
			folderArgv("smb", "hdd/tank", "tank", tank, dir, dir, tower.ModeWritable, false, ""),
			"; tank is as it was before, its folder's mode too"},
		"edited, made writable by guests": {"/shares/edit", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "smb_on": {"1"}, "browseable": {"1"}, "access": {"guest-rw"}, "nfs_on": {"1"}, "clients": {"nas.lan 192.0.2.4"}},
			cuttingOff(folderArgv("smb", "hdd/tank", "tank", tank, dir, dir, tower.ModeWritable, false, ""), "tank"),
			"; tank is as it was before, its folder's mode too"},
	} {
		ts := newTestServer(t)
		setProbe(ts, nfsUp)
		answerExports(ts, rejected)
		w := ts.do("POST", c.path, c.form, true)
		got := shareScripts(ts)
		if len(got) != 3 || !slices.Equal(got[1], takingBack(nfsFileOnly)) || !slices.Equal(got[2], c.back) {
			t.Errorf("%s: runs %q\nwant the third to be %q", name, shownCalls(got), shownCalls([][]string{c.back}))
			continue
		}
		if text := string(ts.fake.Stdin(c.back...)); text != towertest.SMBFileText {
			t.Errorf("%s: the SMB file taken back:\n%s", name, text)
		}
		if e := errShown(t, w); !strings.Contains(e, "duplicated export entries") || !strings.HasSuffix(e, c.msg) {
			t.Errorf("%s: %q, want it to end with %q", name, e, c.msg)
		}
	}

	// A read-only share made writable gets its folder's mode back.
	ts := newTestServer(t)
	setProbe(ts, strings.Replace(nfsUp, "192.0.2.0/24(rw,", "192.0.2.0/24(ro,", 1))
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ShareRecordsOut, tank, "name=tank path=. nfs=ro clients=192.0.2.0/24", 1))}, tower.ArgvShareRecords...)
	answerExports(ts, rejected)
	ts.do("POST", "/shares/edit", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "nfs_on": {"1"}, "nfs_access": {"rw"}, "clients": {"nas.lan 192.0.2.4"}}, true)
	want := folderArgv("smb", "hdd/tank", "tank", "name=tank path=. nfs=ro clients=192.0.2.0/24", dir, dir, tower.ModeRestore, false, "")
	if got := shareScripts(ts); len(got) != 3 || !slices.Equal(got[2], want) {
		t.Errorf("runs %q", shownCalls(got))
	}
}

// A change that leaves the exports as they are is not undone when they cannot be written: nothing
// in them is its own. The failure is still said, and nobody is told the share is taken back.
func TestSharesKeepAChangeTheExportsDoNotHave(t *testing.T) {
	for name, c := range map[string]struct {
		path string
		form url.Values
	}{
		"a new SMB share": {"/shares/new", url.Values{"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "smb_on": {"1"}, "access": {"guest-ro"}, "browseable": {"1"}}},
		"a comment on a share with both": {"/shares/edit", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "smb_on": {"1"}, "access": {"guest-ro"}, "users": {"studio"}, "comment": {"x"}, "browseable": {"1"},
			"nfs_on": {"1"}, "nfs_access": {"rw"}, "clients": {"192.0.2.0/24"}}},
	} {
		ts := newTestServer(t)
		setProbe(ts, strings.Replace(nfsUp, "== nfs\n", "== nfs\n# by hand\n", 1)) // to be written again
		answerExports(ts, runner.Result{Exit: 1, Stderr: []byte("FAILED: cannot write /var/lib/nfs/shares.exports.tmp")})
		w := ts.do("POST", c.path, c.form, true)
		if got := shareScripts(ts); len(got) != 2 || !slices.Equal(got[1], nfsFileOnly) {
			t.Errorf("%s: runs %q", name, shownCalls(got))
		}
		if e := errShown(t, w); !strings.Contains(e, "cannot write /var/lib/nfs/shares.exports.tmp") || strings.Contains(e, "taken back") || strings.Contains(e, "as it was") {
			t.Errorf("%s: %q", name, e)
		}
	}
}

// exportfs -ra looks every client name up again, some 10 s for one that nobody answers for, under
// Tower's lock: a change that has nothing to do with NFS, beside an exports file that is right,
// leaves it alone. A share with an NFS part saved as it is has its names looked up again, and an
// exports file behind the records is written whatever changes.
func TestSharesLeaveTheExportsAlone(t *testing.T) {
	edit := func(holder, key string, more url.Values) url.Values {
		form := url.Values{"holder": {holder}, "key": {key}, "smb_on": {"1"}, "browseable": {"1"}}
		for k, v := range more {
			form[k] = v
		}
		return form
	}
	frames := edit("hdd/studio", "frames", url.Values{"access": {"guest-rw"}, "comment": {"x"}})
	behind := strings.Replace(nfsUp, towertest.NFSFileText, "", 1)
	for name, c := range map[string]struct {
		probe, path string
		form        url.Values
		runs        bool
	}{
		"an SMB share made":                  {nfsUp, "/shares/new", url.Values{"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "smb_on": {"1"}, "access": {"guest-ro"}, "browseable": {"1"}}, false},
		"an SMB share changed":               {nfsUp, "/shares/edit", frames, false},
		"an SMB share unshared":              {nfsUp, "/shares/unshare", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}}, false},
		"an SMB share changed, file behind":  {behind, "/shares/edit", frames, true},
		"an SMB share unshared, file behind": {behind, "/shares/unshare", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}}, true},
		"an NFS share unshared, not in the file": {strings.Replace(nfsUp, towertest.NFSFileText[strings.Index(towertest.NFSFileText, `"/mnt`):], "", 1),
			"/shares/unshare", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}}, true},
		"an NFS share saved as it is": {nfsUp, "/shares/edit", edit("hdd/tank", "tank", url.Values{"access": {"guest-ro"}, "users": {"studio"},
			"nfs_on": {"1"}, "nfs_access": {"rw"}, "clients": {"192.0.2.0/24"}}), true},
		"NFS taken off a share": {nfsUp, "/shares/edit", edit("hdd/tank", "tank", url.Values{"access": {"guest-ro"}, "users": {"studio"}}), true},
	} {
		ts := newTestServer(t)
		setProbe(ts, c.probe)
		answerExports(ts, runner.Result{})
		if w := ts.do("POST", c.path, c.form, true); errOf(t, w) != "" || w.Code != 303 {
			t.Fatalf("%s: %q", name, errShown(t, w))
		}
		if got := shareScripts(ts); got[0][8] != "smb" || (len(got) == 2) != c.runs {
			t.Errorf("%s: runs %q, the exports' too: want %v", name, shownCalls(got), c.runs)
		}
	}
}

// When taking it back fails too, both failures are said. A write whose answer never came is not
// taken back: Tower did not reject it, and the sweep writes the file.
func TestSharesTakingBackFails(t *testing.T) {
	form := url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "nfs_on": {"1"}, "clients": {"192.0.2.4"}}
	ts := newTestServer(t)
	setProbe(ts, nfsUp)
	n := 0
	ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		if !underTowerLock(argv) {
			return runner.Result{}, false, nil
		}
		n++
		return []runner.Result{{}, {Exit: 1, Stderr: []byte("FAILED: exportfs: boom")}, {Exit: 1, Stderr: []byte("FAILED: zfs set: pool suspended")}}[n-1], true, nil
	}
	if e := errShown(t, ts.do("POST", "/shares/edit", form, true)); !strings.Contains(e, "exportfs: boom") || !strings.Contains(e, "; putting tank back as it was failed too: ") || !strings.Contains(e, "pool suspended") {
		t.Errorf("%q", e)
	}
	ts = newTestServer(t)
	setProbe(ts, nfsUp)
	answerExports(ts, runner.Result{Exit: tower.BusyExit})
	ts.do("POST", "/shares/edit", form, true)
	if got := shareScripts(ts); len(got) != 2 {
		t.Errorf("a run the lock refused was taken back: %q", shownCalls(got))
	}
}

// An unshare ends the share's export whatever exportfs says of another share, which its message
// passes on, as a change Tower took in spite of another share's fault does.
func TestSharesUnshareBesideARejectedShare(t *testing.T) {
	warned := runner.Result{Stderr: []byte("WARN: exportfs -ra complains of the exports, and took the rest: exportfs: duplicated export entries:\nexportfs: \tnas.lan:/mnt/hdd/x\n")}
	const note = "; exportfs -ra complains of the exports, and took the rest: exportfs: duplicated export entries: exportfs: nas.lan:/mnt/hdd/x"
	for path, c := range map[string]struct {
		form url.Values
		nfs  []string
		msg  string
	}{
		"/shares/unshare": {url.Values{"holder": {"hdd/tank"}, "key": {"tank"}}, nfsFileOnly, "tank unshared; /mnt/hdd/tank and its files stay"},
		"/shares/edit":    {url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "nfs_on": {"1"}, "clients": {"192.0.2.4"}}, takingBack(nfsFileOnly), "tank saved"},
		"/shares/new":     {url.Values{"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "nfs_on": {"1"}, "clients": {"192.0.2.4"}}, takingBack(nfsFileOnly), "New shared: /mnt/hdd/tank/New"},
	} {
		ts := newTestServer(t)
		setProbe(ts, nfsUp)
		answerExports(ts, warned)
		w := ts.do("POST", path, c.form, true)
		if u, _ := url.Parse(location(w)); u.Query().Get("msg") != c.msg+note {
			t.Errorf("%s: %q, want %q", path, location(w), c.msg+note)
		}
		if got := shareScripts(ts); len(got) != 2 || !slices.Equal(got[1], c.nfs) {
			t.Errorf("%s: runs %q", path, shownCalls(got))
		}
	}
	// the sweep's audit line passes it on too
	ts := newTestServer(t)
	setProbe(ts, strings.Replace(nfsUp, towertest.NFSFileText, "", 1))
	answerExports(ts, warned)
	ts.repairOnce(context.Background())
	if got := shareScripts(ts); len(got) != 1 || !slices.Equal(got[0], nfsFileOnly) || !audited(ts, "sweep share-repair nfs -> ok"+note) {
		t.Errorf("sweep: %q", shownCalls(ts.fake.Calls()))
	}
}

// The Unshare panel promises the kept mode back only where the share script can put it back: on
// the folder itself, not under a holder that is not mounted, through another dataset, or for a
// folder that is missing (final review M5).
func TestSharesUnshareKeptModeWording(t *testing.T) {
	back := "the folder and its files stay, and the folder gets back its mode from before (755)."
	for _, c := range []struct {
		flag string
		set  func(*testServer)
		why  string
	}{
		{"", func(*testServer) {}, ""},
		{"contains another dataset", func(ts *testServer) {
			ts.fake.Set(runner.Result{Stdout: []byte(zfsListWith("hdd/studio/sub\t1\t16306034241536\t1\t1791159952\t/mnt/hdd/studio/Gallery Frames/sub\t-\t-\tno\n"))}, tower.ArgvZfsList...)
		}, ""},
		{"dataset not mounted", unmountStudio, "hdd/studio is not mounted"},
		{"folder missing", func(ts *testServer) { setFolders(ts, "missing /mnt/hdd/studio/Gallery Frames\ndir /mnt/hdd/tank\n") }, "the folder is missing"},
		{"on another dataset now", func(ts *testServer) {
			ts.fake.Set(runner.Result{Stdout: []byte(zfsListWith("hdd/frames\t1\t16306034241536\t1\t1791159952\t/mnt/hdd/studio/Gallery Frames\t-\t-\tyes\n"))}, tower.ArgvZfsList...)
			ts.fake.Set(runner.Result{Stdout: []byte(towertest.MountsOut + "hdd/frames /mnt/hdd/studio/Gallery\\040Frames zfs rw 0 0\n")}, tower.ArgvMounts...)
		}, "another dataset is mounted on the way to the folder"},
	} {
		ts := newTestServer(t)
		c.set(ts)
		ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + "hdd/studio\ttowerui:sharemode:frames\t755\n")}, tower.ArgvShareRecords...)
		body := ts.do("GET", "/shares", nil, true).Body.String()
		panel := body[strings.Index(body, `id="edit-frames"`):]
		panel = panel[:strings.Index(panel, "</section>")]
		if c.flag != "" && !strings.Contains(body, `<span class="name">Frames <span class="tag bad">`+c.flag+`</span>`) {
			t.Fatalf("%q: scene not flagged", c.flag)
		}
		if c.why == "" {
			if !strings.Contains(panel, back) {
				t.Errorf("%q: the panel does not promise the mode back: %s", c.flag, panel)
			}
			continue
		}
		dropped := "the folder and its files stay; its mode from before (755) is dropped, not put back: " + c.why + "."
		if strings.Contains(panel, "gets back its mode") || !strings.Contains(panel, dropped) {
			t.Errorf("%q: the panel says %s", c.flag, panel)
		}
	}
}

// Without the datasets or the mounts read every folder share would look on another dataset now,
// and the policy refuses every change: the rows say their state is not read and offer nothing
// (final review M3).
func TestSharesTabUnread(t *testing.T) {
	for key, argv := range map[string][]string{"mounts": tower.ArgvMounts, "datasets": tower.ArgvZfsList} {
		ts := newTestServer(t)
		ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("boom")}, argv...)
		body := ts.do("GET", "/shares", nil, true).Body.String()
		state := "not read: Tower&#39;s " + key + " could not be read"
		for _, name := range []string{"tank", "Frames"} {
			want := `<span class="led unknown info" tabindex="0" role="img" aria-label="` + state + `"><span class="tip"><span>` + state + `</span></span></span>` +
				`<span class="name">` + name + `</span>`
			if !strings.Contains(body, want) {
				t.Errorf("%s: /shares lacks %q", key, want)
			}
		}
		for _, gone := range []string{`popovertarget="edit-tank"`, `popovertarget="edit-frames"`, `class="tag bad"`, "on another dataset now", "dataset not mounted", `action="/shares/unshare"`} {
			if strings.Contains(body, gone) {
				t.Errorf("%s: /shares has %q", key, gone)
			}
		}
		// towerOS's own share does not depend on the mounts
		if !strings.Contains(body, `<span class="name">studio <span class="tag">towerOS's</span></span>`) {
			t.Errorf("%s: studio is gone", key)
		}
	}
}

// A towerui share named like towerOS's own share is left out of the SMB file: its SMB icon says
// so and, with nothing else served, its light is bad (final review M4).
func TestSharesTabImageSectionName(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + "hdd/tank\ttowerui:share:studio\tname=Studio path=. smb=guest-ro\n")}, tower.ArgvShareRecords...)
	ts.fake.Set(runner.Result{Stdout: []byte("dir /mnt/hdd/studio/Gallery Frames\ndir /mnt/hdd/tank\n")}, tower.ArgvFolders([]tower.FolderAt{{Base: "/mnt/hdd/studio", Folder: "/mnt/hdd/studio/Gallery Frames"}, {Base: "/mnt/hdd/tank", Folder: "/mnt/hdd/tank"}})...)
	body := ts.do("GET", "/shares", nil, true).Body.String()
	left := "left out: towerOS&#39;s own smb.conf has a share named Studio"
	for _, want := range []string{
		`<span class="led bad info" tabindex="0" role="img" aria-label="` + left + `"><span class="tip"><span>` + left + `</span></span></span><span class="name">Studio</span>`,
		`<span class="tip"><span><b>SMB</b> \\tower\Studio</span><span>anyone reads</span><span>` + left + `</span></span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/shares lacks %q", want)
		}
	}
}

// moveTank is Tower after a `zfs set mountpoint=/mnt/tank hdd/tank` typed on it.
func moveTank(ts *testServer) {
	ts.fake.Set(runner.Result{Stdout: []byte(strings.ReplaceAll(towertest.ZfsListOut, "\t/mnt/hdd/tank\t", "\t/mnt/tank\t"))}, tower.ArgvZfsList...)
	ts.fake.Set(runner.Result{Stdout: []byte(strings.ReplaceAll(towertest.MountsOut, " /mnt/hdd/tank ", " /mnt/tank "))}, tower.ArgvMounts...)
	ts.fake.Set(runner.Result{Stdout: []byte("dir /mnt/hdd/studio/Gallery Frames\ndir /mnt/tank\n")},
		tower.ArgvFolders([]tower.FolderAt{towertest.ShareFolders[0], {Base: "/mnt/tank", Folder: "/mnt/tank"}})...)
}

// A share whose folder left /mnt/hdd and /mnt/nvme with its dataset's mount point is in neither
// file: the row says so and offers Unshare alone.
func TestSharesTabFolderMovedAway(t *testing.T) {
	ts := newTestServer(t)
	moveTank(ts)
	body := ts.do("GET", "/shares", nil, true).Body.String()
	const why = "not served: folder cannot be shared"
	for _, want := range []string{
		`<span class="led bad info" tabindex="0" role="img" aria-label="` + why + `"><span class="tip"><span>` + why + `</span></span></span>` +
			`<span class="name">tank <span class="tag bad">folder cannot be shared</span></span><span class="folder">/mnt/tank</span>`,
		`title="Unshare tank"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/shares lacks %q", want)
		}
	}
	w := ts.do("POST", "/shares/edit", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "smb_on": {"1"}, "access": {"guest-ro"}}, true)
	if e := errShown(t, w); !strings.Contains(e, "tank is flagged folder cannot be shared: it can only be unshared") || len(shareScripts(ts)) != 0 {
		t.Errorf("edit: %q", e)
	}
}

// A share is green only when the file of each protocol Tower serves has it: one the file lacks (a
// hand edit, a run that broke off, another record's name) says which file.
func TestSharesTabFileLacksTheShare(t *testing.T) {
	smb, nfs := "not served: /var/lib/samba/shares.conf on Tower lacks it", "not served: /var/lib/nfs/shares.exports on Tower lacks it"
	tankSMB := towertest.SMBFileText[strings.Index(towertest.SMBFileText, "[tank]"):]
	tankNFS := towertest.NFSFileText[strings.Index(towertest.NFSFileText, `"/mnt`):]
	for name, c := range map[string]struct {
		probe          string
		led, state     string
		smbTip, nfsTip string
	}{
		"both have it":   {nfsUp, "on", "served", "", ""},
		"smb lacks it":   {strings.Replace(nfsUp, tankSMB, "", 1), "bad", smb, "<span>" + smb + "</span>", ""},
		"nfs lacks it":   {strings.Replace(nfsUp, tankNFS, "", 1), "bad", nfs, "", "<span>" + nfs + "</span>"},
		"another folder": {strings.Replace(nfsUp, "path = /mnt/hdd/tank\n", "path = /mnt/hdd/tank2\n", 1), "bad", smb, "<span>" + smb + "</span>", ""},
		"nfs is down":    {strings.Replace(withAna, tankNFS, "", 1), "on", "served", "", "<span>not served: NFS is not installed on Tower (nfs-utils): no NFS server</span>"},
	} {
		ts := newTestServer(t)
		setProbe(ts, c.probe)
		body := ts.do("GET", "/shares", nil, true).Body.String()
		for _, want := range []string{
			`<span class="led ` + c.led + ` info" tabindex="0" role="img" aria-label="` + c.state + `"><span class="tip"><span>` + c.state + `</span></span></span><span class="name">tank</span>`,
			`<span><b>SMB</b> \\tower\tank</span><span>anyone reads; studio writes</span>` + c.smbTip + `</span></span>`,
			`<span><b>NFS</b> tower:/mnt/hdd/tank</span><span>for 192.0.2.0/24, read-write</span>` + c.nfsTip + `</span></span>`,
			`title="Edit tank"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: /shares lacks %q", name, want)
			}
		}
	}
}

// A share whose dataset is not mounted is flagged and can still be unshared: the property goes,
// and the kept mode with it, which the audit line says.
func TestSharesUnshareNotMounted(t *testing.T) {
	ts := newTestServer(t)
	unmountStudio(ts)
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + "hdd/studio\ttowerui:sharemode:frames\t755\n")}, tower.ArgvShareRecords...)
	body := ts.do("GET", "/shares", nil, true).Body.String()
	if !strings.Contains(body, `<span class="name">Frames <span class="tag bad">dataset not mounted</span></span><span class="folder">/mnt/hdd/studio/Gallery Frames</span>`) {
		t.Fatal("Frames is not flagged as not mounted")
	}
	smb := cuttingOff(folderArgv("smb", "hdd/studio", "frames", "", "/mnt/hdd/studio/Gallery Frames", "/mnt/hdd/studio", tower.ModeRestore, false, ""), "Frames")
	ts.fake.Set(runner.Result{Stdout: []byte("NOTE: /mnt/hdd/studio/Gallery Frames is not there; the kept mode is dropped\nDONE: smb shares written\n")}, smb...)
	w := ts.do("POST", "/shares/unshare", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}}, true)
	if errOf(t, w) != "" || runs(ts, smb) == 0 {
		t.Fatalf("err %q calls %q", errOf(t, w), shareScripts(ts))
	}
	if text := string(ts.fake.Stdin(smb...)); strings.Contains(text, "Frames") || !strings.Contains(text, "[tank]") {
		t.Fatalf("smb text:\n%s", text)
	}
	if u, _ := url.Parse(location(w)); u.Path != "/shares" || !strings.Contains(u.Query().Get("msg"), "Frames unshared") ||
		!strings.Contains(u.Query().Get("msg"), "its mode from before (755) is not put back: hdd/studio is not mounted") {
		t.Fatalf("redirect %q", location(w))
	}
	if !audited(ts, "password unshare frames on hdd/studio (kept mode 755 dropped: hdd/studio is not mounted) -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
}

func TestSharesBusy(t *testing.T) {
	ts := newTestServer(t)
	ts.actMu.Lock()
	defer ts.actMu.Unlock()
	for path, form := range map[string]url.Values{
		"/shares/new":     {"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "smb_on": {"1"}, "access": {"guest-rw"}},
		"/shares/edit":    {"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "access": {"guest-rw"}},
		"/shares/unshare": {"holder": {"hdd/studio"}, "key": {"frames"}},
	} {
		if w := ts.do("POST", path, form, true); !strings.Contains(errOf(t, w), "another action is running") {
			t.Errorf("%s busy: %q", path, errOf(t, w))
		}
	}
	if n := len(shareScripts(ts)); n != 0 {
		t.Fatalf("a share script ran while busy: %q", shareScripts(ts))
	}
}

// A change on a state whose mounts could not be read is refused: every folder share would read as
// on another dataset now, and the files would be rendered without them.
func TestSharesRefusedWithoutMounts(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("boom")}, tower.ArgvMounts...)
	for path, form := range map[string]url.Values{
		"/shares/new":     {"name": {"New"}, "path": {"/mnt/hdd/tank/New"}, "smb_on": {"1"}, "access": {"guest-rw"}},
		"/shares/edit":    {"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "access": {"guest-rw"}},
		"/shares/unshare": {"holder": {"hdd/studio"}, "key": {"frames"}},
	} {
		if w := ts.do("POST", path, form, true); !strings.Contains(errShown(t, w), "mounts could not be read") {
			t.Errorf("%s: %q", path, errShown(t, w))
		}
	}
	setProbe(ts, strings.Replace(towertest.ShareProbeOut, "\twrite list = studio\n", "", 1))
	ts.opt.ShareRepair = true
	ts.Sweep(context.Background())
	if n := len(shareScripts(ts)); n != 0 {
		t.Fatalf("a share script ran without the mounts: %q", shareScripts(ts))
	}
}

// The Samba password actions live on the Shares tab now: they come back to it.
func TestSharesSambaPasswordsRedirect(t *testing.T) {
	ts := newTestServer(t)
	setProbe(ts, withAna)
	set := locked(tower.ArgvSmbPasswd("studio")...)
	ts.fake.Set(runner.Result{}, set...)
	w := ts.do("POST", "/shares/smbpasswd", url.Values{"user": {"studio"}, "passphrase": {"correct horse"}, "passphrase2": {"correct horse"}}, true)
	if u, _ := url.Parse(location(w)); errOf(t, w) != "" || u.Path != "/shares" {
		t.Fatalf("set: %q", location(w))
	}
	w = ts.do("POST", "/shares/smbpasswd", url.Values{"user": {"studio\nx"}}, true)
	if u, _ := url.Parse(location(w)); u.Path != "/shares" {
		t.Fatalf("refused set: %q", location(w))
	}
	rm := locked(tower.ArgvSmbPasswdRemove("anne")...)
	ts.fake.Set(runner.Result{}, rm...)
	w = ts.do("POST", "/shares/smbpasswd/remove", url.Values{"user": {"anne"}}, true)
	if u, _ := url.Parse(location(w)); errOf(t, w) != "" || u.Path != "/shares" {
		t.Fatalf("remove: %q", location(w))
	}
}

// The sweep renders both files from the folder shares and rewrites the one on Tower that differs.
func TestSweepRepairsFolderShares(t *testing.T) {
	ts := newTestServer(t)
	smb := folderArgv("smb", "", "", "", "", "", tower.ModeKeep, false, "")
	// The fixture's files match the records: nothing to do.
	ts.repairOnce(context.Background())
	if n := len(shareScripts(ts)); n != 0 {
		t.Fatalf("a repair ran with nothing to repair: %q", shareScripts(ts))
	}
	// The SMB file on Tower is stale (edited by hand, or written by an older towerui): rewritten.
	setProbe(ts, strings.Replace(towertest.ShareProbeOut, "\twrite list = studio\n", "", 1))
	ts.fake.Set(runner.Result{}, smb...)
	ts.repairOnce(context.Background())
	if runs(ts, smb) == 0 || string(ts.fake.Stdin(smb...)) != towertest.SMBFileText {
		t.Fatalf("calls %q stdin %q", shareScripts(ts), ts.fake.Stdin(smb...))
	}
	if !audited(ts, "sweep share-repair smb -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
	// The NFS file is gone (a boot) but Tower has no NFS server: nothing is written for it.
	probe := strings.Replace(towertest.ShareProbeOut, towertest.NFSFileText, "", 1)
	setProbe(ts, probe)
	nfs := folderArgv("nfs", "", "", "", "", "", tower.ModeKeep, false, "")
	ts.repairOnce(context.Background())
	if runs(ts, nfs) > 0 {
		t.Fatal("the NFS file was written although Tower serves no NFS")
	}
	// With a server it is, and a repeated failure (retried RepairRetry later) is audited once.
	setProbe(ts, strings.Replace(probe, "nfs-tools=0\nnfs=0", "nfs-tools=1\nnfs=1", 1))
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("FAILED: exportfs -ra: boom")}, nfs...)
	ts.repairOnce(context.Background())
	t0 := ts.opt.Now()
	ts.opt.Now = func() time.Time { return t0.Add(RepairRetry) }
	ts.repairOnce(context.Background())
	if string(ts.fake.Stdin(nfs...)) != towertest.NFSFileText || runs(ts, nfs) != 2 {
		t.Fatalf("nfs runs %q stdin %q", shareScripts(ts), ts.fake.Stdin(nfs...))
	}
	if n := strings.Count(strings.Join(flatten(ts.fake.Calls()), "\n"), "sweep share-repair nfs -> failed"); n != 1 {
		t.Fatalf("a repeated failure is audited %d times, want once", n)
	}
	// A probe that failed leaves everything alone.
	ts.fake.Set(runner.Result{Exit: 1}, probeArgv...)
	before := len(shareScripts(ts))
	ts.repairOnce(context.Background())
	if len(shareScripts(ts)) != before {
		t.Fatal("a repair ran on a failed probe")
	}
}

// runs counts the recorded calls of argv.
func runs(ts *testServer, argv []string) int {
	n := 0
	for _, c := range ts.fake.Calls() {
		if slices.Equal(c, argv) {
			n++
		}
	}
	return n
}

// repairAt runs the repair sweep at sweepT0 + d and returns how often it ran script (a share
// script) and read the share records (once for its own read, twice with the locked re-read).
func repairAt(ts *testServer, script []string, d time.Duration) (writes, reads int) {
	ts.opt.Now = func() time.Time { return sweepT0.Add(d) }
	w, r := runs(ts, script), runs(ts, tower.ArgvShareRecords)
	ts.repairOnce(context.Background())
	return runs(ts, script) - w, runs(ts, tower.ArgvShareRecords) - r
}

// staleSMB is the share probe with an SMB file the records no longer match: the sweep writes it.
var staleSMB = strings.Replace(towertest.ShareProbeOut, "\twrite list = studio\n", "", 1)

// A render Tower rejected is written again only RepairRetry later, the sweeps meanwhile making no
// locked re-read, and at once when the records change it; a file that matches the records forgets
// the failure.
func TestSweepBacksOffARejectedRender(t *testing.T) {
	ts := newTestServer(t)
	smb := folderArgv("smb", "", "", "", "", "", tower.ModeKeep, false, "")
	setProbe(ts, staleSMB)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("FAILED: testparm: boom")}, smb...)
	failed := "sweep share-repair smb -> failed: "
	if w, _ := repairAt(ts, smb, 0); w != 1 || audits(ts, failed) != 1 {
		t.Fatal("the stale file was not written, or its failure not audited")
	}
	for d := time.Minute; d < RepairRetry; d += time.Minute {
		if w, r := repairAt(ts, smb, d); w != 0 || r != 1 {
			t.Fatalf("%v after the failure: %d writes, %d reads of the records, want 0 and 1", d, w, r)
		}
	}
	if w, _ := repairAt(ts, smb, RepairRetry); w != 1 || audits(ts, failed) != 1 {
		t.Fatalf("not retried RepairRetry after the failure, or the repeat audited (%d audits)", audits(ts, failed))
	}
	// The records change the render: it is written at once, its failure audited, and then held.
	recordsB := strings.Replace(towertest.ShareRecordsOut, "smb=guest-rw", "smb=guest-rw comment=x", 1)
	ts.fake.Set(runner.Result{Stdout: []byte(recordsB)}, tower.ArgvShareRecords...)
	if w, _ := repairAt(ts, smb, RepairRetry+time.Minute); w != 1 || audits(ts, failed) != 2 {
		t.Fatal("a changed render was not written at once, or its failure not audited")
	}
	if w, _ := repairAt(ts, smb, RepairRetry+2*time.Minute); w != 0 {
		t.Fatal("the changed render is not held after its failure")
	}
	// The file matches the records: nothing is written and the failure is forgotten, so the same
	// render failing again is written at once and audited.
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut)}, tower.ArgvShareRecords...)
	setProbe(ts, towertest.ShareProbeOut)
	if w, _ := repairAt(ts, smb, RepairRetry+3*time.Minute); w != 0 {
		t.Fatal("a file that matches the records was written")
	}
	ts.fake.Set(runner.Result{Stdout: []byte(recordsB)}, tower.ArgvShareRecords...)
	if w, _ := repairAt(ts, smb, RepairRetry+4*time.Minute); w != 1 || audits(ts, failed) != 3 {
		t.Fatal("a failure from before the file matched still holds the render back")
	}
}

// A write Tower's lock refused says nothing of the render: the next sweep writes it again, after a
// first try as after the retry of a render Tower rejected. The refusals add no audit line: the
// render's first failure is audited, the rest only logged.
func TestSweepRetriesABusyRepairNextMinute(t *testing.T) {
	ts := newTestServer(t)
	smb := folderArgv("smb", "", "", "", "", "", tower.ModeKeep, false, "")
	setProbe(ts, staleSMB)
	busy := runner.Result{Exit: tower.BusyExit}
	ts.fake.Set(busy, smb...)
	if w, _ := repairAt(ts, smb, 0); w != 1 {
		t.Fatal("the stale file was not written")
	}
	if w, _ := repairAt(ts, smb, time.Minute); w != 1 {
		t.Fatal("a write Tower's lock refused is not retried the next minute")
	}
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("FAILED: testparm: boom")}, smb...)
	if w, _ := repairAt(ts, smb, 2*time.Minute); w != 1 {
		t.Fatal("not retried the minute after a second refusal")
	}
	ts.fake.Set(busy, smb...)
	if w, _ := repairAt(ts, smb, 2*time.Minute+RepairRetry); w != 1 {
		t.Fatal("the rejected render is not retried RepairRetry later")
	}
	ts.fake.Set(runner.Result{}, smb...)
	if w, _ := repairAt(ts, smb, 3*time.Minute+RepairRetry); w != 1 || !audited(ts, "sweep share-repair smb -> ok") {
		t.Fatal("a retry Tower's lock refused is not retried the next minute")
	}
	if n := audits(ts, "sweep share-repair smb -> failed: "); n != 1 {
		t.Fatalf("a render's failures are audited %d times, want once", n)
	}
}

// A write that did not run after one whose end was not seen says nothing of the render either: Tower's
// verdict, when it comes, is still told there, once.
func TestSweepAuditsARejectionAfterAnUnseenEnd(t *testing.T) {
	smb := folderArgv("smb", "", "", "", "", "", tower.ModeKeep, false, "")
	for name, between := range map[string]struct {
		res runner.Result
		err error
	}{"busy": {runner.Result{Exit: tower.BusyExit}, nil}, "never sent": {runner.Result{}, errNotSent}} {
		ts := newTestServer(t)
		setProbe(ts, staleSMB)
		for i, step := range []struct {
			res             runner.Result
			err             error
			unknown, failed int // the audit lines so far
		}{
			{runner.Result{}, runner.ErrStillRunning, 1, 0},
			{between.res, between.err, 1, 0},
			{runner.Result{Exit: 1, Stderr: []byte("FAILED: testparm: boom")}, nil, 1, 1},
			{between.res, between.err, 1, 1},
			{runner.Result{Exit: 1, Stderr: []byte("FAILED: testparm: boom")}, nil, 1, 1},
		} {
			ts.fake.Func = func(_ context.Context, a []string) (runner.Result, bool, error) {
				return step.res, slices.Equal(a, smb), step.err
			}
			if w, _ := repairAt(ts, smb, time.Duration(i)*RepairRetry); w != 1 {
				t.Fatalf("%s: sweep %d did not write the file", name, i)
			}
			if u, f := audits(ts, "sweep share-repair smb -> unknown: "), audits(ts, "sweep share-repair smb -> failed: "); u != step.unknown || f != step.failed {
				t.Fatalf("%s: after sweep %d: %d unknown and %d failed, want %d and %d", name, i, u, f, step.unknown, step.failed)
			}
		}
	}
}

// A write the link lost (the session open timed out, the link dropped) never reached Tower's
// verdict either: it is retried the next minute. Only the share script's own failure (testparm,
// exportfs -ra) waits RepairRetry.
func TestSweepRetriesARepairTheLinkLostNextMinute(t *testing.T) {
	ts := newTestServer(t)
	smb := folderArgv("smb", "", "", "", "", "", tower.ModeKeep, false, "")
	setProbe(ts, staleSMB)
	var lost atomic.Bool
	lost.Store(true)
	ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		if lost.Load() && slices.Equal(argv, smb) {
			return runner.Result{}, true, fmt.Errorf("%w: session open timed out", runner.ErrTransport)
		}
		return runner.Result{}, false, nil
	}
	if w, _ := repairAt(ts, smb, 0); w != 1 || audits(ts, "sweep share-repair smb -> failed: ") != 1 {
		t.Fatal("the stale file was not written, or its failure not audited")
	}
	lost.Store(false)
	ts.fake.Set(runner.Result{}, smb...)
	if w, _ := repairAt(ts, smb, time.Minute); w != 1 || !audited(ts, "sweep share-repair smb -> ok") {
		t.Fatal("a write the link lost is not retried the next minute")
	}
}

// beforeHDD sets what Tower answers at a boot while hdd is not imported yet: nothing of it is there
// but its shares in the two files.
func beforeHDD(ts *testServer) {
	without := func(out string) string {
		var b strings.Builder
		for line := range strings.Lines(out) {
			if !strings.HasPrefix(line, "hdd") {
				b.WriteString(line)
			}
		}
		return b.String()
	}
	ts.fake.Set(runner.Result{Stdout: []byte(without(towertest.ZfsListOut))}, tower.ArgvZfsList...)
	ts.fake.Set(runner.Result{Stdout: []byte(without(towertest.MountsOut))}, tower.ArgvMounts...)
	ts.fake.Set(runner.Result{}, tower.ArgvShareRecords...)
}

// At a boot towerui may read Tower before hdd is imported: the sweep leaves the files, which hold
// hdd's shares, as they are, and takes only what is wrong of nvme's out of them.
func TestSweepBeforeThePoolAtBoot(t *testing.T) {
	const gone = "\"/mnt/nvme/gone\" *(rw,sync,no_subtree_check,all_squash,anonuid=65534,anongid=100)\n"
	for extra, runs := range map[string][][]string{"": nil, gone: {nfsFileOnly}} {
		ts := newTestServer(t)
		ts.opt.ShareRepair = true
		setProbe(ts, nfsUp+extra)
		answerScript(ts, "towerui-share", runner.Result{})
		beforeHDD(ts)
		ts.Sweep(context.Background())
		if got := shareScripts(ts); !slices.EqualFunc(got, runs, slices.Equal) {
			t.Fatalf("hdd is not imported, the exports also have %q, and the sweep ran %q", extra, shownCalls(got))
		}
		if text := string(ts.fake.Stdin(nfsFileOnly...)); runs != nil && text != towertest.NFSFileText {
			t.Errorf("the exports written:\n%s", text)
		}
	}
}

// A share made in that window is written beside hdd's, which stay in the files.
func TestSharesNewBeforeThePoolAtBoot(t *testing.T) {
	ts := newTestServer(t)
	setProbe(ts, nfsUp)
	answerScript(ts, "towerui-share", runner.Result{})
	beforeHDD(ts)
	w := ts.do("POST", "/shares/new", url.Values{"name": {"New"}, "path": {"/mnt/nvme/New"}, "smb_on": {"1"}, "access": {"guest-rw"}, "browseable": {"1"}, "nfs_on": {"1"}, "clients": {"*"}}, true)
	got := shareScripts(ts)
	if errOf(t, w) != "" || len(got) != 2 {
		t.Fatalf("err %q runs %q", errOf(t, w), shownCalls(got))
	}
	for i, want := range []string{towertest.SMBFileText, towertest.NFSFileText} {
		_, shares, _ := strings.Cut(want, "\n")
		if text := string(ts.fake.Stdin(got[i]...)); !strings.Contains(text, shares) || !strings.Contains(text, "/mnt/nvme/New") {
			t.Errorf("written:\n%s", text)
		}
	}
}

// A share that is left out of the SMB file while its record stands (its folder is away for a moment,
// its dataset not mounted, its owner's account missing) loses nobody their access: whoever writes
// the file without it, the sweep or another share's change, lets its clients finish. They are cut
// off when the record gives them less than the file did, and by an edit or an unshare of the share
// itself, the file having it still or not.
func TestSharesLeftOutCutsNobodyOff(t *testing.T) {
	const (
		file   = "[Frames]\n\tpath = /mnt/hdd/studio/Gallery Frames\n\tforce user = nobody\n\tforce group = users\n\tguest ok = yes\n\tread only = no\n"
		record = "hdd/studio\ttowerui:share:frames\tname=Frames path=Gallery%20Frames smb=guest-rw"
	)
	missing := func(ts *testServer) {
		ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
			if len(argv) < 4 || argv[3] != "towerui-folders" {
				return runner.Result{}, false, nil
			}
			var out strings.Builder
			for i := 5; i < len(argv); i += 2 {
				out.WriteString(cond(strings.HasPrefix(argv[i], "/mnt/hdd/studio/"), "missing ", "dir ") + argv[i] + "\n")
			}
			return runner.Result{Stdout: []byte(out.String())}, true, nil
		}
	}
	noOwner := func(ts *testServer) {
		allFoldersThere(ts)
		setProbe(ts, strings.Replace(nfsUp, file, strings.Replace(file, "nobody", "gone", 1), 1))
	}
	dropped := func(ts *testServer) {
		missing(ts)
		setProbe(ts, strings.Replace(nfsUp, file, "", 1))
	}
	frames := func(form url.Values) url.Values {
		form.Set("holder", "hdd/studio")
		form.Set("key", "frames")
		return form
	}
	writable := frames(url.Values{"smb_on": {"1"}, "access": {"guest-rw"}, "browseable": {"1"}, "comment": {"x"}})
	readOnly := frames(url.Values{"smb_on": {"1"}, "access": {"guest-ro"}, "browseable": {"1"}})
	tank := url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "smb_on": {"1"}, "access": {"guest-ro"}, "users": {"studio"}, "browseable": {"1"},
		"nfs_on": {"1"}, "nfs_access": {"rw"}, "clients": {"192.0.2.0/24"}, "comment": {"x"}}
	for name, c := range map[string]struct {
		away   func(*testServer)
		record string
		path   string // none: the sweep
		form   url.Values
		cutOff string
	}{
		"folder missing, the sweep":                      {missing, record, "", nil, ""},
		"folder missing, another share changed":          {missing, record, "/shares/edit", tank, ""},
		"not mounted, the sweep":                         {unmountStudio, record, "", nil, ""},
		"not mounted, another share changed":             {unmountStudio, record, "/shares/edit", tank, ""},
		"no owner account, the sweep":                    {noOwner, record + " owner=gone", "", nil, ""},
		"no owner account, another share changed":        {noOwner, record + " owner=gone", "/shares/edit", tank, ""},
		"folder missing, the record opened up":           {missing, strings.Replace(record, "smb=guest-rw", "smb=guest-rw comment=x", 1), "", nil, ""},
		"folder missing, the record read-only by now":    {missing, strings.Replace(record, "guest-rw", "guest-ro", 1), "", nil, "Frames"},
		"not mounted, the record read-only by now":       {unmountStudio, strings.Replace(record, "guest-rw", "guest-ro", 1), "/shares/edit", tank, "Frames"},
		"no owner account, the record read-only by now":  {noOwner, strings.Replace(record, "guest-rw", "guest-ro", 1) + " owner=gone", "", nil, "Frames"},
		"no owner account, which the file does not have": {missing, record + " owner=gone", "", nil, "Frames"},
		"folder missing, the record without SMB by now":  {missing, strings.Replace(record, "smb=guest-rw", "nfs=ro clients=*", 1), "", nil, "Frames"},
		"another folder in the record, missing":          {missing, strings.Replace(record, "Gallery%20Frames", "Other", 1), "", nil, "Frames"},
		"folder missing, the record under another name":  {missing, strings.Replace(record, "name=Frames", "name=Photos", 1), "", nil, "Frames"},
		"folder missing, edited, its access as it was":   {missing, record, "/shares/edit", writable, ""},
		"folder missing, made read-only":                 {missing, record, "/shares/edit", readOnly, "Frames"},
		"folder missing, unshared":                       {missing, record, "/shares/unshare", frames(url.Values{}), "Frames"},
		"not mounted, unshared":                          {unmountStudio, record, "/shares/unshare", frames(url.Values{}), "Frames"},
		"left out already, edited, its access as it was": {dropped, record, "/shares/edit", writable, ""},
		"left out already, made read-only":               {dropped, record, "/shares/edit", readOnly, "Frames"},
		"left out already, unshared":                     {dropped, record, "/shares/unshare", frames(url.Values{}), "Frames"},
	} {
		ts := newTestServer(t)
		setProbe(ts, nfsUp)
		c.away(ts)
		ts.fake.Set(runner.Result{Stdout: []byte(strings.SplitAfter(towertest.ShareRecordsOut, "\n")[0] + c.record + "\n")}, tower.ArgvShareRecords...)
		answerScript(ts, "towerui-share", runner.Result{})
		if c.path == "" {
			ts.repairOnce(context.Background())
		} else if w := ts.do("POST", c.path, c.form, true); errOf(t, w) != "" || w.Code != 303 {
			t.Fatalf("%s: %q", name, errShown(t, w))
		}
		got := shareScripts(ts)
		if len(got) == 0 || got[0][8] != "smb" {
			t.Errorf("%s: runs %q", name, shownCalls(got))
			continue
		}
		if cut := got[0][len(got[0])-2]; cut != c.cutOff {
			t.Errorf("%s: cuts off the clients of %q, want %q", name, cut, c.cutOff)
		}
	}
}

// A share whose folder went missing is left out of the files: the sweep writes them once without
// it and then finds nothing to do (no repair loop).
func TestSweepNoLoopOnMissingFolder(t *testing.T) {
	ts := newTestServer(t)
	setFolders(ts, "missing /mnt/hdd/studio/Gallery Frames\ndir /mnt/hdd/tank\n")
	smb := folderArgv("smb", "", "", "", "", "", tower.ModeKeep, false, "")
	ts.fake.Set(runner.Result{}, smb...)
	ts.repairOnce(context.Background())
	written := string(ts.fake.Stdin(smb...))
	if len(shareScripts(ts)) != 1 || strings.Contains(written, "Frames") || !strings.Contains(written, "[tank]") {
		t.Fatalf("runs %q, text:\n%s", shareScripts(ts), written)
	}
	setProbe(ts, strings.Replace(towertest.ShareProbeOut, towertest.SMBFileText, written, 1))
	for range 3 {
		ts.repairOnce(context.Background())
	}
	if n := len(shareScripts(ts)); n != 1 {
		t.Fatalf("the sweep keeps rewriting a file that already lacks the flagged share: %q", shareScripts(ts))
	}
}

// What towerui check prints: each share's name, folder, protocols and flag.
func TestSharesSummary(t *testing.T) {
	f := towertest.NewFake()
	f.Set(runner.Result{Stdout: []byte("missing /mnt/hdd/studio/Gallery Frames\ndir /mnt/hdd/tank\n")}, tower.ArgvFolders(towertest.ShareFolders)...)
	st, err := tower.Gather(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	lines := ShareSummary(st, "192.0.2.2")
	want := []string{
		"shares smb=served nfs=not installed on Tower (nfs-utils): no NFS server files /var/lib/samba/shares.conf /var/lib/nfs/shares.exports",
		"share studio           /mnt/hdd/studio                  smb     towerOS's",
		"share Frames           /mnt/hdd/studio/Gallery Frames   smb     [folder missing]",
		"share tank             /mnt/hdd/tank                    smb,nfs",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// Storage keeps no share UI: the Shares tab is where shares are made and read.
func TestStorageHasNoShares(t *testing.T) {
	ts := newTestServer(t)
	addDataset(ts)
	body := ts.do("GET", "/storage", nil, true).Body.String()
	for _, gone := range []string{`Shares</h2>`, `popovertarget="share-`, `class="badge"`, `/dataset/share`, `Samba passwords`} {
		if strings.Contains(body, gone) {
			t.Errorf("storage still has %q", gone)
		}
	}
	if r := ts.do("POST", "/dataset/share", url.Values{"dataset": {"hdd/tank"}, "proto": {"smb"}}, true); r.Code != 404 && r.Code != 405 {
		t.Errorf("POST /dataset/share answers %d, want it gone", r.Code)
	}
}
