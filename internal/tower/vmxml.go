package tower

import (
	encxml "encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"reflect"
	"slices"
	"strings"
	"text/template"
)

// Emulator is the only QEMU towerOS ships; prep-xml.sh and tower-accept's T-DEFS insist on it.
const Emulator = "/usr/bin/qemu-system-x86_64"

// CheckDomainXML is ParseDomainXML plus towerOS's definition invariants (the ones prep-xml.sh
// and tower-accept.sh check), so that nothing towerui defines would fail the migration tooling,
// and towerui's own: every console on loopback, no disk or filesystem its rules cannot place, no device
// that reaches the network beyond loopback (offTheNetwork) or a host program or file past the rules
// (noHostAccess), none of the constructs libvirt and encoding/xml read two ways (readsAlike),
// nothing in libvirt's QEMU namespace (readsAlike too), which libvirt hands to QEMU past all of
// those rules, and no element, attribute or value but those towerui knows (onlyAccepted).
func CheckDomainXML(xml string) (VM, error) {
	switch {
	case strings.Contains(xml, "0.0.0.0"):
		return VM{}, errors.New("0.0.0.0 is not allowed: VNC must listen on 127.0.0.1")
	case strings.Contains(xml, "/mnt/user/"):
		return VM{}, errors.New("/mnt/user/ paths do not exist on towerOS")
	case strings.Contains(xml, "type='qxl'"):
		return VM{}, errors.New("qxl video is not supported: use <model type='vga' .../>")
	case strings.Contains(xml, "websocket="):
		return VM{}, errors.New("a VNC websocket is not allowed")
	}
	vm, d, err := parseDomain([]byte(xml))
	if err == nil {
		err = readsAlike(xml)
	}
	var se *encxml.SyntaxError
	if errors.As(err, &se) {
		// the offending text is never repeated: a VNC password may sit right there
		return VM{}, fmt.Errorf("XML syntax error on line %d", se.Line)
	}
	if err != nil {
		return VM{}, err
	}
	// The emulator is the program libvirt runs as root to define the VM: exactly one, towerOS's
	// QEMU, read from the parsed definition (prep-xml.sh's text search is fooled by a comment or a
	// CDATA section beside a real <emulator > elsewhere).
	switch {
	case len(d.Emulators) != 1:
		return VM{}, fmt.Errorf("%d <emulator> elements, want exactly 1", len(d.Emulators))
	case d.Emulators[0] != Emulator:
		return VM{}, fmt.Errorf("the <emulator> must be %s", Emulator)
	}
	// VNC stays on 127.0.0.1: the strings test above is prep-xml.sh's, and this one reads every
	// address a console listens on. No address at all is qemu.conf's, which towerOS leaves at
	// libvirt's 127.0.0.1; a socket, none or a libvirt network is refused.
	for _, l := range vm.Listens {
		switch {
		case l.Type == "address" && (l.Address == "" || loopback[l.Address]):
		case l.Type == "address":
			return VM{}, fmt.Errorf("the console listens on %s; it must listen on 127.0.0.1", l.Address)
		default:
			return VM{}, fmt.Errorf("<listen type='%s'> is not allowed: the console must listen on 127.0.0.1", l.Type)
		}
	}
	// Every disk rule (the replica, a VM's home, the owners of a dataset, the locks) reads the
	// source of a device='disk' as libvirt does: the first <source>, and in it the attribute the
	// disk's type names. Any other device, a disk of another type or with no path to place, and a
	// <disk> that could be read two ways (a second <source>, a source with both file and dev) are
	// refused rather than skipped. An empty CD-ROM is fine.
	for i, x := range d.Disks {
		target := vm.Disks[i].Target
		switch {
		case x.Device != "disk" && x.Device != "cdrom":
			return VM{}, fmt.Errorf("a disk with device=%q is not supported: only disk and cdrom", x.Device)
		case len(x.Sources) > 1:
			return VM{}, fmt.Errorf("%s %s has %d <source> elements: libvirt reads only the first", x.Device, target, len(x.Sources))
		case len(x.Sources) == 1 && x.Sources[0].File != "" && x.Sources[0].Dev != "":
			return VM{}, fmt.Errorf("%s %s's <source> has both file and dev: libvirt reads only the one its type names", x.Device, target)
		case x.Device == "disk" && x.Type != "file" && x.Type != "block":
			return VM{}, fmt.Errorf("disk %s is type=%q: only a file or block disk has a path towerui can place on a dataset", target, x.Type)
		case x.Device == "disk" && vm.Disks[i].Source == "":
			return VM{}, fmt.Errorf("disk %s has no <source %s=...>: towerui cannot tell which dataset holds it", target, sourceAttr[x.Type])
		case x.Device == "cdrom" && x.Type != "" && x.Type != "file":
			return VM{}, fmt.Errorf("cdrom %s is type=%q: a CD-ROM is an ISO file on a dataset towerui knows", target, x.Type)
		}
	}
	// A filesystem's host path is read as libvirt reads it, the attribute its type names in the
	// first <source>, and placed by the policy as a disk's is. Every filesystem but a ram one
	// (memory) needs one: a filesystem of another type (a volume, one towerui does not know), or
	// without that attribute (a virtiofsd socket towerui did not start), is refused, as a second
	// <source> is.
	for i, x := range d.Filesystems {
		target := vm.Filesystems[i].Target
		attr, known := fsSourceAttr[x.Type]
		switch {
		case len(x.Sources) > 1:
			return VM{}, fmt.Errorf("filesystem %s has %d <source> elements: libvirt reads only the first", target, len(x.Sources))
		case x.Type == "ram":
		case !known:
			return VM{}, fmt.Errorf("filesystem %s is type=%q: only a mount, bind, file, block or template filesystem has a path towerui can place on a dataset", target, x.Type)
		case vm.Filesystems[i].Source == "":
			return VM{}, fmt.Errorf("filesystem %s has no <source %s=...>: towerui cannot tell which dataset holds it", target, attr)
		}
	}
	if err := noHostAccess(d); err != nil {
		return VM{}, err
	}
	if err := offTheNetwork(d); err != nil {
		return VM{}, err
	}
	// the rules above name the common mistakes; everything else is refused as unknown
	if err := onlyAccepted(xml); err != nil {
		return VM{}, err
	}
	return vm, nil
}

