package web

import (
	"bytes"
	"context"
	"fmt"
	"log"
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

const puckDisk = "nvme/vms/puck/disk0"

// sweepT0 is the test server's clock, from which the sweeps' times are counted.
var sweepT0 = time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)

// sweep runs one relock sweep at sweepT0 + d and reports whether it unloaded puck's key.
// relockOnce runs one relock sweep on its own state read; Sweep shares one read with the share
// repair.
func (s *Server) relockOnce(ctx context.Context) {
	if st, err := s.state(ctx); err == nil {
		s.relockFrom(ctx, st)
	}
}

// repairOnce runs one repair sweep on its own state read; Sweep shares one read with relock.
func (s *Server) repairOnce(ctx context.Context) {
	if st, err := s.state(ctx); err == nil {
		s.repairFrom(ctx, st)
	}
}

func sweep(ts *testServer, d time.Duration) bool { return sweepWith(ts, d, ts.relockOnce) }

// sweepWith is sweep through run: the relock sweep on its own read, or Sweep.
func sweepWith(ts *testServer, d time.Duration, run func(context.Context)) bool {
	ts.opt.Now = func() time.Time { return sweepT0.Add(d) }
	before := len(ts.fake.Calls())
	run(context.Background())
	want := locked(tower.ArgvUnloadKey(puckDisk)...)
	return slices.ContainsFunc(ts.fake.Calls()[before:], func(c []string) bool { return slices.Equal(c, want) })
}

func relockServer(t *testing.T) *testServer {
	ts := newTestServer(t)
	setKey(ts, "available")
	ts.fake.Set(runner.Result{}, locked(tower.ArgvUnloadKey(puckDisk)...)...)
	setJob(ts, noJob)
	return ts
}

// The job status as Tower prints it: none since the boot, one running, and one finished.
const (
	noJob      = "--towerui--\n--towerui--\n"
	runningJob = "tower-update toweros-20261012.1\n--towerui--\nwriting\n--towerui--\n"
	doneJob    = "tower-update toweros-20261012.1\n--towerui--\ndone\n--towerui--\n0\n"
)

func setJob(ts *testServer, out string) {
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvJobStatus...)
}

// audits counts the lines starting with prefix sent to Tower's syslog with logger -t towerui.
func audits(ts *testServer, prefix string) int {
	n := 0
	for _, c := range ts.fake.Calls() {
		if len(c) == 4 && c[0] == "logger" && strings.HasPrefix(c[3], prefix) {
			n++
		}
	}
	return n
}

// captureLog collects towerui's own log (not Tower's syslog) for the rest of the test. That log
// is the process's, so the test stays serial: call it before the test's server, which would
// otherwise make the test parallel.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	if made, _ := parallelized.LoadOrStore(t, false); made.(bool) {
		t.Fatal("captureLog after the test's server, which made the test parallel: call it first")
	}
	var b bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &b
}

const winDisk = "nvme/vms/Desktop 11"

// setTwoKeys rewrites the fixture so puck's disk and Desktop 11's dataset, an encryption root of
// its own here, both have their key loaded: with their VMs shut off, two disks fall due at once.
func setTwoKeys(ts *testServer) {
	out := strings.Replace(towertest.ZfsListOut, "\tunavailable\tnvme/vms/puck/disk0", "\tavailable\tnvme/vms/puck/disk0", 1)
	out = strings.Replace(out, "\t/mnt/nvme/vms/Desktop 11\t-\t-\t", "\t/mnt/nvme/vms/Desktop 11\tavailable\t"+winDisk+"\t", 1)
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvZfsList...)
}

// A key found loaded with its VM off waits out the grace, then is unloaded and audited.
func TestRelockAfterGrace(t *testing.T) {
	ts := relockServer(t)
	if sweep(ts, 0) || sweep(ts, 9*time.Minute) {
		t.Fatal("unloaded inside the grace")
	}
	if !sweep(ts, 10*time.Minute) || !audited(ts, "sweep lock "+puckDisk+" -> ok") {
		t.Fatal("not unloaded after the grace")
	}
	if sweep(ts, 11*time.Minute) {
		t.Fatal("unloaded twice")
	}
}

