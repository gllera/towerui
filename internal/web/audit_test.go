package web

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// esc is a field as an audit line carries it: quoted when it holds a control character.
func esc(s string) string {
	if strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return strconv.Quote(s)
	}
	return s
}

// A field of the wrong shape (a line break, a space, a name outside the pools) is refused before
// the action's frame and audited like any other refusal: one line, whatever the field holds, with
// the action and target the request names and the error it is shown. Nothing else reaches Tower:
// no read, nothing under its lock.
func TestInputRefusalsAreAudited(t *testing.T) {
	for _, c := range []struct {
		path           string
		form           url.Values
		back           string // where the refusal redirects
		action, target string // the audit line's
	}{
		{"/vm/bad%0Aname/start", nil, "/", "start", "bad\nname"},
		{"/pool/bad%0Apool/scrub/start", nil, "/storage", "scrub-start", "bad\npool"},
		{"/snapshot/create", url.Values{"dataset": {"nvme/x\ny"}}, "/storage", "snapshot", "nvme/x\ny"},
		{"/snapshot/destroy", url.Values{"dataset": {"nvme/vms/Desktop 11"}, "snap": {"ui-1\nx"}, "confirm": {"ui-1\nx"}}, "/storage", "destroy-snapshot", "nvme/vms/Desktop 11@ui-1\nx"},
		{"/snapshot/rollback", url.Values{"dataset": {"hdd/x\n"}, "snap": {"cutover"}}, "/storage", "rollback", "hdd/x\n@cutover"},
		{"/dataset/unlock", url.Values{"dataset": {"tank"}, "passphrase": {"secret phrase"}}, "/storage", "unlock", "tank"},
		{"/dataset/lock", url.Values{"dataset": {"nvme/a\rb"}}, "/storage", "lock", "nvme/a\rb"},
		{"/dataset/create", url.Values{"parent": {"nvme\n"}, "name": {"x"}}, "/storage", "dataset-create", "nvme\n/x"},
		{"/dataset/create", url.Values{"parent": {"nvme"}, "name": {"bad\nname"}}, "/storage", "dataset-create", "nvme/bad\nname"},
		{"/dataset/delete", url.Values{"dataset": {"nvme/x\n"}, "confirm": {"nvme/x\n"}}, "/storage", "dataset-delete", "nvme/x\n"},
		{"/updates/install", url.Values{"id": {"toweros-1\nforged"}, "confirm": {"toweros-1\nforged"}}, "/updates", "install", "toweros-1\nforged"},
		{"/vm/new", url.Values{"name": {"a b"}, "xml": {"<domain/>"}}, "/vm/new", "vm-create", "a b"},
		{"/vm/Desktop%2011/copy", url.Values{"name": {"x\ny"}, "xml": {"<domain/>"}}, "/vm/Desktop%2011/copy", "vm-copy", "x\ny"},
		{"/shares/smbpasswd", url.Values{"user": {"studio\nforged"}, "passphrase": {"correct horse"}, "passphrase2": {"correct horse"}}, "/shares", "smbpasswd", "studio\nforged"},
		{"/shares/smbpasswd/remove", url.Values{"user": {"Studio"}}, "/shares", "smbpasswd-remove", "Studio"},
		{"/shares/new", url.Values{"name": {"a b"}, "path": {"/mnt/hdd/tank/x"}, "smb_on": {"1"}, "access": {"guest-rw"}}, "/shares", "share-new", "a b /mnt/hdd/tank/x"},
		{"/shares/new", url.Values{"name": {"x"}, "path": {"/mnt/hdd/tank/x\nforged"}, "smb_on": {"1"}, "access": {"guest-rw"}}, "/shares", "share-new", "x /mnt/hdd/tank/x\nforged"},
		{"/shares/edit", url.Values{"holder": {"hdd/tank"}, "key": {"a\nb"}, "smb_on": {"1"}, "access": {"guest-rw"}}, "/shares", "share-edit", "a\nb on hdd/tank"},
		{"/shares/unshare", url.Values{"holder": {""}, "key": {"tank"}}, "/shares", "unshare", "tank on "},
	} {
		ts := newTestServer(t)
		w := ts.do("POST", c.path, c.form, true)
		shown := errOf(t, w)
		if u, _ := url.Parse(location(w)); w.Code != 303 || u.Path != mustUnescape(t, c.back) || shown == "" {
			t.Errorf("%s %v: code %d to %q, err %q", c.path, c.form, w.Code, location(w), shown)
			continue
		}
		want := "password " + c.action + " " + esc(c.target) + " -> " + esc("refused: "+shown)
		if calls := ts.fake.Calls(); len(calls) != 1 || !audited(ts, want) {
			t.Errorf("%s %v: Tower got %q, want only the audit line %q", c.path, c.form, calls, want)
		}
		if strings.Contains(want, "secret phrase") || strings.Contains(want, "correct horse") {
			t.Errorf("%s: a passphrase reached the audit line %q", c.path, want)
		}
	}
}

// A refused field is cut at 256 bytes in the audit line, quoted, with the number of bytes left out,
// in the target and in the refusal that repeats it, so a POST carrying megabytes in one field is
// still one short record; the page shows the refusal whole, as before. A field of 256 bytes is
// written as it is.
func TestRefusedFieldIsCappedInTheAudit(t *testing.T) {
	ts := newTestServer(t)
	id := strings.Repeat("a", 300) + "\nforged"
	w := ts.do("POST", "/updates/install", url.Values{"id": {id}, "confirm": {id}}, true)
	msg := `invalid towerOS id "` + strings.Repeat("a", 300) + `\nforged"`
	if errOf(t, w) != msg {
		t.Fatalf("shown %q", errOf(t, w))
	}
	want := "password install " + strconv.Quote(id[:256]) + " (+51 bytes) -> refused: " + strconv.Quote(msg[:256]) + fmt.Sprintf(" (+%d bytes)", len(msg)-256)
	if c := ts.fake.Calls(); len(c) != 1 || !audited(ts, want) {
		t.Fatalf("calls %q, want only %q", c, want)
	}

	ts = newTestServer(t)
	name := strings.Repeat("b", 256)
	ts.do("POST", "/dataset/create", url.Values{"parent": {"nvme"}, "name": {name}}, true)
	want = "password dataset-create " + strconv.Quote("nvme/"+name[:251]) + " (+5 bytes) -> refused: "
	if c := ts.fake.Calls(); len(c) != 1 || audits(ts, want) == 0 {
		t.Fatalf("calls %q, want a line starting %q", c, want)
	}
	ts = newTestServer(t)
	ts.do("POST", "/dataset/create", url.Values{"parent": {"nvme"}, "name": {name[:251]}}, true)
	if want = "password dataset-create nvme/" + name[:251] + " -> refused: "; audits(ts, want) == 0 {
		t.Fatalf("calls %q, want a line starting %q", ts.fake.Calls(), want)
	}
}

func mustUnescape(t *testing.T, p string) string {
	t.Helper()
	u, err := url.PathUnescape(p)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
