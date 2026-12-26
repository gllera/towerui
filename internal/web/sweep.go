package web

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gllera/towerui/internal/policy"
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// The repair sweep renders both files from the folder shares' records and rewrites the one on
// Tower that differs (edited by hand, a holder deleted, a folder gone, an exports run that broke
// off; not a boot, which both files outlive on nvme/sys, the render taking over their shares of a
// pool that is not mounted yet), for a protocol Tower can serve. The pool holds the record; the
// files are derived. A share the renderer leaves out (flagged) is left out of the file it writes,
// so a file that already lacks it is not rewritten again. A failed write is remembered until a
// write succeeds or the file matches the records.
type repairState struct {
	mu         sync.Mutex
	lastFailed map[string]string    // proto → the render that failed last, or whose write's end was not seen
	told       map[string]bool      // proto → its failure was audited, not only an end not seen
	failedAt   map[string]time.Time // proto → when Tower rejected it
}

func newRepairState() repairState {
	return repairState{lastFailed: map[string]string{}, told: map[string]bool{}, failedAt: map[string]time.Time{}}
}

// RepairRetry is how long a render Tower rejected waits before the sweep writes it again: every
// minute would mean a locked re-read and the same refusal each time. A render the records change is
// written at once.
const RepairRetry = 10 * time.Minute

// due reports whether proto's file on Tower, have, is to be written with the render want: it
// differs, and want is not the render that failed last, or Tower did not reject it (its lock
// refused the write, or the link failed), or rejected it RepairRetry ago or more. A file that
// matches forgets the failure.
func (r *repairState) due(proto, want, have string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if want == have {
		r.forgetLocked(proto)
		return false
	}
	at, rejected := r.failedAt[proto]
	return r.lastFailed[proto] != want || !rejected || now.Sub(at) >= RepairRetry
}

// written forgets proto's failure: its file now holds the render.
func (r *repairState) written(proto string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forgetLocked(proto)
}

// forgetLocked drops proto's failure; r.mu is held.
func (r *repairState) forgetLocked(proto string) {
	delete(r.lastFailed, proto)
	delete(r.told, proto)
	delete(r.failedAt, proto)
}

// firstFailure records that writing want, proto's render, failed at now, or that its end was not
// seen (runner.Unseen), and reports whether it is that render's first: that one is audited, the
// repeats are only logged. After an unseen end Tower's rejection is a first one still, and a write
// that did not run (Tower's lock refused it, say) is a repeat that does not stand for it. Only a render
// Tower rejected (rejected: the share script's own failure, testparm's refusal among them)
// waits RepairRetry. A write Tower never judged (its lock refused it, or the link failed before
// the script answered) says nothing of the render, so it is due again on the next sweep.
func (r *repairState) firstFailure(proto, want string, now time.Time, rejected, unseen bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	first := r.lastFailed[proto] != want || rejected && !r.told[proto]
	if first {
		r.lastFailed[proto], r.told[proto] = want, !unseen
	}
	if rejected {
		r.failedAt[proto] = now
	} else {
		delete(r.failedAt, proto)
	}
	return first
}

// repairFrom is one sweep over a state read without the action lock (nothing is due on most
// sweeps); when a file is due it takes the lock, re-reads, re-renders, and writes it where the
// re-read probed it.
func (s *Server) repairFrom(ctx context.Context, st *tower.State) {
	now := s.opt.Now()
	if len(s.dueRepairs(st, now)) == 0 {
		return
	}
	if !s.actMu.TryLock() {
		return
	}
	defer s.actMu.Unlock()
	st, err := s.state(ctx)
	if err != nil {
		return
	}
	for _, proto := range s.dueRepairs(st, now) {
		want, _ := tower.RenderFolderShares(st, proto, nil)
		cutOff := ""
		if proto == "smb" { // a change that could not write the file cut nobody off
			cutOff = strings.Join(tower.SMBNarrowed(st.Shares.SMBText, want), "/")
		}
		cctx, cancel := detach(ctx, 60*time.Second)
		warn, err := tower.ShareFolder(cctx, s.opt.Runner, proto, "", "", "", st.Shares.Paths.File(proto), "", "", tower.ModeKeep, false, "", cutOff, false, want)
		var rejected *tower.CmdError // the script's own exit; a busy lock or a lost link is none
		var unseen *runner.Unseen
		switch {
		case err == nil:
			s.repair.written(proto)
			s.auditSweep(ctx, "share-repair", proto, "ok"+noted(warn))
		case s.repair.firstFailure(proto, want, now, errors.As(err, &rejected), errors.As(err, &unseen)):
			s.auditSweep(ctx, "share-repair", proto, failedResult(err))
		default:
			log.Printf("share-repair %s: again %s", proto, failedResult(err))
		}
		cancel()
	}
}

// auditSweep is audit for a sweep, its user "sweep", with a context of its own too: the command it
// reports may have used up the one it ran on.
func (s *Server) auditSweep(ctx context.Context, action, target, result string) {
	ctx, cancel := detach(ctx, 10*time.Second)
	defer cancel()
	tower.Audit(ctx, s.opt.Runner, "sweep", action, target, result)
}

// dueRepairs lists the protocols whose file on Tower differs from the render, among those
// policy.CanRepairShares allows: Tower serves them, on a complete read. A render Tower rejected
// waits RepairRetry (repairState.due).
func (s *Server) dueRepairs(st *tower.State, now time.Time) []string {
	var due []string
	for _, proto := range []string{"smb", "nfs"} {
		if policy.CanRepairShares(st, proto) != nil {
			continue
		}
		want, err := tower.RenderFolderShares(st, proto, nil)
		if err != nil {
			continue
		}
		if s.repair.due(proto, want, st.Shares.Text(proto), now) {
			due = append(due, proto)
		}
	}
	return due
}

// Sweep is one round of the sweeps the options enable, relock and share repair, on one state
// read; each takes the action lock on its own only when something is due, and then reads
// everything again. The read is the datasets, and with the repair on the mounts and the shares it
// renders from. Relock needs the VMs too, but only while some encryption root's key is loaded: with none,
// policy.LoadedDisks lists nothing whatever the VMs are, so the VMs are read, into the same
// state, only then; otherwise the tracking is forgotten, as that empty list does, unless the
// datasets failed (a key may still be loaded).
func (s *Server) Sweep(ctx context.Context) {
	if !s.opt.AutoLock && !s.opt.ShareRepair {
		return
	}
	need := tower.SecDatasets
	if s.opt.ShareRepair {
		need |= tower.SecMounts | tower.SecShares
	}
	st, err := s.stateFor(ctx, need)
	if err != nil {
		return
	}
	if s.opt.AutoLock {
		_, bad := st.Errors["datasets"]
		switch {
		case anyLoadedRoot(st):
			if vms, err := s.stateFor(ctx, tower.SecVMs); err == nil {
				st.MergeVMs(vms)
				s.relockFrom(ctx, st)
			}
		case !bad:
			s.relock.due(nil, s.opt.Now())
		}
	}
	if s.opt.ShareRepair {
		s.repairFrom(ctx, st)
	}
}

// anyLoadedRoot is true when some dataset is an encryption root with its key loaded
// (policy.LoadedRoot): the only datasets policy.LoadedDisks may list.
func anyLoadedRoot(st *tower.State) bool { return slices.ContainsFunc(st.Datasets, policy.LoadedRoot) }

// RunSweeps sweeps every `every` until ctx is done.
func (s *Server) RunSweeps(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Sweep(ctx)
		}
	}
}
