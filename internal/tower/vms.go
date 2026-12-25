package tower

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/gllera/towerui/internal/runner"
)

type Disk struct {
	Device string // "disk", "cdrom"
	Source string // the path libvirt opens (a file disk's file, a block disk's dev), cleaned; "" for none
	Target string // "hdc"
	Empty  bool   // a drive (CD-ROM, floppy) with nothing in it; false for one whose source has no path
}

// Filesystem is a <filesystem>: a host folder the VM sees (virtiofs or 9p), or for libvirt's other
// types a file, a device or a template.
type Filesystem struct {
	Type   string // libvirt's type, "" for its default (mount)
	Source string // the host path libvirt reads for the type (see fsSourceAttr), cleaned; "" for none
	Target string // <target dir=…>: the tag (or guest path) it is mounted by
}

// HostPath is a path on Tower that a VM's definition has libvirt or QEMU open, as the dataset
// rules place it: a disk's source, a filesystem's (the folder it shares, for a mount or bind
// filesystem), or the kernel, initrd or device tree <os> boots.
type HostPath struct {
	Kind   string // "disk", "lun", "floppy", "filesystem", "kernel", "initrd" or "dtb"
	Target string // the disk's or filesystem's target ("vdb", the tag); "" for a boot file
	Path   string // cleaned; "" for a disk or filesystem with no path towerui can place
	Folder bool   // a folder it shares: every dataset mounted at or below it is shared too
}

// String names the path in a message: its kind, then its path, or its target when it has none.
func (p HostPath) String() string {
	if p.Path == "" {
		return p.Kind + " " + p.Target
	}
	return p.Kind + " " + p.Path
}

// boot is true for a file <os> boots: the kernel, initrd or dtb.
func (p HostPath) boot() bool { return p.Kind == "kernel" || p.Kind == "initrd" || p.Kind == "dtb" }

// Listen is one place a graphics console (VNC, SPICE) listens: a <graphics listen=…> attribute,
// read as type "address", or one of its <listen> elements.
type Listen struct {
	Type    string // "address", "network", "socket", "none"
	Address string // type address only; "" leaves it to qemu.conf (vnc_listen, spice_listen)
}

type VM struct {
	Name                string
	UUID                string // "" when the definition has none (a blank recipe before define)
	NVRAM               string // the <os><nvram> file as libvirt reads it, cleaned; "" when none
	Varstore            string // the <os><varstore path> (libvirt 12.3), cleaned; "<varstore>" without one, "" when none
	State               string // virsh's words: "running", "shut off", "paused", …; "unknown" if dominfo failed
	Autostart           bool
	Once, HasOnce       bool // marked to start once, at the next boot; this libvirt knows that mark (Dominfo)
	MemoryKiB           uint64
	VCPUs               int
	Pins                map[int]string // vCPU → host cpuset
	Disks               []Disk
	Filesystems         []Filesystem
	Kernel, Initrd, DTB string   // the files <os> boots, as written and cleaned; "" for none
	Listens             []Listen // every graphics console's listen attribute and <listen> elements
	Hostdevs            []string // PCI addresses, "0000:01:00.0"
}

// Running is true while the VM holds its resources (memory, hostdevs).
func (v VM) Running() bool {
	return v.State == "running" || v.State == "paused" || v.State == "in shutdown"
}

// Active is true for a VM that may be in use: anything but shut off (running, paused,
// pmsuspended, crashed, in shutdown), one whose state could not be read ("unknown") included.
func (v VM) Active() bool { return v.State != "shut off" }

// DiskSources are the VM's disks as every disk rule sees them: the source of each device='disk'
// that has one. A CD-ROM is not a disk.
func (v VM) DiskSources() []string {
	var srcs []string
	for _, d := range v.Disks {
		if d.Device == "disk" && d.Source != "" {
			srcs = append(srcs, d.Source)
		}
	}
	return srcs
}

