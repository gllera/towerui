package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gllera/towerui/internal/policy"
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// routes registers every signed-in route.
func (s *Server) routes(handle func(string, http.HandlerFunc)) {
	handle("POST /logout", s.logout)
	handle("GET /{$}", s.overview)
	handle("POST /tower/{action}", s.towerPower)
	handle("GET /vm/new", s.vmNewPage)
	handle("POST /vm/new/preview", s.vmNewPreview)
	handle("POST /vm/new", s.vmNewCreate)
	handle("GET /vm/{name}", s.vmPageGone)
	handle("GET /vm/{name}/copy", s.vmCopyPage)
	handle("POST /vm/{name}/copy/preview", s.vmCopyPreview)
	handle("POST /vm/{name}/copy", s.vmCopyCreate)
	handle("GET /vm/{name}/xml", s.vmXMLPage)
	handle("POST /vm/{name}/xml", s.vmXMLPost)
	handle("POST /vm/{name}/delete", s.vmDelete)
	handle("POST /vm/{name}/unlock-start", s.vmUnlockStart)
	handle("POST /vm/{name}/{action}", s.vmAction)
	handle("GET /storage", s.storagePage)
	handle("POST /pool/{pool}/scrub/{action}", s.scrubAction)
	handle("POST /snapshot/create", s.snapshotCreate)
	handle("POST /snapshot/destroy", s.snapshotDestroy)
	handle("POST /snapshot/rollback", s.snapshotRollback)
	handle("POST /dataset/unlock", s.datasetUnlock)
	handle("POST /dataset/lock", s.datasetLock)
	handle("POST /dataset/create", s.datasetCreate)
	handle("POST /dataset/delete", s.datasetDelete)
	handle("POST /backup/restore", s.backupRestore)
	handle("GET /shares", s.sharesPage)
	handle("POST /shares/new", s.shareNew)
	handle("POST /shares/edit", s.shareEdit)
	handle("POST /shares/unshare", s.shareUnshare)
	handle("POST /shares/smbpasswd", s.sambaPassword)
	handle("POST /shares/smbpasswd/remove", s.sambaRemove)
	handle("GET /updates", s.updatesPage)
	handle("POST /updates/install", s.updateInstall)
	handle("POST /updates/back", s.updateBack)
	handle("GET /job", s.jobPage)
	handle("GET /logs", s.logsPage)
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	stick := s.readStick(r.Context())
	st, _ := s.stateFor(r.Context(), tower.SecHost|tower.SecPools|tower.SecDatasets|tower.SecMounts|tower.SecVMs) // the mounts for Delete
	read := <-stick
	d := overviewData{Notice: s.goingText(st)}
	if st != nil {
		down := d.Notice != ""
		_, bad := st.Errors["vms"]
		d.VMs = buildVMRows(st, s.opt.Protected, s.opt.AutoLock, s.progress.stops(st, s.opt.Now()))
		d.NoVMs = len(st.VMs) == 0 && st.HasRead("vms") && !bad
		d.Power = buildPower(st)
		if run := read.Running(); run != nil {
			d.OnTrial = run.OnTrial()
		}
		if next := read.Next(); next != nil && next.OnTrial() {
			d.Power.NextTrial = next.ID
		}
		if down { // every action is refused until Tower is back (PWR-5)
			for i := range d.VMs {
				d.VMs[i].freeze("Tower is on its way down: nothing can be done here until it is back.")
			}
			d.Power = powerView{Restart: "Tower is on its way down", PowerOff: "Tower is on its way down"}
		} else {
			d.Notice = s.bootingText(st)
		}
	}
	p := page{Title: "Overview", State: st, Health: s.health(), Data: d}
	up, ok := upFor(st)
	if d.Notice != "" || ok && up < bootWatch || s.progress.waiting(s.opt.Now()) {
		p.Refresh = refreshEvery
	}
	s.render(w, r, "overview", http.StatusOK, p)
}

