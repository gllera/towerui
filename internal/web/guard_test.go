package web

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// guardRunner is the test server's runner: it checks every command against the two rules the
// handlers and sweeps keep by convention, then hands it on. A command under Tower's lock (Mutate,
// the lifecycle and share scripts, Power) or a job launch runs only while the in-process action
// lock is held: a mutation holds it from before its fresh read until it returns. Any other command
// is one of the reads below. A test's cleanup reports what broke either rule.
type guardRunner struct {
	runner.Runner
	actMu *sync.Mutex // the server's

	mu         sync.Mutex
	violations []string
}

// The $0 of the wrappers tower puts around a mutation (Tower's lock) and a job launch; tower
// exports no constant for them, so they are read off the wrappers' argv.
var (
	lockMarker   = tower.Locked(nil)[3]
	launchMarker = tower.ArgvStartJob(nil)[3]
)

// readScripts are the reads that run as a script, up to their $0: the shares probe, the folders
// check, the zpool events and system logs and the staged versions' listing.
var readScripts = func() [][]string {
	events, _ := tower.ArgvLog(tower.LogZpoolEvents, "", 0)
	messages, _ := tower.ArgvLog(tower.LogMessages, "", 0)
	return [][]string{tower.ArgvShareProbe("", "")[:4], tower.ArgvFolders(nil)[:4], events[:4], messages[:4], tower.ArgvUpdates[:4]}
}()

// isRead reports whether argv only reads Tower: the status reads, the VM definitions, the ISO and
// update listings, the boot stick, the logs, the job's status, and the audit line sent to Tower's syslog.
func isRead(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	sub := func(cmds ...string) bool { return len(argv) > 1 && slices.Contains(cmds, argv[1]) }
	switch argv[0] {
	case "cat", "ls", "tail", "logger":
		return true
	case "virsh":
		return sub("list", "dominfo", "dumpxml")
	case "zfs":
		return sub("list", "get")
	case "zpool":
		return sub("list", "status")
	case "sh":
		return slices.Equal(argv, tower.ArgvJobStatus) || slices.Equal(argv, tower.ArgvStick) ||
			slices.ContainsFunc(readScripts, func(p []string) bool { return len(argv) >= len(p) && slices.Equal(argv[:len(p)], p) })
	}
	return false
}

func underTowerLock(argv []string) bool {
	return len(argv) > 3 && argv[0] == "sh" && argv[1] == "-c" && (argv[3] == lockMarker || argv[3] == launchMarker)
}

// shown is argv as a violation names it: a script by its $0 and parameters, never its text.
func shown(argv []string) string {
	return fmt.Sprintf("%q", unscripted(argv))
}

// unscripted is argv with each script's text left out: sh -c <text> $0 … reads $0 …, and so does
// a script the first one runs (a locked script, a job launch's operation).
func unscripted(argv []string) []string {
	var out []string
	for len(argv) > 3 && argv[0] == "sh" && argv[1] == "-c" {
		out, argv = append(out, argv[3]), argv[4:]
	}
	return append(out, argv...)
}

func (g *guardRunner) Run(ctx context.Context, argv []string, stdin []byte) (runner.Result, error) {
	var v string
	switch {
	case underTowerLock(argv):
		// TryLock succeeds only when nobody holds the action lock; it is given straight back.
		if g.actMu.TryLock() {
			g.actMu.Unlock()
			v = "ran without the action lock: " + shown(argv)
		}
	case !isRead(argv):
		v = "neither a read nor under Tower's lock: " + shown(argv)
	}
	if v != "" {
		g.mu.Lock()
		g.violations = append(g.violations, v)
		g.mu.Unlock()
	}
	return g.Runner.Run(ctx, argv, stdin)
}

// take returns the violations so far and forgets them.
func (g *guardRunner) take() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	v := g.violations
	g.violations = nil
	return v
}

// report fails t once per violation; newTestServer runs it in every test's cleanup.
func (g *guardRunner) report(t *testing.T) {
	for _, v := range g.take() {
		t.Errorf("guard: %s", v)
	}
}

// The guard itself: a command under Tower's lock or a job launch counts as a violation unless the
// action lock is held, and any other command unless it is one of the reads.
func TestGuardFlagsWhatRunsOutsideTheLocks(t *testing.T) {
	ts := newTestServer(t)
	run := func(argv []string) {
		t.Helper()
		if _, err := ts.opt.Runner.Run(context.Background(), argv, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, argv := range [][]string{tower.ArgvVirshList, tower.ArgvJobStatus, tower.ArgvShareProbe("a", "b"), {"logger", "-t", "towerui", "x"}} {
		run(argv)
	}
	ts.actMu.Lock()
	run(locked(tower.ArgvStart("puck")...))
	run(tower.ArgvStartJob(tower.ArgvInstall("toweros-20261012.1")))
	ts.actMu.Unlock()
	if v := ts.guard.take(); len(v) != 0 {
		t.Fatalf("reads and mutations under both locks flagged: %q", v)
	}
	run(locked(tower.ArgvStart("puck")...))                           // Tower's lock without the action lock
	run(tower.ArgvStartJob(tower.ArgvInstall("toweros-20261012.1")))  // a job launched without it
	run(tower.ArgvStart("puck"))                                      // not under Tower's lock at all
	run([]string{"sh", "-c", "zfs destroy -r nvme", "towerui-probe"}) // a read's $0 on another script
	if v := ts.guard.take(); len(v) != 4 {
		t.Fatalf("flagged %d, want 4: %q", len(v), v)
	}
}

// A command a failure names shows each script by its $0 and parameters, never its text: the one a
// wrapper runs too, a job launch's operation (the merge script is 3 KB) or a locked script.
func TestShownLeavesScriptTextOut(t *testing.T) {
	launch := tower.ArgvStartJob(tower.ArgvDatasetMerge("hdd/tank/x", "/mnt/hdd/tank/x", "/mnt/hdd/tank"))
	share := tower.Locked(tower.ArgvShareFolder("smb", "", "", "", tower.DefaultSMBFile, "", "", tower.ModeKeep, false, "", "", false))
	for _, c := range []struct {
		argv []string
		want string
	}{
		{launch, `["towerui-launch" "towerui-merge" "hdd/tank/x" "/mnt/hdd/tank/x" "/mnt/hdd/tank"]`},
		{share, `["towerui-lock" "towerui-share" "smb" "" "" "" "/var/lib/samba/shares.conf" "" "" "" "" "" "" ""]`},
		{tower.Locked(tower.ArgvStart("puck")), `["towerui-lock" "virsh" "start" "puck"]`},
		{tower.ArgvVirshList, `["virsh" "list" "--all" "--name"]`},
	} {
		if got := shown(c.argv); got != c.want {
			t.Errorf("shown(%.40q…) = %s, want %s", c.argv, got, c.want)
		}
		if got, want := shownCalls([][]string{c.argv})[0], strings.Join(unscripted(c.argv), " "); got != want {
			t.Errorf("shownCalls = %q, want %q", got, want)
		}
	}
}
