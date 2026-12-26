package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gllera/towerui/internal/policy"
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
)

// Part 2: making, copying, redefining and deleting VMs. Every mutation keeps Part 1's shape, in
// mutate's frame: the action lock → fresh state → policy → script under Tower's lock → re-read →
// audit.

const (
	lifecycleTimeout = 120 * time.Second // create, copy, define: a 30 s zvol wait plus a slow define
	deleteTimeout    = 180 * time.Second // the retried zfs destroy
)

// vmRead is what the VM pages read before an action: the VMs and the datasets, all that CanCreate,
// CanCopy and CanEdit look at (the New VM preview bounds its form by the host too). The action
// itself reads everything again, in mutate.
const vmRead = tower.SecVMs | tower.SecDatasets

// isos lists the ISO directory; a failure (no directory, Tower down) is an empty list.
func (s *Server) isos(ctx context.Context) []string {
	isos, _, _ := s.listISOs(ctx)
	return isos
}

// listISOs is isos with the ISOs it leaves out for their names, and what made it empty, if anything.
func (s *Server) listISOs(ctx context.Context) (isos, skipped []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return tower.ListISOs(ctx, s.opt.Runner, s.opt.ISODir)
}

type newVMForm struct {
	Name                      string
	MemoryGiB, VCPUs, DiskGiB int
	ISO                       string // file name in the ISO directory, or ""
	Encrypt                   bool
	Existing                  bool // on the disk already at nvme/vms/<name>/disk0 (Restore's): no new one, no DiskGiB
}

// canMake is the rule New VM's form answers to: CanCreate, or CanCreateOnDisk on an existing disk.
func (f newVMForm) canMake(st *tower.State) error {
	if f.Existing {
		return policy.CanCreateOnDisk(st, f.Name)
	}
	return policy.CanCreate(st, f.Name)
}

// isoPath is the full path on Tower of iso, a file name in the ISO directory; "" for none.
func (s *Server) isoPath(iso string) string {
	if iso == "" {
		return ""
	}
	return s.opt.ISODir + "/" + iso
}

// checkISO refuses an ISO other than one of isos, the files in the ISO directory; "" is none.
func checkISO(iso string, isos []string) error {
	if iso != "" && !slices.Contains(isos, iso) {
		return &policy.Refusal{Msg: "the ISO must be one of the files in the ISO directory"}
	}
	return nil
}

// pathVM is the VM name in the request's path, or a 404 and false for a name no VM can have.
func pathVM(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("name")
	if tower.ValidVM(name) != nil {
		http.NotFound(w, r)
		return "", false
	}
	return name, true
}

func formInt(r *http.Request, key string, lo, hi int, what string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue(key)))
	if err != nil || n < lo || n > hi {
		return 0, &policy.Refusal{Msg: fmt.Sprintf("%s must be a whole number from %d to %d", what, lo, hi)}
	}
	return n, nil
}

// parseNewVMForm reads and bounds the New VM form against the host: memory up to the host's RAM,
// vCPUs up to its CPUs (64 when unknown), disk up to nvme's free space.
func parseNewVMForm(r *http.Request, st *tower.State, isos []string) (newVMForm, error) {
	f := newVMForm{Name: strings.TrimSpace(r.PostFormValue("name")), ISO: r.PostFormValue("iso"), Encrypt: r.PostFormValue("encrypt") == "on",
		Existing: r.PostFormValue("existing") == "on"}
	if err := tower.ValidNewVM(f.Name); err != nil {
		return f, &policy.Refusal{Msg: err.Error()}
	}
	if f.Existing && f.Encrypt {
		return f, &policy.Refusal{Msg: "an existing disk keeps its own encryption: leave Encrypt unticked"}
	}
	maxMem := int(st.Host.MemTotalKiB >> 20)
	if maxMem == 0 {
		maxMem = 1024
	}
	maxCPU := st.Host.NCPU
	if maxCPU == 0 {
		maxCPU = 64
	}
	maxDisk := 1 << 20
	if d := st.Dataset("nvme"); d != nil && d.Avail>>30 > 0 {
		maxDisk = int(d.Avail >> 30)
	}
	var err error
	if f.MemoryGiB, err = formInt(r, "memory", 1, maxMem, "memory (GiB)"); err != nil {
		return f, err
	}
	if f.VCPUs, err = formInt(r, "vcpus", 1, maxCPU, "vCPUs"); err != nil {
		return f, err
	}
	if !f.Existing {
		if f.DiskGiB, err = formInt(r, "disk", 1, maxDisk, "disk (GiB)"); err != nil {
			return f, err
		}
	}
	return f, checkISO(f.ISO, isos)
}

