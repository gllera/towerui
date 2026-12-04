package tower

import (
	"context"
	"strconv"
	"strings"

	"github.com/gllera/towerui/internal/runner"
)

// JobDir holds the one background job's command (job.cmd), output (job.log) and exit code (job.rc).
const JobDir = "/run/towerui"

// jobname is how a job's command line is recorded: a script op (sh -c TEXT NAME ARGS...) by its
// NAME ARGS, never its text, which would otherwise fill the job page and a syslog line; anything
// else as it is. It is a function in both scripts, so neither shifts the real "$@" it still needs.
// A function's shift moves only its own parameters.
const jobnameFn = `jobname() { if [ "$1" = sh ] && [ "$2" = -c ]; then shift 3; fi; printf "%s" "$*"; }; `

// The launcher takes the lock (lockTake: exit 75 when held) and keeps it through the
// handoff: it clears the previous job's files and writes job.cmd under the lock, and the detached
// job (setsid, no fds) inherits the locked fd 9, so two simultaneous starts cannot both win.
// The operation's argv arrives as "$@" - it is never spliced into the script text.
//
// The job script re-locks fd 9 (the same open file, so it succeeds; the guard only records 75 if
// that ever fails), runs the operation with fd 9 closed so neither it nor its children hold the
// lock, and writes the exit code. It then logs that exit code on Tower (towerui audits the launch
// only as "started"; the argv again arrives as "$*", never spliced). Only the job shell holds the
// lock, and releases it when it exits, after job.rc is written.
// The script sits inside single quotes in the launcher, so it must never contain one.
const jobTmpl = jobnameFn + `flock -n 9 || { echo @BUSY@ >@DIR@/job.rc; exit @BUSY@; }; "$@" 9>&- >@DIR@/job.log 2>&1; rc=$?; echo $rc >@DIR@/job.rc; logger -t towerui "job exit $rc: $(jobname "$@")"`

const launcherTmpl = jobnameFn + lockTake + `
mkdir -p @DIR@ && rm -f @DIR@/job.rc @DIR@/job.log && printf '%s\n' "$(jobname "$@")" >@DIR@/job.cmd || exit 1
setsid sh -c '` + jobTmpl + `' towerui-job "$@" </dev/null >/dev/null 2>&1 &`

// The exit code is read first: if it exists, the log below it is already complete.
const statusTmpl = `rc=$(cat @DIR@/job.rc 2>/dev/null); cat @DIR@/job.cmd 2>/dev/null; echo '--towerui--'; tail -n 200 @DIR@/job.log 2>/dev/null; echo '--towerui--'; echo "$rc"; true`

func replacer(dir, lock string) *strings.Replacer {
	return strings.NewReplacer("@DIR@", dir, "@LOCK@", lock, "@BUSY@", strconv.Itoa(BusyExit))
}

func jobScripts(dir, lock string) (launcher, status string) {
	rep := replacer(dir, lock)
	return rep.Replace(launcherTmpl), rep.Replace(statusTmpl)
}

var jobLauncher, jobStatus = jobScripts(JobDir, LockPath)

var ArgvJobStatus = []string{"sh", "-c", jobStatus}

func ArgvStartJob(op []string) []string {
	return append([]string{"sh", "-c", jobLauncher, "towerui-launch"}, op...)
}

// StartJob starts op as the background job. ErrBusy when another action holds the lock.
func StartJob(ctx context.Context, r runner.Runner, op []string) error {
	res, err := r.Run(ctx, ArgvStartJob(op), nil)
	return runResult(res, err, op)
}

type Job struct {
	None bool   // no job since Tower booted (/run is a tmpfs)
	Cmd  string // the job's argv, space-joined
	Log  string // last 200 lines of its output
	Done bool
	RC   int // exit code once Done; BusyExit = the lock was taken
}

// Refused is true for a job that ended without running: another action held Tower's lock.
func (j Job) Refused() bool { return j.Done && j.RC == BusyExit }

func ParseJob(b []byte) Job {
	parts := strings.SplitN(string(b), "--towerui--\n", 3)
	if len(parts) != 3 {
		return Job{None: true}
	}
	j := Job{Cmd: strings.TrimSpace(parts[0]), Log: parts[1]}
	if j.Cmd == "" {
		return Job{None: true}
	}
	if rc := strings.TrimSpace(parts[2]); rc != "" {
		if n, err := strconv.Atoi(rc); err == nil {
			j.Done, j.RC = true, n
		}
	}
	return j
}

func JobStatus(ctx context.Context, r runner.Runner) (Job, error) {
	out, err := read(ctx, r, ArgvJobStatus...)
	if err != nil {
		return Job{}, err
	}
	return ParseJob(out), nil
}
