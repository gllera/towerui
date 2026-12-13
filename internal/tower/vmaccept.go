package tower

import (
	encxml "encoding/xml"
	"fmt"
	"slices"
	"strings"
)

// accepted is how CheckDomainXML accepts an element (onlyAccepted): the attributes it may carry,
// each with the values it may take (nil: any), the value libvirt gives an attribute left out where
// that value would not be accepted, and the values its text may take (nil: any). libvirt keeps
// what an opaque element holds without reading it.
type accepted struct {
	attrs  map[string][]string
	absent map[string]string
	text   []string
	opaque bool
}

// acc accepts an element with the attributes specs name: "cache" takes any value, "type=file|block"
// only those.
func acc(specs ...string) accepted {
	r := accepted{attrs: make(map[string][]string, len(specs))}
	for _, s := range specs {
		name, values, limited := strings.Cut(s, "=")
		r.attrs[name] = nil
		if limited {
			r.attrs[name] = strings.Split(values, "|")
		}
	}
	return r
}

// texts accepts an element whose text is one of values.
func texts(values ...string) accepted { return accepted{text: values} }

// leftOut records the value libvirt gives attr when it is left out.
func (r accepted) leftOut(attr, def string) accepted {
	r.absent = map[string]string{attr: def}
	return r
}

// address is a device's guest address, of each kind Tower's definitions carry: PCI, an IDE or SATA
// drive, a virtio-serial port, a USB port.
var address = acc("type=pci|drive|virtio-serial|usb", "domain", "bus", "slot", "function", "multifunction", "controller", "target", "unit", "port")

// acceptedElems is every element CheckDomainXML accepts, by its path below <domain> ("" is
// <domain> itself): the elements, attributes and values of Tower's own definitions (calls.json),
// towerui's recipe with and without an ISO and its copies, and what libvirt writes back for them
// (an IDE or SATA drive address for the CD-ROM). Wherever a value decides what libvirt or QEMU
// opens or runs (a device's type or model, a mode, a backend, a bridge, a firmware format) only the
// values found there are listed; paths are placed by CheckDomainXML and the policy. Anything else
// is refused: towerui does not write it, and what it does not know it cannot check.
var acceptedElems = func() map[string]accepted {
	m := map[string]accepted{
		"":                           acc("type=kvm"),
		"name":                       {},
		"uuid":                       {},
		"description":                {},
		"metadata":                   {opaque: true},
		"memory":                     acc("unit"),
		"currentMemory":              acc("unit"),
		"memoryBacking":              {},
		"memoryBacking/nosharepages": {},
		"vcpu":                       acc("placement=static"),
		"cputune":                    {},
		"cputune/vcpupin":            acc("vcpu", "cpuset"),
		"cputune/emulatorpin":        acc("cpuset"),
		"cputune/shares":             {},
		"os":                         {},
		"os/type":                    {attrs: acc("arch=x86_64", "machine").attrs, text: []string{"hvm"}},
		// the loader's file and the NVRAM template are CheckDomainXML's firmware rule
		"os/loader":       acc("readonly=yes", "type=pflash", "format=raw"),
		"os/nvram":        acc("template", "templateFormat=raw", "format=raw"),
		"features":        {},
		"features/acpi":   {},
		"features/apic":   {},
		"features/hyperv": acc("mode=custom"),
		"cpu":             acc("mode=host-passthrough", "check=none", "migratable"),
		"cpu/topology":    acc("sockets", "dies", "clusters", "cores", "threads"),
		"cpu/cache":       acc("mode=passthrough"),
		"clock":           acc("offset=utc|localtime"),
		"clock/timer":     acc("name=hpet|hypervclock|pit|rtc", "present", "tickpolicy"),
		"on_poweroff":     texts("destroy", "restart"),
		"on_reboot":       texts("destroy", "restart"),
		"on_crash":        texts("destroy", "restart"),
		"devices":         {},
		// towerOS's QEMU, which libvirt runs as root (CheckDomainXML also counts them)
		"devices/emulator": texts(Emulator),
		// a disk's source is placed by CheckDomainXML and the policy, a CD-ROM's too
		"devices/disk":          acc("type=file|block", "device=disk|cdrom"),
		"devices/disk/driver":   acc("name=qemu", "type=raw", "cache", "io", "discard"),
		"devices/disk/source":   acc("file", "dev"),
		"devices/disk/target":   acc("dev", "bus=virtio|ide|sata"),
		"devices/disk/serial":   {},
		"devices/disk/boot":     acc("order"),
		"devices/disk/readonly": {},
		"devices/disk/address":  address,
		"devices/controller": acc("type=pci|usb|ide|sata|virtio-serial", "index", "ports",
			"model=pci-root|pcie-root|pcie-root-port|pci-bridge|qemu-xhci|ich9-ehci1|ich9-uhci1|ich9-uhci2|ich9-uhci3|none"),
		"devices/controller/model":   acc("name=pcie-root-port|pci-bridge"),
		"devices/controller/target":  acc("chassisNr", "chassis", "port"),
		"devices/controller/master":  acc("startport"),
		"devices/controller/address": address,
		// left out, an interface's type is user networking
		"devices/interface":         acc("type=bridge").leftOut("type", "user"),
		"devices/interface/mac":     acc("address"),
		"devices/interface/source":  acc("bridge=br0"),
		"devices/interface/model":   acc("type=virtio|virtio-net"),
		"devices/interface/driver":  acc("name=vhost", "queues"),
		"devices/interface/address": address,
		// left out, a serial's or console's type is pty
		"devices/serial":              acc("type=pty"),
		"devices/serial/target":       acc("type=isa-serial", "port"),
		"devices/serial/target/model": acc("name=isa-serial"),
		"devices/console":             acc("type=pty"),
		"devices/console/target":      acc("type=serial", "port"),
		// the guest agent's channel, whose socket libvirt places: no <source>
		"devices/channel": acc("type=unix").leftOut("type", "pty"),
		// libvirt builds the socket's path from the name, so it is the guest agent's alone
		"devices/channel/target":  acc("type=virtio", "name=org.qemu.guest_agent.0"),
		"devices/channel/address": address,
		"devices/input":           acc("type=mouse|keyboard|tablet", "bus=ps2|usb"),
		"devices/input/address":   address,
		// the listen addresses are CheckDomainXML's console rule
		"devices/graphics":        acc("type=vnc", "port", "autoport", "listen", "sharePolicy", "passwd"),
		"devices/graphics/listen": acc("type=address", "address"),
		"devices/video":           {},
		"devices/video/model":     acc("type=vga", "vram", "heads", "primary"),
		"devices/video/address":   address,
		// the emulator keeps its state where libvirt places it: no <source>
		"devices/tpm":                 acc("model=tpm-tis|tpm-crb"),
		"devices/tpm/backend":         acc("type=emulator", "version=2.0", "persistent_state"),
		"devices/tpm/backend/profile": acc("name"),
		"devices/audio":               acc("id", "type=none"),
		"devices/memballoon":          acc("model=none"),
		"devices/watchdog":            acc("model=itco", "action=reset"),
		// PCI passthrough (VFIO): the host device is the <source>'s address
		"devices/hostdev":                acc("mode=subsystem", "type=pci", "managed"),
		"devices/hostdev/source":         {},
		"devices/hostdev/source/address": acc("type=pci", "domain", "bus", "slot", "function"),
		"devices/hostdev/driver":         acc("name=vfio"),
		// whether the guest sees the device's option ROM (an iGPU's is off); never a ROM file,
		// which QEMU would read from Tower into the guest
		"devices/hostdev/rom":     acc("bar=on|off"),
		"devices/hostdev/address": address,
	}
	// the Hyper-V enlightenments Desktop 11 has, each on or off, with the value some take
	for _, e := range []string{"relaxed", "vapic", "spinlocks", "vpindex", "runtime", "synic", "stimer", "stimer/direct",
		"reset", "vendor_id", "reenlightenment", "tlbflush", "tlbflush/direct", "tlbflush/extended", "ipi", "emsr_bitmap", "xmm_input"} {
		m["features/hyperv/"+e] = acc("state=on|off", "retries", "value")
	}
	return m
}()