type vmNewData struct {
	Form    newVMForm
	ISOs    []string
	Skipped []string // the ISOs not offered because of their names
	ISODir  string   // where the ISOs are listed from, named when there is none or one is skipped
	XML     string
	Preview bool
	Error   string
}

// vmNewPage is the New VM form, which shows nothing of the state but the ISO directory: that is
// all it reads, and the down banner follows that read.
func (s *Server) vmNewPage(w http.ResponseWriter, r *http.Request) {
	isos, skipped, err := s.listISOs(r.Context())
	s.reached(!errors.Is(err, runner.ErrTransport))
	s.render(w, r, "vmnew", http.StatusOK, page{Title: "New VM", Data: vmNewData{ISOs: isos, Skipped: skipped, ISODir: s.opt.ISODir, Form: newVMForm{MemoryGiB: 4, VCPUs: 2, DiskGiB: 40}}})
}

func (s *Server) vmNewPreview(w http.ResponseWriter, r *http.Request) {
	st, ok := s.fresh(w, r, "/vm/new", vmRead|tower.SecHost)
	if !ok {
		return
	}
	isos, skipped, _ := s.listISOs(r.Context())
	d := vmNewData{ISOs: isos, Skipped: skipped, ISODir: s.opt.ISODir}
	f, err := parseNewVMForm(r, st, isos)
	d.Form = f
	if err == nil {
		err = f.canMake(st)
	}
	if err != nil {
		d.Error = err.Error()
	} else {
		d.XML, d.Preview = tower.BlankXML(tower.BlankSpec{Name: f.Name, MemoryGiB: f.MemoryGiB, VCPUs: f.VCPUs, ISO: s.isoPath(f.ISO)}), true
	}
	s.render(w, r, "vmnew", http.StatusOK, page{Title: "New VM", Self: "/vm/new", Data: d})
}

// checkNewXML: the (possibly edited) XML passes tower.CheckDomainXML and still describes the VM
// being made: its name, its UUID (for a blank VM none, which libvirt assigns, or one no VM has,
// policy.CanKeepUUID; for a copy the preview's, whose TPM state is filed under it), exactly one
// disk and it is the new disk, and the NVRAM file is its own; and policy.CanHostPaths allows the
// paths it opens.
func checkNewXML(st *tower.State, xml, name, diskSource, wantUUID string) error {
	vm, err := tower.CheckDomainXML(xml)
	if err != nil {
		return &policy.Refusal{Msg: err.Error()}
	}
	if wantUUID == "" && vm.UUID != "" {
		if err := policy.CanKeepUUID(st, vm.UUID); err != nil {
			return err
		}
	}
	switch {
	case vm.Name != name:
		return &policy.Refusal{Msg: fmt.Sprintf("the XML names %q, not %q", vm.Name, name)}
	case wantUUID != "" && vm.UUID != wantUUID:
		return &policy.Refusal{Msg: "the XML's <uuid> must be the preview's, " + wantUUID}
	case vm.NVRAM != tower.NVRAMPath(name):
		return &policy.Refusal{Msg: "the XML's <nvram> must be " + tower.NVRAMPath(name)}
	}
	var disks []tower.Disk
	for _, d := range vm.Disks {
		if d.Device == "disk" {
			disks = append(disks, d)
		}
	}
	if len(disks) != 1 || disks[0].Source != diskSource {
		return &policy.Refusal{Msg: "the XML must have exactly one disk, on " + diskSource}
	}
	return policy.CanHostPaths(st, vm)
}