// sourceAttr is the <source> attribute libvirt reads a disk's path from, by the disk's type.
var sourceAttr = map[string]string{"file": "file", "block": "dev"}

// firmwareDir is where towerOS ships the UEFI firmware a VM boots: its read-only code and the
// template a new NVRAM file is copied from.
const firmwareDir = "/usr/share/OVMF"

// openingChardev is the character device types that have QEMU open a host path itself: a file it
// writes, a pipe, a host device.
var openingChardev = map[string]bool{"file": true, "pipe": true, "dev": true}

// socketDirs are libvirt's own runtime directories, where a unix character device's socket may be.
var socketDirs = []string{"/run/libvirt", "/var/lib/libvirt/qemu"}

// knownAudio is libvirt's audio backends but file, which writes a host file.
var knownAudio = map[string]bool{"none": true, "alsa": true, "coreaudio": true, "jack": true, "oss": true, "pulseaudio": true,
	"sdl": true, "spice": true, "dbus": true, "pipewire": true}

// pointerInputs is the input devices QEMU emulates, which open nothing on Tower.
var pointerInputs = map[string]bool{"mouse": true, "keyboard": true, "tablet": true}

// noHostAccess refuses what would have libvirt or QEMU, which run as root on towerOS, reach a host
// resource past the disk and folder rules: a program libvirt runs (a filesystem's <binary path>,
// an interface's <script> or <downscript>), a host file QEMU writes (a character device of type
// file, pipe or dev, a <log>, a file audio backend, a writable <loader> or one that is not
// towerOS's firmware, a unix socket outside libvirt's own directories), a host file or device
// mapped into the guest (a memory device's path, an input that is not an emulated pointer or
// keyboard or has a <source>, a TPM backend other than the emulator, a hostdev other than PCI
// passthrough), and a host file read into the guest (an <nvram> template that is not towerOS's, a
// fw_cfg <entry file=...>, an ACPI <table>). An audio or input type towerui does not know is
// refused.
func noHostAccess(d *domXML) error {
	for _, f := range d.Filesystems {
		for _, b := range f.Binaries {
			if b.Path != nil {
				return fmt.Errorf("filesystem %s has a <binary path=...>: libvirt would run that program as root; leave virtiofsd to towerOS", f.Target.Dir)
			}
		}
	}
	for _, i := range d.Interfaces {
		switch {
		case len(i.Scripts) > 0:
			return errors.New("an <interface> has a <script>: libvirt would run it as root")
		case len(i.Downscripts) > 0:
			return errors.New("an <interface> has a <downscript>: libvirt would run it as root")
		}
	}
	for _, c := range chardevs(d) {
		switch {
		case openingChardev[c.dev.Type]:
			return fmt.Errorf("%s of type %q has QEMU open a host file or device as root: use a pty or a unix socket libvirt places", c.what, c.dev.Type)
		case len(c.dev.Logs) > 0:
			return fmt.Errorf("%s has a <log>: QEMU would write that host file as root", c.what)
		case c.dev.Type == "unix":
			for _, s := range c.dev.Sources {
				if p := clean(s.Path); p != "" && !slices.ContainsFunc(socketDirs, func(dir string) bool { return Within(p, dir) }) {
					return fmt.Errorf("%s of type \"unix\" uses the socket %s: only one under /run/libvirt/ or /var/lib/libvirt/qemu/ is allowed, or none, which libvirt places", c.what, p)
				}
			}
		}
	}
	for _, a := range d.Audios {
		switch {
		case a.Type == "file":
			return errors.New(`an <audio> of type "file" has QEMU write a host file as root`)
		case !knownAudio[a.Type]:
			return fmt.Errorf("an <audio> of type %q is not one towerui knows", a.Type)
		}
	}
	if l := d.Loader; l != nil {
		p := clean(l.Path)
		switch {
		case l.Readonly != "yes":
			return errors.New("the <loader> must be readonly='yes': QEMU would write a writable one as root")
		case p == "":
			return errors.New("the <loader> has no path: only firmware under /usr/share/OVMF/, which towerOS ships, is allowed")
		case !Within(p, firmwareDir):
			return fmt.Errorf("the <loader> %s is not under /usr/share/OVMF/, the firmware towerOS ships", p)
		}
	}
	if t := clean(d.NVRAM.Template); t != "" && !Within(t, firmwareDir) {
		return fmt.Errorf("the <nvram> template %s is not under /usr/share/OVMF/, the firmware towerOS ships", t)
	}
	for _, m := range d.MemoryDevices {
		if len(m.Paths) > 0 {
			return fmt.Errorf("a <memory> device maps the host path %s into the guest", strings.Join(m.Paths, ", "))
		}
	}
	for _, i := range d.Inputs {
		switch {
		case !pointerInputs[i.Type]:
			return fmt.Errorf("an <input> of type %q is not a mouse, keyboard or tablet: evdev and passthrough hand a host device to the guest", i.Type)
		case len(i.Sources) > 0:
			return errors.New("an <input> with a <source> hands a host device to the guest")
		}
	}
	for _, t := range d.TPMs {
		if t.Backend.Type != "emulator" {
			return fmt.Errorf("a <tpm> backend of type %q hands over a host TPM or socket: only the emulator is allowed", t.Backend.Type)
		}
	}
	for _, h := range d.Hostdevs {
		if (h.Mode != "" && h.Mode != "subsystem") || h.Type != "pci" {
			mode := h.Mode
			if mode == "" {
				mode = "subsystem"
			}
			return fmt.Errorf("a <hostdev> of mode %q and type %q is not allowed: only PCI passthrough (mode='subsystem' type='pci')", mode, h.Type)
		}
	}
	for _, s := range d.Sysinfos {
		for _, e := range s.Entries {
			if e.File != nil {
				return fmt.Errorf("a <sysinfo> <entry> with file=%q reads a host file into the guest", *e.File)
			}
		}
	}
	if len(d.ACPITables) > 0 {
		return errors.New("an <acpi> <table> under <os> reads a host file into the guest")
	}
	return nil
}

