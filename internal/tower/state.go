package tower

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gllera/towerui/internal/runner"
)

// State is everything the pages show and the policy checks, read in one go: all of it, or the
// sections a read names (GatherWith), the rest marked Unread.
type State struct {
	VMs      []VM
	Pools    []Pool
	Datasets []Dataset
	Host     Host
	Shares   Shares
	Errors   map[string]string // section → what went wrong; the rest of State is still valid
	Unread   Sections          // what this read did not ask for: unknown, not empty (zero: everything was read)
}

// Sections names parts of the state, for a read that needs only some of them (GatherWith).
type Sections uint8

const (
	SecHost Sections = 1 << iota
	SecPools
	SecDatasets
	SecMounts
	SecShares // the records, their folders and the probe
	SecVMs
	All = SecHost | SecPools | SecDatasets | SecMounts | SecShares | SecVMs
)

// sectionBits are the Errors sections a Sections bit stands for; a VM's own key (VMKey) is the VMs'.
var sectionBits = map[string]Sections{"host": SecHost, "pools": SecPools, "datasets": SecDatasets, "mounts": SecMounts, "shares": SecShares, "vms": SecVMs}

// VMKey is the Errors key of one VM's own reads (its dominfo and dumpxml), read with the VMs.
func VMKey(name string) string { return "vm " + name }

// IsVMKey is true for a VM's own Errors key (VMKey).
func IsVMKey(key string) bool { return strings.HasPrefix(key, "vm ") }

// KeySection is the section an Errors key is read with: "vms" for a VM's own key, else the key.
func KeySection(key string) string {
	if IsVMKey(key) {
		return "vms"
	}
	return key
}

// HasRead is true when this read asked for section, an Errors key (a VM's own is read with the
// VMs). Whether it read it completely is Errors' to say.
func (s *State) HasRead(section string) bool {
	return s.Unread&sectionBits[KeySection(section)] == 0
}

// MergeVMs takes the VMs of v, a read of them (SecVMs), into s: the VMs, their errors ("vms" and
// each VM's own) and the section, now read.
func (s *State) MergeVMs(v *State) {
	s.VMs = v.VMs
	for k, e := range v.Errors {
		if KeySection(k) == "vms" {
			s.Errors[k] = e
		}
	}
	s.Unread &^= SecVMs
}

var (
	ArgvHost        = []string{"cat", "/proc/meminfo", "/proc/spl/kstat/zfs/arcstats", "/etc/toweros-manifest", "/proc/uptime", "/sys/devices/system/cpu/online"}
	ArgvZpoolList   = []string{"zpool", "list", "-Hp"}
	ArgvZpoolStatus = []string{"zpool", "status", "-p"}
	ArgvZfsList     = []string{"zfs", "list", "-Hp", "-t", "filesystem,volume,snapshot", "-o", "name,used,avail,refer,creation,mountpoint,keystatus,encryptionroot,mounted"}
	ArgvVirshList   = []string{"virsh", "list", "--all", "--name"}
)

func ArgvDominfo(vm string) []string { return []string{"virsh", "dominfo", vm} }
func ArgvDumpXML(vm string) []string { return []string{"virsh", "dumpxml", "--inactive", vm} }

// ArgvDumpXMLSecure includes secrets (a VNC password): the text the editor shows and copies.
func ArgvDumpXMLSecure(vm string) []string {
	return []string{"virsh", "dumpxml", "--inactive", "--security-info", vm}
}

// find is the first element of xs that match accepts, in place, or nil.
func find[T any](xs []T, match func(*T) bool) *T {
	for i := range xs {
		if match(&xs[i]) {
			return &xs[i]
		}
	}
	return nil
}

func (s *State) VM(name string) *VM { return find(s.VMs, func(v *VM) bool { return v.Name == name }) }

func (s *State) Pool(name string) *Pool {
	return find(s.Pools, func(p *Pool) bool { return p.Name == name })
}

func (s *State) Dataset(name string) *Dataset {
	return find(s.Datasets, func(d *Dataset) bool { return d.Name == name })
}

// SnapshotsBeside are the snapshots whose names a new one of ds keeps clear of: ds's own and, for a
// dataset in the VMs' tree, every other VM's. A copy's disk is a clone, and deleting the VM it was
// made from promotes it, which moves that VM's snapshots onto it: zfs refuses when one of the clone's
// has the name of one of those, as two taken in the same minute would.
func (s *State) SnapshotsBeside(ds string) []Snapshot {
	var out []Snapshot
	for _, d := range s.Datasets {
		if d.Name == ds || strings.HasPrefix(ds, VMDataset("")) && strings.HasPrefix(d.Name, VMDataset("")) {
			out = append(out, d.Snapshots...)
		}
	}
	return out
}

