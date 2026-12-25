package web

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

const (
	trialID    = "toweros-20261012.1"
	provenID   = "toweros-20261007.2"
	olderID    = "toweros-20261001.1"
	goBackNow  = `<summary>Go back now</summary>`
	installURL = `action="/updates/install"`
	backURL    = `action="/updates/back"`
	restartURL = `action="/tower/restart"`
)

func setStick(ts *testServer, out string) {
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvStick...)
}

// runTrial has Tower run the trial of towertest.StickTrialOut, up for seconds.
func runTrial(ts *testServer, seconds string) {
	setStick(ts, towertest.StickTrialOut)
	out := strings.ReplaceAll(towertest.HostOut, provenID, trialID)
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(out, "173865.41 ", seconds+" ", 1))}, tower.ArgvHost...)
}

// slowly has each read take as long as wait says, none for zero, or run into its own deadline; a read
// that takes longer than that ends there, as on a real link.
func slowly(ts *testServer, wait func(argv []string) time.Duration) {
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		select {
		case <-ctx.Done():
			return runner.Result{}, true, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
		case <-time.After(wait(argv)):
			return runner.Result{}, false, nil
		}
	}
}

func pageOf(t *testing.T, ts *testServer, path string) string {
	t.Helper()
	w := ts.do(http.MethodGet, path, nil, true)
	if w.Code != http.StatusOK {
		t.Fatalf("%s: %d", path, w.Code)
	}
	return html.UnescapeString(w.Body.String())
}

// With nothing on trial, Updates lists the stick's versions and offers the older one, and the staged
// versions that are not on the stick.
func TestUpdatesListsTheStick(t *testing.T) {
	ts := newTestServer(t)
	body := pageOf(t, ts, "/updates")
	holds(t, body, []string{
		"On the boot stick", "<span>running, proven</span>", "<span>proven</span>", olderID,
		"Go back to this", `<input type="hidden" name="id" value="` + olderID + `">`,
	}, []string{"on trial</h3>", restartURL, "Could not be read"})
	if n := strings.Count(body, backURL); n != 1 {
		t.Errorf("%d versions to go back to, want the one that does not run", n)
	}
	if n := strings.Count(body, installURL); n != 2 {
		t.Errorf("%d versions to install, want the two not on the stick", n)
	}
}

// Going back is tower-config's own boot of the older base, as the job.
func TestUpdatesGoBack(t *testing.T) {
	ts := newTestServer(t)
	launch := tower.ArgvStartJob(tower.ArgvBootBase(olderID))
	ts.fake.Set(runner.Result{}, launch...)
	post := func(id, confirm string) string {
		w := ts.do(http.MethodPost, "/updates/back", url.Values{"id": {id}, "confirm": {confirm}}, true)
		if e := errOf(t, w); e != "" {
			return e
		}
		return location(w)
	}
	if got := post(olderID, "x"); !strings.Contains(got, "to confirm") || runs(ts, launch) > 0 {
		t.Errorf("not confirmed: %q", got)
	}
	if got := post(provenID, provenID); !strings.Contains(got, "runs "+provenID+" already") {
		t.Errorf("the running one: %q", got)
	}
	if got := post("--help", "--help"); !strings.Contains(got, "invalid") {
		t.Errorf("an option: %q", got)
	}
	if got := post(olderID, olderID); !strings.HasPrefix(got, "/job") || runs(ts, launch) == 0 || !audited(ts, "password go-back "+olderID+" -> started") {
		t.Errorf("go back: %q", got)
	}
	setStick(ts, towertest.StickWaitingOut)
	if got := post(olderID, olderID); !strings.Contains(got, trialID+" is on trial") {
		t.Errorf("a trial waits: %q", got)
	}
	ts.fake.Set(runner.Result{Exit: 127, Stderr: []byte("not found")}, tower.ArgvStick...)
	if got := post(olderID, olderID); !strings.Contains(got, "not found") {
		t.Errorf("no stick: %q", got)
	}
}