// chardev is a character device and how a message names it ("a <serial>").
type chardev struct {
	what string
	dev  domChardev
}

// chardevs lists every character device of the definition: the serials, parallels, consoles,
// channels and USB redirections, the smartcards (a passthrough one's), and the rngs' backends.
func chardevs(d *domXML) []chardev {
	var devs []chardev
	for _, g := range []struct {
		what string
		devs []domChardev
	}{
		{"a <serial>", d.Serials}, {"a <parallel>", d.Parallels}, {"a <console>", d.Consoles}, {"a <channel>", d.Channels},
		{"a <redirdev>", d.Redirdevs}, {"a <smartcard>", d.Smartcards},
	} {
		for _, c := range g.devs {
			devs = append(devs, chardev{g.what, c})
		}
	}
	for _, r := range d.RNGs {
		devs = append(devs, chardev{"an <rng>'s <backend>", r.Backend})
	}
	return devs
}

// socketNetdevs is the interface types that are QEMU socket netdevs, listening or connecting on the
// host network themselves; knownInterfaces is every type libvirt has ("" is its default, user).
var (
	socketNetdevs   = map[string]bool{"server": true, "client": true, "udp": true, "mcast": true}
	knownInterfaces = map[string]bool{"": true, "user": true, "network": true, "bridge": true, "direct": true, "ethernet": true,
		"vhostuser": true, "hostdev": true, "vdpa": true, "null": true, "vds": true, "server": true, "client": true, "udp": true, "mcast": true}
)

// socketNetdev refuses an interface of a type towerui does not know, and a socket netdev (server,
// client, udp, mcast) unless every address it names, a udp one's <local> included, is loopback:
// an absent address is every address.
func socketNetdev(typ string, sources []domNetSource) error {
	switch {
	case !knownInterfaces[typ]:
		return fmt.Errorf("an <interface> of type %q is not one towerui knows", typ)
	case !socketNetdevs[typ]:
		return nil
	case len(sources) == 0:
		return fmt.Errorf("an <interface> of type %q has no <source>: it would reach every address; it must name 127.0.0.1, ::1 or localhost", typ)
	}
	for _, s := range sources {
		switch {
		case s.Address == "":
			return fmt.Errorf("an <interface> of type %q has a <source> with no address: it would reach every address; it must name 127.0.0.1, ::1 or localhost", typ)
		case !loopback[s.Address]:
			return fmt.Errorf("an <interface> of type %q reaches %s: a socket netdev must stay on 127.0.0.1, ::1 or localhost", typ, s.Address)
		case typ == "udp" && len(s.Locals) == 0:
			return errors.New(`an <interface> of type "udp" has a <source> with no <local>: it would listen on every address; it must name 127.0.0.1, ::1 or localhost`)
		}
		for _, l := range s.Locals {
			switch {
			case l.Address == "":
				return fmt.Errorf("an <interface> of type %q has a <local> with no address: it would listen on every address; it must name 127.0.0.1, ::1 or localhost", typ)
			case !loopback[l.Address]:
				return fmt.Errorf("an <interface> of type %q reaches %s: a socket netdev must stay on 127.0.0.1, ::1 or localhost", typ, l.Address)
			}
		}
	}
	return nil
}