// Once the VM has run, the key is unloaded on the first sweep that sees it shut off.
func TestRelockOnceVMStops(t *testing.T) {
	ts := relockServer(t)
	setDominfo(ts, "puck", "running")
	if sweep(ts, 0) || sweep(ts, time.Minute) || sweep(ts, time.Hour) {
		t.Fatal("unloaded while running")
	}
	setDominfo(ts, "puck", "shut off")
	if !sweep(ts, time.Hour+time.Minute) {
		t.Fatal("not unloaded after the stop")
	}
}

// A UI unlock restarts the grace from the moment of the unlock.
func TestRelockGraceRunsFromUnlock(t *testing.T) {
	ts := relockServer(t)
	setKey(ts, "unavailable")
	if sweep(ts, 0) {
		t.Fatal("locked disk unloaded")
	}
	ts.opt.Now = func() time.Time { return time.Date(2026, 10, 10, 12, 8, 0, 0, time.UTC) }
	ts.fake.Set(runner.Result{}, locked(tower.ArgvLoadKey(puckDisk)...)...)
	if w := ts.do("POST", "/dataset/unlock", url.Values{"dataset": {puckDisk}, "passphrase": {"s3cret"}}, true); errOf(t, w) != "" {
		t.Fatal(errOf(t, w))
	}
	setKey(ts, "available")
	if sweep(ts, 17*time.Minute) {
		t.Fatal("unloaded 9 minutes after the unlock")
	}
	if !sweep(ts, 18*time.Minute) {
		t.Fatal("not unloaded 10 minutes after the unlock")
	}
}

// A VM's disk image on an encrypted filesystem is relocked too: once the VM has stopped, the sweep
// unmounts the filesystem with every filesystem below it and unloads its key and those below it
// (tower.ArgvUnmountUnload), where zfs unload-key alone would refuse a mounted one.
func TestRelockAFilesystemRoot(t *testing.T) {
	ts := relockServer(t)
	out := strings.Replace(towertest.ZfsListOut, "\t/mnt/nvme/vms/Desktop 11\t-\t-\t", "\t/mnt/nvme/vms/Desktop 11\tavailable\t"+winDisk+"\t", 1)
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvZfsList...)
	unmount := locked(tower.ArgvUnmountUnload(winDisk)...)
	ts.fake.Set(runner.Result{}, unmount...)
	sweep(ts, 0)
	if runs(ts, unmount) > 0 {
		t.Fatal("relocked inside the grace")
	}
	sweep(ts, 10*time.Minute)
	if runs(ts, unmount) == 0 || runs(ts, locked(tower.ArgvUnloadKey(winDisk)...)) > 0 || !audited(ts, "sweep lock "+winDisk+" -> ok") {
		t.Fatalf("not unmounted and relocked after the grace: %q", shownCalls(ts.fake.Calls()))
	}
}

// A lock of a filesystem unloads the keys below it too: a disk below it that is due in the same
// sweep is locked with it, and is not locked again, which zfs refuses.
func TestRelockLeavesADiskLockedWithTheFilesystemAboveIt(t *testing.T) {
	ts := relockServer(t)
	out := strings.Replace(towertest.ZfsListOut, "\tunavailable\tnvme/vms/puck/disk0", "\tavailable\tnvme/vms/puck/disk0", 1)
	out = strings.Replace(out, "\t/mnt/nvme/vms/puck\t-\t-\t", "\t/mnt/nvme/vms/puck\tavailable\tnvme/vms/puck\t", 1)
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvZfsList...)
	ts.fake.Set(runner.Result{}, locked(tower.ArgvUnmountUnload("nvme/vms/puck")...)...)
	ts.fake.Set(runner.Result{Exit: 255, Stderr: []byte("Key unload error: Key already unloaded for '" + puckDisk + "'.\n")}, locked(tower.ArgvUnloadKey(puckDisk)...)...)
	sweep(ts, 0)
	again := sweep(ts, 10*time.Minute)
	if !audited(ts, "sweep lock nvme/vms/puck -> ok") {
		t.Fatalf("the filesystem was not locked: %q", shownCalls(ts.fake.Calls()))
	}
	if again || audits(ts, "sweep lock "+puckDisk) != 0 {
		t.Fatalf("the disk below was locked again: %q", shownCalls(ts.fake.Calls()))
	}
}