// While a trial runs, Updates says what towerOS does by itself and when, and offers the way back;
// nothing can be installed meanwhile.
func TestUpdatesWhileATrialRuns(t *testing.T) {
	ts := newTestServer(t)
	runTrial(ts, "240.50")
	body := pageOf(t, ts, "/updates")
	holds(t, body, []string{
		trialID + " is on trial", "about 6 min left", "restarts by itself: into " + provenID + " once the trial has failed",
		goBackNow, restartURL, `<input type="hidden" name="boot" value="` + provenID + `">`,
		`value="puck.v2" required`, "Restart into " + provenID, "the restart after this one tries it again",
		"<span>running, on trial</span>", "Nothing can be installed until towerOS has kept " + trialID,
	}, []string{installURL, backURL})
	if s, ok := refreshes(body); s != "15" || !ok {
		t.Errorf("the page refreshes every %q s", s)
	}
	over := overviewOf(t, ts)
	if !strings.Contains(over, `<a class="tag" href="/updates">on trial</a>`) {
		t.Error("the overview does not say it is on trial")
	}
	if !strings.Contains(hostPanel(t, ts), "Boots "+trialID+", on trial") {
		t.Error("Tower's panel does not say that a plain restart boots the trial again")
	}
}

func TestUpdatesTrialStates(t *testing.T) {
	last := strings.Replace(towertest.StickTrialOut, "trial running", "bad running", 1)
	alone := trialID + " base " + trialID + " trial running\nsite: as live\n"
	for name, c := range map[string]struct {
		stick, up string
		set       func(*testServer)
		want, not []string
		every     string
	}{
		"its last try": {last, "240.50", nil,
			[]string{goBackNow, "on trial, its last try", "it is not tried again"}, []string{"tries it again", "Boots " + trialID}, "15"},
		"the checks are due": {towertest.StickTrialOut, "700.50", nil,
			[]string{"towerOS is checking it", goBackNow}, []string{" left"}, "15"},
		"the checks never ended": {towertest.StickTrialOut, "7200.50", nil,
			[]string{"has done neither", `href="/logs?src=bless"`, goBackNow}, []string{" left", "let them finish"}, ""},
		"nothing to go back to": {alone, "240.50", nil,
			[]string{"No proven version is on the boot stick"}, []string{goBackNow, restartURL}, "15"},
		"a VM stops the restart": {towertest.StickTrialOut, "240.50", func(ts *testServer) { setDominfo(ts, "puck.v2", "paused") },
			[]string{"Restart into " + provenID + ": puck.v2 is paused"}, []string{goBackNow, restartURL}, "15"},
		"it waits for the restart": {towertest.StickWaitingOut, "", nil,
			[]string{"The next restart boots it.", "Restart into " + provenID + " instead", installURL}, []string{goBackNow, backURL, "Nothing can be installed", "nothing else can be installed"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ts := newTestServer(t)
			if c.up != "" {
				runTrial(ts, c.up)
			}
			setStick(ts, c.stick)
			if c.set != nil {
				c.set(ts)
			}
			body := pageOf(t, ts, "/updates")
			holds(t, body, c.want, c.not)
			if s, _ := refreshes(body); s != c.every {
				t.Errorf("refreshes every %q s, want %q", s, c.every)
			}
		})
	}
}

// A towerOS without tower-config, or a stick it cannot read, leaves the staged list, and no banner.
func TestUpdatesWithoutTheStick(t *testing.T) {
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Exit: 2, Stderr: []byte("tower-config: the stick is not mounted at /mnt/stick")}, tower.ArgvStick...)
	body := pageOf(t, ts, "/updates")
	holds(t, body, []string{"Could not be read: ", "the stick is not mounted", "<span>running</span>", installURL}, []string{backURL, restartURL, `class="banner`})
	if over := overviewOf(t, ts); strings.Contains(over, "not mounted") || strings.Contains(over, "on trial") {
		t.Error("the overview speaks of the stick")
	}
}

