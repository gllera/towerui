package web

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// linkLost is what the runner reports of a changing command whose answer the link lost.
var linkLost error = &runner.Unseen{Why: "the command was sent to Tower, but its end was not seen (EOF)"}

// errNotSent is what it reports of a command that did not reach Tower.
var errNotSent = fmt.Errorf("%w: dial tcp: no route to host", runner.ErrTransport)

// unseen makes every run under Tower's lock that match takes, and every job launch it takes, end unseen
// with err; the others go on to what answered before.
func unseen(ts *testServer, err error, match func(argv []string) bool) {
	prev := ts.fake.Func
	ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if underTowerLock(argv) && match(argv) {
			return runner.Result{}, true, err
		}
		if prev != nil {
			return prev(ctx, argv)
		}
		return runner.Result{}, false, nil
	}
}

func anyRun([]string) bool { return true }

// script matches the locked script whose $0 is marker.
func script(marker string) func([]string) bool {
	return func(argv []string) bool { return len(argv) > 7 && argv[7] == marker }
}

// A command that ran past its deadline, or whose answer the link lost, may have done all it was asked:
// neither the page nor the audit line calls it a failure or tells the operator to undo or finish it by
// hand. Both say that its result is not known, and why.
func TestACommandWhoseEndWasNotSeenIsNoFailure(t *testing.T) {
	form := func(f url.Values, kv ...string) url.Values {
		f = maps.Clone(f)
		if f == nil {
			f = url.Values{}
		}
		for i := 0; i < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return f
	}
	idle := func(ts *testServer, _ *testing.T) { setDominfo(ts, "puck.v2", "shut off") }
	for _, c := range []struct {
		path  string
		form  url.Values
		setup func(ts *testServer, t *testing.T)
		audit string // the line's start: the user, the action and its target
		also  string // what else the page says, "" for nothing
	}{
		{"/tower/restart", url.Values{"confirm": {"tower"}}, idle, "restart tower", ""},
		{"/tower/poweroff", url.Values{"confirm": {"tower"}}, idle, "poweroff tower", ""},
		{"/vm/Desktop%2011/start", nil, idle, "start Desktop 11", ""},
		{"/vm/puck/unlock-start", url.Values{"dataset": {puckDisk}, "passphrase": {"correct horse"}}, nil, "unlock " + puckDisk, ""},
		{"/vm/puck.v2/forceoff", url.Values{"confirm": {"puck.v2"}}, nil, "forceoff puck.v2", ""},
		{"/vm/new", form(newForm, "xml", blank(false)), nil, "vm-create ui-test", ""},
		{"/vm/Desktop%2011/xml", url.Values{"xml": {winXML(t)}}, func(ts *testServer, t *testing.T) { setWinXML(ts, t) }, "vm-define Desktop 11", ""},
		{"/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, func(ts *testServer, t *testing.T) { deleteReady(ts, t) }, "vm-delete Desktop 11",
			"; asked of Tower so far: virsh undefine Desktop 11, "},
		{"/snapshot/create", url.Values{"dataset": {"nvme/vms/Desktop 11"}}, nil, "snapshot nvme/vms/Desktop 11@", ""},
		{"/snapshot/rollback", url.Values{"dataset": {"nvme/vms/Desktop 11"}, "snap": {"cutover"}, "confirm": {"Desktop 11"}}, nil, "rollback nvme/vms/Desktop 11@cutover", ""},
		{"/dataset/lock", url.Values{"dataset": {puckDisk}}, func(ts *testServer, _ *testing.T) { setKey(ts, "available") }, "lock " + puckDisk, ""},
		{"/shares/edit", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}, "smb_on": {"1"}, "access": {"guest-rw"}}, nil, "share-edit frames on hdd/studio", ""},
		{"/shares/unshare", url.Values{"holder": {"hdd/studio"}, "key": {"frames"}}, nil, "unshare frames on hdd/studio", ""},
		{"/updates/install", url.Values{"id": {"toweros-20261012.1"}, "confirm": {"toweros-20261012.1"}}, nil, "install toweros-20261012.1", ""},
	} {
		for why, err := range map[string]error{"still running on Tower": runner.ErrStillRunning, "its end was not seen (EOF)": linkLost} {
			t.Run(strings.TrimPrefix(c.path, "/")+"/"+why, func(t *testing.T) {
				ts := newTestServer(t)
				setISOs(ts)
				if c.setup != nil {
					c.setup(ts, t)
				}
				unseen(ts, err, anyRun)
				shown := errShown(t, ts.do(http.MethodPost, c.path, form(c.form), true))
				if !strings.HasPrefix(shown, err.Error()) || !strings.Contains(shown, why) || !strings.Contains(shown, "its result is not known") || !strings.Contains(shown, c.also) {
					t.Errorf("the page says %q", shown)
				}
				for _, claim := range []string{"by hand", "remains", "failed", "did not start"} {
					if strings.Contains(shown, claim) {
						t.Errorf("the page claims %q: %q", claim, shown)
					}
				}
				told := slices.DeleteFunc(ts.fake.Calls(), func(a []string) bool { return a[0] != "logger" })
				if len(told) != 1 || !strings.HasPrefix(told[0][3], "password "+c.audit) || !strings.Contains(told[0][3], " -> unknown: "+err.Error()) {
					t.Errorf("not audited as unknown: %q", told)
				}
			})
		}
	}
}