// localChardev is the character device types that open nothing on the network ("" is libvirt's
// default, a pty). Every other type, tcp and udp and any type towerui does not know, is taken for
// a network one.
var localChardev = map[string]bool{"": true, "null": true, "vc": true, "pty": true, "dev": true, "file": true, "pipe": true,
	"stdio": true, "unix": true, "spicevmc": true, "spiceport": true, "nmdm": true, "qemu-vdagent": true, "dbus": true}

// offTheNetwork refuses a device that would reach the network beyond Tower's loopback, past the
// console listen rule: a character device of a network type (a serial, parallel, console, channel
// or USB redirection, a passthrough smartcard, an rng's egd backend) whose <source> names a host
// other than 127.0.0.1, ::1 or localhost, or none (a bind with no host listens on every address);
// a D-Bus display on a bus address that is not a unix: socket, alternatives included; a socket
// netdev (socketNetdev) off loopback; and a port forward on another address or none, which
// forwards on every address.
func offTheNetwork(d *domXML) error {
	for _, c := range chardevs(d) {
		if localChardev[c.dev.Type] {
			continue
		}
		if len(c.dev.Sources) == 0 {
			return fmt.Errorf("%s of type %q has no <source>: towerui cannot tell where it reaches; a network character device must name 127.0.0.1, ::1 or localhost", c.what, c.dev.Type)
		}
		for _, s := range c.dev.Sources {
			switch {
			case s.Host == "":
				return fmt.Errorf("%s of type %q has a <source> with no host: it would listen on every address; a network character device must name 127.0.0.1, ::1 or localhost", c.what, c.dev.Type)
			case !loopback[s.Host]:
				return fmt.Errorf("%s of type %q reaches %s: a network character device must stay on 127.0.0.1, ::1 or localhost", c.what, c.dev.Type, s.Host)
			}
		}
	}
	for _, g := range d.Graphics {
		if g.Type != "dbus" {
			continue
		}
		for a := range strings.SplitSeq(g.Address, ";") {
			if a != "" && !strings.HasPrefix(a, "unix:") {
				return fmt.Errorf("<graphics type='dbus'> has the address %q: a D-Bus display must stay on a unix: socket", g.Address)
			}
		}
	}
	for _, i := range d.Interfaces {
		if err := socketNetdev(i.Type, i.Sources); err != nil {
			return err
		}
		for _, f := range i.PortForwards {
			switch {
			case f.Address == "":
				return errors.New("an <interface>'s <portForward> has no address: it would forward on every address; it must name 127.0.0.1, ::1 or localhost")
			case !loopback[f.Address]:
				return fmt.Errorf("an <interface>'s <portForward> listens on %s; it must listen on 127.0.0.1, ::1 or localhost", f.Address)
			}
		}
	}
	return nil
}

