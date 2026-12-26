package web

import (
	"errors"
	"net/http"
	"time"

	"github.com/gllera/towerui/internal/policy"
	"github.com/gllera/towerui/internal/tower"
)

// mutation is one action as its frame (mutate) runs it: where it reports, how the audit line names
// it, and what it decides on.
type mutation struct {
	Back, Action, Target string
	// Pre is an input refusal found before the lock (a typed confirmation, a passphrase): it is
	// audited, and nothing runs.
	Pre error
	// Fail, when set, shows a refusal or failure (Pre, busy, Tower unreachable, the policy, the
	// command) by re-rendering the form with the operator's text kept; Back then takes only a
	// success. st is nil when the refusal came before the fresh read, and a hook that needs the
	// state to render may redirect then, as the frame does without one (the share forms).
	Fail func(st *tower.State, err error)
	// Done, when set, answers a success itself, in the redirect's place: once Tower goes down there
	// is nobody left to answer the page the redirect leads to.
	Done func(st *tower.State)
}

// outcome is what a mutation reports on success: its message, and Job when it launched the job
// (audited "started" and reported on /job).
type outcome struct {
	Msg string
	Job bool
}

// mutate is every action's frame: Pre, the in-process action lock, a fresh state, then body (the
// policy check and the command; it may refine m.Target once the state names it), then the audit
// and the report. The lock is held from before the fresh read until the report is written, past
// the command (or job launch) and its audit line. Tower's lock serialises only the commands, so
// without it two requests could both pass a policy on the same state: two Starts that fit in
// memory only one at a time, or a Start landing between a rollback's check and its launch. While
// another action holds it, the request is refused exactly as tower.ErrBusy. body never gets w:
// only the frame writes the response.
func (s *Server) mutate(w http.ResponseWriter, r *http.Request, m mutation, body func(m *mutation, st *tower.State) (outcome, error)) {
	fail := func(st *tower.State, err error) {
		if m.Fail == nil {
			s.report(w, r, m.Back, m.Action, m.Target, "ok", "", err)
			return
		}
		s.audit(r, m.Action, m.Target, "ok", err)
		m.Fail(st, err)
	}
	if m.Pre != nil {
		fail(nil, m.Pre)
		return
	}
	if !s.actMu.TryLock() {
		fail(nil, tower.ErrBusy)
		return
	}
	defer s.actMu.Unlock()
	st, err := s.state(r.Context())
	if err != nil { // not audited, as nothing was decided or run
		err = errors.New("Tower unreachable: " + err.Error())
		if m.Fail != nil {
			m.Fail(nil, err)
		} else {
			redirect(w, r, m.Back, "", err.Error())
		}
		return
	}
	out, err := body(&m, st)
	switch {
	case err != nil:
		fail(st, err)
	case out.Job:
		// Audited as "started": the launch is all towerui sees, and the job logs the real exit code
		// on Tower.
		s.report(w, r, "/job", m.Action, m.Target, "started", out.Msg, nil)
	case m.Done != nil:
		s.audit(r, m.Action, m.Target, "ok", nil)
		m.Done(st)
	default:
		s.report(w, r, m.Back, m.Action, m.Target, "ok", out.Msg, nil)
	}
}

// run runs argv under Tower's lock with a budget of d.
func (s *Server) run(r *http.Request, d time.Duration, argv []string) error {
	ctx, cancel := detached(r, d)
	defer cancel()
	_, err := tower.Mutate(ctx, s.opt.Runner, argv)
	return err
}

// job launches argv as the background job (30 s budget for the launch).
func (s *Server) job(r *http.Request, argv []string) error {
	ctx, cancel := detached(r, 30*time.Second)
	defer cancel()
	return tower.StartJob(ctx, s.opt.Runner, argv)
}

// newPassphrase is a new passphrase typed twice (passphrases), with zfs's and Samba's floor of 8
// characters.
func newPassphrase(r *http.Request) (string, error) {
	p, err := passphrases(r)
	if err == nil && len(p) < 8 {
		err = &policy.Refusal{Msg: "the passphrase must be 8 characters at least"}
	}
	return p, err
}