// The sweep steps aside for a running action, and never acts on a state it could not read fully.
func TestRelockSkipsBusyAndPartial(t *testing.T) {
	ts := relockServer(t)
	sweep(ts, 0) // first sight: the grace starts
	ts.actMu.Lock()
	busy := sweep(ts, time.Hour)
	ts.actMu.Unlock()
	if busy {
		t.Fatal("ran under a held action lock")
	}
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("libvirt down")}, "virsh", "dominfo", "gateway")
	if sweep(ts, time.Hour) {
		t.Fatal("ran with a VM in an unknown state")
	}
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.Dominfo["gateway"])}, "virsh", "dominfo", "gateway")
	ts.fake.Set(runner.Result{Stdout: []byte("garbage")}, tower.ArgvZfsList...)
	if sweep(ts, time.Hour) {
		t.Fatal("ran with unreadable datasets")
	}
	setKey(ts, "available")
	if !sweep(ts, time.Hour) {
		t.Fatal("positive control: a complete state an hour in must unload")
	}
}

// A failed unload is audited and retried on the next sweep.
func TestRelockRetriesFailure(t *testing.T) {
	ts := relockServer(t)
	sweep(ts, 0)
	argv := locked(tower.ArgvUnloadKey(puckDisk)...)
	ts.fake.Set(runner.Result{Exit: 255, Stderr: []byte("Key unload error: 'nvme/vms/puck/disk0' is busy.\n")}, argv...)
	if !sweep(ts, time.Hour) || !audited(ts, "sweep lock "+puckDisk+" -> failed: "+puckDisk+" is busy: something on Tower holds it open; close it and try again (Key unload error: 'nvme/vms/puck/disk0' is busy.)") {
		t.Fatalf("failure not audited: %q", ts.fake.Calls())
	}
	ts.fake.Set(runner.Result{}, argv...)
	if !sweep(ts, time.Hour+time.Minute) {
		t.Fatal("not retried")
	}
}

// A failed unload is audited once: its repeats are only logged here, until the disk stops being
// due (here its VM runs again) and a failure is audited anew.
func TestRelockAuditsARepeatedFailureOnce(t *testing.T) {
	ts := relockServer(t)
	sweep(ts, 0)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("dataset is busy")}, locked(tower.ArgvUnloadKey(puckDisk)...)...)
	failed := "sweep lock " + puckDisk + " -> failed: "
	for i, d := range []time.Duration{time.Hour, time.Hour + time.Minute, time.Hour + 2*time.Minute} {
		if !sweep(ts, d) {
			t.Fatalf("sweep %d did not retry", i)
		}
	}
	if n := audits(ts, failed); n != 1 {
		t.Fatalf("a repeated failure is audited %d times, want once", n)
	}
	setDominfo(ts, "puck", "running")
	if sweep(ts, time.Hour+3*time.Minute) {
		t.Fatal("unloaded while running")
	}
	setDominfo(ts, "puck", "shut off")
	if !sweep(ts, time.Hour+4*time.Minute) || audits(ts, failed) != 2 {
		t.Fatalf("a failure once the disk is due again is audited %d times in all, want twice", audits(ts, failed))
	}
	ts.fake.Set(runner.Result{}, locked(tower.ArgvUnloadKey(puckDisk)...)...)
	if !sweep(ts, time.Hour+5*time.Minute) || !audited(ts, "sweep lock "+puckDisk+" -> ok") {
		t.Fatal("the success after the failures is not audited")
	}
}