// DiskDataset is the dataset holding a disk source (a clean path, as ParseDomainXML leaves every
// disk's): the zvol itself for /dev/zvol/… (udev's zvol_id writes each space as "+", which no ZFS
// name can contain), else the dataset with the longest mountpoint containing the file. "" when
// none does.
func (s *State) DiskDataset(source string) string {
	if rest, ok := strings.CutPrefix(source, "/dev/zvol/"); ok {
		rest = strings.ReplaceAll(rest, "+", " ")
		if s.Dataset(rest) != nil {
			return rest
		}
		return ""
	}
	best, bestLen := "", 0
	for _, d := range s.Datasets {
		mp := strings.TrimSuffix(d.Mountpoint, "/")
		if mp != "" && strings.HasPrefix(source, mp+"/") && len(mp) > bestLen {
			best, bestLen = d.Name, len(mp)
		}
	}
	return best
}

// FolderDataset is the dataset holding the folder dir (a clean path): the one whose mountpoint it
// is, else the one with the longest mountpoint containing it, as DiskDataset places a file; ""
// when none is. A folder is placed by mountpoint alone: a zvol holds no folders.
func (s *State) FolderDataset(dir string) string {
	best, bestLen := "", 0
	for _, d := range s.Datasets {
		mp := strings.TrimSuffix(d.Mountpoint, "/")
		if mp != "" && Within(dir, mp) && len(mp) > bestLen {
			best, bestLen = d.Name, len(mp)
		}
	}
	return best
}

// Place lists the datasets p is on, the one holding it first (DiskDataset, or FolderDataset for a
// folder), then for a folder every filesystem whose mountpoint lies at or below it, whose files a
// share of it reaches too. ok is false when towerui cannot place p: a disk or a filesystem on no
// dataset it knows (a /dev/zdN or /dev/disk/by-id alias, a relative path, one with no path at
// all), or a boot file on none that is relative, under /mnt or /dev, where it could be the replica
// under another name, or under /proc or /sys, whose links lead anywhere (/proc/self/root/mnt/…). A
// boot file elsewhere is outside every dataset's mountpoint (Tower's root, or towerOS's own
// legacy-mounted state such as /var/lib/libvirt/boot): placed, on no dataset.
func (s *State) Place(p HostPath) (datasets []string, ok bool) {
	var holder string
	switch {
	case p.Path == "":
	case p.Folder:
		holder = s.FolderDataset(p.Path)
	default:
		holder = s.DiskDataset(p.Path)
	}
	if holder == "" {
		return nil, p.boot() && strings.HasPrefix(p.Path, "/") && !slices.ContainsFunc([]string{"/mnt", "/dev", "/proc", "/sys"}, func(dir string) bool {
			return Within(p.Path, dir)
		})
	}
	datasets = []string{holder}
	if p.Folder {
		for _, d := range s.Datasets {
			if mp := strings.TrimSuffix(d.Mountpoint, "/"); d.Name != holder && mp != "" && Within(mp, p.Path) {
				datasets = append(datasets, d.Name)
			}
		}
	}
	return datasets, true
}

// Unplaced lists the paths vm's definition opens that towerui cannot place (Place): a rule that
// asks which VMs use a dataset cannot tell whether vm uses it through them.
func (s *State) Unplaced(vm *VM) []HostPath {
	var out []HostPath
	for _, p := range vm.HostPaths() {
		if _, ok := s.Place(p); !ok {
			out = append(out, p)
		}
	}
	return out
}

// Uses lists the paths of vm that use ds: placed (Place) on ds or below it, or on a dataset that
// takes its key from ds (a clone outside the name hierarchy shares its origin's key).
func (s *State) Uses(vm *VM, ds string) []HostPath { return s.paths(vm, ds, true) }

// On lists the paths of vm placed on ds or below it: what changes when ds itself does (a rollback),
// unlike a dataset that only takes its key from ds.
func (s *State) On(vm *VM, ds string) []HostPath { return s.paths(vm, ds, false) }