// readsAlike refuses a definition that libvirt's parser (libxml2) and encoding/xml would read
// differently, though both accept it. Of the attributes:
//   - an element with two attributes of one local name (file beside y:file, or beside an
//     xmlns:file declaration): libvirt reads the first of the attributes, encoding/xml the last
//     of them all;
//   - a namespace declaration named like an attribute towerui reads (xmlns:device on a <disk>):
//     encoding/xml hands it to that attribute, while libxml2 keeps it as a declaration, so libvirt
//     sees no such attribute and applies its default (a disk, KiB, PCI domain 0);
//   - an attribute towerui reads, under a namespace prefix (y:unit on a <memory>): encoding/xml
//     matches it by its local name whatever the prefix, but libvirt reads some attributes through
//     XPath (string(./memory[1]/@unit) among them), which matches only an unprefixed attribute,
//     so it applies the default there too (KiB); which attributes it reads that way is libvirt's
//     own detail, so every one towerui reads is refused under a prefix.
//
// Of the elements at a path towerui reads (readElems), which libvirt reads through XPath as well
// (string(./name[1]), ./os/nvram[1], ./devices/disk):
//   - one in a namespace (a prefix, or a default xmlns): encoding/xml matches it by its local
//     name whatever the namespace, XPath only one in none, so <name>gateway</name> beside
//     <name xmlns='urn:x'>puck</name> is puck to towerui and gateway to libvirt;
//   - a second of one towerui reads once (a <name>, <uuid>, <memory>, <vcpu>, <os>, <nvram>, a
//     disk's <target>): libvirt reads the first, encoding/xml keeps the last;
//   - an element inside one towerui reads by its text (<nvram>/<x>mnt/hdd/backups/</x>…</nvram>):
//     libvirt reads all the text in it, encoding/xml only the text directly in it.
//
// And a <!DOCTYPE>: libvirt applies the attribute defaults it declares (a listen address, say),
// which encoding/xml never sees.
//
// An attribute towerui does not read may sit under a prefix (y:note), and an element it does not
// read may be in a namespace (the metadata's): neither side reads it as towerui's. (One in
// libvirt's QEMU namespace is refused all the same, wherever it sits, for what libvirt hands
// QEMU from it.) readsAlike reads up to the end of the root element, as xml.Unmarshal does.
func readsAlike(xml string) error {
	// element is an open element: its local name, its path as readElems names it (read is false
	// for one towerui does not read, and for every element in it) and how many it holds so far of
	// each element read once.
	type element struct {
		name, path string
		read       bool
		once       map[string]int
	}
	var open []element // the elements open at the token, the root first
	dec := encxml.NewDecoder(strings.NewReader(xml))
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case encxml.Directive:
			return errors.New("a <!DOCTYPE> is not allowed: libvirt would apply attribute defaults from it that towerui does not read")
		case encxml.StartElement:
			// libvirt hands what its QEMU namespace holds to QEMU as it is: a qemu:commandline -drive
			// would open the replica and a -vnc listen on the LAN, and a qemu:override would set a
			// device's properties, past every console and disk rule CheckDomainXML and the policy read
			// from the definition. libvirt finds the namespace by its URI, not by the qemu prefix its
			// own XML writes, so the URI is matched under whatever prefix declares it, and as a
			// default namespace.
			if t.Name.Space == qemuNamespace {
				return fmt.Errorf("<%s> is in libvirt's QEMU namespace, which is not allowed: libvirt would hand it to QEMU past the console and disk rules", t.Name.Local)
			}
			if err := attrsAlike(t); err != nil {
				return err
			}
			el := element{name: t.Name.Local}
			switch {
			case len(open) == 0: // the root, which parseDomain has found to be a <domain>
				if t.Name.Space != "" {
					return fmt.Errorf("<%s> is in a namespace: towerui would read it, libvirt may not", t.Name.Local)
				}
				el.read = true
			case open[len(open)-1].read:
				up := &open[len(open)-1]
				if readElems[up.path].text {
					return fmt.Errorf("<%s> holds an element (<%s>): libvirt would read the text in it too, towerui would not", up.name, t.Name.Local)
				}
				path := t.Name.Local
				if up.path != "" {
					path = up.path + "/" + path
				}
				e, ok := readElems[path]
				if !ok {
					break
				}
				if t.Name.Space != "" {
					return fmt.Errorf("<%s> in <%s> is in a namespace: towerui would read it, libvirt would not", t.Name.Local, up.name)
				}
				if e.once {
					if up.once == nil {
						up.once = map[string]int{}
					}
					if up.once[t.Name.Local]++; up.once[t.Name.Local] > 1 {
						return fmt.Errorf("<%s> has two <%s> elements: libvirt would read the first, towerui the last", up.name, t.Name.Local)
					}
				}
				el.path, el.read = path, true
			}
			open = append(open, el)
		case encxml.EndElement:
			if open = open[:len(open)-1]; len(open) == 0 {
				return nil
			}
		}
	}
}

// attrsAlike is readsAlike's rules for one element's attributes.
func attrsAlike(t encxml.StartElement) error {
	seen := make(map[string]bool, len(t.Attr))
	for _, a := range t.Attr {
		if seen[a.Name.Local] {
			return fmt.Errorf("<%s> has two %s attributes: libvirt and towerui would read different ones", t.Name.Local, a.Name.Local)
		}
		seen[a.Name.Local] = true
		if a.Name.Space == "xmlns" && readAttrs[a.Name.Local] {
			return fmt.Errorf("<%s> declares xmlns:%s: towerui would read it as a %s attribute, libvirt would not", t.Name.Local, a.Name.Local, a.Name.Local)
		}
	}
	for _, a := range t.Attr {
		if a.Name.Space != "" && a.Name.Space != "xmlns" && readAttrs[a.Name.Local] {
			return fmt.Errorf("<%s> has %s under a namespace prefix: towerui would read it as a %s attribute, libvirt may not", t.Name.Local, a.Name.Local, a.Name.Local)
		}
	}
	return nil
}

// qemuNamespace is libvirt's QEMU namespace: qemu:commandline, qemu:capabilities, qemu:override,
// qemu:deprecation and whatever libvirt adds to it.
const qemuNamespace = "http://libvirt.org/schemas/domain/qemu/1.0"

// elemRead is how towerui reads an element.
type elemRead struct {
	once bool // as one value, of which encoding/xml keeps the last
	text bool // by the text in it
}

// readElems is every element towerui reads from a definition, by its path below <domain> ("" is
// <domain> itself, then "os", "os/nvram", "devices/disk/source"): domXML's element fields at any
// depth, every step of an a>b field included, so that a field added there is covered here too.
var readElems = elemPaths(reflect.TypeFor[domXML]())