// A sweep's command that uses up its whole budget still has its outcome logged on Tower: the audit has a
// context of its own, as an action's has. The bubble's clock makes the budget's minute pass at once.
func TestSweepsAuditACommandThatUsedUpItsTime(t *testing.T) {
	parallel(t)
	for name, c := range map[string]struct {
		argv  []string
		sweep func(ts *testServer)
		line  string
	}{
		"relock": {locked(tower.ArgvUnloadKey(puckDisk)...), func(ts *testServer) {
			setKey(ts, "available")
			setJob(ts, noJob)
			sweep(ts, 0)
			sweep(ts, time.Hour)
		}, "sweep lock " + puckDisk + " -> "},
		"share repair": {folderArgv("smb", "", "", "", "", "", tower.ModeKeep, false, ""), func(ts *testServer) {
			setProbe(ts, staleSMB)
			ts.repairOnce(context.Background())
		}, "sweep share-repair smb -> "},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ts := newTestServer(t)
				var told []string // what logger was given a live context for
				ts.fake.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
					switch {
					case slices.Equal(argv, c.argv):
						<-ctx.Done()
						return runner.Result{}, true, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
					case argv[0] == "logger" && ctx.Err() == nil:
						told = append(told, argv[3])
					}
					return runner.Result{}, argv[0] == "logger", nil
				}
				c.sweep(ts)
				if len(told) != 1 || !strings.HasPrefix(told[0], c.line) {
					t.Fatalf("logged on Tower: %q, want one line %q…", told, c.line)
				}
			})
		})
	}
}

// An unload refused because Tower's lock is held (another action, a job, Tower going down) is
// not a failure of the relock: nothing is audited, and the next sweep tries again.
func TestRelockRetriesBusyUnaudited(t *testing.T) {
	ts := relockServer(t)
	sweep(ts, 0)
	argv := locked(tower.ArgvUnloadKey(puckDisk)...)
	ts.fake.Set(runner.Result{Exit: tower.BusyExit}, argv...)
	if !sweep(ts, time.Hour) {
		t.Fatal("not tried")
	}
	ts.fake.Set(runner.Result{Exit: tower.BusyExit, Stderr: []byte("reboot\n")}, argv...)
	if !sweep(ts, time.Hour+time.Minute) {
		t.Fatal("not retried")
	}
	if n := audits(ts, "sweep lock "); n != 0 {
		t.Fatalf("a busy refusal is audited %d times, want never", n)
	}
	ts.fake.Set(runner.Result{}, argv...)
	if !sweep(ts, time.Hour+2*time.Minute) || audits(ts, "sweep lock ") != 1 || !audited(ts, "sweep lock "+puckDisk+" -> ok") {
		t.Fatal("not unloaded and audited once Tower's lock is free")
	}
}

// A refusal by Tower's lock ends the round: the other due disks are not tried, and the next sweep
// unloads them all once the lock is free.
func TestRelockBusyStopsTheRound(t *testing.T) {
	ts := relockServer(t)
	setTwoKeys(ts)
	win, puck := locked(tower.ArgvUnmountUnload(winDisk)...), locked(tower.ArgvUnloadKey(puckDisk)...)
	ts.fake.Set(runner.Result{Exit: tower.BusyExit}, win...)
	ts.fake.Set(runner.Result{Exit: tower.BusyExit}, puck...)
	sweep(ts, 0)
	sweep(ts, time.Hour)
	if n := runs(ts, win) + runs(ts, puck); n != 1 {
		t.Fatalf("a round Tower's lock refused tried %d unloads, want 1", n)
	}
	ts.fake.Set(runner.Result{}, win...)
	ts.fake.Set(runner.Result{}, puck...)
	sweep(ts, time.Hour+time.Minute)
	if !audited(ts, "sweep lock "+winDisk+" -> ok") || !audited(ts, "sweep lock "+puckDisk+" -> ok") {
		t.Fatalf("not both unloaded once Tower's lock is free: %q", shownCalls(ts.fake.Calls()))
	}
}

// A refusal by Tower's lock neither sets nor clears the failure mark: a failure after one is
// audited as the first, and one failure, a refusal and another failure are audited once.
func TestRelockBusyLeavesTheFailureMark(t *testing.T) {
	ts := relockServer(t)
	sweep(ts, 0)
	argv := locked(tower.ArgvUnloadKey(puckDisk)...)
	busy, fail := runner.Result{Exit: tower.BusyExit}, runner.Result{Exit: 1, Stderr: []byte("dataset is busy")}
	for i, step := range []struct {
		res    runner.Result
		audits int
	}{{busy, 0}, {fail, 1}, {busy, 1}, {fail, 1}} {
		ts.fake.Set(step.res, argv...)
		if !sweep(ts, time.Hour+time.Duration(i)*time.Minute) {
			t.Fatalf("sweep %d did not try", i)
		}
		if n := audits(ts, "sweep lock "+puckDisk+" -> failed: "); n != step.audits {
			t.Fatalf("after sweep %d the failure is audited %d times, want %d", i, n, step.audits)
		}
	}
}