// HostPaths lists the paths the VM's definition opens on Tower that the dataset rules place: each
// device='disk', and a hand-defined VM's lun and floppy (CheckDomainXML refuses both; a CD-ROM is
// not a disk) but an empty floppy drive, which opens nothing, each filesystem but a ram one (whose
// source is memory), then the kernel, initrd and dtb it boots.
func (v VM) HostPaths() []HostPath {
	var ps []HostPath
	for _, d := range v.Disks {
		if d.Device == "disk" || d.Device == "lun" || d.Device == "floppy" && !d.Empty {
			ps = append(ps, HostPath{Kind: d.Device, Target: d.Target, Path: d.Source})
		}
	}
	for _, f := range v.Filesystems {
		if f.Type != "ram" {
			ps = append(ps, HostPath{Kind: "filesystem", Target: f.Target, Path: f.Source, Folder: fsSourceAttr[f.Type] == "dir"})
		}
	}
	for _, b := range []HostPath{{Kind: "kernel", Path: v.Kernel}, {Kind: "initrd", Path: v.Initrd}, {Kind: "dtb", Path: v.DTB}} {
		if b.Path != "" {
			ps = append(ps, b)
		}
	}
	return ps
}

// ParseVirshList parses `virsh list --all --name`.
func ParseVirshList(b []byte) []string {
	var names []string
	for _, l := range lines(b) {
		names = append(names, strings.TrimSpace(l))
	}
	return names
}

// Dominfo is what `virsh dominfo` says of a VM's state.
type Dominfo struct {
	State     string // virsh's words: "running", "shut off", "paused", …
	Autostart bool   // it starts with Tower
	Once      bool   // it is marked to start once, at the next boot (virsh autostart --once)
	HasOnce   bool   // this libvirt knows that mark (11.2 and later): dominfo has a line for it
}

// ParseDominfo reads `virsh dominfo`.
func ParseDominfo(b []byte) (Dominfo, error) {
	var d Dominfo
	for _, l := range lines(b) {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "State":
			d.State = v
		case "Autostart":
			d.Autostart = v == "enable"
		case "Autostart Once":
			d.Once, d.HasOnce = v == "enable", true
		}
	}
	if d.State == "" {
		return Dominfo{}, errors.New("dominfo: no State line")
	}
	return d, nil
}

