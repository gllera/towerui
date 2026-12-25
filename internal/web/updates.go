package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gllera/towerui/internal/policy"
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

const (
	// blessWindow is how long after a boot towerOS's bless takes to keep a version on trial or to go
	// back from it; blessLate is when one still on trial needs a look at its log.
	blessWindow = 10 * time.Minute
	blessLate   = 15 * time.Minute
	// trialEvery is how often, in seconds, Updates refreshes itself while a trial runs.
	trialEvery = 15
)

// updatesData is the Updates tab: what the boot stick holds, the version on trial, and the versions
// staged on the pool.
type updatesData struct {
	Stick         []stickRow // nil when it could not be read, and StickErr says why
	StickErr      string
	Switch        bool // a settings switch is not kept yet: tower-update and tower-config refuse until it is
	Trial         *trialView
	Unlisted      bool        // the staged versions could not be read
	Staged, Older []stagedRow // Older: older than the version that runs
}

// stickRow is a version on the boot stick.
type stickRow struct {
	tower.Generation
	Words string // its state
	Led   string
	Back  bool // policy.CanGoBack: the panel that makes its base the next boot's trial
}

// stagedRow is a version staged on the pool.
type stagedRow struct {
	ID      string
	Runs    bool // it is the base of the version that runs
	OnStick bool
	Install bool // offered: tower-update does not refuse it for what the stick holds
}

// trialView is the version on trial, running or waiting for the next restart, and the way out of it.
type trialView struct {
	ID       string
	Running  bool
	LastTry  bool   // it runs on its last try
	Fallback string // the proven version a restart can boot in its place, "" for none
	Left     string // how long towerOS's checks still take, "" when that is over or unknown
	Late     bool   // they should be over by now
	Refusal  string // why a restart into Fallback cannot run now
	Power    powerView
}

// genWords is a version's state in words.
func genWords(g *tower.Generation) string {
	run := cond(g.Running, "running, ", "")
	switch {
	case g.State == tower.GenBad && g.Running:
		return run + "on trial, its last try"
	case g.State == tower.GenBad:
		return "failed its checks"
	case g.State == tower.GenTrial:
		return run + "on trial"
	}
	return run + "proven"
}

func genLed(g *tower.Generation) string {
	switch {
	case g.State == tower.GenBad && !g.Running:
		return "bad"
	case g.Running:
		return cond(g.OnTrial(), "stopping", "on")
	}
	return "off"
}

// buildStick is the stick's rows. The first row of each base that Tower can go back to offers it:
// a later row of the same base only had older settings, which going back does not bring.
func buildStick(stick tower.Stick) []stickRow {
	rows := make([]stickRow, len(stick.Generations))
	offered := map[string]bool{}
	for i := range stick.Generations {
		g := &stick.Generations[i]
		rows[i] = stickRow{Generation: *g, Words: genWords(g), Led: genLed(g)}
		if !offered[g.Base] && policy.CanGoBack(stick, g.Base) == nil {
			offered[g.Base], rows[i].Back = true, true
		}
	}
	return rows
}

// buildTrial is the version on trial, nil when there is none; st is nil when Tower's state could not
// be read, and the way out is then refused.
func buildTrial(stick tower.Stick, st *tower.State) *trialView {
	t := stick.Trial()
	if t == nil {
		return nil
	}
	v := &trialView{ID: t.ID, Running: t.Running, LastTry: t.State == tower.GenBad}
	if up, ok := upFor(st); ok && t.Running {
		if left := blessWindow - up; left > 0 {
			v.Left = fmtAgo(left)
		}
		v.Late = up >= blessLate
	}
	if p := stick.Proven(); p != nil {
		v.Fallback = p.ID
		switch err := policy.CanBootOnce(stick, p.ID); {
		case err != nil:
			v.Refusal = err.Error()
		case st == nil:
			v.Refusal = "Tower could not be read; try again"
		default:
			v.Power = buildPower(st)
			v.Refusal = v.Power.Restart
		}
	}
	return v
}

// buildStaged splits the staged versions into those from the running one on and the older ones.
func buildStaged(ups []tower.UpdateEntry, stick tower.Stick) (newer, older []stagedRow) {
	base := "" // the staged version Tower runs, as itself or with settings of its own
	if run := stick.Running(); run != nil {
		base = run.Base
	}
	for _, u := range ups {
		if u.Booted && base == "" {
			base = u.ID
		}
	}
	for _, u := range ups {
		row := stagedRow{ID: u.ID, Runs: u.ID == base, OnStick: stick.HasBase(u.ID)}
		row.Install = !row.Runs && !row.OnStick && installable(stick, u.ID)
		if base != "" && tower.CompareVersions(u.ID, base) < 0 {
			older = append(older, row)
		} else {
			newer = append(newer, row)
		}
	}
	return newer, older
}