// Of two commands the second one's end was not seen: the page and the audit say what is known of the
// first, and claim nothing of the second.
func TestASecondCommandWhoseEndWasNotSeen(t *testing.T) {
	open := runner.ErrStillRunning.Error()
	t.Run("unlock and start", func(t *testing.T) {
		ts := newTestServer(t)
		ts.fake.Set(runner.Result{}, locked(tower.ArgvUnlock(tower.Dataset{Name: puckDisk, Volume: true})...)...)
		unseen(ts, runner.ErrStillRunning, script("towerui-start"))
		shown := errShown(t, ts.do(http.MethodPost, "/vm/puck/unlock-start", url.Values{"dataset": {puckDisk}, "passphrase": {"correct horse"}}, true))
		if want := "unlocked " + puckDisk + ", but " + open; shown != want || !audited(ts, "password unlock "+puckDisk+" -> ok") || !audited(ts, "password start puck -> unknown: "+want) {
			t.Fatalf("shown %q, calls %q", shown, shownCalls(ts.fake.Calls()))
		}
	})
	t.Run("create and undo", func(t *testing.T) {
		ts := newTestServer(t)
		setISOs(ts)
		answerScript(ts, "towerui-create", runner.Result{Stdout: []byte("DONE\n")})
		defined(ts, "ui-test", "<domain") // what towerui cannot parse, it removes again
		unseen(ts, runner.ErrStillRunning, script("towerui-undo-create"))
		f := maps.Clone(newForm)
		f.Set("xml", blank(false))
		shown := errShown(t, ts.do(http.MethodPost, "/vm/new", f, true))
		if !strings.Contains(shown, "could not be parsed") || !strings.HasSuffix(shown, "; removing ui-test again: "+open) || strings.Contains(shown, "by hand") {
			t.Fatalf("shown %q", shown)
		}
		if audits(ts, "password vm-create ui-test -> failed: the new definition could not be parsed") != 1 {
			t.Fatalf("not audited: %q", shownCalls(ts.fake.Calls()))
		}
	})
	t.Run("define and restore", func(t *testing.T) {
		const backup = "/mnt/nvme/vms/Desktop 11/towerui-20261010-120000.xml"
		ts := newTestServer(t)
		x := setWinXML(ts, t)
		answerScript(ts, "towerui-define", runner.Result{Stdout: []byte(backup + "\n")})
		prev := ts.fake.Func
		ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
			if slices.Equal(argv, tower.ArgvDumpXML("Desktop 11")) && len(scriptCalls(ts, "towerui-define")) > 0 {
				return runner.Result{Exit: 1, Stderr: []byte("error: failed to get domain\n")}, true, nil
			}
			return prev(ctx, argv)
		}
		unseen(ts, runner.ErrStillRunning, script("towerui-restore"))
		shown := errShown(t, ts.do(http.MethodPost, "/vm/Desktop%2011/xml", url.Values{"xml": {x}}, true))
		if !strings.HasPrefix(shown, "could not be verified") || !strings.HasSuffix(shown, "; restoring the previous definition from "+backup+": "+open) || strings.Contains(shown, "NOT") {
			t.Fatalf("shown %q", shown)
		}
		if audits(ts, "password vm-define Desktop 11 -> failed: could not be verified") != 1 {
			t.Fatalf("not audited: %q", shownCalls(ts.fake.Calls()))
		}
	})
}