type domXML struct {
	XMLName xml.Name `xml:"domain"` // a different root element fails to unmarshal
	Name    string   `xml:"name"`
	Memory  struct {
		Unit  string `xml:"unit,attr"`
		Value uint64 `xml:",chardata"`
	} `xml:"memory"`
	UUID     string     `xml:"uuid"`
	NVRAM    domNVRAM   `xml:"os>nvram"`
	Loader   *domLoader `xml:"os>loader"`
	Varstore *struct {
		Path string `xml:"path,attr"`
	} `xml:"os>varstore"`
	Kernel string `xml:"os>kernel"`
	Initrd string `xml:"os>initrd"`
	DTB    string `xml:"os>dtb"`
	// ACPITables are <os><acpi><table>s, which QEMU reads from host files into the guest.
	ACPITables []struct {
		Type string `xml:"type,attr"`
	} `xml:"os>acpi>table"`
	Sysinfos []struct {
		Entries []struct {
			File *string `xml:"file,attr"` // a fw_cfg entry's host file, nil when it has none
		} `xml:"entry"`
	} `xml:"sysinfo"`
	VCPU int `xml:"vcpu"`
	Pins []struct {
		VCPU   int    `xml:"vcpu,attr"`
		CPUSet string `xml:"cpuset,attr"`
	} `xml:"cputune>vcpupin"`
	Emulators   []string        `xml:"devices>emulator"`
	Disks       []domDisk       `xml:"devices>disk"`
	Filesystems []domFilesystem `xml:"devices>filesystem"`
	Graphics    []struct {
		Type    string `xml:"type,attr"`
		Address string `xml:"address,attr"` // a D-Bus display's bus address
		Listen  string `xml:"listen,attr"`
		Listens []struct {
			Type    string `xml:"type,attr"`
			Address string `xml:"address,attr"`
		} `xml:"listen"`
	} `xml:"devices>graphics"`
	Hostdevs []struct {
		Mode string `xml:"mode,attr"`
		Type string `xml:"type,attr"`
		Addr struct {
			Domain   string `xml:"domain,attr"`
			Bus      string `xml:"bus,attr"`
			Slot     string `xml:"slot,attr"`
			Function string `xml:"function,attr"`
		} `xml:"source>address"`
	} `xml:"devices>hostdev"`
	// The character devices, each read for the network check (CheckDomainXML): a smartcard's in
	// passthrough mode, an rng's in its egd backend.
	Serials    []domChardev `xml:"devices>serial"`
	Parallels  []domChardev `xml:"devices>parallel"`
	Consoles   []domChardev `xml:"devices>console"`
	Channels   []domChardev `xml:"devices>channel"`
	Redirdevs  []domChardev `xml:"devices>redirdev"`
	Smartcards []domChardev `xml:"devices>smartcard"`
	RNGs       []struct {
		Backend domChardev `xml:"backend"`
	} `xml:"devices>rng"`
	Interfaces []struct {
		Type         string         `xml:"type,attr"`
		Sources      []domNetSource `xml:"source"`
		Scripts      []struct{}     `xml:"script"`
		Downscripts  []struct{}     `xml:"downscript"`
		PortForwards []struct {
			Address string `xml:"address,attr"`
		} `xml:"portForward"`
	} `xml:"devices>interface"`
	Audios []struct {
		Type string `xml:"type,attr"`
	} `xml:"devices>audio"`
	MemoryDevices []struct {
		Paths []string `xml:"source>path"`
	} `xml:"devices>memory"`
	Inputs []struct {
		Type    string     `xml:"type,attr"`
		Sources []struct{} `xml:"source"`
	} `xml:"devices>input"`
	TPMs []struct {
		Backend struct {
			Type string `xml:"type,attr"`
		} `xml:"backend"`
	} `xml:"devices>tpm"`
}

// domNetSource is an interface's <source>: for a socket netdev, the address it listens on or
// reaches, and a udp one's <local> address.
type domNetSource struct {
	Address string `xml:"address,attr"`
	Locals  []struct {
		Address string `xml:"address,attr"`
	} `xml:"local"`
}

// domLoader is the <os>'s <loader>: the firmware file QEMU maps, writable unless readonly='yes'.
type domLoader struct {
	Readonly string `xml:"readonly,attr"`
	Path     string `xml:",chardata"`
}

// domChardev is a character device as written: its type, the host or the socket path each
// <source> names (a tcp device reads its first, a udp one a bind and a connect source), and its
// <log>s.
type domChardev struct {
	Type    string `xml:"type,attr"`
	Sources []struct {
		Host string `xml:"host,attr"`
		Path string `xml:"path,attr"`
	} `xml:"source"`
	Logs []struct{} `xml:"log"`
}

// domDisk is a <disk> as written: every <source> and both path attributes, of which libvirt reads
// only some (see source).
type domDisk struct {
	Type    string `xml:"type,attr"`
	Device  string `xml:"device,attr"`
	Sources []struct {
		File string `xml:"file,attr"`
		Dev  string `xml:"dev,attr"`
	} `xml:"source"`
	Target struct {
		Dev string `xml:"dev,attr"`
	} `xml:"target"`
}

// source is the path libvirt opens for the disk: it reads the first <source> only, and in it the
// attribute the disk's type names, file for type file (also its default) and dev for type block.
// Any other type (a pool volume, a network disk, a directory) has no path, whatever stray
// attributes its <source> carries.
func (x domDisk) source() string {
	if len(x.Sources) == 0 {
		return ""
	}
	switch x.Type {
	case "", "file":
		return x.Sources[0].File
	case "block":
		return x.Sources[0].Dev
	}
	return ""
}