// towerPower restarts or powers off Tower once "tower" is typed back, through towerOS's own
// shutdown. Policy keeps it from stopping a VM started by hand, but for one that a restart is to
// start again (the form's ticked boxes, "start"); Tower refuses while its boot stick is being
// written or a live switch applied, and the reboot undoes a switch still unconfirmed. "boot" is the
// proven version to boot once in place of the one on trial (the Updates tab's form).
//
// Its answer is a page of its own, not a redirect: Tower stops a towerui that runs on it before
// its VMs, once the answers under way are out, so the overview would not be there to say it.
func (s *Server) towerPower(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if action != "restart" && action != "poweroff" {
		http.NotFound(w, r)
		return
	}
	m := mutation{Back: "/", Action: action, Target: "tower", Pre: confirmed(r, "tower"), Done: func(st *tower.State) {
		s.render(w, r, "going", http.StatusOK, page{Title: "Overview", Self: "/", Refresh: refreshEvery, Bare: true, Data: s.goingText(st)})
	}}
	var start []string
	var boot string // the version the next boot takes once, in place of the one on trial
	if action == "restart" {
		if boot = r.PostForm.Get("boot"); boot != "" {
			m.Back = "/updates" // where its form is
			if err := tower.ValidUpdateID(boot); err != nil {
				s.refuseInput(w, r, m.Back, action, m.Target, err)
				return
			}
			m.Target += " [boot=" + boot + "]"
		}
		for _, vm := range r.PostForm["start"] {
			if err := tower.ValidVM(vm); err != nil {
				s.refuseInput(w, r, m.Back, action, m.Target, err)
				return
			}
			if !slices.Contains(start, vm) {
				start = append(start, vm)
			}
		}
		if len(start) > 0 {
			m.Target += " [start=" + strings.Join(start, ",") + "]"
		}
	}
	s.mutate(w, r, m, func(_ *mutation, st *tower.State) (outcome, error) {
		plan := tower.PowerPlan{Action: action}
		going := powerDown{Action: action, At: s.opt.Now()}
		if action == "restart" {
			if err := policy.CanRestart(st, start); err != nil {
				return outcome{}, err
			}
			if boot != "" {
				stick, err := tower.ReadStick(r.Context(), s.opt.Runner)
				if err == nil {
					err = policy.CanBootOnce(stick, boot)
				}
				if err != nil {
					return outcome{}, err
				}
				plan.Boot, going.Boot = boot, boot
			}
			plan.Mark, plan.Unmark, going.Starts = bootStarts(st, start)
		} else if err := policy.CanPowerOff(st); err != nil {
			return outcome{}, err
		}
		ctx, cancel := detached(r, plan.Budget())
		defer cancel()
		err := tower.Power(ctx, s.opt.Runner, plan)
		if err == nil {
			s.progress.going(going)
		}
		return outcome{}, err
	})
}

// bootStarts is what the next boot starts when start names the VMs ticked: the ones to mark, the
// ones whose mark from before goes, since only what was ticked is to start, and all that then
// start, those that start with Tower included.
func bootStarts(st *tower.State, start []string) (mark, unmark, all []string) {
	for _, vm := range st.VMs {
		ticked := slices.Contains(start, vm.Name)
		switch {
		case ticked && !vm.Once:
			mark = append(mark, vm.Name)
		case !ticked && vm.Once && !vm.Autostart && tower.ValidVM(vm.Name) == nil && tower.VirshName(vm.Name, vm.UUID) == nil:
			unmark = append(unmark, vm.Name)
		}
		if ticked || vm.Autostart {
			all = append(all, vm.Name)
		}
	}
	return mark, unmark, all
}

func redirect(w http.ResponseWriter, r *http.Request, path, msg, errMsg string) {
	q := url.Values{}
	if msg != "" {
		q.Set("msg", msg)
	}
	if errMsg != "" {
		q.Set("err", errMsg)
	}
	http.Redirect(w, r, pathWith(path, q), http.StatusSeeOther)
}

// confirmed checks the typed confirmation of a destructive action.
func confirmed(r *http.Request, want string) error {
	if r.PostFormValue("confirm") != want {
		return &policy.Refusal{Msg: fmt.Sprintf("type %q to confirm", want)}
	}
	return nil
}

