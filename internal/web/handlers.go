package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
	handle("GET /job", s.jobPage)
	handle("GET /logs", s.logsPage)
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	st, _ := s.stateFor(r.Context(), tower.SecHost|tower.SecPools|tower.SecDatasets|tower.SecVMs)
	p := page{Title: "Overview", State: st, Health: s.health()}
	if st != nil {
		_, bad := st.Errors["vms"]
		p.Data = overviewData{VMs: buildVMRows(st, s.opt.Protected, s.opt.AutoLock), Power: buildPower(st),
			NoVMs: len(st.VMs) == 0 && st.HasRead("vms") && !bad}
	}
	s.render(w, r, "overview", http.StatusOK, p)
}

// towerPower restarts or powers off Tower once "tower" is typed back, through towerOS's own
// shutdown. Policy keeps it from stopping a VM started by hand; Tower refuses while its boot stick
// is being written or a live switch applied, and the reboot undoes a switch still unconfirmed.
func (s *Server) towerPower(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	var okMsg string
	switch action {
	case "restart":
		okMsg = "Tower is restarting: its VMs shut down first (up to 3 minutes), then it boots"
	case "poweroff":
		okMsg = "Tower is powering off: its VMs shut down first (up to 3 minutes). It stays off until its power button is pressed"
	default:
		http.NotFound(w, r)
		return
	}
	s.mutate(w, r, mutation{Back: "/", Action: action, Target: "tower", Pre: confirmed(r, "tower")}, func(_ *mutation, st *tower.State) (outcome, error) {
		if err := policy.CanPower(st); err != nil {
			return outcome{}, err
		}
		ctx, cancel := detached(r, 60*time.Second)
		defer cancel()
		return outcome{Msg: okMsg}, tower.Power(ctx, s.opt.Runner, action)
	})
}

func redirect(w http.ResponseWriter, r *http.Request, path, msg, errMsg string) {
	q := url.Values{}
	if msg != "" {
		q.Set("msg", msg)
	}
	if errMsg != "" {
		q.Set("err", errMsg)
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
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

// done audits an action's outcome (ok, refused or failed) and redirects with a message.
func (s *Server) done(w http.ResponseWriter, r *http.Request, back, action, target, okMsg string, err error) {
	s.report(w, r, back, action, target, "ok", okMsg, err)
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

// started reports a job launch, audited as "started" rather than "ok": the launch is all towerui
// sees, and the job script logs the real exit code on Tower when the job ends.
func (s *Server) started(w http.ResponseWriter, r *http.Request, action, target, okMsg string) {
	s.report(w, r, "/job", action, target, "started", okMsg, nil)
}

// audit writes an action's outcome (success when err is nil, else refused or failed).
func (s *Server) audit(r *http.Request, action, target, success string, err error) {
	user, _ := userFrom(r.Context())
	result := success
	var ref *policy.Refusal
	switch {
	case errors.As(err, &ref):
		result = "refused: " + ref.Msg
	case err != nil:
		result = "failed: " + err.Error()
	}
	ctx, cancel := detached(r, 10*time.Second)
	defer cancel()
	tower.Audit(ctx, s.opt.Runner, user, action, target, result)
}

// report audits an action (as success when err is nil, else refused or failed) and redirects with a message.
func (s *Server) report(w http.ResponseWriter, r *http.Request, back, action, target, success, okMsg string, err error) {
	s.audit(r, action, target, success, err)
	if err != nil {
		redirect(w, r, back, "", err.Error())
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
		argv, check, okMsg = tower.ArgvStart(name), policy.CanStart, name+" started"
	case "shutdown":
		argv, check, okMsg = tower.ArgvShutdown(name), policy.CanShutdown, "ACPI shutdown sent to "+name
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
		return outcome{Msg: okMsg}, s.run(r, 60*time.Second, argv)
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

func (s *Server) scrubAction(w http.ResponseWriter, r *http.Request) {
	pool, action := r.PathValue("pool"), r.PathValue("action")
	const back = "/storage"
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
		snap := tower.UISnapshotName(s.opt.Now(), st.Dataset(ds).Snapshots)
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
	back := "/storage"
	if r.PostFormValue("back") == "/" { // a VM's panel on the overview
		back = "/"
	}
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
		if err == nil {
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
	m := mutation{Back: back, Action: "dataset-create", Target: parent + "/" + name}
	var pass string
	if r.PostFormValue("passphrase") != "" || r.PostFormValue("passphrase2") != "" {
		pass, m.Pre = newPassphrase(r)
	}
	s.mutate(w, r, m, func(m *mutation, st *tower.State) (outcome, error) {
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
// clones, which the state does not carry.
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
			clones, _, err := tower.SnapInfo(ctx, s.opt.Runner, ds, snap.Name)
			cancel()
			if err != nil {
				return outcome{}, err
			}
			if clones != "" {
				return outcome{}, &policy.Refusal{Msg: fmt.Sprintf("%s has a clone (%s); delete that first", snap.Full(), clones)}
			}
		}
		if keep { // the copy of a big tree outlives a request: it runs as the job, like a rollback
			return outcome{Msg: "deleting " + ds + " with its files kept in " + parent.Name + ": started", Job: true},
				s.job(r, tower.ArgvDatasetMerge(ds, st.Dataset(ds).Mountpoint, parent.Mountpoint))
		}
		return outcome{Msg: "deleted " + ds}, s.run(r, deleteTimeout, tower.ArgvDestroyRecursive(ds))
	})
}

// updatesPage lists the staged versions; Tower's being down shows in the down banner, which this
// read keeps as a state read does.
func (s *Server) updatesPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	ups, err := tower.ReadUpdates(ctx, s.opt.Runner)
	down := errors.Is(err, runner.ErrTransport)
	s.reached(!down)
	p := page{Title: "Updates", Data: ups}
	if err != nil && !down {
		p.Err = err.Error()
	}
	s.render(w, r, "updates", http.StatusOK, p)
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

// jobPage shows the last job; Tower's being down shows in the down banner, which this read keeps
// as a state read does.
func (s *Server) jobPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	p := page{Title: "Job"}
	j, err := tower.JobStatus(ctx, s.opt.Runner)
	s.reached(!errors.Is(err, runner.ErrTransport))
	if err != nil {
		// One failed read (a blip during tower-update) must not end the refresh: it stops only
		// once job.rc exists or there is no job.
		p.Err = err.Error()
		p.Refresh = 3
	} else {
		p.Data = j
		if !j.None && !j.Done {
			p.Refresh = 3 // the layout reloads the bare path, so the redirect's banner is not re-shown
		}
	}
	s.render(w, r, "job", http.StatusOK, p)
}

type logsData struct {
	Sources     []tower.LogSource
	Src         tower.LogSource
	VM          string
	N           int
	Text, Error string
}

// logsPage tails the chosen log; Tower's being down shows in the down banner, which this read keeps
// as a state read does. A source or VM refused before anything runs leaves the banner as it was.
func (s *Server) logsPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := logsData{Sources: tower.LogSources, Src: tower.LogSource(q.Get("src")), VM: q.Get("vm")}
	if d.Src == "" {
		d.Src = tower.LogMessages
	}
	n, _ := strconv.Atoi(q.Get("n"))
	d.N = tower.LogLines(n)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	text, err := tower.ReadLog(ctx, s.opt.Runner, d.Src, d.VM, d.N)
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
