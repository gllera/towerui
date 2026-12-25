package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
)

// retryCard is the Shares tab's retry card in body, "" when it has none.
func retryCard(body string) string {
	i := strings.Index(body, `<section class="card retry">`)
	if i < 0 {
		return ""
	}
	card := body[i:]
	return card[:strings.Index(card, "</section>")+len("</section>")]
}

// A New share form refused once Tower's state is read shows the Shares tab again, the refusal in
// its banner and the form at its top with every field as it was posted, since a page cannot reopen
// a panel without a script. Its Refresh leads to the tab, and nothing ran under Tower's lock.
func TestShareNewRefusedKeepsTheForm(t *testing.T) {
	ts := newTestServer(t)
	setProbe(ts, strings.Replace(withAna, "nfs-tools=0\nnfs=0", "nfs-tools=1\nnfs=1", 1))
	form := url.Values{"name": {"Music"}, "path": {"/mnt/hdd/tank/"}, "owner": {"anne"}, "smb_on": {"1"}, "access": {"users"},
		"users": {"studio, anne"}, "readers": {"anne"}, "comment": {" Family music "}, "nfs_on": {"1"}, "clients": {"192.0.2.0/24 10.0.0.5"}, "nfs_access": {"rw"}}
	w := ts.do(http.MethodPost, "/shares/new", form, true)
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("%d %q, want the tab rendered", w.Code, location(w))
	}
	if got := errShown(t, w); !strings.Contains(got, "already shared") {
		t.Errorf("banner %q, want the refusal", got)
	}
	card := retryCard(body)
	for _, want := range []string{
		`<h3>New share</h3>`, `<form method="post" action="/shares/new" class="form">`,
		`<input name="name" value="Music" autocomplete="off" autocapitalize="off" pattern="[A-Za-z0-9][A-Za-z0-9._\-]{0,79}" required>`,
		`<input name="path" value="/mnt/hdd/tank" list="share-folders"`,
		`<option value="anne" selected>anne:users</option>`,
		`<input type="checkbox" name="smb_on" value="1" checked>`, `<option value="users" selected>`,
		`<input name="users" value="studio anne"`, `<input name="readers" value="anne"`, `<input name="comment" value="Family music"`,
		`<input type="checkbox" name="browseable" value="1">`,
		`<input type="checkbox" name="nfs_on" value="1" checked>`, `<input name="clients" value="192.0.2.0/24 10.0.0.5"`,
		`<option value="rw" selected>Read-write</option>`,
		`<div class="actions"><button class="primary">Share</button><a class="btn" href="/shares">Cancel</a></div>`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("the retry card lacks %q:\n%s", want, card)
		}
	}
	// The card comes first, then the tab as it is: its rows and its own New share panel.
	if i, j := strings.Index(body, `<section class="card retry">`), strings.Index(body, `<div class="sharerows">`); i < 0 || j < i ||
		!strings.Contains(body, `<div class="modal narrow" id="share-new" popover>`) {
		t.Errorf("not the Shares tab with the card at its top:\n%s", body)
	}
	if m := refreshLink(body); m != "/shares" {
		t.Errorf("Refresh leads to %q, want /shares", m)
	}
	if g := ts.do(http.MethodGet, "/shares", nil, true); g.Code != http.StatusOK || retryCard(g.Body.String()) != "" {
		t.Errorf("Refresh: %d, or the card stays", g.Code)
	}
	if audits(ts, "password share-new Music /mnt/hdd/tank [") == 0 || ranUnderLock(ts) || len(shareScripts(ts)) != 0 {
		t.Errorf("want the refusal audited and nothing run: %q", ts.fake.Calls())
	}
}