// elemPaths collects the element paths of t's fields and of every struct they hold. A step is read
// once when a field that is not a slice goes through it, as encoding/xml keeps the last element it
// matches for such a field, and by its text when the field's value is its character data.
func elemPaths(t reflect.Type) map[string]elemRead {
	paths := map[string]elemRead{"": {once: true}}
	var walk func(t reflect.Type, under string)
	walk = func(t reflect.Type, under string) {
		for i := range t.NumField() {
			f := t.Field(i)
			name, opts, _ := strings.Cut(f.Tag.Get("xml"), ",")
			if !f.IsExported() || f.Name == "XMLName" || name == "-" || slices.ContainsFunc(strings.Split(opts, ","), func(o string) bool {
				return o == "attr" || o == "chardata" || o == "cdata" || o == "innerxml" || o == "comment" || o == "any"
			}) {
				continue
			}
			if name == "" {
				name = f.Name
			}
			ft, list := f.Type, false
			if ft.Kind() == reflect.Slice && ft.Elem().Kind() != reflect.Uint8 {
				ft, list = ft.Elem(), true
			}
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			path := under
			for step := range strings.SplitSeq(name, ">") {
				if path != "" {
					path += "/"
				}
				path += step
				e := paths[path]
				e.once = e.once || !list
				paths[path] = e
			}
			e := paths[path]
			e.text = e.text || readsText(ft)
			paths[path] = e
			if ft.Kind() == reflect.Struct {
				walk(ft, path)
			}
		}
	}
	walk(t, "")
	return paths
}

// readsText reports whether encoding/xml reads a value of type t from its element's text: a
// string, a number, or a struct with a chardata field.
func readsText(t reflect.Type) bool {
	if t.Kind() != reflect.Struct {
		return true
	}
	for i := range t.NumField() {
		if _, opts, _ := strings.Cut(t.Field(i).Tag.Get("xml"), ","); slices.Contains(strings.Split(opts, ","), "chardata") {
			return true
		}
	}
	return false
}

// readAttrs is the local name of every attribute towerui reads from a definition: domXML's attr
// fields, at any depth, so that a field added there is covered here too.
var readAttrs = attrNames(reflect.TypeFor[domXML]())

// attrNames collects the names of the `xml:"…,attr"` fields of t and of every struct it holds.
func attrNames(t reflect.Type) map[string]bool {
	names := map[string]bool{}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for t.Kind() == reflect.Slice || t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct {
			return
		}
		for i := range t.NumField() {
			f := t.Field(i)
			name, opts, _ := strings.Cut(f.Tag.Get("xml"), ",")
			if slices.Contains(strings.Split(opts, ","), "attr") {
				if name == "" {
					name = f.Name
				}
				names[name] = true
			}
			walk(f.Type)
		}
	}
	walk(t)
	return names
}

// loopback is the console addresses that stay on Tower.
var loopback = map[string]bool{"127.0.0.1": true, "::1": true, "localhost": true}

// BlankSpec is the New VM form: everything else in the definition is towerui's recipe.
type BlankSpec struct {
	Name      string
	MemoryGiB int
	VCPUs     int
	ISO       string // full path on Tower, or "" for no CD-ROM
}

// cdromTmpl is the CD-ROM block as vm-zvol.sh's newxml writes it; the copy rewrite appends it too.
const cdromTmpl = `    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <source file='{{.}}'/>
      <target dev='hda' bus='ide'/>
      <readonly/>
      <boot order='2'/>
    </disk>
`

// blankTmpl is puck's definition (2026-10-18) without its pins, emulator pin, shares, hostdevs and
// PCI addresses, plus a VGA console on localhost VNC. libvirt fills in uuid, MAC and addresses.
const blankTmpl = `<domain type='kvm'>
  <name>{{.Name}}</name>
  <memory unit='GiB'>{{.MemoryGiB}}</memory>
  <currentMemory unit='GiB'>{{.MemoryGiB}}</currentMemory>
  <vcpu placement='static'>{{.VCPUs}}</vcpu>
  <os>
    <type arch='x86_64' machine='pc-i440fx-9.1'>hvm</type>
    <loader readonly='yes' type='pflash' format='raw'>/usr/share/OVMF/OVMF_CODE.fd</loader>
    <nvram template='/usr/share/OVMF/OVMF_VARS.fd' templateFormat='raw' format='raw'>/etc/libvirt/qemu/nvram/{{.Name}}_VARS.fd</nvram>
  </os>
  <features>
    <acpi/>
    <apic/>
  </features>
  <cpu mode='host-passthrough' check='none' migratable='off'>
    <cache mode='passthrough'/>
  </cpu>
  <clock offset='utc'>
    <timer name='hpet' present='no'/>
    <timer name='pit' tickpolicy='delay'/>
    <timer name='rtc' tickpolicy='catchup'/>
  </clock>
  <on_poweroff>destroy</on_poweroff>
  <on_reboot>restart</on_reboot>
  <on_crash>restart</on_crash>
  <devices>
    <emulator>/usr/bin/qemu-system-x86_64</emulator>
    <disk type='block' device='disk'>
      <driver name='qemu' type='raw' cache='none' io='native' discard='unmap'/>
      <source dev='/dev/zvol/nvme/vms/{{.Name}}/disk0'/>
      <target dev='vda' bus='virtio'/>
      <boot order='1'/>
    </disk>
{{if .ISO}}{{template "cdrom" .ISO}}{{end}}    <controller type='pci' index='0' model='pci-root'/>
    <controller type='ide' index='0'/>
    <controller type='virtio-serial' index='0'/>
    <controller type='usb' index='0' model='none'/>
    <interface type='bridge'>
      <source bridge='br0'/>
      <model type='virtio'/>
      <driver name='vhost' queues='4'/>
    </interface>
    <serial type='pty'>
      <target type='isa-serial' port='0'>
        <model name='isa-serial'/>
      </target>
    </serial>
    <console type='pty'>
      <target type='serial' port='0'/>
    </console>
    <channel type='unix'>
      <target type='virtio' name='org.qemu.guest_agent.0'/>
    </channel>
    <input type='mouse' bus='ps2'/>
    <input type='keyboard' bus='ps2'/>
    <graphics type='vnc' port='-1' autoport='yes' listen='127.0.0.1'>
      <listen type='address' address='127.0.0.1'/>
    </graphics>
    <video>
      <model type='vga' vram='16384' heads='1' primary='yes'/>
    </video>
    <tpm model='tpm-tis'>
      <backend type='emulator' version='2.0' persistent_state='yes'>
        <profile name='default-v1'/>
      </backend>
    </tpm>
    <audio id='1' type='none'/>
    <memballoon model='none'/>
  </devices>
</domain>
`

