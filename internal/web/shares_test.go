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

var probeArgv = tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile)

// setProbe makes the shares probe print out from now on, as a change on Tower would.
func setProbe(ts *testServer, out string) {
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, probeArgv...)
}

// withAna is the fixture probe with a second Samba user and account, anne, whom no smb.conf names.
var withAna = strings.Replace(strings.Replace(towertest.ShareProbeOut, "user=studio\n", "user=studio\nuser=anne\n", 1),
	"account=studio:1002:100:users\n", "account=studio:1002:100:users\naccount=anne:1004:100:users\naccount=bob:1003:1003:bob\n", 1)

func TestSharesUnknownWhenProbeFails(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("probe boom")}, probeArgv...)
	body := ts.do("GET", "/shares", nil, true).Body.String()
	if !strings.Contains(body, `<b>SMB</b> unknown: `) || !strings.Contains(body, `<b>NFS</b> unknown: `) || strings.Contains(body, "not served") {
		t.Fatalf("a failed probe must read as unknown, not as not served")
	}
	if strings.Contains(body, "Samba users") || strings.Contains(body, `id="smbpasswd"`) {
		t.Fatal("the Samba users line is shown on a failed probe")
	}
	// The sweep writes nothing on a partial read.
	ts.opt.ShareRepair = true
	ts.Sweep(context.Background())
	if len(shareScripts(ts)) != 0 {
		t.Fatal("the sweep wrote on a failed probe")
	}
	// A Samba password is refused too: the accounts are unknown.
	w := ts.do("POST", "/shares/smbpasswd", url.Values{"user": {"studio"}, "passphrase": {"correct horse"}, "passphrase2": {"correct horse"}}, true)
	if !strings.Contains(errOf(t, w), "could not be read") || runs(ts, locked(tower.ArgvSmbPasswd("studio")...)) > 0 {
		t.Fatalf("smbpasswd on a failed probe: %q", errOf(t, w))
	}
}

func TestSweepSharesOneRead(t *testing.T) {
	ts := newTestServer(t)
	ts.opt.ShareRepair = true
	before := len(ts.fake.Calls())
	ts.Sweep(context.Background())
	n := 0
	for _, c := range ts.fake.Calls()[before:] {
		if strings.Join(c, " ") == strings.Join(tower.ArgvZfsList, " ") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("one sweep gathered the state %d times, want 1", n)
	}
	ts.opt.AutoLock, ts.opt.ShareRepair = false, false
	before = len(ts.fake.Calls())
	ts.Sweep(context.Background())
	if len(ts.fake.Calls()) != before {
		t.Fatal("a sweep with nothing enabled read the state")
	}
}

// The shares probe runs with every read of the shares, as the records do: nothing keeps it between
// page loads and sweeps.
func TestProbeRunsWithEveryRead(t *testing.T) {
	ts := newTestServer(t)
	ts.opt.ShareRepair = true
	ts.do("GET", "/shares", nil, true)
	ts.do("GET", "/shares", nil, true)
	ts.Sweep(context.Background())
	if n := runs(ts, probeArgv); n != 3 {
		t.Fatalf("the probe ran %d times over two pages and a sweep, want 3", n)
	}
}

// A server configured with other share files probes and writes those, and words SMB's state with
// the one it probed; nothing reads or writes the default files, not even the re-read that
// deletes a copy towerui made but cannot parse.
func TestSharesUseTheConfiguredPaths(t *testing.T) {
	ts := newTestServer(t)
	paths := tower.SharePaths{SMB: "/etc/samba/x.conf", NFS: "/etc/x.exports"}
	ts.opt.SharePaths, ts.opt.ShareRepair = paths, true
	probe := tower.ArgvShareProbe(paths.SMB, paths.NFS)
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ShareProbeOut, "smb-include=1", "smb-include=0", 1))}, probe...)
	if body := ts.do("GET", "/shares", nil, true).Body.String(); !strings.Contains(body, "<b>SMB</b> not served: towerOS&#39;s smb.conf does not include /etc/samba/x.conf") {
		t.Fatal("the Shares tab does not name the configured file")
	}
	// A stale SMB file is rewritten at the configured path.
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ShareProbeOut, "\twrite list = studio\n", "", 1))}, probe...)
	smb := locked(tower.ArgvShareFolder("smb", "", "", "", paths.SMB, "", "", tower.ModeKeep, false, "", "", false)...)
	ts.fake.Set(runner.Result{}, smb...)
	ts.Sweep(context.Background())
	if runs(ts, smb) == 0 {
		t.Fatalf("the repair did not write %s: %q", paths.SMB, shareScripts(ts))
	}
	// The re-read after a copy's unparseable definition, before it is deleted again.
	setISOs(ts)
	setWinXML(ts, t)
	answerScript(ts, "towerui-copy", runner.Result{})
	defined(ts, "win-next", "<domain type='kvm'>\n  <name>win-next</name>\n</domain>\n") // no memory: unparseable
	prev := ts.fake.Func
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 4 && argv[3] == "towerui-lock" && (argv[4] == "zfs" || argv[4] == "sh") {
			return runner.Result{}, true, nil
		}
		return prev(ctx, argv)
	}
	f, _ := copyForm(t, ts, "win-next", testUUID, "")
	if e := errShown(t, ts.do("POST", "/vm/Desktop%2011/copy", f, true)); !strings.Contains(e, "removed again") {
		t.Fatalf("copy: %q", e)
	}
	if len(scriptCalls(ts, "towerui-delete")) != 1 {
		t.Fatalf("the copy was not deleted again: %q", ts.fake.Calls())
	}
	if runs(ts, probeArgv) > 0 {
		t.Fatal("a read probed the default share files")
	}
}