// passphrases reads the pair of passphrase fields of an encrypting form.
func passphrases(r *http.Request) (string, error) {
	p1, p2 := r.PostFormValue("passphrase"), r.PostFormValue("passphrase2")
	switch {
	case p1 == "":
		return "", &policy.Refusal{Msg: "enter the passphrase twice"}
	case p1 != p2:
		return "", &policy.Refusal{Msg: "the passphrases differ"}
	case strings.ContainsAny(p1, "\r\n"):
		return "", &policy.Refusal{Msg: "the passphrase cannot contain a line break"}
	}
	return p1, nil
}

// unparseable is a definition towerui wrote but cannot read back: the one case that undoes it.
type unparseable struct{ err error }

func (e unparseable) Error() string {
	return "the new definition could not be parsed (" + e.err.Error() + ")"
}

// refusedReadBack is a definition towerui wrote whose reading by libvirt (its normalised dumpxml)
// a rule refuses: libvirt defined something other than what the rules passed.
type refusedReadBack struct{ err error }

func (e refusedReadBack) Error() string {
	return "as libvirt reads it, the new definition is refused (" + e.err.Error() + ")"
}

// readBackFault says, for the restore's line in vm-zvol.log, what was wrong with libvirt's reading
// of a definition the editor wrote (verifyDefined's error).
func readBackFault(err error) string {
	var refused refusedReadBack
	var up unparseable
	switch {
	case errors.As(err, &refused):
		return "a refused read-back"
	case errors.As(err, &up):
		return "an unparseable read-back"
	}
	return "a failed read-back"
}

// verifyDefined re-reads a definition towerui just wrote, as libvirt normalised it, and checks it
// again: tower.CheckDomainXML, then accept when given (the editor's policy.CanDefine, against the
// state the save was decided on). A read that fails for any other reason (libvirt or the link) is
// reported as such: the VM may well be fine.
func (s *Server) verifyDefined(ctx context.Context, name string, accept func(tower.VM) error) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	xml, err := tower.DomainXML(ctx, s.opt.Runner, name, false)
	if err != nil {
		return fmt.Errorf("could not be verified (%v)", err)
	}
	vm, err := tower.CheckDomainXML(xml)
	if err != nil {
		return unparseable{err}
	}
	if accept != nil {
		if err := accept(vm); err != nil {
			return refusedReadBack{err}
		}
	}
	return nil
}

// afterNew settles a create or copy after its script: a definition towerui cannot parse is
// removed again by undo; one it cannot read is kept and the operator told to check it.
func (s *Server) afterNew(ctx context.Context, name string, undo func(context.Context) error) error {
	err := s.verifyDefined(ctx, name, nil)
	var up unparseable
	switch {
	case err == nil:
		return nil
	case errors.As(err, &up):
		uerr := undo(ctx)
		var unseen *runner.Unseen
		switch {
		case errors.As(uerr, &unseen):
			return fmt.Errorf("%v; removing %s again: %v", err, name, uerr)
		case uerr != nil:
			return fmt.Errorf("%v; %s could not be removed again (%v): delete it by hand", err, name, uerr)
		}
		return fmt.Errorf("%v; %s was removed again", err, name)
	}
	return fmt.Errorf("%s was defined but %v: check its definition (Edit XML) before using it", name, err)
}