// empty is true for a drive with nothing in it: only a CD-ROM or a floppy may have no source, and
// only a file or block one has none when it has no path (a pool volume or a network image has a
// source, which is no path).
func (x domDisk) empty() bool {
	return (x.Device == "cdrom" || x.Device == "floppy") && (x.Type == "" || x.Type == "file" || x.Type == "block") && x.source() == ""
}

// domNVRAM is an <nvram> as written: its text, or with a type its <source>s.
type domNVRAM struct {
	Type     string `xml:"type,attr"`
	Template string `xml:"template,attr"` // the file a new NVRAM file is copied from
	Text     string `xml:",chardata"`
	Sources  []struct {
		File string `xml:"file,attr"`
		Dev  string `xml:"dev,attr"`
	} `xml:"source"`
}

// path is the NVRAM file libvirt reads, cleaned: the text of an <nvram> without a type, else the
// first <source>'s file (type file) or dev (type block). A typed one towerui cannot read (a
// network one, one without a source) is named by its type, so that no check takes it for none and
// none takes it for the VM's own file.
func (n domNVRAM) path() string {
	var p string
	switch {
	case n.Type == "":
		return clean(strings.TrimSpace(n.Text))
	case len(n.Sources) == 0:
	case n.Type == "file":
		p = n.Sources[0].File
	case n.Type == "block":
		p = n.Sources[0].Dev
	}
	if p == "" {
		return "<nvram type='" + n.Type + "'>"
	}
	return clean(p)
}

// domFilesystem is a <filesystem> as written: every <source> and each attribute a type reads its
// host path from, of which libvirt reads only the one its type names, in the first <source>.
type domFilesystem struct {
	Type     string `xml:"type,attr"`
	Binaries []struct {
		Path *string `xml:"path,attr"` // the virtiofsd libvirt runs, nil when it chooses its own
	} `xml:"binary"`
	Sources []struct {
		Dir  string `xml:"dir,attr"`
		File string `xml:"file,attr"`
		Dev  string `xml:"dev,attr"`
		Name string `xml:"name,attr"`
	} `xml:"source"`
	Target struct {
		Dir string `xml:"dir,attr"`
	} `xml:"target"`
}

// fsSourceAttr is the <source> attribute libvirt reads a filesystem's host path from, by its type:
// dir for a mount filesystem (libvirt's default, which virtiofs and 9p share) or a bind one, file,
// dev or name for the others. A ram filesystem has none, and towerui places no other type.
var fsSourceAttr = map[string]string{"": "dir", "mount": "dir", "bind": "dir", "file": "file", "block": "dev", "template": "name"}

// source is the host path libvirt reads for the filesystem, "" for none.
func (x domFilesystem) source() string {
	if len(x.Sources) == 0 {
		return ""
	}
	s := x.Sources[0]
	switch fsSourceAttr[x.Type] {
	case "dir":
		return s.Dir
	case "file":
		return s.File
	case "dev":
		return s.Dev
	case "name":
		return s.Name
	}
	return ""
}

// clean is a path as every rule places it: cleaned lexically (.., ., //), "" kept "" rather than
// ".". towerui reads no links on Tower, so a symlink on the way still places the path by the
// link's own path.
func clean(p string) string {
	if p == "" {
		return ""
	}
	return path.Clean(p)
}

// hexs reads a part of a PCI address; one that is missing is 0, as libvirt reads it.
func hexs(s string) (uint64, error) {
	if s == "" {
		return 0, nil
	}
	return strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 64)
}

// ParseDomainXML reads the parts of `virsh dumpxml --inactive` towerui shows and checks.
func ParseDomainXML(b []byte) (VM, error) {
	vm, _, err := parseDomain(b)
	return vm, err
}