func TestSambaBusy(t *testing.T) {
	ts := newTestServer(t)
	ts.actMu.Lock()
	defer ts.actMu.Unlock()
	w := ts.do("POST", "/shares/smbpasswd", url.Values{"user": {"studio"}, "passphrase": {"correct horse"}, "passphrase2": {"correct horse"}}, true)
	if !strings.Contains(errOf(t, w), "another action is running") {
		t.Fatalf("smbpasswd busy: %q", errOf(t, w))
	}
	w = ts.do("POST", "/shares/smbpasswd/remove", url.Values{"user": {"studio"}}, true)
	if !strings.Contains(errOf(t, w), "another action is running") {
		t.Fatalf("remove busy: %q", errOf(t, w))
	}
}

// changedSincePage loads the Shares tab while the probe prints out, then lets the fake print next
// from now on: a change on Tower since the page the operator acts from was read.
func changedSincePage(ts *testServer, out, next string) {
	setProbe(ts, out)
	ts.do("GET", "/shares", nil, true)
	ts.fake.Set(runner.Result{Stdout: []byte(next)}, probeArgv...)
}

// Every action that reads the shares decides on a probe run for it, never on a page load's (Review
// Q1): here only the new probe lists anne (passdb) and bob (account).
func TestShareActionsReadAFreshProbe(t *testing.T) {
	ts := newTestServer(t)

	changedSincePage(ts, towertest.ShareProbeOut, withAna)
	smb := folderArgv("smb", "hdd/tank", "anne", "name=Anne path=Anne smb=users users=anne", "/mnt/hdd/tank/Anne", "/mnt/hdd/tank", tower.ModeWritable, true, "65534:100")
	ts.fake.Set(runner.Result{}, smb...)
	ts.fake.Set(runner.Result{}, takingBack(nfsFileOnly)...)
	w := ts.do("POST", "/shares/new", url.Values{"name": {"Anne"}, "path": {"/mnt/hdd/tank/Anne"}, "smb_on": {"1"}, "access": {"users"}, "users": {"anne"}, "browseable": {"1"}}, true)
	if errOf(t, w) != "" || runs(ts, smb) == 0 {
		t.Fatalf("share: the handler decided on the page's probe: %q", errOf(t, w))
	}

	changedSincePage(ts, towertest.ShareProbeOut, withAna)
	set := locked(tower.ArgvSmbPasswd("bob")...)
	ts.fake.Set(runner.Result{}, set...)
	w = ts.do("POST", "/shares/smbpasswd", url.Values{"user": {"bob"}, "passphrase": {"correct horse"}, "passphrase2": {"correct horse"}}, true)
	if errOf(t, w) != "" || runs(ts, set) == 0 {
		t.Fatalf("smbpasswd: the handler decided on the page's probe: %q", errOf(t, w))
	}

	changedSincePage(ts, towertest.ShareProbeOut, withAna)
	rm := locked(tower.ArgvSmbPasswdRemove("anne")...)
	ts.fake.Set(runner.Result{}, rm...)
	w = ts.do("POST", "/shares/smbpasswd/remove", url.Values{"user": {"anne"}}, true)
	if errOf(t, w) != "" || runs(ts, rm) == 0 {
		t.Fatalf("remove: the handler decided on the page's probe: %q", errOf(t, w))
	}

	// The repair: the unlocked first read may be stale (here a file text that makes a repair look
	// due); the locked re-read probes anew, finds the file right, and writes nothing.
	stale := strings.Replace(towertest.ShareProbeOut, "\twrite list = studio\n", "", 1)
	changedSincePage(ts, stale, towertest.ShareProbeOut)
	before := len(shareScripts(ts))
	ts.repairOnce(context.Background())
	if len(shareScripts(ts)) != before {
		t.Fatalf("the repair wrote from the unlocked read's probe: %q", ts.fake.Calls())
	}
}

