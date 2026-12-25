package web

import (
	"context"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/gllera/towerui/internal/policy"
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// The relock sweep unloads a VM disk's key again once the VM has stopped, so that a key entered
// before a start does not stay loaded until the next reboot. It watches the same state the pages
// read, so a shutdown from inside the guest or a crash is caught too, and it survives a restart.
const (
	RelockEvery = time.Minute
	// RelockGrace keeps a freshly loaded key (or one found loaded at start-up) long enough to press
	// Start; after it, a key whose VM never ran is unloaded too.
	RelockGrace = 10 * time.Minute
	// RelockJobWait is how long a due disk waits on a background job Tower reports as running
	// before the sweep tries its unload under Tower's lock all the same, and again every
	// RelockJobWait while the job lasts: a job whose shell died without recording its end reads as
	// running until the next job or a reboot, while Tower's lock is free. A try the job's lock
	// refuses is not audited.
	RelockJobWait = 10 * time.Minute
)

// relockState remembers, per loaded VM disk, since when its key is loaded and whether an owning
// VM has run since: either makes the disk due once every owner is shut off. For a due disk, failed
// holds an unload that was audited, true once one failed and false while the end of one was only not
// seen (runner.Unseen), until one succeeds or the disk is no longer due, and waited is since when it
// has waited on a running job (or since its last try meanwhile), until the job ends or the disk is no
// longer due.
type relockState struct {
	mu     sync.Mutex
	since  map[string]time.Time
	ran    map[string]bool
	failed map[string]bool
	waited map[string]time.Time
}

func newRelockState() relockState {
	return relockState{since: map[string]time.Time{}, ran: map[string]bool{}, failed: map[string]bool{}, waited: map[string]time.Time{}}
}

// unlocked records a key loaded through the UI: the grace runs from now, and no VM has run yet.
func (r *relockState) unlocked(ds string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.since[ds], r.ran[ds] = now, false
}

func (r *relockState) forget(ds string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forgetLocked(ds)
}

// forgetLocked drops everything tracked of ds; r.mu is held.
func (r *relockState) forgetLocked(ds string) {
	delete(r.since, ds)
	delete(r.ran, ds)
	delete(r.failed, ds)
	delete(r.waited, ds)
}

// firstFailure records a failed unload of ds, or one whose end was not seen, and reports whether it is
// the first since the disk became due: that one is audited, the repeats are only logged. A failure
// after unseen ends alone is a first one still.
func (r *relockState) firstFailure(ds string, unseen bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	failed, told := r.failed[ds]
	r.failed[ds] = failed || !unseen
	return !told || !failed && !unseen
}

// waitJob records that the due disks wait on a running background job. It returns the disks to
// try under Tower's lock all the same, those that have waited RelockJobWait since the wait began
// or since their last try, and the disks whose wait begins now.
func (r *relockState) waitJob(due []string, now time.Time) (try, began []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ds := range due {
		since, ok := r.waited[ds]
		switch {
		case !ok:
			r.waited[ds] = now
			began = append(began, ds)
		case now.Sub(since) >= RelockJobWait:
			r.waited[ds] = now
			try = append(try, ds)
		}
	}
	return try, began
}

// jobEnded forgets every wait on a job: none is running.
func (r *relockState) jobEnded() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.waited)
}

// due updates the tracking from one state read and returns the disks to lock now.
func (r *relockState) due(disks []policy.LoadedDisk, now time.Time) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, d := range disks {
		seen[d.Dataset] = true
		if _, ok := r.since[d.Dataset]; !ok {
			r.since[d.Dataset] = now
		}
		if d.InUse {
			r.ran[d.Dataset] = true
		} else if r.ran[d.Dataset] || now.Sub(r.since[d.Dataset]) >= RelockGrace {
			out = append(out, d.Dataset)
			continue
		}
		delete(r.failed, d.Dataset) // not due: a failure once it is due again is audited,
		delete(r.waited, d.Dataset) // and a wait on a job starts over
	}
	for ds := range r.since { // locked meanwhile, or no longer a VM's disk
		if !seen[ds] {
			r.forgetLocked(ds)
		}
	}
	return out
}

// relockFrom is one sweep over a state read without the action lock (nothing is due on most
// sweeps, and a held lock would turn a click meanwhile into "another action is running"); when a
// disk is due it takes the lock, re-reads a fresh state like every mutation, and unloads the key of
// each due disk the policy still allows, auditing each as the user "sweep". A read that is
// incomplete, a held lock or a disk the policy no longer allows is left for the next sweep. A held
// lock is the action lock, a running background job, which holds Tower's lock until it ends (the
// re-read is skipped, and the first sweep after the job unloads; a disk that has waited
// RelockJobWait on the job is tried all the same, in case its end went unrecorded), or Tower's
// lock refusing an unload (logged here); none is audited, as none is a failure of the relock. A
// failed unload is audited the first time, then only logged while the disk stays due; one whose end
// was not seen is audited as unknown, once too.
func (s *Server) relockFrom(ctx context.Context, st *tower.State) {
	disks, err := policy.LoadedDisks(st)
	if err != nil {
		log.Printf("relock: %v", err)
		return
	}
	now := s.opt.Now()
	due := s.relock.due(disks, now)
	if len(due) == 0 {
		return
	}
	if !s.actMu.TryLock() {
		return
	}
	defer s.actMu.Unlock()
	if s.jobRunning(ctx) {
		try, began := s.relock.waitJob(due, now)
		for _, ds := range began {
			log.Printf("relock %s: waiting for Tower's background job to end", ds)
		}
		if due = try; len(due) == 0 {
			return
		}
	} else {
		s.relock.jobEnded()
	}
	st, err = s.state(ctx)
	if err != nil {
		return
	}
	var locked []string // in this sweep; a filesystem's lock unloads the keys below it too
	for _, ds := range due {
		if slices.ContainsFunc(locked, func(l string) bool { return tower.Within(ds, l) }) {
			s.relock.forget(ds)
			continue
		}
		if err := policy.CanLock(st, ds); err != nil {
			log.Printf("relock %s: %v", ds, err)
			continue
		}
		cctx, cancel := detach(ctx, 60*time.Second)
		err := tower.Lock(cctx, s.opt.Runner, *st.Dataset(ds))
		busy := errors.Is(err, tower.ErrBusy)
		var unseen *runner.Unseen
		switch {
		case err == nil:
			s.relock.forget(ds)
			locked = append(locked, ds)
			s.auditSweep(ctx, "lock", ds, "ok")
		case busy:
			log.Printf("relock %s: %v", ds, err)
		case s.relock.firstFailure(ds, errors.As(err, &unseen)):
			s.auditSweep(ctx, "lock", ds, failedResult(err))
		default:
			log.Printf("relock %s: again %s", ds, failedResult(err))
		}
		cancel()
		if busy { // Tower's lock is held: the other disks wait for the next sweep too
			return
		}
	}
}

// jobRunning reports whether Tower's background job is running. A status that cannot be read
// counts as no job: the re-read and the unload under Tower's lock still decide.
func (s *Server) jobRunning(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	j, err := tower.JobStatus(ctx, s.opt.Runner)
	return err == nil && !j.None && !j.Done
}