// detached outlives the request: a phone locking mid-action must not cancel a command on Tower.
func detached(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return detach(r.Context(), d)
}

// detach is a context of d that keeps ctx's values but not its end, for a command that must not
// stop halfway when ctx does.
func detach(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

// refuseInput audits and reports a field refused before the action's frame (a name with a space or
// a line break, a dataset outside the pools), as the refusal it is. The audit line carries the
// fields as they came, escaped where they hold a control character (tower.Audit) and each cut at
// refusedMax bytes (capRefused); the page shows the refusal whole.
func (s *Server) refuseInput(w http.ResponseWriter, r *http.Request, back, action, target string, err error) {
	s.audit(r, capRefused(action), capRefused(target), "", &policy.Refusal{Msg: capRefused(err.Error())})
	redirect(w, r, back, "", err.Error())
}

// refusedMax is the most of a refused field an audit line carries: a POST can carry megabytes in one
// field, and journald cuts a line past its LineMax into several records.
const refusedMax = 256

// capRefused is s, or past refusedMax bytes its first refusedMax quoted and the count of the rest.
func capRefused(s string) string {
	if len(s) <= refusedMax {
		return s
	}
	return strconv.Quote(s[:refusedMax]) + fmt.Sprintf(" (+%d bytes)", len(s)-refusedMax)
}

// failedResult is err as an audit line's result. A command whose end was not seen (runner.Unseen) may
// have done all it was asked: it is unknown, not failed.
func failedResult(err error) string {
	var unseen *runner.Unseen
	if errors.As(err, &unseen) {
		return "unknown: " + err.Error()
	}
	return "failed: " + err.Error()
}

// audit writes an action's outcome (success when err is nil, else refused, failed or unknown).
func (s *Server) audit(r *http.Request, action, target, success string, err error) {
	user, _ := userFrom(r.Context())
	result := success
	var ref *policy.Refusal
	switch {
	case errors.As(err, &ref):
		result = "refused: " + ref.Msg
	case err != nil:
		result = failedResult(err)
	}
	ctx, cancel := detached(r, 10*time.Second)
	defer cancel()
	tower.Audit(ctx, s.opt.Runner, user, action, target, result)
}

// report audits an action (as success when err is nil, else refused or failed) and redirects with a message.
func (s *Server) report(w http.ResponseWriter, r *http.Request, back, action, target, success, okMsg string, err error) {
	s.audit(r, action, target, success, err)
	if err != nil {
		q := url.Values{"err": {err.Error()}}
		var failed *tower.StartError
		if errors.As(err, &failed) { // the banner links QEMU's log of the VM
			q.Set("log", failed.VM)
		}
		http.Redirect(w, r, pathWith(back, q), http.StatusSeeOther)
		return
	}
	redirect(w, r, back, okMsg, "")
}

// fresh re-gathers the sections need of Tower's state for a preview. On failure it redirects back
// to `back` with the error and returns false; the caller must then return without writing.
func (s *Server) fresh(w http.ResponseWriter, r *http.Request, back string, need tower.Sections) (*tower.State, bool) {
	st, err := s.stateFor(r.Context(), need)
	if err != nil {
		redirect(w, r, back, "", "Tower unreachable: "+err.Error())
		return nil, false
	}
	return st, true
}

// vmPageGone sends an old link to a VM's page to the overview, where its row's panel holds what
// the page did.
func (s *Server) vmPageGone(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) vmAction(w http.ResponseWriter, r *http.Request) {
	name, action := r.PathValue("name"), r.PathValue("action")
	if err := tower.ValidVM(name); err != nil {
		s.refuseInput(w, r, "/", action, name, err)
		return
	}
	m := mutation{Back: "/", Action: action, Target: name}
	var (
		argv  []string
		check func(*tower.State, string) error
		okMsg string
	)
	switch action {
	case "start":
		check = policy.CanStart
	case "shutdown":
		argv, check = tower.ArgvShutdown(name), policy.CanShutdown // no message: the VM's row says it
	case "forceoff":
		argv, check, okMsg = tower.ArgvDestroy(name), policy.CanForceOff, name+" forced off"
		m.Pre = confirmed(r, name)
	case "autostart":
		on := r.FormValue("on") == "1"
		argv = tower.ArgvAutostart(name, on)
		check = func(st *tower.State, n string) error { return policy.CanAutostart(st, n, on) }
		okMsg = "autostart " + cond(on, "on", "off") + " for " + name
	default:
		http.NotFound(w, r)
		return
	}
	s.mutate(w, r, m, func(_ *mutation, st *tower.State) (outcome, error) {
		if err := check(st, name); err != nil {
			return outcome{}, err
		}
		if action == "start" {
			return s.start(r, name)
		}
		if err := s.run(r, 60*time.Second, argv); err != nil {
			return outcome{}, err
		}
		switch action {
		case "shutdown":
			s.progress.asked(name, s.opt.Now())
		case "forceoff":
			s.progress.cut(name, s.opt.Now())
		}
		return outcome{Msg: okMsg}, nil
	})
}

// start starts a VM that policy accepts; zvols are its volumes unlocked just now (tower.Start).
func (s *Server) start(r *http.Request, name string, zvols ...string) (outcome, error) {
	ctx, cancel := detached(r, 90*time.Second)
	defer cancel()
	if err := tower.Start(ctx, s.opt.Runner, name, zvols...); err != nil {
		return outcome{}, err
	}
	s.progress.started(name)
	return outcome{Msg: name + " started"}, nil
}

// vmUnlockStart unlocks a VM's one locked disk and starts it: two actions with one passphrase, each
// with its own audit line, both decided before the first runs. When the start then fails the disk
// stays unlocked, which the message says; the relock sweep locks it again. A filesystem of the disk's
// that did not mount stops the start only when the VM has something on it, or when it is not known
// which one it was.
func (s *Server) vmUnlockStart(w http.ResponseWriter, r *http.Request) {
	name, ds := r.PathValue("name"), r.PostFormValue("dataset")
	m := mutation{Back: "/", Action: "unlock-start", Target: name}
	err := tower.ValidVM(name)
	if err == nil {
		err = tower.ValidDataset(ds)
	}
	if err != nil {
		s.refuseInput(w, r, m.Back, m.Action, name, err)
		return
	}
	passphrase := r.PostFormValue("passphrase")
	if passphrase == "" {
		m.Pre = &policy.Refusal{Msg: "enter the passphrase"}
	}
	s.mutate(w, r, m, func(m *mutation, st *tower.State) (outcome, error) {
		if err := policy.CanUnlockStart(st, ds, name); err != nil {
			return outcome{}, err
		}
		m.Action, m.Target = "unlock", ds
		ctx, cancel := detached(r, 60*time.Second)
		defer cancel()
		err := tower.Unlock(ctx, s.opt.Runner, *st.Dataset(ds), passphrase)
		var part *tower.NotMounted
		if err != nil && !errors.As(err, &part) {
			return outcome{}, err
		}
		s.relock.unlocked(ds, s.opt.Now())
		vm := st.VM(name)
		if part != nil && (len(part.Datasets) == 0 || slices.ContainsFunc(part.Datasets, func(d string) bool { return st.OpensOn(vm, d) })) {
			return outcome{}, fmt.Errorf("%w; %s was not started", part, name)
		}
		s.audit(r, m.Action, m.Target, "ok", err)
		m.Action, m.Target = "start", name
		out, err := s.start(r, name, st.ZvolsUnder(vm, ds)...)
		switch {
		case err != nil && part != nil:
			return out, fmt.Errorf("%w; %w", part, err)
		case err != nil:
			return out, fmt.Errorf("unlocked %s, but %w", ds, err)
		case part != nil:
			out.Msg += "; " + part.Error()
		}
		return out, nil
	})
}

func (s *Server) storagePage(w http.ResponseWriter, r *http.Request) {
	st, _ := s.state(r.Context())
	p := page{Title: "Storage", State: st}
	if st != nil {
		p.Data = buildStorage(st, s.opt.AutoLock)
	}
	s.render(w, r, "storage", http.StatusOK, p)
}

// backTo is where an action that the overview and Storage both offer reports: the page its form was
// on. Only the overview says so ("back"); anything else is Storage.
func backTo(r *http.Request) string {
	if r.PostFormValue("back") == "/" {
		return "/"
	}
	return "/storage"
}

func (s *Server) scrubAction(w http.ResponseWriter, r *http.Request) {
	pool, action, back := r.PathValue("pool"), r.PathValue("action"), backTo(r)
	if err := tower.ValidPool(pool); err != nil {
		s.refuseInput(w, r, back, "scrub-"+action, pool, err)
		return
	}
	argv, err := tower.ArgvScrub(pool, action)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.mutate(w, r, mutation{Back: back, Action: "scrub-" + action, Target: pool}, func(_ *mutation, st *tower.State) (outcome, error) {
		if err := policy.CanScrub(st, pool); err != nil {
			return outcome{}, err
		}
		return outcome{Msg: "scrub " + action + ": " + pool}, s.run(r, 60*time.Second, argv)
	})
}

// snapForm reads and validates dataset and snap from a POST.
func snapForm(r *http.Request) (ds, snap string, err error) {
	ds, snap = r.PostFormValue("dataset"), r.PostFormValue("snap")
	if err = tower.ValidDataset(ds); err == nil {
		err = tower.ValidSnapshot(snap)
	}
	return
}

func (s *Server) snapshotCreate(w http.ResponseWriter, r *http.Request) {
	const back = "/storage"
	ds := r.PostFormValue("dataset")
	if err := tower.ValidDataset(ds); err != nil {
		s.refuseInput(w, r, back, "snapshot", ds, err)
		return
	}
	recursive := r.PostFormValue("recursive") == "on"
	s.mutate(w, r, mutation{Back: back, Action: "snapshot", Target: ds}, func(m *mutation, st *tower.State) (outcome, error) {
		if err := policy.CanSnapshotCreate(st, ds, recursive); err != nil {
			return outcome{}, err
		}
		taken := st.SnapshotsBeside(ds)
		if recursive { // the name must be free on every dataset below too, or zfs makes none
			for _, d := range st.Datasets {
				if tower.Within(d.Name, ds) {
					taken = append(taken, d.Snapshots...)
				}
			}
		}
		snap := tower.UISnapshotName(s.opt.Now(), taken)
		m.Target = ds + "@" + snap
		return outcome{Msg: "created " + m.Target}, s.run(r, 60*time.Second, tower.ArgvSnapshot(ds, snap, recursive))
	})
}

func (s *Server) snapshotDestroy(w http.ResponseWriter, r *http.Request) {
	const back = "/storage"
	ds, snap, err := snapForm(r)
	target := ds + "@" + snap
	if err != nil {
		s.refuseInput(w, r, back, "destroy-snapshot", target, err)
		return
	}
	s.mutate(w, r, mutation{Back: back, Action: "destroy-snapshot", Target: target, Pre: confirmed(r, snap)}, func(_ *mutation, st *tower.State) (outcome, error) {
		ctx, cancel := detached(r, 10*time.Second)
		defer cancel()
		clones, refs, err := tower.SnapInfo(ctx, s.opt.Runner, ds, snap)
		if err == nil {
			err = policy.CanSnapshotDestroy(st, ds, snap, clones, refs)
		}
		if err != nil {
			return outcome{}, err
		}
		return outcome{Msg: "destroyed " + target}, s.run(r, 60*time.Second, tower.ArgvDestroySnapshot(ds, snap))
	})
}

func (s *Server) snapshotRollback(w http.ResponseWriter, r *http.Request) {
	const back = "/storage"
	ds, snap, err := snapForm(r)
	target := ds + "@" + snap
	if err != nil {
		s.refuseInput(w, r, back, "rollback", target, err)
		return
	}
	s.mutate(w, r, mutation{Back: back, Action: "rollback", Target: target}, func(_ *mutation, st *tower.State) (outcome, error) {
		vm, err := policy.CanRollback(st, ds, snap)
		if err == nil {
			err = confirmed(r, vm) // the VM's name is typed back, and only the state gives it
		}
		if err == nil {
			err = s.job(r, tower.ArgvRollback(vm, ds, snap))
		}
		return outcome{Msg: "rollback of " + target + " started", Job: true}, err
	})
}

// datasetUnlock unlocks an encrypted dataset (tower.Unlock: its key loaded, and a filesystem mounted
// with the filesystems below it). The passphrase is read from the form and handed to zfs on stdin
// only: it is not validated beyond being non-empty, never logged and never audited.
func (s *Server) datasetUnlock(w http.ResponseWriter, r *http.Request) {
	back := backTo(r)
	ds := r.PostFormValue("dataset")
	if err := tower.ValidDataset(ds); err != nil {
		s.refuseInput(w, r, back, "unlock", ds, err)
		return
	}
	passphrase := r.PostFormValue("passphrase")
	m := mutation{Back: back, Action: "unlock", Target: ds}
	if passphrase == "" {
		m.Pre = &policy.Refusal{Msg: "enter the passphrase"}
	}
	s.mutate(w, r, m, func(_ *mutation, st *tower.State) (outcome, error) {
		if err := policy.CanUnlock(st, ds); err != nil {
			return outcome{}, err
		}
		ctx, cancel := detached(r, 60*time.Second)
		defer cancel()
		err := tower.Unlock(ctx, s.opt.Runner, *st.Dataset(ds), passphrase)
		var part *tower.NotMounted
		if err == nil || errors.As(err, &part) { // the key is loaded either way
			s.relock.unlocked(ds, s.opt.Now())
		}
		return outcome{Msg: "unlocked " + ds}, err
	})
}

// datasetLock locks an encrypted dataset (tower.Lock: its key unloaded, and for a filesystem every
// filesystem mounted at or below it unmounted first, the keys of the encryption roots below it
// unloaded too); the relock sweep does the same on its own once the VM has stopped.
func (s *Server) datasetLock(w http.ResponseWriter, r *http.Request) {
	const back = "/storage"
	ds := r.PostFormValue("dataset")
	if err := tower.ValidDataset(ds); err != nil {
		s.refuseInput(w, r, back, "lock", ds, err)
		return
	}
	s.mutate(w, r, mutation{Back: back, Action: "lock", Target: ds}, func(_ *mutation, st *tower.State) (outcome, error) {
		if err := policy.CanLock(st, ds); err != nil {
			return outcome{}, err
		}
		ctx, cancel := detached(r, 60*time.Second)
		defer cancel()
		err := tower.Lock(ctx, s.opt.Runner, *st.Dataset(ds))
		if err == nil {
			s.relock.forget(ds)
		}
		return outcome{Msg: "locked " + ds}, err
	})
}

// datasetCreate makes a filesystem under a chosen parent, encrypted when a passphrase is typed
// (twice, and 8 characters at least, which is zfs's own floor).
func (s *Server) datasetCreate(w http.ResponseWriter, r *http.Request) {
	const back = "/storage"
	parent, name := r.PostFormValue("parent"), r.PostFormValue("name")
	props := tower.DatasetProps{Compression: r.PostFormValue("compression"), RecordSize: r.PostFormValue("recordsize")}
	err := tower.ValidDataset(parent)
	if err == nil {
		err = tower.ValidNewDatasetPart(name)
	}
	if err == nil {
		err = props.Valid()
	}
	if err != nil {
		s.refuseInput(w, r, back, "dataset-create", parent+"/"+name, err)
		return
	}
	m := mutation{Back: back, Action: "dataset-create", Target: parent + "/" + name, Fail: func(st *tower.State, err error) {
		s.datasetFailed(w, r, st, err, datasetRetry{Parent: parent, Name: name, Props: props, Encrypted: r.PostFormValue("passphrase") != ""})
	}}
	s.mutate(w, r, m, func(m *mutation, st *tower.State) (outcome, error) {
		// Checked here and not as Pre: with the state read, the form is shown again as it was filled in.
		var pass string
		if r.PostFormValue("passphrase") != "" || r.PostFormValue("passphrase2") != "" {
			var err error
			if pass, err = newPassphrase(r); err != nil {
				return outcome{}, err
			}
		}
		ds, err := policy.CanDatasetCreate(st, parent, name)
		if err != nil {
			return outcome{}, err
		}
		m.Target = ds
		ctx, cancel := detached(r, 60*time.Second)
		defer cancel()
		return outcome{Msg: "created " + ds}, tower.CreateDataset(ctx, s.opt.Runner, ds, pass, props)
	})
}

// datasetFailed is the Fail of New dataset (mutation.Fail): Storage with the error and, at its top,
// the form as posted. Its passphrase is not kept, and the form asks for it again. Refused before the
// read (another action running, Tower unreachable) it goes back to the tab with the error alone, as
// shareFailed does.
func (s *Server) datasetFailed(w http.ResponseWriter, r *http.Request, st *tower.State, err error, rt datasetRetry) {
	if st == nil {
		redirect(w, r, "/storage", "", err.Error())
		return
	}
	d := buildStorage(st, s.opt.AutoLock)
	rt.Gone = !slices.Contains(d.Parents, rt.Parent)
	d.Retry = &rt
	s.render(w, r, "storage", http.StatusOK, page{Title: "Storage", Self: "/storage", Err: err.Error(), State: st, Data: d})
}

// backupRestore restores a VM disk from its nightly copy (policy.CanRestoreDisk picks the newest
// bk- snapshot) as nvme/vms/<name>/disk0, as the job: the copy may be hundreds of GB on the hdd
// pool. The VM is made afterwards in New VM, on that disk.
func (s *Server) backupRestore(w http.ResponseWriter, r *http.Request) {
	const back = "/storage"
	replica, name := r.PostFormValue("replica"), strings.TrimSpace(r.PostFormValue("name"))
	err := tower.ValidDataset(replica)
	if err == nil {
		err = tower.ValidNewVM(name)
	}
	if err != nil {
		s.refuseInput(w, r, back, "disk-restore", name, err)
		return
	}
	s.mutate(w, r, mutation{Back: back, Action: "disk-restore", Target: name}, func(_ *mutation, st *tower.State) (outcome, error) {
		snap, err := policy.CanRestoreDisk(st, replica, name)
		if err == nil {
			err = s.job(r, tower.ArgvRestoreDisk(replica, snap.Name, name))
		}
		return outcome{Msg: "restore of " + snap.Full() + " to " + tower.VMZvol(name) + " started", Job: true}, err
	})
}

// datasetDelete destroys a dataset and its own snapshots once its full name is typed back. The
// policy rule keeps pools, the replica, the VMs' datasets and parents out; zfs is asked about
// clones and holds, which the state does not carry.
func (s *Server) datasetDelete(w http.ResponseWriter, r *http.Request) {
	const back = "/storage"
	ds := r.PostFormValue("dataset")
	if err := tower.ValidDataset(ds); err != nil {
		s.refuseInput(w, r, back, "dataset-delete", ds, err)
		return
	}
	keep := r.PostFormValue("keep") == "on"
	s.mutate(w, r, mutation{Back: back, Action: "dataset-delete", Target: ds, Pre: confirmed(r, ds)}, func(_ *mutation, st *tower.State) (outcome, error) {
		var parent *tower.Dataset
		var err error
		if keep {
			parent, err = policy.CanDatasetMerge(st, ds)
		} else {
			err = policy.CanDatasetDelete(st, ds)
		}
		if err != nil {
			return outcome{}, err
		}
		for _, snap := range st.Dataset(ds).Snapshots {
			ctx, cancel := detached(r, 10*time.Second)
			clones, holds, err := tower.SnapInfo(ctx, s.opt.Runner, ds, snap.Name)
			cancel()
			if err != nil {
				return outcome{}, err
			}
			if clones != "" {
				return outcome{}, &policy.Refusal{Msg: fmt.Sprintf("%s has a clone (%s); delete that first", snap.Full(), clones)}
			}
			if holds != 0 { // zfs would destroy the snapshots before it, and then fail
				return outcome{}, &policy.Refusal{Msg: fmt.Sprintf("%s has %d hold(s); release them first", snap.Full(), holds)}
			}
		}
		if keep { // the copy of a big tree outlives a request: it runs as the job, like a rollback
			return outcome{Msg: "deleting " + ds + " with its files kept in " + parent.Name + ": started", Job: true},
				s.job(r, tower.ArgvDatasetMerge(ds, st.Dataset(ds).Mountpoint, parent.Mountpoint))
		}
		return outcome{Msg: "deleted " + ds}, s.run(r, deleteTimeout, tower.ArgvDestroyRecursive(ds))
	})
}

// refreshEvery is how often, in seconds, a page that shows something under way refreshes itself.
const refreshEvery = 3

// jobPage shows the last job; Tower's being down shows in the down banner, which this read keeps
// as a state read does.
func (s *Server) jobPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	p := page{Title: "Job", Bare: true}
	j, err := tower.JobStatus(ctx, s.opt.Runner)
	s.reached(!errors.Is(err, runner.ErrTransport))
	if err != nil {
		// One failed read (a blip during tower-update) must not end the refresh: it stops only
		// once job.rc exists or there is no job.
		p.Err = err.Error()
		p.Refresh = refreshEvery
	} else {
		p.Data = j
		if !j.None && !j.Done {
			p.Refresh = refreshEvery
		}
	}
	s.render(w, r, "job", http.StatusOK, p)
}