// A share change is several runs of the share script. When the end of one after the first was not seen,
// nothing more is run, since it may still be running, and the page and the audit line say what the ones
// before it did without calling it a failure.
func TestAShareRunAfterTheFirstWhoseEndWasNotSeen(t *testing.T) {
	const saved = "tank is saved and the SMB file written, but not its exports; the exports file did not match the shares, and putting that right came first: "
	rejected := runner.Result{Exit: 1, Stderr: []byte("FAILED: exportfs -ra rejected the new exports: boom")}
	for name, c := range map[string]struct {
		probe   string
		answers []runner.Result // the share runs' before the unseen one
		msg     string          // how the page's message ends before that one's error
	}{
		"bringing the exports up to the records": {strings.Replace(nfsUp, towertest.NFSFileText, "", 1), []runner.Result{{}}, saved},
		"taking the change back":                 {nfsUp, []runner.Result{{}, rejected}, "rejected the new exports: boom; putting tank back as it was: "},
	} {
		for _, open := range []error{runner.ErrStillRunning, linkLost} {
			ts := newTestServer(t)
			setProbe(ts, c.probe)
			n := 0
			ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
				if !underTowerLock(argv) {
					return runner.Result{}, false, nil
				}
				switch n++; {
				case n <= len(c.answers):
					return c.answers[n-1], true, nil
				case n == len(c.answers)+1:
					return runner.Result{}, true, open
				}
				return runner.Result{Exit: tower.BusyExit}, true, nil // it still runs, and holds the lock
			}
			shown := errShown(t, ts.do(http.MethodPost, "/shares/edit", url.Values{"holder": {"hdd/tank"}, "key": {"tank"}, "nfs_on": {"1"}, "clients": {"192.0.2.4"}}, true))
			if !strings.HasSuffix(shown, c.msg+open.Error()) || strings.Contains(shown, "failed") {
				t.Errorf("%s: the page says %q", name, shown)
			}
			if got := shareScripts(ts); len(got) != len(c.answers)+1 {
				t.Errorf("%s: runs %q", name, shownCalls(got))
			}
			if audits(ts, "password share-edit tank on hdd/tank [name=tank path=. nfs=ro clients=192.0.2.4] -> unknown: "+shown) != 1 {
				t.Errorf("%s: not audited as unknown: %q", name, shownCalls(ts.fake.Calls()))
			}
		}
	}
}

// A sweep's command whose end was not seen is audited as unknown, once. It does not count as the relock's
// first failure: that one, when it comes, is still told on Tower.
func TestSweepsAuditAnUnseenEndAsUnknown(t *testing.T) {
	ts := relockServer(t)
	argv := locked(tower.ArgvUnloadKey(puckDisk)...)
	sweep(ts, 0)
	fail := runner.Result{Exit: 1, Stderr: []byte("dataset is busy")}
	for i, step := range []struct {
		err             error // nil: fail
		unknown, failed int   // the audit lines so far
	}{{runner.ErrStillRunning, 1, 0}, {linkLost, 1, 0}, {nil, 1, 1}, {linkLost, 1, 1}, {nil, 1, 1}} {
		ts.fake.Func = func(_ context.Context, a []string) (runner.Result, bool, error) {
			if step.err == nil {
				return fail, slices.Equal(a, argv), nil
			}
			return runner.Result{}, slices.Equal(a, argv), step.err
		}
		if !sweep(ts, time.Hour+time.Duration(i)*time.Minute) {
			t.Fatalf("sweep %d did not try", i)
		}
		if u, f := audits(ts, "sweep lock "+puckDisk+" -> unknown: "), audits(ts, "sweep lock "+puckDisk+" -> failed: "); u != step.unknown || f != step.failed {
			t.Fatalf("after sweep %d: %d unknown and %d failed, want %d and %d", i, u, f, step.unknown, step.failed)
		}
	}

	ts = newTestServer(t)
	smb := folderArgv("smb", "", "", "", "", "", tower.ModeKeep, false, "")
	setProbe(ts, staleSMB)
	answer := func(res runner.Result, err error) {
		ts.fake.Func = func(_ context.Context, a []string) (runner.Result, bool, error) {
			return res, slices.Equal(a, smb), err
		}
	}
	answer(runner.Result{}, runner.ErrStillRunning)
	for d := range 2 { // retried the next minute, as any write Tower never judged
		if w, _ := repairAt(ts, smb, time.Duration(d)*time.Minute); w != 1 {
			t.Fatalf("minute %d: the file was not written", d)
		}
	}
	repairs := func(when string, unknown, failed int) {
		t.Helper()
		if u, f := audits(ts, "sweep share-repair smb -> unknown: "+runner.ErrStillRunning.Error()), audits(ts, "sweep share-repair smb -> failed: "); u != unknown || f != failed {
			t.Fatalf("%s: %d unknown and %d failed, want %d and %d", when, u, f, unknown, failed)
		}
	}
	repairs("after two unseen ends", 1, 0)
	// Tower's verdict on the same render is its first failure still; the next ones are repeats.
	answer(runner.Result{Exit: 1, Stderr: []byte("FAILED: testparm: boom")}, nil)
	for i, at := range []time.Duration{2 * time.Minute, 2*time.Minute + RepairRetry} {
		if w, _ := repairAt(ts, smb, at); w != 1 {
			t.Fatalf("rejection %d: the file was not written", i)
		}
		repairs("after a rejection", 1, 1)
	}
	answer(runner.Result{}, runner.ErrStillRunning)
	if w, _ := repairAt(ts, smb, 2*time.Minute+2*RepairRetry); w != 1 {
		t.Fatal("the rejected render is not retried")
	}
	repairs("an unseen end after a rejection", 1, 1)
	if !errors.Is(runner.ErrStillRunning, runner.ErrTransport) {
		t.Fatal("an unseen end is no transport failure")
	}
}