// parseDomain is ParseDomainXML that also returns the definition as written, for CheckDomainXML.
func parseDomain(b []byte) (VM, *domXML, error) {
	var d domXML
	if err := xml.Unmarshal(b, &d); err != nil {
		return VM{}, nil, fmt.Errorf("dumpxml: %w", err)
	}
	vm := VM{Name: d.Name, UUID: strings.TrimSpace(d.UUID), NVRAM: d.NVRAM.path(), VCPUs: d.VCPU, Pins: map[int]string{}}
	switch d.Memory.Unit {
	case "", "KiB", "k", "K":
		vm.MemoryKiB = d.Memory.Value
	case "MiB", "M":
		vm.MemoryKiB = d.Memory.Value * 1024
	case "GiB", "G":
		vm.MemoryKiB = d.Memory.Value * 1024 * 1024
	case "b", "bytes":
		vm.MemoryKiB = d.Memory.Value / 1024
	default:
		return VM{}, nil, fmt.Errorf("dumpxml %s: memory unit %q", d.Name, d.Memory.Unit)
	}
	// Fail closed: a domain without a name or memory would hide the memory and hostdev checks.
	if d.Name == "" {
		return VM{}, nil, errors.New("dumpxml: no domain name")
	}
	if vm.MemoryKiB == 0 {
		return VM{}, nil, fmt.Errorf("dumpxml %s: no memory", d.Name)
	}
	for _, p := range d.Pins {
		vm.Pins[p.VCPU] = p.CPUSet
	}
	// Each path is cleaned once, here, so that DiskDataset and every rule built on it place it
	// where it leads (/mnt/nvme/vms/../data/x.img is on nvme/data); an empty CD-ROM keeps "". A
	// boot file is kept as written, spaces included, as libvirt reads its text.
	for _, x := range d.Disks {
		vm.Disks = append(vm.Disks, Disk{Device: x.Device, Source: clean(x.source()), Target: x.Target.Dev, Empty: x.empty()})
	}
	for _, x := range d.Filesystems {
		vm.Filesystems = append(vm.Filesystems, Filesystem{Type: x.Type, Source: clean(x.source()), Target: x.Target.Dir})
	}
	vm.Kernel, vm.Initrd, vm.DTB = clean(d.Kernel), clean(d.Initrd), clean(d.DTB)
	if d.Varstore != nil {
		vm.Varstore = clean(d.Varstore.Path)
		if vm.Varstore == "" {
			vm.Varstore = "<varstore>"
		}
	}
	for _, g := range d.Graphics {
		if g.Listen != "" {
			vm.Listens = append(vm.Listens, Listen{Type: "address", Address: g.Listen})
		}
		for _, l := range g.Listens {
			vm.Listens = append(vm.Listens, Listen{Type: l.Type, Address: l.Address})
		}
	}
	for _, h := range d.Hostdevs {
		if h.Type != "pci" {
			continue
		}
		dom, e1 := hexs(h.Addr.Domain)
		bus, e2 := hexs(h.Addr.Bus)
		slot, e3 := hexs(h.Addr.Slot)
		fn, e4 := hexs(h.Addr.Function)
		if err := errors.Join(e1, e2, e3, e4); err != nil {
			return VM{}, nil, fmt.Errorf("dumpxml %s hostdev: %w", d.Name, err)
		}
		vm.Hostdevs = append(vm.Hostdevs, fmt.Sprintf("%04x:%02x:%02x.%x", dom, bus, slot, fn))
	}
	return vm, &d, nil
}

// DomainXML is vm's inactive definition as virsh prints it; secure includes its secrets (a VNC
// password): the text the editor shows and a copy keeps.
func DomainXML(ctx context.Context, r runner.Runner, vm string, secure bool) (string, error) {
	argv := ArgvDumpXML(vm)
	if secure {
		argv = ArgvDumpXMLSecure(vm)
	}
	out, err := read(ctx, r, argv...)
	return string(out), err
}

// ListISOs lists the ISO files in dir, for the New VM and Copy forms, and those it leaves out for
// their names (ParseISOs). A failure (no directory, Tower down) is an empty list, and the error
// says why.
func ListISOs(ctx context.Context, r runner.Runner, dir string) (isos, skipped []string, err error) {
	out, err := read(ctx, r, ArgvListISOs(dir)...)
	if err != nil {
		return nil, nil, err
	}
	isos, skipped = ParseISOs(out)
	return isos, skipped, nil
}