// elemName names an element by its path below <domain>, as the messages do: "<devices><rom>".
func elemName(path []string) string {
	if len(path) == 0 {
		return "<domain>"
	}
	return "<" + strings.Join(path, "><") + ">"
}

// onlyAccepted refuses an element, an attribute or a value outside acceptedElems, an element or
// attribute in a namespace (a namespace declaration is fine), and text an element may not hold.
// What a <metadata> holds is libvirt's opaque store and is not walked (readsAlike still walks it).
// It reads up to the end of the root element, as readsAlike does.
func onlyAccepted(xml string) error {
	const edit = "; edit it on Tower with virsh"
	dec := encxml.NewDecoder(strings.NewReader(xml))
	var path []string // the open elements' local names below <domain>
	var texts []*strings.Builder
	var rules []accepted
	depth, opaque := 0, 0 // opaque counts the open elements inside an opaque one, itself included
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case encxml.StartElement:
			if opaque > 0 {
				opaque++
				continue
			}
			if depth > 0 {
				path = append(path, t.Name.Local)
			}
			depth++
			name := elemName(path)
			if t.Name.Space != "" {
				return fmt.Errorf("%s is in a namespace, which towerui does not accept%s", name, edit)
			}
			rule, ok := acceptedElems[strings.Join(path, "/")]
			if !ok {
				return fmt.Errorf("%s is not an element towerui accepts%s", name, edit)
			}
			seen := map[string]bool{}
			for _, at := range t.Attr {
				switch {
				case at.Name.Space == "xmlns", at.Name.Space == "" && at.Name.Local == "xmlns":
					continue
				case at.Name.Space != "":
					return fmt.Errorf("%s has %s under a namespace prefix, which towerui does not accept%s", name, at.Name.Local, edit)
				}
				values, ok := rule.attrs[at.Name.Local]
				switch {
				case !ok:
					return fmt.Errorf("%s has %s=, which towerui does not accept%s", name, at.Name.Local, edit)
				case values != nil && !slices.Contains(values, at.Value):
					return fmt.Errorf("%s %s='%s' is not a value towerui accepts%s", name, at.Name.Local, at.Value, edit)
				}
				seen[at.Name.Local] = true
			}
			for attr, def := range rule.absent {
				if !seen[attr] && !slices.Contains(rule.attrs[attr], def) {
					return fmt.Errorf("%s without %s= is %s='%s' to libvirt, which towerui does not accept%s", name, attr, attr, def, edit)
				}
			}
			if rule.opaque {
				opaque = 1
			}
			rules, texts = append(rules, rule), append(texts, &strings.Builder{})
		case encxml.CharData:
			if opaque == 0 && len(texts) > 0 {
				texts[len(texts)-1].Write(t)
			}
		case encxml.EndElement:
			if opaque > 1 {
				opaque--
				continue
			}
			opaque = 0
			rule, text := rules[len(rules)-1], texts[len(texts)-1].String()
			if rule.text != nil && !slices.Contains(rule.text, text) {
				return fmt.Errorf("%s holds %q, which is not a value towerui accepts%s", elemName(path), text, edit)
			}
			rules, texts = rules[:len(rules)-1], texts[:len(texts)-1]
			if depth--; depth == 0 {
				return nil
			}
			path = path[:len(path)-1]
		}
	}
}
