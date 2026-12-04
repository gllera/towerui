package tower

import (
	"maps"
	"testing"
)

// readElems holds every element ParseDomainXML reads, each step of an a>b field included: the
// ones encoding/xml keeps the last of (read once) and the ones it reads by their text.
func TestReadElems(t *testing.T) {
	want := map[string]elemRead{
		"":                               {once: true},
		"name":                           {once: true, text: true},
		"uuid":                           {once: true, text: true},
		"memory":                         {once: true, text: true},
		"vcpu":                           {once: true, text: true},
		"os":                             {once: true},
		"os/nvram":                       {once: true, text: true},
		"os/nvram/source":                {},
		"os/varstore":                    {once: true},
		"os/kernel":                      {once: true, text: true},
		"os/initrd":                      {once: true, text: true},
		"os/dtb":                         {once: true, text: true},
		"cputune":                        {},
		"cputune/vcpupin":                {},
		"devices":                        {},
		"devices/emulator":               {text: true},
		"devices/disk":                   {},
		"devices/disk/source":            {},
		"devices/disk/target":            {once: true},
		"devices/graphics":               {},
		"devices/graphics/listen":        {},
		"devices/hostdev":                {},
		"devices/hostdev/source":         {once: true},
		"devices/hostdev/source/address": {once: true},
		"devices/serial":                 {},
		"devices/serial/source":          {},
		"devices/parallel":               {},
		"devices/parallel/source":        {},
		"devices/console":                {},
		"devices/console/source":         {},
		"devices/channel":                {},
		"devices/channel/source":         {},
		"devices/redirdev":               {},
		"devices/redirdev/source":        {},
		"devices/smartcard":              {},
		"devices/smartcard/source":       {},
		"devices/rng":                    {},
		"devices/rng/backend":            {once: true},
		"devices/rng/backend/source":     {},
		"devices/interface":              {},
		"devices/interface/portForward":  {},
		"devices/filesystem":             {},
		"devices/filesystem/source":      {},
		"devices/filesystem/target":      {once: true},
		"devices/filesystem/binary":      {},
		"devices/serial/log":             {},
		"devices/parallel/log":           {},
		"devices/console/log":            {},
		"devices/channel/log":            {},
		"devices/redirdev/log":           {},
		"devices/smartcard/log":          {},
		"devices/rng/backend/log":        {},
		"devices/interface/source":       {},
		"devices/interface/source/local": {},
		"devices/interface/script":       {},
		"devices/interface/downscript":   {},
		"devices/audio":                  {},
		"devices/memory":                 {},
		"devices/memory/source":          {},
		"devices/memory/source/path":     {text: true},
		"devices/input":                  {},
		"devices/input/source":           {},
		"devices/tpm":                    {},
		"devices/tpm/backend":            {once: true},
		"os/loader":                      {once: true, text: true},
		"os/acpi":                        {},
		"os/acpi/table":                  {},
		"sysinfo":                        {},
		"sysinfo/entry":                  {},
	}
	if !maps.Equal(readElems, want) {
		t.Fatalf("readElems %v\nwant %v", readElems, want)
	}
}

// readAttrs holds every attribute ParseDomainXML reads, so that an xmlns: declaration named like
// any of them is refused, the nested ones (a disk's source, a hostdev's address) included.
func TestReadAttrs(t *testing.T) {
	for _, a := range []string{"unit", "vcpu", "cpuset", "type", "device", "file", "dev", "listen", "address", "domain", "bus", "slot", "function", "host", "dir", "name",
		"path", "readonly", "template", "mode"} {
		if !readAttrs[a] {
			t.Errorf("readAttrs lacks %q: %v", a, readAttrs)
		}
	}
	for _, a := range []string{"uuid", "memory", "source", "qemu", "y"} {
		if readAttrs[a] {
			t.Errorf("readAttrs has %q, which towerui reads as no attribute", a)
		}
	}
}