// The job status is read only while a disk is due: a sweep with nothing due runs nothing more.
func TestRelockAsksNoJobUnlessDue(t *testing.T) {
	ts := relockServer(t)
	sweep(ts, 0)
	sweep(ts, 9*time.Minute) // inside the grace
	setDominfo(ts, "puck", "running")
	sweep(ts, time.Hour) // in use
	if runs(ts, tower.ArgvJobStatus) > 0 {
		t.Fatal("the job status was read with no disk due")
	}
	setDominfo(ts, "puck", "shut off")
	if !sweep(ts, time.Hour+time.Minute) || runs(ts, tower.ArgvJobStatus) == 0 {
		t.Fatal("positive control: a due disk reads the job status and unloads")
	}
}

// While a background job runs every unload would be refused, so a due disk waits without the
// locked re-read; the first sweep after the job ends unloads it. A job status that cannot be read
// holds nothing back.
func TestRelockWaitsOutAJob(t *testing.T) {
	ts := relockServer(t)
	sweep(ts, 0)
	setJob(ts, runningJob)
	before, reads, jobs := len(ts.fake.Calls()), runs(ts, tower.ArgvZfsList), runs(ts, tower.ArgvJobStatus)
	if sweep(ts, time.Hour) {
		t.Fatal("unloaded while a job runs")
	}
	if runs(ts, tower.ArgvJobStatus) != jobs+1 || runs(ts, tower.ArgvZfsList) != reads+1 {
		t.Fatalf("a sweep during a job asked no job status, or re-read the state: %q", shownCalls(ts.fake.Calls()[before:]))
	}
	setJob(ts, doneJob)
	if !sweep(ts, time.Hour+time.Minute) {
		t.Fatal("not unloaded the minute after the job ended")
	}
	ts = relockServer(t)
	sweep(ts, 0)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("cat: boom")}, tower.ArgvJobStatus...)
	if !sweep(ts, time.Hour) {
		t.Fatal("an unreadable job status held the relock back")
	}
}

// A job Tower reports as running but whose shell died without recording its end reads as running
// until the next job or a reboot, while Tower's lock is free. A due disk waits on it RelockJobWait
// and is then tried under Tower's lock all the same, and again every RelockJobWait; the wait is
// logged here once, and a try the lock refuses is not audited.
func TestRelockTriesUnderAJobThatNeverEnds(t *testing.T) {
	logs := captureLog(t)
	ts := relockServer(t)
	sweep(ts, 0)
	setJob(ts, runningJob)
	argv := locked(tower.ArgvUnloadKey(puckDisk)...)
	ts.fake.Set(runner.Result{Exit: tower.BusyExit}, argv...)
	for d := time.Duration(0); d <= 2*RelockJobWait; d += time.Minute {
		if tried, want := sweep(ts, time.Hour+d), d > 0 && d%RelockJobWait == 0; tried != want {
			t.Fatalf("%v into the wait: tried %v, want %v", d, tried, want)
		}
	}
	if n := strings.Count(logs.String(), "relock "+puckDisk+": waiting"); n != 1 || audits(ts, "sweep lock ") != 0 {
		t.Fatalf("the wait is logged %d times (want once), or a refused try audited:\n%s", n, logs)
	}
	ts.fake.Set(runner.Result{}, argv...) // the job's shell is gone and Tower's lock free
	if !sweep(ts, time.Hour+3*RelockJobWait) || !audited(ts, "sweep lock "+puckDisk+" -> ok") {
		t.Fatal("a disk waiting on a job that never ends is not unloaded")
	}
}