func TestSambaPassword(t *testing.T) {
	ts := newTestServer(t)
	setProbe(ts, withAna)
	ts.do("GET", "/shares", nil, true)
	argv := locked(tower.ArgvSmbPasswd("studio")...)
	ts.fake.Set(runner.Result{}, argv...)
	w := ts.do("POST", "/shares/smbpasswd", url.Values{"user": {"studio"}, "passphrase": {"correct horse"}, "passphrase2": {"correct horse"}}, true)
	if errOf(t, w) != "" || runs(ts, argv) == 0 {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
	if got := string(ts.fake.Stdin(argv...)); got != "correct horse\ncorrect horse\n" {
		t.Fatalf("stdin %q", got)
	}
	if u, _ := url.Parse(location(w)); u.Query().Get("msg") != "Samba password set for studio" {
		t.Fatalf("redirect %q", location(w))
	}
	if !audited(ts, "password smbpasswd studio -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
	// The passdb changed: the next read probes again.
	probes := runs(ts, probeArgv)
	ts.do("GET", "/shares", nil, true)
	if runs(ts, probeArgv) != probes+1 {
		t.Fatal("the probe was not run again after a password change")
	}
	// An account with no passdb entry yet is added.
	add := locked(tower.ArgvSmbPasswd("bob")...)
	ts.fake.Set(runner.Result{}, add...)
	if w := ts.do("POST", "/shares/smbpasswd", url.Values{"user": {"bob"}, "passphrase": {"12345678"}, "passphrase2": {"12345678"}}, true); errOf(t, w) != "" || runs(ts, add) == 0 {
		t.Fatalf("add bob: %q", errOf(t, w))
	}
	// A failure is reported, without the password.
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("Failed to add entry for user studio.")}, argv...)
	w = ts.do("POST", "/shares/smbpasswd", url.Values{"user": {"studio"}, "passphrase": {"correct horse"}, "passphrase2": {"correct horse"}}, true)
	if !strings.Contains(errOf(t, w), "Failed to add entry") || !audited(ts, "password smbpasswd studio -> failed: smbpasswd -s -a studio: exit 1: Failed to add entry for user studio.") {
		t.Fatalf("failure: %q calls %q", errOf(t, w), ts.fake.Calls())
	}

	// Refusals run nothing (Review Focus 3); none of them is audited with the password.
	before := len(ts.fake.Calls())
	for _, c := range []struct {
		user, p1, p2, want string
		audited            bool
	}{
		{"studio", "correct horse", "correct hose", "the passphrases differ", true},
		{"studio", "short", "short", "8 characters", true},
		{"studio", "", "", "enter the passphrase twice", true},
		{"studio", "line\nbreak!", "line\nbreak!", "line break", true},
		{"studio", "carriage\rreturn", "carriage\rreturn", "line break", true},
		{"nobody", "correct horse", "correct horse", "guests", true},
		{"ghost", "correct horse", "correct horse", `no account "ghost" on Tower`, true},
		{"root", "correct horse", "correct horse", `no account "root" on Tower`, true},
		{"", "correct horse", "correct horse", "choose an account", true},
		{"studio\nforged", "correct horse", "correct horse", "lowercase letters", true},
		{"Studio", "correct horse", "correct horse", "lowercase letters", true},
	} {
		w := ts.do("POST", "/shares/smbpasswd", url.Values{"user": {c.user}, "passphrase": {c.p1}, "passphrase2": {c.p2}}, true)
		if !strings.Contains(errOf(t, w), c.want) {
			t.Errorf("%q %q: err %q, want %q", c.user, c.p1, errOf(t, w), c.want)
		}
		if got := audits(ts, "password smbpasswd "+esc(c.user)+" -> refused") > 0; got != c.audited {
			t.Errorf("%q: audited %v, want %v", c.user, got, c.audited)
		}
	}
	for _, c := range ts.fake.Calls()[before:] {
		if slices.Contains(c, "smbpasswd") {
			t.Fatalf("smbpasswd ran on a refused form: %q", c)
		}
	}
	if c := argvMentions(ts, "horse", "12345678", "correct hose"); c != nil {
		t.Fatalf("a password reached an argv: %q", c)
	}
}