// deleteNew is a copy's undo: Delete, on Tower read again (the copy is in it now), since a copy
// has snapshots and vTPM state of its own. A create has its own undo, tower.UndoCreate.
func (s *Server) deleteNew(st *tower.State, name string) func(context.Context) error {
	return func(ctx context.Context) error {
		if fresh, err := s.state(ctx); err == nil {
			st = fresh
		}
		_, err := tower.DeleteVM(ctx, s.opt.Runner, st, name)
		return err
	}
}

func (s *Server) vmNewCreate(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if err := tower.ValidNewVM(name); err != nil {
		s.refuseInput(w, r, "/vm/new", "vm-create", name, err)
		return
	}
	xml := r.PostFormValue("xml")
	form := newVMForm{Name: name, ISO: r.PostFormValue("iso"), Encrypt: r.PostFormValue("encrypt") == "on", Existing: r.PostFormValue("existing") == "on"}
	form.MemoryGiB, _ = strconv.Atoi(r.PostFormValue("memory"))
	form.VCPUs, _ = strconv.Atoi(r.PostFormValue("vcpus"))
	form.DiskGiB, _ = strconv.Atoi(r.PostFormValue("disk"))
	fail := func(st *tower.State, err error) { // the preview again, with the operator's text kept
		s.render(w, r, "vmnew", http.StatusOK, page{Title: "New VM", Data: vmNewData{Form: form, XML: xml, Preview: true, Error: err.Error()}})
	}
	s.mutate(w, r, mutation{Back: "/", Action: "vm-create", Target: name, Fail: fail}, func(_ *mutation, st *tower.State) (outcome, error) {
		f, err := parseNewVMForm(r, st, s.isos(r.Context()))
		if err != nil {
			return outcome{}, err
		}
		form = f
		if err := f.canMake(st); err != nil {
			return outcome{}, err
		}
		var pass string
		if f.Encrypt {
			if pass, err = passphrases(r); err != nil {
				return outcome{}, err
			}
		}
		if err := checkNewXML(st, xml, f.Name, tower.VMZvolDev(f.Name), ""); err != nil {
			return outcome{}, err
		}
		ctx, cancel := detached(r, lifecycleTimeout)
		defer cancel()
		err = tower.CreateVM(ctx, s.opt.Runner, tower.CreateSpec{Name: f.Name, Existing: f.Existing, Bytes: uint64(f.DiskGiB) << 30, Encrypt: f.Encrypt, ISO: s.isoPath(f.ISO), XML: xml, Passphrase: pass})
		if err == nil {
			err = s.afterNew(ctx, f.Name, func(ctx context.Context) error { return tower.UndoCreate(ctx, s.opt.Runner, f.Name, f.Existing) })
		}
		return outcome{Msg: name + " created"}, err
	})
}

// Copy

type vmCopyData struct {
	Src     string
	Name    string
	ISO     string
	ISOs    []string
	XML     string
	UUID    string
	Preview bool
	Devs    []string // the source's passthrough devices: the copy keeps them
	Error   string
}

// sourceXML reads the source's definition with its secrets (the copy keeps a VNC password).
func (s *Server) sourceXML(ctx context.Context, src string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return tower.DomainXML(ctx, s.opt.Runner, src, true)
}

// hostdevs is the passthrough devices of st's VM src, none when st or src is missing.
func hostdevs(st *tower.State, src string) []string {
	if st == nil {
		return nil
	}
	if vm := st.VM(src); vm != nil {
		return vm.Hostdevs
	}
	return nil
}

// noSuchVM is true when name is no VM of Tower's. When the list could not be read nobody knows: the
// page then opens and says that (policy.CanCopy, policy.CanEdit).
func noSuchVM(st *tower.State, name string) bool {
	_, failed := st.Errors["vms"]
	return st.VM(name) == nil && !failed
}