// A listing that failed, or a Tower that is down, is no word on what is staged: the page says that it
// could not be read, and not that there is nothing.
func TestUpdatesWithoutTheStagedList(t *testing.T) {
	const unread, none = `<p class="muted">Could not be read</p>`, "Nothing staged in " + tower.UpdatesDir
	ts := newTestServer(t)
	ts.fake.Set(runner.Result{Exit: 2, Stderr: []byte("Input/output error")}, tower.ArgvUpdates...)
	if body := pageOf(t, ts, "/updates"); !strings.Contains(body, "Input/output error") || !strings.Contains(body, unread) || strings.Contains(body, none) {
		t.Errorf("the listing failed: %s", body)
	}
	ts.fake.Func = func(context.Context, []string) (runner.Result, bool, error) {
		return runner.Result{}, true, runner.ErrTransport
	}
	_, staged, _ := strings.Cut(pageOf(t, ts, "/updates"), "<h2>Staged towerOS versions</h2>")
	if !strings.Contains(staged, unread) || strings.Contains(staged, none) {
		t.Errorf("Tower is down: %s", staged)
	}
	ts.fake.Func = nil
	ts.fake.Set(runner.Result{}, tower.ArgvUpdates...)
	if body := pageOf(t, ts, "/updates"); strings.Contains(body, unread) || !strings.Contains(body, none) {
		t.Errorf("nothing is staged: %s", body)
	}
}

// The staged versions older than the running one fold away, by date and number.
func TestUpdatesFoldsOlderVersions(t *testing.T) {
	ts := newTestServer(t)
	setStick(ts, "toweros-20261014.10 base toweros-20261012.1 blessed running\ntoweros-20261007.2 base toweros-20261007.2 blessed\nsite: as live\n")
	body := pageOf(t, ts, "/updates")
	newer, older, ok := strings.Cut(body[strings.Index(body, "Staged towerOS versions"):], "Older versions (1)")
	if !ok || !strings.Contains(newer, "toweros-20261015.1") || !strings.Contains(newer, "<h3>toweros-20261012.1</h3>") || !strings.Contains(older, "<h3>"+provenID+"</h3>") {
		t.Fatalf("staged: %s", body)
	}
	holds(t, older, []string{"<span>on the boot stick</span>"}, []string{installURL})
	holds(t, body, []string{"settings changed on toweros-20261012.1"}, nil)
}

// The way out of a trial is Restart with the version to boot once: the same rules, script and page.
func TestRestartOutOfATrial(t *testing.T) {
	ts := newTestServer(t)
	runTrial(ts, "240.50")
	plan := tower.PowerPlan{Action: "restart", Boot: provenID, Mark: []string{"puck.v2"}}
	argv := planArgv(t, plan)
	ts.fake.Set(runner.Result{}, locked(argv...)...)
	form := func(boot string, start ...string) url.Values {
		return url.Values{"confirm": {"tower"}, "boot": {boot}, "start": start}
	}
	w := ts.do(http.MethodPost, "/tower/restart", form(provenID), true)
	if e := errOf(t, w); !strings.Contains(e, "puck.v2 is running") || !strings.HasPrefix(location(w), "/updates") {
		t.Errorf("without the tick: %q to %q", e, location(w))
	}
	w = ts.do(http.MethodPost, "/tower/restart", form(trialID, "puck.v2"), true)
	if e := errOf(t, w); !strings.Contains(e, "not the version Tower falls back to") {
		t.Errorf("into the trial: %q", e)
	}
	w = ts.do(http.MethodPost, "/tower/restart", form("../x", "puck.v2"), true)
	if e := errOf(t, w); !strings.Contains(e, "invalid") || ran(ts, argv...) {
		t.Errorf("no version: %q", e)
	}
	w = ts.do(http.MethodPost, "/tower/restart", form(provenID, "puck.v2"), true)
	if w.Code != http.StatusOK || !ran(ts, argv...) || !strings.Contains(w.Body.String(), "then it boots "+provenID+" and starts gateway and puck.v2.") {
		t.Errorf("%d %q: %s", w.Code, errShown(t, w), w.Body)
	}
	if !audited(ts, "password restart tower [boot="+provenID+"] [start=puck.v2] -> ok") {
		t.Errorf("audit: %q", ts.fake.Calls())
	}
}

// With no trial on the stick, a restart takes no version to boot.
func TestRestartBootsNoOtherVersion(t *testing.T) {
	ts := newTestServer(t)
	w := ts.do(http.MethodPost, "/tower/restart", url.Values{"confirm": {"tower"}, "boot": {olderID}, "start": {"puck.v2"}}, true)
	if e := errOf(t, w); !strings.Contains(e, "no version is on trial") {
		t.Errorf("got %q", e)
	}
}