// installable says whether tower-update takes id for what the stick holds: not while a settings switch
// waits or a trial runs, and in place of a trial that waits only a newer version (R192; it also
// refuses one that has booted before, which tower-config status does not tell).
func installable(stick tower.Stick, id string) bool {
	t := stick.Trial()
	return stick.Switch == "" && (t == nil || !t.Running && tower.CompareVersions(id, t.Base) > 0)
}

// updatesPage lists the boot stick's versions and the staged ones. A stick that cannot be read (a
// towerOS without tower-config, say) leaves the staged list, with a line that says so.
func (s *Server) updatesPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), updatesBudget)
	defer cancel()
	stick := s.readStick(ctx)
	staged := make(chan stagedRead, 1)
	go func() {
		ups, err := tower.ReadUpdates(ctx, s.opt.Runner)
		staged <- stagedRead{ups, err}
	}()
	read := <-stick
	d := updatesData{Stick: buildStick(read.Stick), Switch: read.Switch != ""}
	if read.Trial() != nil { // beside the listing, which can hang on hdd
		st, _ := s.stateFor(ctx, tower.SecHost|tower.SecDatasets|tower.SecVMs)
		d.Trial = buildTrial(read.Stick, st)
	}
	list := <-staged
	down := errors.Is(list.err, runner.ErrTransport)
	s.reached(!down)
	p := page{Title: "Updates"}
	if list.err != nil && !down {
		p.Err = list.err.Error()
	}
	if read.err != nil && !down {
		d.StickErr = read.err.Error()
	}
	d.Unlisted = list.err != nil
	d.Staged, d.Older = buildStaged(list.ups, read.Stick)
	now := s.opt.Now()
	if read.err == nil {
		s.progress.sawTrial(d.Trial != nil && d.Trial.Running && !d.Trial.Late, now)
	}
	// One look at the stick that fails (Tower restarting out of the trial, say) does not end the wait.
	if s.progress.onTrial(now) {
		p.Refresh = trialEvery
	}
	p.Data = d
	s.render(w, r, "updates", http.StatusOK, p)
}

// updatesBudget is what Updates may take for all it reads: refresh.js gives a page 10 s, then says
// that Tower does not answer.
const updatesBudget = 9 * time.Second

// stagedRead is the staged versions, or why they could not be listed.
type stagedRead struct {
	ups []tower.UpdateEntry
	err error
}

// stickRead is the boot stick, or why it could not be read.
type stickRead struct {
	tower.Stick
	err error
}

// readStick reads the boot stick beside a page's other reads. Only what is on trial hangs on it, so
// its failure is no error of the page's.
func (s *Server) readStick(ctx context.Context) <-chan stickRead {
	c := make(chan stickRead, 1)
	go func() {
		stick, err := tower.ReadStick(ctx, s.opt.Runner)
		c <- stickRead{stick, err}
	}()
	return c
}

func (s *Server) updateInstall(w http.ResponseWriter, r *http.Request) {
	const back = "/updates"
	id := r.PostFormValue("id")
	if err := tower.ValidUpdateID(id); err != nil {
		s.refuseInput(w, r, back, "install", id, err)
		return
	}
	s.mutate(w, r, mutation{Back: back, Action: "install", Target: id, Pre: confirmed(r, id)}, func(_ *mutation, st *tower.State) (outcome, error) {
		ctx, cancel := detached(r, 30*time.Second)
		defer cancel()
		ups, err := tower.ListUpdates(ctx, s.opt.Runner, st.Host.TowerOSID)
		if err == nil {
			err = policy.CanInstall(st, ups, id)
		}
		if err == nil {
			err = tower.StartJob(ctx, s.opt.Runner, tower.ArgvInstall(id))
		}
		return outcome{Msg: "tower-update " + id + " started", Job: true}, err
	})
}

// updateBack makes an older version on the boot stick the next boot's trial, as the job.
func (s *Server) updateBack(w http.ResponseWriter, r *http.Request) {
	const back = "/updates"
	id := r.PostFormValue("id")
	if err := tower.ValidUpdateID(id); err != nil {
		s.refuseInput(w, r, back, "go-back", id, err)
		return
	}
	s.mutate(w, r, mutation{Back: back, Action: "go-back", Target: id, Pre: confirmed(r, id)}, func(*mutation, *tower.State) (outcome, error) {
		ctx, cancel := detached(r, 30*time.Second)
		defer cancel()
		stick, err := tower.ReadStick(ctx, s.opt.Runner)
		if err == nil {
			err = policy.CanGoBack(stick, id)
		}
		if err == nil {
			err = tower.StartJob(ctx, s.opt.Runner, tower.ArgvBootBase(id))
		}
		return outcome{Msg: "tower-config boot --base " + id + " started", Job: true}, err
	})
}