func (s *Server) vmCopyPage(w http.ResponseWriter, r *http.Request) {
	src, ok := pathVM(w, r)
	if !ok {
		return
	}
	st, _ := s.stateFor(r.Context(), vmRead)
	p := page{Title: "Copy " + src}
	if st != nil {
		if noSuchVM(st, src) {
			http.NotFound(w, r)
			return
		}
		d := vmCopyData{Src: src, ISOs: s.isos(r.Context()), Devs: hostdevs(st, src)}
		if err := policy.CanCopy(st, src, "ui-probe"); err != nil {
			d.Error = err.Error()
		}
		p.Data = d
	}
	s.render(w, r, "vmcopy", http.StatusOK, p)
}

func (s *Server) vmCopyPreview(w http.ResponseWriter, r *http.Request) {
	src, ok := pathVM(w, r)
	if !ok {
		return
	}
	back := "/vm/" + url.PathEscape(src) + "/copy"
	st, ok := s.fresh(w, r, back, vmRead)
	if !ok {
		return
	}
	d := vmCopyData{Src: src, Name: strings.TrimSpace(r.PostFormValue("name")), ISO: r.PostFormValue("iso"), ISOs: s.isos(r.Context()), Devs: hostdevs(st, src)}
	err := policy.CanCopy(st, src, d.Name)
	if err == nil {
		err = checkISO(d.ISO, d.ISOs)
	}
	var xml string
	if err == nil {
		if xml, err = s.sourceXML(r.Context(), src); err == nil {
			d.UUID = tower.NewUUID()
			d.XML, _, err = tower.CopyXML(tower.CopySpec{Name: d.Name, UUID: d.UUID, ISO: s.isoPath(d.ISO), SourceXML: xml})
		}
	}
	if err != nil {
		d.Error = err.Error()
	} else {
		d.Preview = true
	}
	s.render(w, r, "vmcopy", http.StatusOK, page{Title: "Copy " + src, Self: back, Data: d})
}

func (s *Server) vmCopyCreate(w http.ResponseWriter, r *http.Request) {
	src, ok := pathVM(w, r)
	if !ok {
		return
	}
	back := "/vm/" + url.PathEscape(src) + "/copy"
	name := strings.TrimSpace(r.PostFormValue("name"))
	if err := tower.ValidNewVM(name); err != nil {
		s.refuseInput(w, r, back, "vm-copy", name, err)
		return
	}
	uuid, iso, xml := r.PostFormValue("uuid"), r.PostFormValue("iso"), r.PostFormValue("xml")
	fail := func(st *tower.State, err error) { // the preview again, with the operator's text kept
		d := vmCopyData{Src: src, Name: name, ISO: iso, UUID: uuid, XML: xml, Preview: true, Devs: hostdevs(st, src), Error: err.Error()}
		s.render(w, r, "vmcopy", http.StatusOK, page{Title: "Copy " + src, Data: d})
	}
	s.mutate(w, r, mutation{Back: "/", Action: "vm-copy", Target: name, Fail: fail}, func(_ *mutation, st *tower.State) (outcome, error) {
		if err := policy.CanCopy(st, src, name); err != nil {
			return outcome{}, err
		}
		if !tower.UUIDRe.MatchString(uuid) {
			return outcome{}, &policy.Refusal{Msg: "the copy's UUID is malformed; start the copy again"}
		}
		if err := checkISO(iso, s.isos(r.Context())); err != nil {
			return outcome{}, err
		}
		srcXML, err := s.sourceXML(r.Context(), src)
		if err != nil {
			return outcome{}, err
		}
		// the fresh source decides the disk and the TPM state; the posted XML must agree
		_, diskSource, err := tower.CopyXML(tower.CopySpec{Name: name, UUID: uuid, ISO: s.isoPath(iso), SourceXML: srcXML})
		if err != nil {
			return outcome{}, err
		}
		if err := checkNewXML(st, xml, name, diskSource, uuid); err != nil {
			return outcome{}, err
		}
		_, ds, file, _ := policy.SourceDisk(st, src)
		a := tower.CopyArgs{Src: src, Name: name, SrcDataset: ds, FileDisk: file, SrcUUID: tower.DomainUUID(srcXML), UUID: uuid, XML: xml,
			Snap: tower.UISnapshotName(s.opt.Now(), st.SnapshotsBeside(ds))}
		ctx, cancel := detached(r, lifecycleTimeout)
		defer cancel()
		err = tower.CopyVM(ctx, s.opt.Runner, a)
		if err == nil {
			err = s.afterNew(ctx, name, s.deleteNew(st, name))
		}
		return outcome{Msg: name + " copied from " + src}, err
	})
}