// A disk's wait on a job starts over, logged again, once the job ends or the disk stops being due.
func TestRelockJobWaitStartsOver(t *testing.T) {
	logs := captureLog(t)
	ts := relockServer(t)
	sweep(ts, 0)
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("dataset is busy")}, locked(tower.ArgvUnloadKey(puckDisk)...)...)
	waits := func() int { return strings.Count(logs.String(), "relock "+puckDisk+": waiting") }
	setJob(ts, runningJob)
	sweep(ts, time.Hour)
	setJob(ts, doneJob)
	if !sweep(ts, time.Hour+5*time.Minute) {
		t.Fatal("not tried once the job ended")
	}
	setJob(ts, runningJob) // the next job
	if sweep(ts, time.Hour+6*time.Minute) || sweep(ts, time.Hour+10*time.Minute) || waits() != 2 {
		t.Fatalf("the wait on the next job did not start over (%d waits logged)", waits())
	}
	if !sweep(ts, time.Hour+16*time.Minute) {
		t.Fatal("not tried RelockJobWait into the next job")
	}
	setDominfo(ts, "puck", "running")
	sweep(ts, time.Hour+17*time.Minute)
	setDominfo(ts, "puck", "shut off")
	if sweep(ts, time.Hour+18*time.Minute) || sweep(ts, time.Hour+26*time.Minute) || waits() != 3 {
		t.Fatalf("the wait did not start over once the disk was due again (%d waits logged)", waits())
	}
	if !sweep(ts, time.Hour+28*time.Minute) {
		t.Fatal("not tried RelockJobWait after it was due again")
	}
}

// Sweep reads the VMs only while an encryption root's key is loaded, and relocks on that read as
// the relock sweep does on its own: after the grace, and never with a VM it could not read.
func TestSweepRelocksOnItsNarrowRead(t *testing.T) {
	ts := relockServer(t)
	ts.opt.ShareRepair = true
	if sweepWith(ts, 0, ts.Sweep) || runs(ts, tower.ArgvVirshList) == 0 {
		t.Fatal("a sweep with a key loaded must read the VMs and wait out the grace")
	}
	ts.fake.Set(runner.Result{Exit: 1, Stderr: []byte("libvirt down")}, "virsh", "dominfo", "gateway")
	if sweepWith(ts, time.Hour, ts.Sweep) {
		t.Fatal("ran with a VM in an unknown state")
	}
	ts.fake.Set(runner.Result{Stdout: []byte(towertest.Dominfo["gateway"])}, "virsh", "dominfo", "gateway")
	if !sweepWith(ts, time.Hour, ts.Sweep) || !audited(ts, "sweep lock "+puckDisk+" -> ok") {
		t.Fatal("not unloaded after the grace")
	}
}

// With no key loaded Sweep reads no VM and forgets the tracking, as LoadedDisks' empty list makes
// the relock sweep do: a key loaded again later gets its grace anew.
func TestSweepForgetsAKeyLockedMeanwhile(t *testing.T) {
	ts := relockServer(t)
	sweepWith(ts, 0, ts.Sweep)
	setKey(ts, "unavailable")
	before := len(ts.fake.Calls())
	sweepWith(ts, 5*time.Minute, ts.Sweep)
	if slices.ContainsFunc(ts.fake.Calls()[before:], func(c []string) bool { return c[0] == "virsh" }) {
		t.Fatal("a sweep with no key loaded read the VMs")
	}
	setKey(ts, "available")
	if sweepWith(ts, 12*time.Minute, ts.Sweep) {
		t.Fatal("a key loaded again was unloaded on the grace of the first load")
	}
	if !sweepWith(ts, 22*time.Minute, ts.Sweep) {
		t.Fatal("not unloaded 10 minutes after it was seen loaded again")
	}
}

// A sweep whose datasets did not read keeps the tracking: it cannot tell that a key was unloaded.
func TestSweepKeepsTrackingWhenDatasetsFail(t *testing.T) {
	ts := relockServer(t)
	sweepWith(ts, 0, ts.Sweep)
	ts.fake.Set(runner.Result{Stdout: []byte("garbage")}, tower.ArgvZfsList...)
	sweepWith(ts, 5*time.Minute, ts.Sweep)
	setKey(ts, "available")
	if !sweepWith(ts, 10*time.Minute, ts.Sweep) {
		t.Fatal("the grace restarted after a sweep that could not read the datasets")
	}
}