// paths lists the paths of vm placed on ds or below it, and with keyed those on a dataset that
// takes its key from ds.
func (s *State) paths(vm *VM, ds string, keyed bool) []HostPath {
	var out []HostPath
	for _, p := range vm.HostPaths() {
		on, _ := s.Place(p)
		if slices.ContainsFunc(on, func(d string) bool {
			x := s.Dataset(d)
			return Within(d, ds) || keyed && x != nil && x.EncryptionRoot == ds
		}) {
			out = append(out, p)
		}
	}
	return out
}

// OpensOn reports whether vm opens a disk, a folder or a boot file on the filesystem ds itself, which
// must then be mounted for vm to start.
func (s *State) OpensOn(vm *VM, ds string) bool {
	return slices.ContainsFunc(vm.HostPaths(), func(p HostPath) bool {
		on, _ := s.Place(p)
		return slices.Contains(on, ds)
	})
}

// LockedDisks lists the encryption roots that must be unlocked before vm can start: one per disk
// whose dataset is encrypted and has no key loaded (a locked zvol has no /dev/zvol node at all).
func (s *State) LockedDisks(vm *VM) []string { return s.diskRoots(vm, (*Dataset).Locked) }

// ZvolsUnder lists the volumes vm's disks are on that take their key from ds.
func (s *State) ZvolsUnder(vm *VM, ds string) []string {
	var out []string
	for _, src := range vm.DiskSources() {
		if d := s.Dataset(s.DiskDataset(src)); d != nil && d.Volume && d.EncryptionRoot == ds && !slices.Contains(out, d.Name) {
			out = append(out, d.Name)
		}
	}
	return out
}

// Unlocked is the state as it will be once the encryption root ds is unlocked: every dataset that
// takes its key from ds has it loaded.
func (s *State) Unlocked(ds string) *State {
	c := *s
	c.Datasets = slices.Clone(s.Datasets)
	for i := range c.Datasets {
		if d := &c.Datasets[i]; d.EncryptionRoot == ds && d.Locked() {
			d.KeyStatus = "available"
		}
	}
	return &c
}

// EncryptedDisks lists the encryption roots vm's disks sit on, whether or not their key is loaded
// now: what would have to be unlocked for vm to start at boot, when no key ever is. A disk towerui
// cannot place (Unplaced) is on none it can name: a rule about a boot refuses that one itself.
func (s *State) EncryptedDisks(vm *VM) []string {
	return s.diskRoots(vm, func(d *Dataset) bool { return d.EncryptionRoot != "" })
}

// diskRoots lists, once each, the encryption roots of vm's disks whose dataset keep accepts.
func (s *State) diskRoots(vm *VM, keep func(*Dataset) bool) []string {
	var roots []string
	for _, src := range vm.DiskSources() {
		d := s.Dataset(s.DiskDataset(src))
		if d != nil && keep(d) && !slices.Contains(roots, d.EncryptionRoot) {
			roots = append(roots, d.EncryptionRoot)
		}
	}
	return roots
}

// DatasetOwners lists the VMs that use ds (Uses): with a disk, a shared folder (or a dataset
// mounted inside it) or a boot file in ds or below it, or on a dataset that takes its key from ds.
func (s *State) DatasetOwners(ds string) []string {
	var owners []string
	for i := range s.VMs {
		if len(s.Uses(&s.VMs[i], ds)) > 0 {
			owners = append(owners, s.VMs[i].Name)
		}
	}
	return owners
}

// cmdTimeout bounds each status command, below the page's 10 s budget, so that one hung command
// (a suspended pool, a stuck libvirtd) fails only its own section instead of the whole page.
const cmdTimeout = 8 * time.Second

// cmdBudget is one command's deadline: cmdTimeout, capped at four fifths of what is left of ctx,
// so that the command's own deadline fires while ctx is still alive.
func cmdBudget(ctx context.Context) time.Duration {
	d := cmdTimeout
	if dl, ok := ctx.Deadline(); ok {
		left := time.Until(dl)
		d = min(d, left-left/5)
	}
	return d
}

// TimeoutError is a status command that missed its own deadline while the page's budget was still
// running: that command is stuck, not the link. GatherWith records it as a section error.
type TimeoutError struct {
	Argv  []string
	After time.Duration
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("%s timed out after %s", shown(e.Argv), e.After.Round(100*time.Millisecond))
}