// XML editor

type vmXMLData struct {
	Name     string
	XML      string
	Error    string
	ReadOnly bool // policy would refuse a save on state alone (running or protected): no Save button
}

func (s *Server) vmXMLPage(w http.ResponseWriter, r *http.Request) {
	name, ok := pathVM(w, r)
	if !ok {
		return
	}
	st, _ := s.stateFor(r.Context(), vmRead)
	p := page{Title: name + " XML"}
	if st != nil {
		if noSuchVM(st, name) {
			http.NotFound(w, r)
			return
		}
		d := vmXMLData{Name: name}
		uuid := "" // not known when the VMs could not be read
		if vm := st.VM(name); vm != nil {
			uuid = vm.UUID
		}
		err := tower.VirshName(name, uuid) // or the text could be another VM's
		if err == nil {
			d.XML, err = s.sourceXML(r.Context(), name)
		}
		if err != nil {
			d.Error = err.Error()
		}
		if err := policy.CanEdit(st, name, s.opt.Protected); err != nil {
			d.ReadOnly, d.Error = true, err.Error()
		}
		p.Data = d
	}
	s.render(w, r, "vmxml", http.StatusOK, p)
}

func (s *Server) vmXMLPost(w http.ResponseWriter, r *http.Request) {
	name, ok := pathVM(w, r)
	if !ok {
		return
	}
	xml := r.PostFormValue("xml")
	fail := func(st *tower.State, err error) { // the editor again, with the operator's text kept
		s.render(w, r, "vmxml", http.StatusOK, page{Title: name + " XML", Data: vmXMLData{Name: name, XML: xml, Error: err.Error()}})
	}
	s.mutate(w, r, mutation{Back: "/", Action: "vm-define", Target: name, Fail: fail}, func(_ *mutation, st *tower.State) (outcome, error) {
		vm, err := tower.CheckDomainXML(xml)
		if err != nil {
			err = &policy.Refusal{Msg: err.Error()}
		} else {
			err = policy.CanDefine(st, name, s.opt.Protected, vm)
		}
		if err != nil {
			return outcome{}, err
		}
		ctx, cancel := detached(r, lifecycleTimeout)
		defer cancel()
		stamp := s.opt.Now().UTC().Format("20060102-150405")
		backup, err := tower.DefineVM(ctx, s.opt.Runner, name, stamp, xml)
		if err == nil {
			accept := func(vm tower.VM) error { return policy.CanDefine(st, name, s.opt.Protected, vm) }
			if verr := s.verifyDefined(ctx, name, accept); verr != nil {
				rerr := tower.RestoreVM(ctx, s.opt.Runner, name, stamp, readBackFault(verr))
				var unseen *runner.Unseen
				switch {
				case errors.As(rerr, &unseen):
					err = fmt.Errorf("%v; restoring the previous definition from %s: %v", verr, backup, rerr)
				case rerr != nil:
					err = fmt.Errorf("%v; the previous definition could NOT be restored (%v): define %s by hand", verr, rerr, backup)
				default:
					err = fmt.Errorf("%v; the previous definition was restored from %s", verr, backup)
				}
			}
		}
		return outcome{Msg: name + " redefined; previous definition kept as " + backup}, err
	})
}

// Delete