type logsData struct {
	Options     []logOption
	N           int
	Text, Error string
}

// logOption is an entry of the Logs tab's list; Value is what src takes ("qemu:NAME" for a VM's log).
type logOption struct {
	Value, Label string
	Selected     bool
}

// logOptions are the logs the tab lists, the one of src and vm selected: Tower's own, then QEMU's of
// each VM. A VM that Tower no longer defines, whose log an old link names, is listed while it is read.
func logOptions(src tower.LogSource, vm string, vms []string) []logOption {
	opts := []logOption{
		{Value: string(tower.LogMessages), Label: "System log"},
		{Value: string(tower.LogMessagesAll), Label: "System log, with cron's lines"},
		{Value: string(tower.LogZpoolEvents), Label: "ZFS pool events"},
		{Value: string(tower.LogBoots), Label: "Boots"},
		{Value: string(tower.LogBless), Label: "Checks of a new towerOS"},
		{Value: string(tower.LogStickCheck), Label: "Boot stick checks"},
	}
	if src == tower.LogQemu && tower.ValidVM(vm) == nil && !slices.Contains(vms, vm) {
		vms = append(slices.Clone(vms), vm)
	}
	for _, n := range vms {
		opts = append(opts, logOption{Value: qemuPrefix + n, Label: "QEMU: " + n})
	}
	chosen := string(src)
	if src == tower.LogQemu {
		chosen = qemuPrefix + vm
	}
	for i := range opts {
		opts[i].Selected = opts[i].Value == chosen
	}
	return opts
}

