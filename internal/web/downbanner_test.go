package web

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// Logs and Job read Tower outside a state gather and keep the down banner as one does: a read that
// cannot reach Tower starts it, and shows it, and one that reaches Tower clears it, whether the
// command succeeds or exits non-zero (Tower answered). A log source or VM refused before anything
// runs leaves it as it was.
func TestLogsAndJobKeepTheDownBanner(t *testing.T) {
	const banner = "Tower unreachable since"
	down := func(context.Context, []string) (runner.Result, bool, error) {
		return runner.Result{}, true, runner.ErrTransport
	}
	messages, err := tower.ArgvLog(tower.LogMessages, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		argv []string // the page's read
	}{
		{"/logs", messages},
		{"/job", tower.ArgvJobStatus},
	} {
		ts := newTestServer(t)
		ts.fake.Func = down
		if w := ts.do("GET", c.path, nil, true); w.Code != 200 || !strings.Contains(w.Body.String(), banner) {
			t.Errorf("%s: code %d, no down banner: %s", c.path, w.Code, w.Body.String())
		}
		ts.fake.Func = nil
		ts.fake.Set(runner.Result{Stdout: []byte("--towerui--\n--towerui--\n")}, c.argv...)
		if w := ts.do("GET", c.path, nil, true); strings.Contains(w.Body.String(), "unreachable") {
			t.Errorf("%s: the banner stays once Tower answers", c.path)
		}

		// Tower answers with a failed command: it was reached, so the banner clears.
		ts.fake.Func = down
		ts.do("GET", c.path, nil, true)
		ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
			return runner.Result{Exit: 1, Stderr: []byte("No such file or directory")}, slices.Equal(argv, c.argv), nil
		}
		if w := ts.do("GET", c.path, nil, true); strings.Contains(w.Body.String(), "unreachable") || !strings.Contains(w.Body.String(), "No such file or directory") {
			t.Errorf("%s: after a failed command: %s", c.path, w.Body.String())
		}
	}

	// A refused log source reads no log, only the VMs' names for the list, which say nothing of Tower:
	// the banner neither starts nor clears.
	ts := newTestServer(t)
	before := len(ts.fake.Calls())
	if body := ts.do("GET", "/logs?src=/etc/shadow", nil, true).Body.String(); strings.Contains(body, banner) || !strings.Contains(body, "unknown log source") {
		t.Errorf("a refused source while Tower answers: %s", body)
	}
	if calls := ts.fake.Calls()[before:]; len(calls) != 1 || !slices.Equal(calls[0], tower.ArgvVirshList) {
		t.Errorf("a refused source ran %q", calls)
	}
	ts.fake.Func = down
	ts.do("GET", "/job", nil, true)
	ts.fake.Func = nil
	for _, path := range []string{"/logs?src=/etc/shadow", "/logs?src=qemu&vm=a%0Ab"} {
		if body := ts.do("GET", path, nil, true).Body.String(); !strings.Contains(body, banner) {
			t.Errorf("%s cleared the banner without reaching Tower: %s", path, body)
		}
	}
}