// outputWithin is output under the command's own deadline (cmdBudget), as a read (runner.WithRead):
// one still running when its deadline or ctx ends is killed on Tower. A transport failure caused
// by that deadline while ctx is still alive becomes a *TimeoutError; any other transport failure
// (dial, handshake, dropped link, session open timeout, or ctx itself ending) is returned as is.
func outputWithin(ctx context.Context, r runner.Runner, argv []string) ([]byte, error) {
	d := cmdBudget(ctx)
	cctx, cancel := context.WithTimeout(runner.WithRead(ctx), d)
	defer cancel()
	out, err := output(cctx, r, argv...)
	if errors.Is(err, runner.ErrTransport) && cctx.Err() != nil && ctx.Err() == nil {
		return nil, &TimeoutError{Argv: argv, After: d}
	}
	return out, err
}

// runAll runs the commands concurrently, at most 8 at a time (sshd's MaxSessions is 10), each
// under its own deadline (outputWithin).
func runAll(ctx context.Context, r runner.Runner, cmds [][]string) ([][]byte, []error) {
	outs, errs := make([][]byte, len(cmds)), make([]error, len(cmds))
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, argv := range cmds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			outs[i], errs[i] = outputWithin(ctx, r, argv)
			<-slots
		}()
	}
	wg.Wait()
	return outs, errs
}

func firstTransport(errs []error) error {
	for _, err := range errs {
		if errors.Is(err, runner.ErrTransport) {
			return err
		}
	}
	return nil
}

// Gather reads all of Tower's state, with the default share files (GatherWith).
func Gather(ctx context.Context, r runner.Runner) (*State, error) {
	return GatherWith(ctx, r, DefaultSharePaths, All)
}

// GatherWith reads Tower's state: the sections need names, the others not asked for and marked
// Unread, with the share files' paths, which the shares probe reads (an empty one is the default
// file) and Shares.Paths keeps. The shares pull in the mounts their folders resolve against, and
// the mounts the datasets they are read into. It fails only when Tower cannot be reached (a
// link-level transport failure, or ctx ending); a command that fails, times out (TimeoutError) or
// prints something the parser rejects is recorded in State.Errors and the rest of the state is
// still returned.
func GatherWith(ctx context.Context, r runner.Runner, paths SharePaths, need Sections) (*State, error) {
	if need&SecShares != 0 {
		need |= SecMounts
	}
	if need&SecMounts != 0 {
		need |= SecDatasets
	}
	if paths.SMB == "" {
		paths.SMB = DefaultSMBFile
	}
	if paths.NFS == "" {
		paths.NFS = DefaultNFSFile
	}
	st := &State{Errors: map[string]string{}, Unread: All &^ need, Shares: Shares{Paths: paths}}
	var cmds [][]string
	at := map[string]int{} // each command's place in cmds
	for _, c := range []struct {
		sec  Sections
		name string
		argv []string
	}{
		{SecHost, "host", ArgvHost},
		{SecPools, "zpool list", ArgvZpoolList},
		{SecPools, "zpool status", ArgvZpoolStatus},
		{SecDatasets, "zfs list", ArgvZfsList},
		{SecVMs, "virsh list", ArgvVirshList},
		{SecMounts, "mounts", ArgvMounts},
		{SecShares, "records", ArgvShareRecords},
		{SecShares, "probe", ArgvShareProbe(paths.SMB, paths.NFS)},
	} {
		if need&c.sec != 0 {
			at[c.name] = len(cmds)
			cmds = append(cmds, c.argv)
		}
	}
	outs, errs := runAll(ctx, r, cmds)
	if err := firstTransport(errs); err != nil {
		return nil, err
	}
	// The VM round needs the names virsh list printed, so it runs once the first round is done, and
	// at once: before the folders round, so that the VM commands never wait behind a second command
	// that could hang to its deadline and keep its sshd session open. The VMs are put together from
	// its answers at the end.
	var names []string
	var vouts [][]byte
	var verrs []error
	if i, ok := at["virsh list"]; ok && errs[i] == nil {
		names = ParseVirshList(outs[i])
		var vcmds [][]string
		for _, n := range names {
			vcmds = append(vcmds, ArgvDominfo(n), ArgvDumpXML(n))
		}
		vouts, verrs = runAll(ctx, r, vcmds)
		if err := firstTransport(verrs); err != nil {
			return nil, err
		}
	}
	res := func(name string) ([]byte, error) { return outs[at[name]], errs[at[name]] }
	fail := func(section string, err error) { st.Errors[section] = err.Error() }
	// read hands the command's answer to parse unless the command failed; a failure of either is
	// section's, and read is then false. Every parser returns its zero value with an error, so
	// parse assigns its result whatever it is.
	read := func(section, cmd string, parse func([]byte) error) bool {
		out, err := res(cmd)
		if err == nil {
			err = parse(out)
		}
		if err != nil {
			fail(section, err)
		}
		return err == nil
	}

	if need&SecHost != 0 {
		read("host", "host", func(b []byte) (err error) { st.Host, err = ParseHost(b); return err })
	}

	if need&SecPools != 0 && read("pools", "zpool list", func(b []byte) (err error) { st.Pools, err = ParseZpoolList(b); return err }) {
		var status map[string]PoolStatus
		if read("pools", "zpool status", func(b []byte) (err error) { status, err = ParseZpoolStatus(b); return err }) {
			for i := range st.Pools {
				ps := status[st.Pools[i].Name]
				st.Pools[i].Scan, st.Pools[i].Errors = ps.Scan, ps.Errors
			}
		}
	}

	if need&SecDatasets != 0 && read("datasets", "zfs list", func(b []byte) (err error) { st.Datasets, err = ParseZfsList(b); return err }) && need&SecMounts != 0 {
		var mounts map[string]string
		if read("mounts", "mounts", func(b []byte) (err error) { mounts, err = ParseMounts(b); return err }) {
			for i := range st.Datasets {
				st.Datasets[i].MountedOn = mounts[st.Datasets[i].Name]
			}
		}
	}

	if need&SecShares != 0 {
		out, err := res("records")
		if err := st.gatherFolderShares(ctx, r, out, err); err != nil {
			return nil, err
		}
		read("shares", "probe", func(b []byte) error { return ParseShareProbe(b, &st.Shares) })
	}

	if need&SecVMs == 0 {
		return st, nil
	}
	if _, err := res("virsh list"); err != nil {
		fail("vms", err)
		return st, nil
	}
	for i, name := range names {
		vm := VM{Name: name, State: "unknown"}
		if err := verrs[2*i]; err != nil {
			fail(VMKey(name), err)
		} else if d, err := ParseDominfo(vouts[2*i]); err != nil {
			fail(VMKey(name), err)
		} else {
			vm.State, vm.Autostart, vm.Once, vm.HasOnce = d.State, d.Autostart, d.Once, d.HasOnce
		}
		if err := verrs[2*i+1]; err != nil {
			fail(VMKey(name), err)
		} else if x, err := ParseDomainXML(vouts[2*i+1]); err != nil {
			fail(VMKey(name), err)
		} else if x.Name != name { // virsh took the name for another VM's ID or UUID (VirshName), for its state too
			err := fmt.Errorf("asked for the VM %q, virsh answered with the VM %q", name, x.Name)
			if why := VirshName(name, ""); why != nil {
				err = fmt.Errorf("%w: %w", err, why)
			}
			fail(VMKey(name), err)
			vm = VM{Name: name, State: "unknown"}
		} else {
			x.State, x.Autostart, x.Once, x.HasOnce = vm.State, vm.Autostart, vm.Once, vm.HasOnce
			vm = x
		}
		st.VMs = append(st.VMs, vm)
	}
	return st, nil
}