// saveDeletedXML keeps a deleted VM's definition on this box: the only copy once its dataset
// (which held create.xml and the editor's backups) is gone.
func saveDeletedXML(stateDir, name, stamp, xml string) (string, error) {
	dir := filepath.Join(stateDir, "deleted")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name+"-"+stamp+".xml")
	if err := os.WriteFile(path, []byte(xml), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// noHolds refuses when a snapshot that goes with ds is held (zfs hold): zfs would not destroy it, and
// would say so only once the VM's definition is gone. The state does not carry the holds.
func (s *Server) noHolds(r *http.Request, st *tower.State, ds string) error {
	for _, d := range st.Datasets {
		if !tower.Within(d.Name, ds) {
			continue
		}
		for _, snap := range d.Snapshots {
			ctx, cancel := detached(r, 10*time.Second)
			clones, holds, err := tower.SnapInfo(ctx, s.opt.Runner, d.Name, snap.Name)
			cancel()
			if err != nil {
				return err
			}
			if holds != 0 && !movesAway(clones, ds) {
				return &policy.Refusal{Msg: fmt.Sprintf("%s has %d hold(s), so zfs cannot destroy it; release them first (zfs release), or wait if a zfs send took them: they go when it ends", snap.Full(), holds)}
			}
		}
	}
	return nil
}

// movesAway is true for a snapshot that a delete of ds does not destroy, since every one of its clones
// (SnapInfo's list) is outside ds: the clone's promote takes it along, its holds too.
func movesAway(clones, ds string) bool {
	return clones != "" && !slices.ContainsFunc(strings.Split(clones, ","), func(c string) bool { return tower.Within(strings.TrimSpace(c), ds) })
}

func (s *Server) vmDelete(w http.ResponseWriter, r *http.Request) {
	name, ok := pathVM(w, r)
	if !ok {
		return
	}
	s.mutate(w, r, mutation{Back: "/", Action: "vm-delete", Target: name, Pre: confirmed(r, name)}, func(_ *mutation, st *tower.State) (outcome, error) {
		err := policy.CanDelete(st, name, s.opt.Protected)
		if err == nil {
			err = s.noHolds(r, st, tower.VMDataset(name))
		}
		if err == nil {
			var xml string
			if xml, err = s.sourceXML(r.Context(), name); err == nil {
				_, err = saveDeletedXML(s.opt.StateDir, name, s.opt.Now().UTC().Format("20060102-150405"), xml)
			}
		}
		if err != nil {
			return outcome{}, err
		}
		ctx, cancel := detached(r, deleteTimeout)
		defer cancel()
		if steps, err := tower.DeleteVM(ctx, s.opt.Runner, st, name); err != nil {
			done := ""
			if len(steps) > 0 {
				done = "; done so far: " + strings.Join(steps, ", ")
			}
			var unseen *runner.Unseen
			switch {
			case errors.As(err, &unseen): // the last step may still run, so what it leaves is not known
				return outcome{}, fmt.Errorf("%w; asked of Tower so far: %s; look at what is left there once it has ended (the definition is kept on this box)", err, strings.Join(steps, ", "))
			case tower.DeleteRefused(err), done != "" && (errors.Is(err, tower.ErrBusy) || runner.NotRun(err)): // the VM itself is untouched, and a clone promoted stays so
				return outcome{}, fmt.Errorf("%v%s", err, done)
			case done == "": // nothing ran: no clone, and Tower's lock was held or the command never got there
				return outcome{}, err
			case strings.HasPrefix(steps[len(steps)-1], "rmdir "): // the VM is gone whole: what is left in its folder is not its own, as err says
				return outcome{}, fmt.Errorf("%v%s (the definition is kept on this box)", err, done)
			}
			return outcome{}, fmt.Errorf("%v%s; what remains must be removed by hand (the definition is kept on this box)", err, done)
		}
		return outcome{Msg: name + " deleted"}, nil
	})
}