// While a trial waits, tower-update takes only a newer version than the trial's in its place, so an
// older one is not offered.
func TestUpdatesInstallsOnlyNewerThanAWaitingTrial(t *testing.T) {
	ts := newTestServer(t)
	setStick(ts, towertest.StickWaitingOut)
	ids := []string{"toweros-20261013.1", "toweros-20261010.1", trialID, provenID}
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Join(ids, "/\n") + "/\n")}, tower.ArgvUpdates...)
	body := pageOf(t, ts, "/updates")
	_, staged, _ := strings.Cut(body, "Staged towerOS versions")
	if n := strings.Count(staged, installURL); n != 1 || !strings.Contains(staged, `<input type="hidden" name="id" value="`+ids[0]+`">`) {
		t.Errorf("%d versions to install, want %s alone:\n%s", n, ids[0], staged)
	}
	if !strings.Contains(staged, "only while that has never booted") {
		t.Error("it does not say when tower-update refuses it")
	}
}

// A settings switch that waits stops tower-update and tower-config alike.
func TestUpdatesWhileASwitchWaits(t *testing.T) {
	ts := newTestServer(t)
	setStick(ts, "toweros-20261013.1 base "+provenID+" pending switch, live: tower-config confirm keeps it, or the host reboots at 12:00\n"+towertest.StickOut)
	holds(t, pageOf(t, ts, "/updates"), []string{"A settings switch waits to be confirmed", olderID}, []string{installURL, backURL})
}

// A look at the stick that fails while a trial runs, as when Tower restarts out of it, does not end
// the wait; one that shows no trial does, and so does time.
func TestUpdatesKeepsAskingThroughATrial(t *testing.T) {
	ts := newTestServer(t)
	pass := clock(ts)
	every := func() string { s, _ := refreshes(pageOf(t, ts, "/updates")); return s }
	runTrial(ts, "240.50")
	if s := every(); s != "15" {
		t.Fatalf("the trial runs: every %q s", s)
	}
	ts.fake.Func = func(context.Context, []string) (runner.Result, bool, error) {
		return runner.Result{}, true, runner.ErrTransport
	}
	if s := every(); s != "15" {
		t.Errorf("Tower does not answer: every %q s", s)
	}
	pass(blessLate)
	if s := every(); s != "" {
		t.Errorf("it never came back: every %q s", s)
	}
	ts.fake.Func = nil
	every()
	setStick(ts, towertest.StickOut)
	if s := every(); s != "" {
		t.Errorf("the trial is over: every %q s", s)
	}
	ts.fake.Set(runner.Result{Exit: 2, Stderr: []byte("the boot stick is not mounted")}, tower.ArgvStick...)
	if s := every(); s != "" {
		t.Errorf("no trial was seen: every %q s", s)
	}
}

// refresh.js gives a page 10 s, then says that Tower does not answer. Updates, which refreshes itself
// while a version is on trial, answers before that when a read hangs (the staged versions are on hdd,
// the pool whose disks sleep or die) and the others are slow.
func TestUpdatesAnswersBeforeTheRefreshGivesUp(t *testing.T) {
	const hangs = time.Hour
	for name, c := range map[string]struct {
		staged, stick, state time.Duration
		says                 string
	}{
		"the staged versions hang":                    {staged: hangs, state: 2 * time.Second, says: "Go back now"},
		"the stick is slow, then Tower's state hangs": {stick: 5 * time.Second, state: hangs, says: "Restart into toweros-20261007.2: "},
		"all of it hangs":                             {staged: hangs, stick: hangs, state: hangs, says: "On the boot stick"},
	} {
		t.Run(name, func(t *testing.T) {
			ts := newTestServer(t)
			runTrial(ts, "240.50")
			slowly(ts, func(argv []string) time.Duration {
				switch {
				case slices.Equal(argv, tower.ArgvUpdates):
					return c.staged
				case slices.Equal(argv, tower.ArgvStick):
					return c.stick
				}
				return c.state
			})
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				body := pageOf(t, ts, "/updates")
				if took := time.Since(start); took > 9500*time.Millisecond {
					t.Errorf("the page took %s", took)
				}
				if !strings.Contains(body, c.says) {
					t.Errorf("the page lacks %q: %s", c.says, body)
				}
			})
		})
	}
}