// gatherFolderShares fills Shares.Records from ArgvShareRecords' output, resolves the folders
// (the datasets and their mounts are parsed by now) and asks Tower which exist, each walked from
// its holder's mount point. A failure goes to
// Errors["shares"]; only a transport failure of the folders round is returned.
func (st *State) gatherFolderShares(ctx context.Context, r runner.Runner, out []byte, err error) error {
	fail := func(err error) error { st.Errors["shares"] = err.Error(); return nil }
	if err != nil {
		return fail(err)
	}
	recs, err := ParseShareRecords(out)
	if err != nil {
		return fail(err)
	}
	st.Shares.Records = recs
	st.ResolveFolders()
	var folders []FolderAt
	for _, rec := range st.Shares.Records {
		if rec.Folder != "" && !slices.ContainsFunc(folders, func(f FolderAt) bool { return f.Folder == rec.Folder }) {
			folders = append(folders, FolderAt{Base: st.MountBase(rec.Holder), Folder: rec.Folder})
		}
	}
	if len(folders) == 0 {
		return nil
	}
	fout, err := outputWithin(ctx, r, ArgvFolders(folders))
	if errors.Is(err, runner.ErrTransport) {
		return err
	}
	if err != nil {
		return fail(err)
	}
	present, err := ParseFolders(fout)
	if err != nil {
		return fail(err)
	}
	for i := range st.Shares.Records {
		if f := st.Shares.Records[i].Folder; f != "" {
			st.Shares.Records[i].Missing = !present[f]
		}
	}
	return nil
}
