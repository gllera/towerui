package web

import (
	"fmt"
	"html/template"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/gllera/towerui/internal/policy"
	"github.com/gllera/towerui/internal/tower"
)

func fmtDate(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }

func fmtDur(d time.Duration) string {
	days, hours := int(d.Hours())/24, int(d.Hours())%24
	if days > 0 {
		return fmt.Sprintf("%dd %dh", days, hours)
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dh %dm", hours, int(d.Minutes())%60)
}

// scanBadge is a pool's scan as one icon at the end of its row: State colours it ("ok" a finished
// scan with no errors and nothing repaired, "bad" one with either, "idle" a running, paused or
// canceled one, a pool never scrubbed, or a line towerui cannot read), and Lines are its tip, each
// fact once (zpool's own line only when towerui cannot read it); Label says all of it for screen
// readers.
type scanBadge struct {
	State, Icon, Label string
	Lines              []tipLine
}

type tipLine struct {
	Text string
	Bad  bool
}

func scanView(s tower.Scan) scanBadge {
	v := scanBadge{State: "idle", Icon: "scan-idle"}
	add := func(text string, bad bool) { v.Lines = append(v.Lines, tipLine{text, bad}) }
	switch {
	case s.Active:
		v.Icon = "scan-run"
		what := strings.ToUpper(s.Kind[:1]) + s.Kind[1:] + " running"
		if !s.At.IsZero() {
			what += " since " + fmtDate(s.At)
		}
		add(what, false)
		if s.Percent >= 0 {
			add(fmt.Sprintf("%.0f%% done", s.Percent), false)
		}
		if s.ToGo != "" {
			add(s.ToGo+" to go", false)
		}
	case s.Paused:
		v.Icon = "scan-pause"
		if s.At.IsZero() {
			add("Paused", false)
		} else {
			add("Paused since "+fmtDate(s.At), false)
		}
		if s.Percent >= 0 {
			add(fmt.Sprintf("%.0f%% done", s.Percent), false)
		}
	case s.Canceled:
		if s.At.IsZero() {
			add("Last "+s.Kind+" canceled", false)
		} else {
			add("Last "+s.Kind+" canceled "+fmtDate(s.At), false)
		}
	case !s.At.IsZero():
		add("Last "+s.Kind+" "+fmtDate(s.At), false)
		if s.Took > 0 {
			add("took "+fmtDur(s.Took), false)
		}
		wrote := s.Repaired != "" && s.Repaired != "0B" && s.Repaired != "0"
		// A scrub writes only over damage. A resilver writes what a new or returning disk lacks,
		// which is its work and no sign of damage.
		repaired := wrote && s.Kind != "resilver"
		if s.Errors >= 0 {
			add(fmt.Sprintf("%d error%s", s.Errors, cond(s.Errors != 1, "s", "")), s.Errors > 0)
			v.State, v.Icon = "ok", "scan-ok"
		}
		if repaired {
			add("repaired "+s.Repaired, true)
		} else if wrote {
			add("resilvered "+s.Repaired, false)
		}
		if s.Errors > 0 || repaired {
			v.State, v.Icon = "bad", "scan-bad"
		}
	case s.Kind == "none":
		add("Never scrubbed", false)
	default:
		add(s.Text, false)
	}
	labels := make([]string, len(v.Lines))
	for i, l := range v.Lines {
		labels[i] = l.Text
	}
	v.Label = strings.Join(labels, ", ")
	return v
}

// vmRow is a VM on the overview: its row, and the panel its ⋯ opens, with what policy allows now.
type vmRow struct {
	tower.VM
	Locked     []string // encryption roots to unlock before it can start: the row's padlock, the panel's unlock
	Protected  bool     // in [vms] protected: never deleted or redefined here
	Stoppable  bool     // running: the panel offers Shut down beside Force off, which takes any state but shut off
	Switchable bool     // it and the datasets were read (all that switching autostart off asks): the panel offers the toggle
	Editable   bool     // the XML editor would save it (shut off, not protected); otherwise it only shows the XML
	Deletable  bool     // shut off and not protected: the panel offers Delete
	AutoLock   bool     // its disk locks again on its own once it has stopped
	Startable  bool     // policy.CanStart: Start on its row and in its panel
	NoStart    string   // shut off, and why it cannot start now (its lock apart, which Locked says)
	UnlockTo   bool     // policy.CanUnlockStart: its one locked disk is unlocked and it starts in one go
	Frozen     string   // why the panel offers no action: Tower is on its way down, or virsh cannot be given the VM's name
	Asked      string   // how long ago it was asked to shut down from here, "" when it was not
	Stopping   bool     // asked less than stopPatience ago: on its way down, whatever libvirt says
}

// Status is the VM's state in words. libvirt says it is running until its guest has gone off.
func (v vmRow) Status() string {
	if v.Stopping {
		return "shutting down"
	}
	return v.State
}

// Led is the class of its light: running is lit, on its way down a green ring, off a grey one,
// anything else is bad.
func (v vmRow) Led() string {
	switch v.Status() {
	case "running":
		return "on"
	case "shutting down", "in shutdown":
		return "stopping"
	case "shut off":
		return "off"
	}
	return "bad"
}

// buildVMRows builds the overview's rows; stops is how long ago each VM on its way down was asked
// to shut down (progress.stops).
func buildVMRows(st *tower.State, protected []string, autoLock bool, stops map[string]time.Duration) []vmRow {
	rows := make([]vmRow, len(st.VMs))
	for i := range st.VMs {
		n := st.VMs[i].Name
		rows[i] = vmRow{VM: st.VMs[i], Locked: st.LockedDisks(&st.VMs[i]), Protected: policy.IsProtectedVM(n, protected),
			Stoppable: policy.CanShutdown(st, n) == nil, Switchable: policy.CanAutostart(st, n, false) == nil,
			Editable: policy.CanEdit(st, n, protected) == nil, Deletable: policy.CanDelete(st, n, protected) == nil, AutoLock: autoLock}
		rows[i].setStart(st)
		switch ago, ok := stops[n]; {
		case !ok:
		case st.VMs[i].State == "paused", st.VMs[i].State == "crashed", st.VMs[i].State == "pmsuspended":
			// no longer on its way down: that state is what the row must say
		default:
			rows[i].Asked, rows[i].Stopping = fmtAgo(ago), ago < stopPatience
		}
		if err := tower.VirshName(n, st.VMs[i].UUID); err != nil {
			rows[i].freeze(err.Error())
		}
	}
	return rows
}

// setStart fills in what a VM that is shut off can do to run: start, or be unlocked and started in one
// go, or why neither.
func (v *vmRow) setStart(st *tower.State) {
	if v.Active() {
		return
	}
	var err error
	switch len(v.Locked) {
	case 0:
		err = policy.CanStart(st, v.Name)
		v.Startable = err == nil
	case 1:
		err = policy.CanUnlockStart(st, v.Locked[0], v.Name)
		v.UnlockTo = err == nil
	}
	if err != nil {
		v.NoStart = err.Error()
	}
}

// freeze takes back what the row and its panel offer, which then says why.
func (v *vmRow) freeze(why string) {
	v.Frozen, v.Startable, v.UnlockTo, v.Stoppable, v.Switchable, v.Editable, v.Deletable = why, false, false, false, false, false, false
	v.NoStart = ""
}

// overviewData is the overview's VM rows and Tower's power panel.
type overviewData struct {
	VMs     []vmRow
	NoVMs   bool // Tower's VMs were read and there are none (a fresh towerOS), not merely unread
	Power   powerView
	OnTrial bool   // the version that runs is on trial: Updates has the way back
	Notice  string // Tower is on its way down, or a VM that starts with it is not up yet; "" otherwise
}

// powerView is Tower's power panel: why Restart and Power off cannot run now ("" when they can),
// and what each does to the VMs.
type powerView struct {
	Restart, PowerOff string
	Back              []string   // running, and start with Tower: they go down and come back with it
	Running           []string   // everything a power off stops
	NextTrial         string     // the version on trial that a plain restart boots, "" for none
	Boxes             []startBox // Restart's boxes: the VMs that do not start with Tower and may start once after the boot
}

// startBox is a VM that Restart can have started once after the boot. While it runs, the restart
// takes it down, so its box must be ticked.
type startBox struct {
	Name          string
	Running, Once bool // Once: it is marked already, by hand
}

func buildPower(st *tower.State) powerView {
	var v powerView
	var must []string // the VMs Restart takes down that must be ticked for it
	for _, vm := range st.VMs {
		if !vm.Active() {
			continue
		}
		v.Running = append(v.Running, vm.Name)
		if vm.Autostart {
			v.Back = append(v.Back, vm.Name)
		}
		if policy.CanStartOnce(st, vm.Name) == nil {
			must = append(must, vm.Name)
		}
	}
	if err := policy.CanRestart(st, must); err != nil {
		v.Restart = err.Error()
	}
	if err := policy.CanPowerOff(st); err != nil {
		v.PowerOff = err.Error()
	}
	for _, vm := range st.VMs {
		runs := slices.Contains(must, vm.Name)
		// one that is off, only if it can start beside those that run
		if runs || !vm.Active() && policy.CanRestart(st, append(slices.Clone(must), vm.Name)) == nil {
			v.Boxes = append(v.Boxes, startBox{Name: vm.Name, Running: runs, Once: vm.Once})
		}
	}
	return v
}

func cond(c bool, a, b string) string {
	if c {
		return a
	}
	return b
}

var funcs = template.FuncMap{
	"bytes":   tower.HumanBytes,
	"kib":     func(k uint64) string { return tower.HumanBytes(k * 1024) },
	"pathEsc": url.PathEscape,
	"asset":   assetPath,
	"date":    fmtDate,
	"dur":     fmtDur,
	"scan":    scanView,
	"join":    strings.Join,
	"names":   tower.AndList,
	"icon":    icon,
	"tabs":    func() []tab { return tabs },
	// wbrPath lets a long path wrap after any of its slashes rather than inside a name.
	"wbrPath": func(p string) template.HTML {
		return template.HTML(strings.ReplaceAll(template.HTMLEscapeString(p), "/", "/<wbr>"))
	},
	"cond": cond,
	// dict builds a partial's argument from key/value pairs: {{template "x" (dict "A" 1 "B" .)}}.
	"dict": func(kv ...any) (map[string]any, error) {
		if len(kv)%2 != 0 {
			return nil, fmt.Errorf("dict: odd number of arguments")
		}
		m := make(map[string]any, len(kv)/2)
		for i := 0; i < len(kv); i += 2 {
			k, ok := kv[i].(string)
			if !ok {
				return nil, fmt.Errorf("dict: key %v is not a string", kv[i])
			}
			m[k] = kv[i+1]
		}
		return m, nil
	},
}

type snapView struct {
	tower.Snapshot
	Protected, UI bool
	Destroyable   bool // policy.Destroyable: the Destroy button
}

type dsView struct {
	tower.Dataset
	Owner       string     // the one VM whose dataset this is ("" otherwise): enables rollback
	Backup      bool       // under hdd/backups: read-only
	Recursive   bool       // a recursive snapshot of it is allowed
	Unlockable  bool       // its key is not loaded and it is the one to give it to
	Lockable    bool       // its key is loaded and no VM is using it
	Deletable   bool       // nothing stands on it: the Delete panel is offered
	Mergeable   bool       // its files can be kept in the parent when it is deleted
	MergeParent string     // that parent's name
	MergePath   string     // where the files end up: the dataset's name under the parent's mountpoint
	AutoLock    bool       // the relock sweep will lock it once its VM stops
	Relocks     bool       // it holds a VM's disk and the sweep is on: unlocked, it locks again (its Unlock panel)
	UISnaps     []snapView // listed first in the snapshots panel
	OtherSnaps  []snapView // listed after them under "Made elsewhere"
	Restore     string     // a nightly copy of a VM disk: its newest bk- snapshot, which Restore receives
	RestoreName string     // the name Restore offers for the new VM ("" when none would do)
}

// restoreName is the name Restore offers for the VM whose nightly copy replica is
// (hdd/backups/vms/<vm>/disk0): <vm> with a dash for each space, if New VM takes it.
func restoreName(replica string) string {
	name := strings.ReplaceAll(path.Base(path.Dir(replica)), " ", "-")
	if tower.ValidNewVM(name) != nil {
		return ""
	}
	return name
}

// Snaps is the number of snapshots the dataset's panel lists.
func (d dsView) Snaps() int { return len(d.UISnaps) + len(d.OtherSnaps) }

// Main reports whether the dataset is listed open on Storage: a VM's dataset, a locked one or
// one with ui- snapshots.
func (d dsView) Main() bool {
	return !d.Backup && (d.Owner != "" || d.Locked() || len(d.UISnaps) > 0)
}

func buildDatasets(st *tower.State, autoLock bool) []dsView {
	var out []dsView
	for _, d := range st.Datasets {
		v := dsView{
			Dataset:    d,
			Backup:     policy.UnderBackups(d.Name),
			Owner:      policy.RollbackOwner(st, d.Name),
			Recursive:  policy.CanSnapshotCreate(st, d.Name, true) == nil,
			Unlockable: policy.CanUnlock(st, d.Name) == nil,
			Lockable:   policy.CanLock(st, d.Name) == nil,
			Deletable:  policy.CanDatasetDelete(st, d.Name) == nil,
			Relocks:    autoLock && policy.HoldsVMDisk(st, d.Name),
		}
		v.AutoLock = v.Relocks && policy.LoadedRoot(d)
		if s, ok := tower.NewestBackup(d); ok && v.Backup && d.Volume {
			v.Restore, v.RestoreName = s.Name, restoreName(d.Name)
		}
		if v.Deletable {
			if p, err := policy.CanDatasetMerge(st, d.Name); err == nil {
				v.Mergeable, v.MergeParent, v.MergePath = true, p.Name, policy.MergePath(p, d.Name)
			}
		}
		for _, s := range d.Snapshots {
			sv := snapView{Snapshot: s, Protected: policy.IsProtected(d.Name, s.Name), UI: tower.IsUISnapshot(s.Name), Destroyable: policy.Destroyable(d.Name, s.Name)}
			if sv.UI {
				v.UISnaps = append(v.UISnaps, sv)
			} else {
				v.OtherSnaps = append(v.OtherSnaps, sv)
			}
		}
		out = append(out, v)
	}
	return out
}

// storageData splits the datasets into the open list and the two folds of the Storage page.
type storageData struct {
	Main, Other, Backups []dsView
	Parents              []string // where a new dataset may be made
	// the compressions and record sizes a new dataset may set instead of inheriting them
	Compressions, RecordSizes []string
	Retry                     *datasetRetry // a New dataset form shown again at the top, with its error
}

// NewForm is the New dataset panel's fields.
func (d storageData) NewForm() datasetRetry { return datasetRetry{} }

// datasetRetry is a New dataset form refused or failed, as it was posted but for its passphrase.
type datasetRetry struct {
	Parent, Name string
	Props        tower.DatasetProps
	Encrypted    bool // a passphrase was typed, and is to be typed again
	Gone         bool // Parent is not one a dataset may be made under: it stays chosen, so that no other is by mistake
}

func buildStorage(st *tower.State, autoLock bool) storageData {
	d := storageData{Parents: policy.DatasetParents(st), Compressions: tower.DatasetCompressions, RecordSizes: tower.DatasetRecordSizes}
	for _, v := range buildDatasets(st, autoLock) {
		switch {
		case v.Backup:
			d.Backups = append(d.Backups, v)
		case v.Main():
			d.Main = append(d.Main, v)
		default:
			d.Other = append(d.Other, v)
		}
	}
	return d
}