func TestSambaRemove(t *testing.T) {
	ts := newTestServer(t)
	setProbe(ts, withAna)
	body := ts.do("GET", "/shares", nil, true).Body.String()
	if !strings.Contains(body, `<form method="post" action="/shares/smbpasswd/remove" class="row"><input type="hidden" name="user" value="anne"><span>anne</span><button>Remove</button></form>`) ||
		strings.Contains(body, `name="user" value="studio"><span>`) || strings.Contains(body, `name="user" value="bob"><span>`) {
		t.Fatal("Remove is offered for anne alone (studio is towerOS's own, bob has no password)")
	}
	argv := locked(tower.ArgvSmbPasswdRemove("anne")...)
	ts.fake.Set(runner.Result{}, argv...)
	w := ts.do("POST", "/shares/smbpasswd/remove", url.Values{"user": {"anne"}}, true)
	if errOf(t, w) != "" || runs(ts, argv) == 0 {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
	if !audited(ts, "password smbpasswd-remove anne -> ok") {
		t.Fatalf("not audited: %q", ts.fake.Calls())
	}
	probes := runs(ts, probeArgv)
	ts.do("GET", "/shares", nil, true)
	if runs(ts, probeArgv) != probes+1 {
		t.Fatal("the probe was not run again after a removal")
	}
	before := len(ts.fake.Calls())
	for _, c := range []struct{ user, want string }{
		{"studio", "towerOS's own smb.conf"},
		{"bob", "no Samba password"},
		{"ghost", "no Samba password"},
		{"", "choose an account"},
		{"x y", "lowercase letters"},
	} {
		w := ts.do("POST", "/shares/smbpasswd/remove", url.Values{"user": {c.user}}, true)
		if !strings.Contains(errOf(t, w), c.want) {
			t.Errorf("%q: err %q, want %q", c.user, errOf(t, w), c.want)
		}
	}
	for _, c := range ts.fake.Calls()[before:] {
		if slices.Contains(c, "smbpasswd") {
			t.Fatalf("smbpasswd ran on a refused removal: %q", c)
		}
	}
	// A passdb entry outside the account shape (a machine account) is listed, without a Remove
	// button the handler would refuse (Review Q5).
	setProbe(ts, strings.Replace(withAna, "user=anne\n", "user=anne\nuser=pc$\n", 1))
	body = ts.do("GET", "/shares", nil, true).Body.String()
	if !strings.Contains(body, `<span>pc$: password set (no account)</span>`) || strings.Contains(body, `name="user" value="pc$"`) {
		t.Fatal("pc$ is not listed, or is offered for a removal the handler refuses")
	}
	if w := ts.do("POST", "/shares/smbpasswd/remove", url.Values{"user": {"pc$"}}, true); !strings.Contains(errOf(t, w), "lowercase letters") {
		t.Fatalf("pc$: %q", errOf(t, w))
	}
	// A user a folder share names is kept.
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.ShareRecordsOut + "hdd/studio\ttowerui:share:s2\tname=S2 path=. smb=users readers=anne\n")}, tower.ArgvShareRecords...)
	ts.fake.Set(runner.Result{Stdout: []byte("dir /mnt/hdd/studio/Gallery Frames\ndir /mnt/hdd/studio\ndir /mnt/hdd/tank\n")},
		tower.ArgvFolders([]tower.FolderAt{{Base: "/mnt/hdd/studio", Folder: "/mnt/hdd/studio/Gallery Frames"}, {Base: "/mnt/hdd/studio", Folder: "/mnt/hdd/studio"}, {Base: "/mnt/hdd/tank", Folder: "/mnt/hdd/tank"}})...)
	w = ts.do("POST", "/shares/smbpasswd/remove", url.Values{"user": {"anne"}}, true)
	if !strings.Contains(errOf(t, w), "share S2 names anne") || !audited(ts, "password smbpasswd-remove anne -> refused: share S2 names anne; take anne out of it first") {
		t.Fatalf("named: %q", errOf(t, w))
	}
	// And the tab says why it has no Remove button.
	setProbe(ts, withAna)
	body = ts.do("GET", "/shares", nil, true).Body.String()
	if !strings.Contains(body, `<p class="muted">Kept: studio, anne (towerOS's own smb.conf or a share names them).</p>`) || strings.Contains(body, `name="user" value="anne"><span>`) {
		t.Fatal("anne, named by a folder share, is offered for a removal")
	}
}

func flatten(calls [][]string) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = strings.Join(c, " ")
	}
	return out
}

// A typed list is trimmed of every Unicode space at its ends, as well as split on the separators:
// a non-breaking space pasted around a name is no item of its own.
func TestListItemsTrimsUnicodeSpace(t *testing.T) {
	for in, want := range map[string][]string{
		"":                      nil,
		" , ;":                  nil,
		"\u00a0":                nil,
		"\v alice, bob;\f":      {"alice", "bob"},
		" alice ":               {"alice"},
		"\u00a0alice\u00a0":     {"alice"},
		"\u00a0alice bob\u00a0": {"alice", "bob"},
	} {
		if got := listItems(in); !slices.Equal(got, want) {
			t.Errorf("listItems(%q) = %q, want %q", in, got, want)
		}
	}
}