var blankT = template.Must(template.New("blank").Parse(
	`{{define "cdrom"}}` + cdromTmpl + `{{end}}` + blankTmpl))

// BlankXML renders the blank recipe. Values are XML-escaped (the name rule forbids anything that
// would need it, but the template must not trust that).
func BlankXML(s BlankSpec) string {
	esc := struct {
		Name, ISO        string
		MemoryGiB, VCPUs int
	}{html.EscapeString(s.Name), html.EscapeString(s.ISO), s.MemoryGiB, s.VCPUs}
	var b strings.Builder
	if err := blankT.Execute(&b, esc); err != nil {
		panic("blank template: " + err.Error()) // a constant template with plain fields cannot fail
	}
	return b.String()
}

// CopySpec is a copy of an existing VM: its inactive definition (with --security-info) rewritten
// for a new name, UUID and disk, with an optional ISO in its CD-ROM, the first when it has several.
type CopySpec struct {
	Name, UUID, ISO string
	SourceXML       string
}

const (
	loaderLine = "<loader readonly='yes' type='pflash' format='raw'>/usr/share/OVMF/OVMF_CODE.fd</loader>"
	nvramLine  = "<nvram template='/usr/share/OVMF/OVMF_VARS.fd' templateFormat='raw' format='raw'>%s</nvram>"
	zvolDriver = "<driver name='qemu' type='raw' cache='none' io='native' discard='unmap'/>"
)

func indentOf(l string) string { return l[:len(l)-len(strings.TrimLeft(l, " \t"))] }

// dropElements is x without the root's own children of the given names, each with the line it leaves
// empty. The rewrite below reads line by line, and these hold text of any shape: a metadata element
// may have one of its own name in it, a description lines that read as the definition's.
func dropElements(x string, names ...string) (string, error) {
	var b strings.Builder
	d := encxml.NewDecoder(strings.NewReader(x))
	from, depth := 0, 0
	for {
		at := int(d.InputOffset())
		tok, err := d.Token()
		if err == io.EOF {
			b.WriteString(x[from:])
			return b.String(), nil
		}
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case encxml.StartElement:
			if depth != 1 || t.Name.Space != "" || !slices.Contains(names, t.Name.Local) {
				depth++
				continue
			}
			if err := d.Skip(); err != nil {
				return "", err
			}
			end := int(d.InputOffset())
			if line := from + len(strings.TrimRight(x[from:at], " \t")); strings.HasSuffix(x[:line], "\n") && strings.HasPrefix(x[end:], "\n") {
				at, end = line, end+1
			}
			b.WriteString(x[from:at])
			from = end
		case encxml.EndElement:
			depth--
		}
	}
}