const qemuPrefix = string(tower.LogQemu) + ":"

// logsPage tails the chosen log; Tower's being down shows in the down banner, which this read keeps
// as a state read does. A source or VM refused before anything runs leaves the banner as it was.
func (s *Server) logsPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	src, vm := tower.LogSource(q.Get("src")), q.Get("vm")
	if src == "" {
		src = tower.LogMessages
	}
	if n, ok := strings.CutPrefix(string(src), qemuPrefix); ok {
		src, vm = tower.LogQemu, n
	}
	n, _ := strconv.Atoi(q.Get("n"))
	d := logsData{N: tower.LogLines(n)}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	names := make(chan []string, 1)
	go func() {
		vms, _ := tower.VMNames(ctx, s.opt.Runner) // unread, the list is without the VMs' logs
		names <- vms
	}()
	text, err := tower.ReadLog(ctx, s.opt.Runner, src, vm, d.N)
	d.Options = logOptions(src, vm, <-names)
	var exited *tower.CmdError // the read ran, and Tower answered with its exit
	switch {
	case errors.Is(err, runner.ErrTransport):
		s.reached(false)
	case err == nil || errors.As(err, &exited):
		s.reached(true)
	}
	if err != nil {
		d.Error = err.Error()
	}
	d.Text = text
	s.render(w, r, "logs", http.StatusOK, page{Title: "Logs", Data: d})
}