// An Edit form that fails at its command (here the share script) is shown again too: the share's
// folder, its name kept in the hidden field, the posted settings and Save.
func TestShareEditFailedKeepsTheForm(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		return runner.Result{Exit: 1, Stderr: []byte("disk on fire")}, underTowerLock(argv), nil
	}
	w := ts.do(http.MethodPost, "/shares/edit", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "owner": {"studio"}, "smb_on": {"1"}, "access": {"guest-ro"},
		"users": {"studio"}, "comment": {"Frames"}, "browseable": {"1"}}, true)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(errShown(t, w), "disk on fire") {
		t.Fatalf("%d %q, want the tab with the failure", w.Code, errShown(t, w))
	}
	card := retryCard(body)
	for _, want := range []string{
		`<h3>Edit Frames</h3>`, `<form method="post" action="/shares/edit" class="form">`, `<input type="hidden" name="holder" value="hdd/studio"><input type="hidden" name="key" value="frames">`,
		`<p class="muted">/mnt/hdd/studio/Gallery Frames, on hdd/studio</p>`,
		`<option value="studio" selected>studio:users</option>`, `<option value="guest-ro" selected>`, `<input name="users" value="studio"`,
		`<input name="comment" value="Frames"`, `<input type="checkbox" name="browseable" value="1" checked>`,
		`<input type="checkbox" name="nfs_on" value="1">`,
		`<div class="actions"><button class="primary">Save</button><a class="btn" href="/shares">Cancel</a></div>`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("the retry card lacks %q:\n%s", want, card)
		}
	}
	if strings.Contains(card, `name="path"`) {
		t.Error("an Edit card offers the folder: it stays the record's")
	}
	if m := refreshLink(body); m != "/shares" {
		t.Errorf("Refresh leads to %q, want /shares", m)
	}
	if audits(ts, "password share-edit frames on hdd/studio [name=Frames ") == 0 {
		t.Errorf("not audited: %q", ts.fake.Calls())
	}
}

// What is refused before Tower's state is read keeps the redirect to the tab: an input refused
// before the lock, another action running, and Tower unreachable at the read. There is no state to
// show the tab from.
func TestShareFormsRefusedBeforeTheReadRedirect(t *testing.T) {
	for _, c := range []struct {
		name, path string
		form       url.Values
		busy, down bool
		want       string
	}{
		{"input", "/shares/new", url.Values{"name": {"x"}, "path": {"/mnt/hdd/tank/x"}}, false, false, "SMB, NFS or both"},
		{"input", "/shares/edit", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "owner": {"studio smb=guest-rw"}}, false, false, "no spaces"},
		{"busy", "/shares/new", url.Values{"name": {"x"}, "path": {"/mnt/hdd/tank/x"}, "smb_on": {"1"}, "access": {"guest-rw"}}, true, false, "another action is running"},
		{"busy", "/shares/edit", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "access": {"guest-rw"}}, true, false, "another action is running"},
		{"down", "/shares/new", url.Values{"name": {"x"}, "path": {"/mnt/hdd/tank/x"}, "smb_on": {"1"}, "access": {"guest-rw"}}, false, true, "Tower unreachable"},
		{"down", "/shares/edit", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "access": {"guest-rw"}}, false, true, "Tower unreachable"},
	} {
		t.Run(c.name+c.path, func(t *testing.T) {
			ts := newTestServer(t)
			if c.busy {
				ts.actMu.Lock()
				defer ts.actMu.Unlock()
			}
			if c.down {
				ts.fake.Func = func(context.Context, []string) (runner.Result, bool, error) {
					return runner.Result{}, true, runner.ErrTransport
				}
			}
			w := ts.do(http.MethodPost, c.path, c.form, true)
			if u, _ := url.Parse(location(w)); w.Code != http.StatusSeeOther || u.Path != "/shares" || !strings.Contains(errOf(t, w), c.want) {
				t.Fatalf("%d %q, want a redirect to /shares with %q", w.Code, location(w), c.want)
			}
			if ranUnderLock(ts) {
				t.Fatalf("ran under Tower's lock: %q", ts.fake.Calls())
			}
		})
	}
}

// refreshLink is the href of a page's Refresh link, "" when it has none.
func refreshLink(body string) string {
	const pre = `<a class="refresh" href="`
	i := strings.Index(body, pre)
	if i < 0 {
		return ""
	}
	rest := body[i+len(pre):]
	return rest[:strings.Index(rest, `"`)]
}

// landing is where a New share or Edit form's answer leaves the operator: the page it redirects
// to, or the page a rendered answer's Refresh leads to.
func landing(w *httptest.ResponseRecorder) string {
	if w.Code == http.StatusSeeOther {
		u, _ := url.Parse(location(w))
		return u.Path
	}
	return refreshLink(w.Body.String())
}