// CopyXML rewrites a source definition for the copy, as vm-zvol.sh's newxml does, and reports the
// new disk's path: the copy's zvol for a zvol source, or the same file name under the copy's
// directory for a file source under /mnt/nvme/vms/<src>/. Hostdevs, pins and every other element
// are kept; uuid, MAC, metadata and description go (libvirt makes new ones, or they are the
// source's); the firmware lines become the canonical R148 ones, whatever the source booted.
func CopyXML(s CopySpec) (xml string, diskSource string, err error) {
	kept, err := dropElements(s.SourceXML, "metadata", "description")
	if err != nil {
		return "", "", fmt.Errorf("the source's definition: %w", err)
	}
	src := strings.Split(kept, "\n")
	name, iso := html.EscapeString(s.Name), html.EscapeString(s.ISO)
	// pass 1: the counts, the disk source, the machine and the targets taken
	disks, loaders, nvrams, cdroms := 0, 0, 0, 0
	inDisk, q35 := false, false
	var oldSource string
	targets := map[string]bool{}
	for _, l := range src {
		t := strings.TrimSpace(l)
		if _, rest, ok := strings.Cut(t, "<target dev='"); ok {
			dev, _, _ := strings.Cut(rest, "'")
			targets[dev] = true
		}
		switch {
		case strings.HasPrefix(t, "<type ") && strings.Contains(t, "machine='pc-q35-"):
			q35 = true
		case strings.HasPrefix(t, "<disk ") && strings.Contains(t, "device='disk'"):
			disks++
			inDisk = true
		case strings.HasPrefix(t, "<disk ") && strings.Contains(t, "device='cdrom'"):
			cdroms++
		case t == "</disk>":
			inDisk = false
		case inDisk && strings.HasPrefix(t, "<source "):
			oldSource = t
		case strings.HasPrefix(t, "<loader"):
			loaders++
		case strings.HasPrefix(t, "<nvram"):
			nvrams++
		}
	}
	switch {
	case disks != 1:
		return "", "", fmt.Errorf("the source has %d disks (want 1)", disks)
	case loaders != 1:
		return "", "", fmt.Errorf("the source has %d <loader> lines (want 1)", loaders)
	case nvrams != 1:
		return "", "", fmt.Errorf("the source has %d <nvram> lines (want 1)", nvrams)
	}
	var newType, newSourceLine, newDriver string
	switch {
	case strings.HasPrefix(oldSource, "<source dev='/dev/zvol/nvme/vms/"):
		diskSource = VMZvolDev(s.Name)
		newType, newDriver = "block", zvolDriver
		newSourceLine = "<source dev='" + html.EscapeString(diskSource) + "'/>"
	case strings.HasPrefix(oldSource, "<source file='/mnt/nvme/vms/"):
		path := html.UnescapeString(strings.TrimSuffix(strings.TrimPrefix(oldSource, "<source file='"), "'/>")) // the name itself, not as XML has it
		rest := strings.TrimPrefix(path, "/mnt/nvme/vms/")
		_, base, ok := strings.Cut(rest, "/")
		if !ok || strings.Contains(base, "/") {
			return "", "", fmt.Errorf("the source disk %s is not directly under its VM's directory", path)
		}
		diskSource = VMDir(s.Name) + "/" + base
		newType = "file"
		newSourceLine = "<source file='" + html.EscapeString(diskSource) + "'/>"
	default:
		return "", "", fmt.Errorf("the source disk %s is not under nvme/vms", strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(oldSource, "<source dev='"), "<source file='"), "'/>"))
	}
	// an appended CD-ROM is IDE's hda, or on a q35 machine, which has no IDE, the first free SATA sdX
	cdrom := cdromTmpl
	if q35 {
		dev := "sda"
		for c := 'a'; c <= 'z' && targets["sd"+string(c)]; c++ {
			dev = "sd" + string(c+1)
		}
		cdrom = strings.Replace(cdrom, "<target dev='hda' bus='ide'/>", "<target dev='"+dev+"' bus='sata'/>", 1)
	}
	// pass 2: the rewrite
	var out []string
	inDisk, inCDROM := false, false
	nth := 0 // the CD-ROM the line is in: the first takes the ISO and boots before the disk, no other boots
	for _, l := range src {
		t := strings.TrimSpace(l)
		ind := indentOf(l)
		switch {
		case strings.HasPrefix(t, "<uuid>"), strings.HasPrefix(t, "<mac address="):
			continue
		case strings.HasPrefix(t, "<name>"):
			out = append(out, ind+"<name>"+name+"</name>", ind+"<uuid>"+html.EscapeString(s.UUID)+"</uuid>")
			continue
		case strings.HasPrefix(t, "<loader"):
			out = append(out, ind+loaderLine)
			continue
		case strings.HasPrefix(t, "<nvram"):
			out = append(out, ind+fmt.Sprintf(nvramLine, html.EscapeString(NVRAMPath(s.Name))))
			continue
		case strings.HasPrefix(t, "<disk ") && strings.Contains(t, "device='disk'"):
			inDisk = true
			out = append(out, ind+"<disk type='"+newType+"' device='disk'>")
			continue
		case inDisk && strings.HasPrefix(t, "<driver ") && newDriver != "":
			out = append(out, ind+newDriver)
			continue
		case inDisk && strings.HasPrefix(t, "<source "):
			out = append(out, ind+newSourceLine)
			continue
		case inDisk && iso != "" && strings.HasPrefix(t, "<boot "):
			continue // the ISO boots first: the disk's boot line is re-emitted as order 2 below
		case inDisk && t == "</disk>":
			inDisk = false
			if iso != "" {
				out = append(out, ind+"  <boot order='2'/>")
			}
			out = append(out, l)
			if iso != "" && cdroms == 0 {
				out = append(out, strings.TrimSuffix(strings.ReplaceAll(strings.ReplaceAll(cdrom, "{{.}}", iso), "<boot order='2'/>", "<boot order='1'/>"), "\n"))
			}
			continue
		case strings.HasPrefix(t, "<disk ") && strings.Contains(t, "device='cdrom'"):
			inCDROM = true
			nth++
		case inCDROM && iso != "" && (nth == 1 && strings.HasPrefix(t, "<source ") || strings.HasPrefix(t, "<boot ")):
			continue
		case inCDROM && iso != "" && nth == 1 && strings.HasPrefix(t, "<target "):
			out = append(out, ind+"<source file='"+iso+"'/>")
		case inCDROM && t == "</disk>":
			inCDROM = false
			if iso != "" && nth == 1 {
				out = append(out, ind+"  <boot order='1'/>")
			}
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n"), diskSource, nil
}
