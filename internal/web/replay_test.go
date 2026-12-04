package web

import (
	"context"
	"html"
	"net/http"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// replayLog answers the Logs page's default read, which the capture leaves out: Tower's syslog is
// no parser's input, and it does not belong in the repository.
func replayLog(t *testing.T) runner.Call {
	t.Helper()
	argv, err := tower.ArgvLog(tower.LogMessages, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return runner.Call{Argv: argv, Stdout: "Oct 21 12:00:00 tower syslog.info syslogd started: BusyBox v1.37.0\n"}
}

// pagesRender signs in to a server answering from f and checks that every tab renders whole: 200,
// and no error banner (a section that failed, Tower unreachable, a failed read).
func pagesRender(t *testing.T, f *runner.Fake) {
	t.Helper()
	hash, _ := bcrypt.GenerateFromPassword([]byte("hunter2"), bcrypt.MinCost)
	s, err := New(Options{Runner: f, PasswordHash: hash, Secret: testSecret, AutoLock: true, ShareRepair: true,
		Protected: []string{"gateway"}, ISODir: "/mnt/hdd/isos", StateDir: t.TempDir(), Version: "v9.9.9-test"})
	if err != nil {
		t.Fatal(err)
	}
	ts := &testServer{Server: s, fake: f, h: s.Handler()}
	ts.cookie = &http.Cookie{Name: cookieName, Value: s.newSession()}
	for _, path := range []string{"/", "/storage", "/shares", "/updates", "/logs"} {
		w := ts.do("GET", path, nil, true)
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d", path, w.Code)
		}
		for _, m := range bannerRe.FindAllStringSubmatch(w.Body.String(), -1) {
			t.Errorf("%s shows an error: %s", path, html.UnescapeString(m[1]))
		}
	}
}

// TestRealCapturePages renders every tab from Tower's real output: calls.json, recorded with
// towerui's own argv by scripts/capture-real.sh.
func TestRealCapturePages(t *testing.T) {
	pagesRender(t, towertest.ReplayReal(t, filepath.Join("..", "tower", "testdata", "real", "calls.json"), replayLog(t)))
}

// The same check on a capture of towertest's Tower, recorded with towerui-capture's reads of
// these pages (the state and the updates listing), so that it runs without a real capture.
func TestReplayedCapturePages(t *testing.T) {
	ctx := context.Background()
	rec := &runner.Recorder{R: towertest.NewFake()}
	st, err := tower.GatherWith(ctx, rec, tower.DefaultSharePaths, tower.All)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tower.ListUpdates(ctx, rec, st.Host.TowerOSID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "calls.json")
	if err := runner.WriteCalls(path, rec.Calls()); err != nil {
		t.Fatal(err)
	}
	pagesRender(t, towertest.ReplayReal(t, path, replayLog(t)))
}
