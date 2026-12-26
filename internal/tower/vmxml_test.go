package tower_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner/runnertest"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

func puckFull(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/dumpxml-puck-full.xml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCheckDomainXML(t *testing.T) {
	x := puckFull(t)
	vm, err := tower.CheckDomainXML(x)
	if err != nil || vm.Name != "puck" || len(vm.Hostdevs) != 3 {
		t.Fatalf("puck: %v %+v", err, vm)
	}
	emu := "<emulator>/usr/bin/qemu-system-x86_64</emulator>"
	bad := map[string]struct{ xml, want string }{
		"other emulator": {strings.Replace(x, emu, "<emulator>/usr/local/bin/qemu</emulator>", 1), "<emulator>"},
		"two emulators":  {strings.Replace(x, emu, emu+"\n    "+emu, 1), "2 <emulator>"},
		"0.0.0.0":        {strings.Replace(x, "</devices>", "<graphics type='vnc' port='-1' listen='0.0.0.0'/>\n  </devices>", 1), "0.0.0.0"},
		"mnt/user":       {strings.Replace(x, "<memballoon model='none'/>", "<disk type='file' device='cdrom'><source file='/mnt/user/isos/x.iso'/><target dev='hda' bus='ide'/></disk>", 1), "/mnt/user/"},
		"qxl":            {strings.Replace(x, "</devices>", "<video><model type='qxl' vram='65536'/></video>\n  </devices>", 1), "qxl"},
		"websocket":      {strings.Replace(x, "</devices>", "<graphics type='vnc' port='-1' websocket='-1' listen='127.0.0.1'/>\n  </devices>", 1), "websocket"},
		"no name":        {strings.Replace(x, "<name>puck</name>", "", 1), "name"},
	}
	refuses(t, bad)
}

func TestBlankXML(t *testing.T) {
	x := tower.BlankXML(tower.BlankSpec{Name: "ui-test", MemoryGiB: 4, VCPUs: 2, ISO: "/mnt/hdd/isos/u.iso"})
	vm, err := tower.CheckDomainXML(x)
	if err != nil {
		t.Fatalf("%v\n%s", err, x)
	}
	if vm.Name != "ui-test" || vm.MemoryKiB != 4<<20 || vm.VCPUs != 2 || len(vm.Pins) != 0 || len(vm.Hostdevs) != 0 {
		t.Fatalf("parsed %+v", vm)
	}
	wantDisks := []tower.Disk{{Device: "disk", Source: "/dev/zvol/nvme/vms/ui-test/disk0", Target: "vda"}, {Device: "cdrom", Source: "/mnt/hdd/isos/u.iso", Target: "hda"}}
	if len(vm.Disks) != 2 || vm.Disks[0] != wantDisks[0] || vm.Disks[1] != wantDisks[1] {
		t.Fatalf("disks %+v", vm.Disks)
	}
	for _, want := range []string{
		"<loader readonly='yes' type='pflash' format='raw'>/usr/share/OVMF/OVMF_CODE.fd</loader>",
		"<nvram template='/usr/share/OVMF/OVMF_VARS.fd' templateFormat='raw' format='raw'>/etc/libvirt/qemu/nvram/ui-test_VARS.fd</nvram>",
		"<source bridge='br0'/>", "listen='127.0.0.1'", "<model type='vga' vram='16384' heads='1' primary='yes'/>",
		"<tpm model='tpm-tis'>", "<memballoon model='none'/>", "<boot order='2'/>", "machine='pc-i440fx-9.1'",
		"<cpu mode='host-passthrough' check='none' migratable='off'>",
	} {
		if !strings.Contains(x, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, no := range []string{"<uuid>", "<mac ", "<hostdev", "<cputune>", "<address type='pci'"} {
		if strings.Contains(x, no) {
			t.Errorf("unexpected %s", no)
		}
	}
}

func TestBlankXMLNoISO(t *testing.T) {
	x := tower.BlankXML(tower.BlankSpec{Name: "ui-test", MemoryGiB: 1, VCPUs: 1})
	if strings.Contains(x, "device='cdrom'") || strings.Contains(x, "<boot order='2'/>") {
		t.Fatalf("has a cdrom:\n%s", x)
	}
	if _, err := tower.CheckDomainXML(x); err != nil {
		t.Fatal(err)
	}
}

func TestBlankXMLEscapes(t *testing.T) {
	x := tower.BlankXML(tower.BlankSpec{Name: "a&b", MemoryGiB: 1, VCPUs: 1, ISO: "/mnt/hdd/isos/a'b.iso"})
	if !strings.Contains(x, "<name>a&amp;b</name>") || !strings.Contains(x, "a&#39;b.iso") || strings.Contains(x, "a'b.iso") {
		t.Fatalf("not escaped:\n%s", x)
	}
}

func puckV2(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/real/dumpxml-puck.v2.xml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// puckV2OnTowerOS is puck.v2's definition from its previous host with the firmware towerOS ships: that host's
// loader (/usr/share/qemu/ovmf-x64/) is no file on towerOS, and CheckDomainXML refuses a loader
// outside /usr/share/OVMF/ (TestCheckDomainXMLRefusesHostAccess); CopyXML writes these lines.
func puckV2OnTowerOS(t *testing.T) string {
	t.Helper()
	x := puckV2(t)
	for old, new := range map[string]string{
		"<loader readonly='yes' type='pflash' format='raw'>/usr/share/qemu/ovmf-x64/OVMF_CODE-pure-efi-tpm.fd</loader>": "<loader readonly='yes' type='pflash' format='raw'>/usr/share/OVMF/OVMF_CODE.fd</loader>",
	} {
		if !strings.Contains(x, old) {
			t.Fatalf("puck.v2's definition has no %q", old)
		}
		x = strings.Replace(x, old, new, 1)
	}
	if _, err := tower.CheckDomainXML(puckV2(t)); err == nil || !strings.Contains(err.Error(), "is not under /usr/share/OVMF/") {
		t.Fatalf("puck.v2 with its previous host's loader: %v", err)
	}
	return x
}

const emptyCDROM = `    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <target dev='hda' bus='ide'/>
      <readonly/>
    </disk>
`

func TestCopyXMLZvol(t *testing.T) {
	x, disk, err := tower.CopyXML(tower.CopySpec{Name: "puck-next", UUID: "11111111-2222-4333-8444-555555555555", SourceXML: puckFull(t)})
	if err != nil {
		t.Fatal(err)
	}
	if disk != "/dev/zvol/nvme/vms/puck-next/disk0" {
		t.Fatalf("disk %q", disk)
	}
	if !strings.Contains(x, "  <name>puck-next</name>\n  <uuid>11111111-2222-4333-8444-555555555555</uuid>\n") {
		t.Fatalf("name/uuid:\n%s", x)
	}
	for _, want := range []string{
		"<loader readonly='yes' type='pflash' format='raw'>/usr/share/OVMF/OVMF_CODE.fd</loader>",
		"<nvram template='/usr/share/OVMF/OVMF_VARS.fd' templateFormat='raw' format='raw'>/etc/libvirt/qemu/nvram/puck-next_VARS.fd</nvram>",
		"<disk type='block' device='disk'>\n      <driver name='qemu' type='raw' cache='none' io='native' discard='unmap'/>\n      <source dev='/dev/zvol/nvme/vms/puck-next/disk0'/>",
		"<address domain='0x0000' bus='0x01' slot='0x00' function='0x0'/>",
	} {
		if !strings.Contains(x, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, no := range []string{"<mac address", "<metadata>", "<description>", "81efe34f", "puck_VARS", "device='cdrom'"} {
		if strings.Contains(x, no) {
			t.Errorf("unexpected %s", no)
		}
	}
	if strings.Count(x, "<uuid>") != 1 {
		t.Errorf("%d uuid lines", strings.Count(x, "<uuid>"))
	}
	vm, err := tower.CheckDomainXML(x)
	if err != nil || len(vm.Hostdevs) != 3 || vm.Name != "puck-next" {
		t.Fatalf("check: %v %+v", err, vm)
	}
}

func TestCopyXMLFileDisk(t *testing.T) {
	x, disk, err := tower.CopyXML(tower.CopySpec{Name: "puck-next", UUID: "u", SourceXML: puckV2(t)})
	if err != nil {
		t.Fatal(err)
	}
	if disk != "/mnt/nvme/vms/puck-next/vdisk1.img" {
		t.Fatalf("disk %q", disk)
	}
	want := "<disk type='file' device='disk'>\n      <driver name='qemu' type='raw' cache='writeback' discard='unmap'/>\n      <source file='/mnt/nvme/vms/puck-next/vdisk1.img'/>"
	if !strings.Contains(x, want) {
		t.Fatalf("file disk not rewritten:\n%s", x)
	}
	// pre-R148 firmware lines are canonicalised, not just renamed
	if strings.Contains(x, "pure-efi") || !strings.Contains(x, "<nvram template='/usr/share/OVMF/OVMF_VARS.fd' templateFormat='raw' format='raw'>/etc/libvirt/qemu/nvram/puck-next_VARS.fd</nvram>") {
		t.Fatalf("firmware lines:\n%s", x)
	}
	if strings.Contains(x, "<metadata>") || strings.Contains(x, "<description>") || strings.Contains(x, "<mac address") {
		t.Fatal("metadata, description or mac kept")
	}
}

func TestCopyXMLFillsEmptyCDROM(t *testing.T) {
	src := strings.Replace(puckFull(t), "    <controller type='pci' index='0' model='pci-root'/>\n", emptyCDROM+"    <controller type='pci' index='0' model='pci-root'/>\n", 1)
	x, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: "u", ISO: "/mnt/hdd/isos/u.iso", SourceXML: src})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(x, "device='cdrom'") != 1 || !strings.Contains(x, "<target dev='hda' bus='ide'/>") {
		t.Fatalf("cdrom blocks:\n%s", x)
	}
	if !strings.Contains(x, "<driver name='qemu' type='raw'/>\n      <source file='/mnt/hdd/isos/u.iso'/>\n      <target dev='hda' bus='ide'/>") {
		t.Fatalf("source not filled:\n%s", x)
	}
	// an existing source is replaced
	src2 := strings.Replace(src, "<driver name='qemu' type='raw'/>\n      <target dev='hda'", "<driver name='qemu' type='raw'/>\n      <source file='/mnt/hdd/isos/old.iso'/>\n      <target dev='hda'", 1)
	x2, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: "u", ISO: "/mnt/hdd/isos/u.iso", SourceXML: src2})
	if err != nil || strings.Contains(x2, "old.iso") || strings.Count(x2, "u.iso") != 1 {
		t.Fatalf("replace: %v\n%s", err, x2)
	}
	// no ISO: the block is left as is
	x3, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: "u", SourceXML: src2})
	if err != nil || !strings.Contains(x3, "old.iso") {
		t.Fatalf("keep: %v\n%s", err, x3)
	}
}

// With two CD-ROMs (a Windows VM keeps its drivers' ISO in the second) only the first takes the
// ISO and boots first; the second keeps its own and boots no more, since libvirt refuses a boot order
// used twice.
func TestCopyXMLFillsOnlyTheFirstCDROM(t *testing.T) {
	const ctl = "    <controller type='pci' index='0' model='pci-root'/>\n"
	first := strings.Replace(emptyCDROM, "<readonly/>", "<readonly/>\n      <boot order='2'/>", 1)
	second := strings.Replace(emptyCDROM, "      <target dev='hda' bus='ide'/>", "      <source file='/mnt/hdd/isos/virtio.iso'/>\n      <target dev='hdb' bus='ide'/>", 1)
	second = strings.Replace(second, "<readonly/>", "<readonly/>\n      <boot order='3'/>", 1)
	src := strings.Replace(puckFull(t), ctl, first+second+ctl, 1)
	x, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: "11111111-2222-4333-8444-555555555555", ISO: "/mnt/hdd/isos/u.iso", SourceXML: src})
	if err != nil {
		t.Fatal(err)
	}
	vm, err := tower.CheckDomainXML(x)
	if err != nil {
		t.Fatal(err)
	}
	var cds []string
	for _, d := range vm.Disks {
		if d.Device == "cdrom" {
			cds = append(cds, d.Target+" "+d.Source)
		}
	}
	if !slices.Equal(cds, []string{"hda /mnt/hdd/isos/u.iso", "hdb /mnt/hdd/isos/virtio.iso"}) {
		t.Errorf("the CD-ROMs are %q", cds)
	}
	if strings.Count(x, "<boot order='1'/>") != 1 || strings.Count(x, "<boot order=") != 2 {
		t.Errorf("the boot orders:\n%s", x)
	}
	// no ISO: both are left as they are
	if x, _, err = tower.CopyXML(tower.CopySpec{Name: "n", UUID: "u", SourceXML: src}); err != nil || strings.Count(x, "<boot order=") != 3 || !strings.Contains(x, "virtio.iso") {
		t.Errorf("without an ISO: %v\n%s", err, x)
	}
}

func TestCopyXMLAppendsCDROM(t *testing.T) {
	x, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: "u", ISO: "/mnt/hdd/isos/u.iso", SourceXML: puckFull(t)})
	if err != nil {
		t.Fatal(err)
	}
	want := "    </disk>\n    <disk type='file' device='cdrom'>\n      <driver name='qemu' type='raw'/>\n      <source file='/mnt/hdd/isos/u.iso'/>\n      <target dev='hda' bus='ide'/>\n      <readonly/>\n      <boot order='1'/>\n    </disk>\n"
	if !strings.Contains(x, want) {
		t.Fatalf("cdrom not appended after the disk:\n%s", x)
	}
	vm, err := tower.CheckDomainXML(x)
	if err != nil || len(vm.Disks) != 2 || vm.Disks[1].Source != "/mnt/hdd/isos/u.iso" {
		t.Fatalf("%v %+v", err, vm.Disks)
	}
}

// A <description> goes whole, on however many lines libvirt prints it.
func TestCopyXMLDropsADescriptionOfSeveralLines(t *testing.T) {
	const uuid = "11111111-2222-4333-8444-555555555555"
	full := puckFull(t)
	for _, desc := range []string{"  <description>Remark\n  &lt;name&gt;two\nlast line</description>\n", "  <description>Remark\n</description>\n", "  <description>Remark</description>\n"} {
		x, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: uuid, SourceXML: strings.Replace(full, "  <memory ", desc+"  <memory ", 1)})
		if err != nil {
			t.Fatal(err)
		}
		if vm, err := tower.CheckDomainXML(x); err != nil || vm.Name != "n" || vm.UUID != uuid || strings.Contains(x, "Remark") || strings.Contains(x, "last line") {
			t.Errorf("%q: %v %+v\n%.300s", desc, err, vm, x)
		}
	}
}

// The metadata goes whole, whatever is in it: an element of that name of its own, on one line or on
// several, what reads as a line of the definition, or a comment.
func TestCopyXMLDropsMetadataWhateverItHolds(t *testing.T) {
	const uuid = "11111111-2222-4333-8444-555555555555"
	full := puckFull(t)
	for name, in := range map[string]string{
		"nested, one line":      "      <metadata>z</metadata>\n",
		"nested, several lines": "      <metadata>\n        <y/>\n      </metadata>\n",
		"nested, prefixed":      "      <x:metadata xmlns:x='http://x/'>z</x:metadata>\n",
		"a disk":                "      <disk type='file' device='disk'>\n        <source file='/mnt/nvme/vms/x/x.img'/>\n      </disk>\n      <loader>x</loader>\n",
		"a comment":             "      <!-- </metadata> -->\n",
	} {
		meta := "  <metadata>\n    <x xmlns='http://a/'>\n" + in + "      <left/>\n    </x>\n  </metadata>\n"
		x, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: uuid, SourceXML: strings.Replace(full, "  <memory ", meta+"  <memory ", 1)})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if vm, err := tower.CheckDomainXML(x); err != nil || vm.Name != "n" || strings.Contains(x, "http://a/") || strings.Contains(x, "left") || strings.Contains(x, "metadata") {
			t.Errorf("%s: %v %+v\n%.400s", name, err, vm, x)
		}
	}
	plain, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: uuid, SourceXML: full})
	if err != nil {
		t.Fatal(err)
	}
	oneLine := strings.Replace(full, "  <memory ", "  <metadata><x xmlns='http://a/'/></metadata>\n  <description>a\nb</description>\n  <memory ", 1)
	if x, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: uuid, SourceXML: oneLine}); err != nil || x != plain {
		t.Errorf("%v: the rest of the definition is not as without them:\n%.400s", err, x)
	}
}

// A file disk's name is read as XML has it and written back the same: an & in it is one &.
func TestCopyXMLFileDiskWithAnEntityInItsName(t *testing.T) {
	src := strings.ReplaceAll(puckV2(t), "vdisk1.img", "R&amp;D&apos;s.img")
	x, disk, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: "11111111-2222-4333-8444-555555555555", SourceXML: src})
	if err != nil || disk != "/mnt/nvme/vms/n/R&D's.img" {
		t.Fatalf("%v: the disk is %q", err, disk)
	}
	if vm, err := tower.CheckDomainXML(x); err != nil || vm.DiskSources()[0] != disk {
		t.Fatalf("%v: the definition has %q, want %q", err, vm.DiskSources(), disk)
	}
}

func TestCopyXMLRefusals(t *testing.T) {
	full := puckFull(t)
	diskBlock := full[strings.Index(full, "    <disk type='block'") : strings.Index(full, "    </disk>\n")+len("    </disk>\n")]
	cases := map[string]struct{ xml, want string }{
		"two disks": {strings.Replace(full, diskBlock, diskBlock+diskBlock, 1), "2 disks"},
		"no disk":   {strings.Replace(full, diskBlock, "", 1), "0 disks"},
		"hdd disk":  {strings.Replace(full, "/dev/zvol/nvme/vms/puck/disk0", "/mnt/hdd/x.img", 1), "/mnt/hdd/x.img"},
		"two nvram": {strings.Replace(full, "</nvram>\n", "</nvram>\n    <nvram>/x</nvram>\n", 1), "<nvram>"},
	}
	for k, c := range cases {
		if _, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: "u", SourceXML: c.xml}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", k, err, c.want)
		}
	}
}

// An ISO chosen for a copy must boot before the cloned disk, which already holds a bootable OS.
func TestCopyXMLBootsISO(t *testing.T) {
	full := puckFull(t)
	empty := strings.Replace(full, "    <controller type='pci' index='0' model='pci-root'/>\n", emptyCDROM+"    <controller type='pci' index='0' model='pci-root'/>\n", 1)
	for name, src := range map[string]string{"appended": full, "filled": empty} {
		x, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: "u", ISO: "/mnt/hdd/isos/u.iso", SourceXML: src})
		if err != nil {
			t.Fatal(err)
		}
		cd := x[strings.Index(x, "device='cdrom'"):]
		cd = cd[:strings.Index(cd, "</disk>")]
		if !strings.Contains(cd, "<boot order='1'/>") {
			t.Errorf("%s: the CD-ROM does not boot first:\n%s", name, cd)
		}
		disk := x[strings.Index(x, "device='disk'"):]
		disk = disk[:strings.Index(disk, "</disk>")]
		if !strings.Contains(disk, "<boot order='2'/>") || strings.Contains(disk, "<boot order='1'/>") {
			t.Errorf("%s: the disk is not second:\n%s", name, disk)
		}
		if strings.Count(x, "<boot order=") != 2 {
			t.Errorf("%s: %d boot lines", name, strings.Count(x, "<boot order="))
		}
	}
	// without an ISO the source's boot order is untouched
	x, _, _ := tower.CopyXML(tower.CopySpec{Name: "n", UUID: "u", SourceXML: full})
	if strings.Count(x, "<boot order='1'/>") != 1 || strings.Contains(x, "<boot order='2'/>") {
		t.Fatalf("no ISO: boot order changed:\n%s", x)
	}
}

func TestCheckDomainXMLReadsUUIDAndNVRAM(t *testing.T) {
	vm, err := tower.CheckDomainXML(puckFull(t))
	if err != nil || vm.UUID != "81efe34f-ffc2-47b3-acab-d6e3a5ab0430" || vm.NVRAM != "/etc/libvirt/qemu/nvram/puck_VARS.fd" {
		t.Fatalf("%v %+v", err, vm)
	}
	// libvirt takes the first <name>/<uuid>; towerui must not be fooled by a second one
	two := strings.Replace(puckFull(t), "</uuid>\n", "</uuid>\n  <uuid>00000000-0000-4000-8000-000000000000</uuid>\n", 1)
	if _, err := tower.CheckDomainXML(two); err == nil || !strings.Contains(err.Error(), "<uuid>") {
		t.Fatalf("two uuids: %v", err)
	}
	twoNames := strings.Replace(puckFull(t), "<name>puck</name>\n", "<name>gateway</name>\n  <name>puck</name>\n", 1)
	if _, err := tower.CheckDomainXML(twoNames); err == nil || !strings.Contains(err.Error(), "<name>") {
		t.Fatalf("two names: %v", err)
	}
	blank := tower.BlankXML(tower.BlankSpec{Name: "x", MemoryGiB: 1, VCPUs: 1})
	if vm, err := tower.CheckDomainXML(blank); err != nil || vm.UUID != "" || vm.NVRAM != "/etc/libvirt/qemu/nvram/x_VARS.fd" {
		t.Fatalf("blank: %v %+v", err, vm)
	}
}

// A syntax error names the line, never the text around it (a VNC password may be there).
func TestCheckDomainXMLSyntaxErrorHidesText(t *testing.T) {
	bad := strings.Replace(puckFull(t), "</devices>", "<graphics type='vnc' passwd='s3&dor3'/>\n  </devices>", 1)
	_, err := tower.CheckDomainXML(bad)
	if err == nil || strings.Contains(err.Error(), "dor3") || !strings.Contains(err.Error(), "line") {
		t.Fatalf("err %v", err)
	}
}

// refuses checks that CheckDomainXML refuses each case's xml with an error that holds its want.
func refuses(t *testing.T, cases map[string]struct{ xml, want string }) {
	t.Helper()
	for k, c := range cases {
		if _, err := tower.CheckDomainXML(c.xml); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error containing %q", k, err, c.want)
		}
	}
}

// refusedAsUnknown checks that CheckDomainXML refuses x as an element, attribute or value towerui
// does not accept (onlyAccepted): a shape the rule named passes, the allowlist does not.
func refusedAsUnknown(t *testing.T, name, x string) {
	t.Helper()
	if _, err := tower.CheckDomainXML(x); err == nil || (!strings.Contains(err.Error(), "towerui accepts; edit it on Tower with virsh") &&
		!strings.Contains(err.Error(), "towerui does not accept; edit it on Tower with virsh")) {
		t.Errorf("%s: got %v, want a refusal as an element, attribute or value towerui does not accept", name, err)
	}
}

// withDevice puts dev into puck's definition, before its last device (the memballoon).
func withDevice(t *testing.T, dev string) string {
	t.Helper()
	return strings.Replace(puckFull(t), "    <memballoon model='none'/>\n", "    "+dev+"\n    <memballoon model='none'/>\n", 1)
}

// The console (VNC or SPICE) listens on loopback, a socket or nothing: an address is parsed out of
// the listen attribute and every <listen>, so '::', a LAN address or a libvirt network cannot slip
// past the 0.0.0.0 test.
func TestCheckDomainXMLConsoleListen(t *testing.T) {
	for k, dev := range map[string]string{
		"listen ::":             "<graphics type='vnc' port='-1' autoport='yes' listen='::'/>",
		"listen LAN":            "<graphics type='vnc' port='-1' autoport='yes' listen='192.0.2.2'/>",
		"listen element ::":     "<graphics type='vnc' port='-1' autoport='yes'><listen type='address' address='::'/></graphics>",
		"listen element [::]":   "<graphics type='vnc' port='-1' autoport='yes'><listen type='address' address='[::]'/></graphics>",
		"spice LAN":             "<graphics type='spice' autoport='yes' listen='192.0.2.2'/>",
		"spice element LAN":     "<graphics type='spice' autoport='yes'><listen type='address' address='192.0.2.2'/></graphics>",
		"network":               "<graphics type='vnc' port='-1' autoport='yes'><listen type='network' network='default'/></graphics>",
		"loopback then LAN":     "<graphics type='vnc' port='-1' listen='127.0.0.1'><listen type='address' address='192.0.2.2'/></graphics>",
		"second console on LAN": "<graphics type='vnc' listen='127.0.0.1'/>\n    <graphics type='spice' listen='192.0.2.4'/>",
		"unknown listen type":   "<graphics type='vnc' port='-1' autoport='yes'><listen type='bogus'/></graphics>",
	} {
		if _, err := tower.CheckDomainXML(withDevice(t, dev)); err == nil || !strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("%s: got %v, want a refusal naming 127.0.0.1", k, err)
		}
	}
	for k, dev := range map[string]string{
		"listen 127.0.0.1": "<graphics type='vnc' port='-1' autoport='yes' listen='127.0.0.1'><listen type='address' address='127.0.0.1'/></graphics>",
		"listen ::1":       "<graphics type='vnc' port='-1' autoport='yes' listen='::1'/>",
		"listen localhost": "<graphics type='vnc' autoport='yes' listen='localhost'/>",
		"no listen":        "<graphics type='vnc' port='-1' autoport='yes'/>",
		"libvirt default":  "<graphics type='vnc' port='-1' autoport='yes'><listen type='address'/></graphics>",
	} {
		if _, err := tower.CheckDomainXML(withDevice(t, dev)); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	// a listen on a socket or none is refused by the listen rule, which accepts only an address
	for k, dev := range map[string]string{
		"socket":         "<graphics type='vnc'><listen type='socket' socket='/run/libvirt/qemu/puck.vnc'/></graphics>",
		"socket default": "<graphics type='vnc'><listen type='socket'/></graphics>",
		"none":           "<graphics type='vnc'><listen type='none'/></graphics>",
	} {
		if _, err := tower.CheckDomainXML(withDevice(t, dev)); err == nil || !strings.Contains(err.Error(), "the console must listen on 127.0.0.1") {
			t.Errorf("%s: got %v, want a refusal naming 127.0.0.1", k, err)
		}
	}
	// SPICE on loopback passes the listen rule, but it is not what towerui writes
	for k, dev := range map[string]string{
		"spice":        "<graphics type='spice' autoport='yes' listen='localhost'/>",
		"a vnc socket": "<graphics type='vnc' socket='/mnt/hdd/backups/x.sock'/>",
	} {
		refusedAsUnknown(t, k, withDevice(t, dev))
	}
}

// Every rule on a VM's disks keys on device='disk' and the path libvirt opens for it: any other
// device kind, a disk towerui cannot place on a dataset, and a disk that could be read two ways
// are refused rather than skipped.
func TestCheckDomainXMLDisks(t *testing.T) {
	for k, c := range map[string]struct{ dev, want string }{
		"lun on the replica":    {"<disk type='block' device='lun'><source dev='/dev/zvol/hdd/backups/nvme/vms/puck/disk0'/><target dev='sdb' bus='scsi'/></disk>", `device="lun"`},
		"floppy on the replica": {"<disk type='block' device='floppy'><source dev='/dev/zvol/hdd/backups/nvme/vms/puck/disk0'/><target dev='fda' bus='fdc'/></disk>", `device="floppy"`},
		"no device":             {"<disk type='file'><source file='/mnt/hdd/backups/x.img'/><target dev='vdb' bus='virtio'/></disk>", `device=""`},
		"volume":                {"<disk type='volume' device='disk'><source pool='backups' volume='x'/><target dev='vdb' bus='virtio'/></disk>", `vdb is type="volume"`},
		"network":               {"<disk type='network' device='disk'><source protocol='nbd' name='x'><host name='192.0.2.4' port='10809'/></source><target dev='vdb' bus='virtio'/></disk>", `vdb is type="network"`},
		"no source":             {"<disk type='file' device='disk'><target dev='vdb' bus='virtio'/></disk>", "vdb has no <source file=...>"},
		// a decoy attribute libvirt ignores is not where the disk is
		"volume with a decoy file":       {"<disk type='volume' device='disk'><source pool='backups' volume='x' file='/mnt/nvme/vms/puck/x.img'/><target dev='vdb' bus='virtio'/></disk>", `vdb is type="volume"`},
		"network with a decoy file":      {"<disk type='network' device='disk'><source protocol='nbd' name='x' file='/mnt/nvme/vms/puck/x.img'><host name='192.0.2.4' port='10809'/></source><target dev='vdb' bus='virtio'/></disk>", `vdb is type="network"`},
		"dir":                            {"<disk type='dir' device='disk'><source dir='/mnt/hdd/backups/nvme'/><target dev='vdb' bus='virtio'/></disk>", `vdb is type="dir"`},
		"no type":                        {"<disk device='disk'><source file='/mnt/nvme/vms/puck/x.img'/><target dev='vdb' bus='virtio'/></disk>", `vdb is type=""`},
		"file and dev":                   {"<disk type='block' device='disk'><source file='/mnt/nvme/vms/Desktop 11/vdisk1.img' dev='/dev/zvol/hdd/backups/nvme/vms/puck/disk0'/><target dev='vdb' bus='virtio'/></disk>", "disk vdb's <source> has both file and dev"},
		"two sources":                    {"<disk type='file' device='disk'><source file='/mnt/hdd/backups/nvme/x.img'/><source file='/mnt/nvme/vms/puck/x.img'/><target dev='vdb' bus='virtio'/></disk>", "disk vdb has 2 <source> elements"},
		"a second source in a namespace": {"<disk type='file' device='disk'><source file='/mnt/hdd/backups/nvme/x.img'/><y:source xmlns:y='urn:x' file='/mnt/nvme/vms/puck/x.img'/><target dev='vdb' bus='virtio'/></disk>", "<source> in <disk> is in a namespace"},
		"cdrom with two sources":         {"<disk type='file' device='cdrom'><source file='/mnt/hdd/isos/u.iso'/><source file='/mnt/hdd/isos/v.iso'/><target dev='hdb' bus='ide'/></disk>", "cdrom hdb has 2 <source> elements"},
		"block disk with a file":         {"<disk type='block' device='disk'><source file='/mnt/nvme/vms/puck/x.img'/><target dev='vdb' bus='virtio'/></disk>", "vdb has no <source dev=...>"},
		// a CD-ROM is an ISO file, which the policy places on a dataset
		"network cdrom":        {"<disk type='network' device='cdrom'><source protocol='https' name='/u.iso'><host name='example.org'/></source><target dev='hdb' bus='ide'/><readonly/></disk>", `cdrom hdb is type="network"`},
		"block cdrom":          {"<disk type='block' device='cdrom'><source dev='/dev/nvme0n1'/><target dev='hdb' bus='ide'/><readonly/></disk>", `cdrom hdb is type="block"`},
		"file disk with a dev": {"<disk type='file' device='disk'><source dev='/dev/zvol/nvme/vms/puck/disk1'/><target dev='vdb' bus='virtio'/></disk>", "vdb has no <source file=...>"},
	} {
		if _, err := tower.CheckDomainXML(withDevice(t, c.dev)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error containing %q", k, err, c.want)
		}
	}
	for k, dev := range map[string]string{
		"empty cdrom":      strings.TrimSpace(emptyCDROM),
		"cdrom with ISO":   "<disk type='file' device='cdrom'><source file='/mnt/hdd/isos/u.iso'/><target dev='hda' bus='ide'/><readonly/></disk>",
		"second zvol disk": "<disk type='block' device='disk'><source dev='/dev/zvol/nvme/vms/puck/disk1'/><target dev='vdb' bus='virtio'/></disk>",
	} {
		if _, err := tower.CheckDomainXML(withDevice(t, dev)); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
}

// A disk's source is the one libvirt opens: the first <source>, and in it the attribute the disk's
// type names; another type has none. The state reads take it so, whatever else the XML carries.
func TestParseDomainXMLReadsTheSourceLibvirtReads(t *testing.T) {
	x := strings.Replace(puckFull(t), "<source dev='/dev/zvol/nvme/vms/puck/disk0'/>",
		"<source file='/mnt/nvme/vms/puck/decoy.img' dev='/dev/zvol/nvme/vms/puck/disk0'/>", 1)
	x = strings.Replace(x, "    <memballoon model='none'/>\n", "    "+strings.Join([]string{
		"<disk type='file' device='disk'><source dev='/dev/zvol/nvme/vms/puck/decoy' file='/mnt/hdd/backups/nvme/x.img'/><target dev='vdb' bus='virtio'/></disk>",
		"<disk device='disk'><source file='/mnt/nvme/vms/puck/default.img'/><target dev='vdc' bus='virtio'/></disk>",
		"<disk type='file' device='disk'><source file='/mnt/hdd/backups/nvme/first.img'/><source file='/mnt/nvme/vms/puck/second.img'/><target dev='vdd' bus='virtio'/></disk>",
		"<disk type='volume' device='disk'><source pool='backups' volume='x' file='/mnt/nvme/vms/puck/decoy.img'/><target dev='vde' bus='virtio'/></disk>",
		"<disk type='network' device='cdrom'><source protocol='https' name='/u.iso' file='/mnt/hdd/isos/decoy.iso'/><target dev='hdb' bus='ide'/></disk>",
	}, "\n    ")+"\n    <memballoon model='none'/>\n", 1)
	vm, err := tower.ParseDomainXML([]byte(x))
	if err != nil {
		t.Fatal(err)
	}
	want := []tower.Disk{
		{Device: "disk", Source: "/dev/zvol/nvme/vms/puck/disk0", Target: "hdc"},
		{Device: "disk", Source: "/mnt/hdd/backups/nvme/x.img", Target: "vdb"},
		{Device: "disk", Source: "/mnt/nvme/vms/puck/default.img", Target: "vdc"},
		{Device: "disk", Source: "/mnt/hdd/backups/nvme/first.img", Target: "vdd"},
		{Device: "disk", Source: "", Target: "vde"},
		{Device: "cdrom", Source: "", Target: "hdb"},
	}
	if !slices.Equal(vm.Disks, want) {
		t.Fatalf("disks %+v, want %+v", vm.Disks, want)
	}
}

// What libvirt's parser and encoding/xml would read two ways is refused: an attribute written
// twice, once under a prefix or as a namespace declaration (libvirt reads the first, Go the last),
// an attribute towerui reads under a prefix (Go reads it, libvirt's XPath does not), and a
// DOCTYPE, whose attribute defaults only libvirt applies.
func TestCheckDomainXMLReadsAlike(t *testing.T) {
	disk := func(open, source string) string {
		return open + "<source " + source + "/><target dev='vdb' bus='virtio'/></disk>"
	}
	refuses(t, map[string]struct{ xml, want string }{
		"file under a prefix": {withDevice(t, disk("<disk type='file' device='disk'>",
			"file='/mnt/hdd/backups/nvme/x.img' y:file='/mnt/nvme/vms/puck/x.img' xmlns:y='urn:x'")), "<source> has two file attributes"},
		"prefixed file first": {withDevice(t, disk("<disk type='file' device='disk'>",
			"xmlns:y='urn:x' y:file='/mnt/hdd/backups/nvme/x.img' file='/mnt/nvme/vms/puck/x.img'")), "<source> has two file attributes"},
		"xmlns:file": {withDevice(t, disk("<disk type='file' device='disk'>",
			"file='/mnt/hdd/backups/nvme/x.img' xmlns:file='/mnt/nvme/vms/puck/x.img'")), "<source> has two file attributes"},
		"dev under a prefix": {withDevice(t, disk("<disk type='block' device='disk'>",
			"dev='/dev/zvol/hdd/backups/nvme/vms/puck/disk0' y:dev='/dev/zvol/nvme/vms/puck/disk1' xmlns:y='urn:x'")), "<source> has two dev attributes"},
		"type under a prefix": {withDevice(t, disk("<disk type='block' y:type='file' xmlns:y='urn:x' device='disk'>",
			"file='/mnt/nvme/vms/puck/x.img'")), "<disk> has two type attributes"},
		"device under a prefix": {withDevice(t, disk("<disk type='file' device='disk' y:device='cdrom' xmlns:y='urn:x'>",
			"file='/mnt/hdd/backups/nvme/x.img'")), "<disk> has two device attributes"},
		"listen under a prefix": {withDevice(t, "<graphics type='vnc' port='-1' listen='192.0.2.2' y:listen='127.0.0.1' xmlns:y='urn:x'/>"),
			"<graphics> has two listen attributes"},
		"doctype listen default": {"<!DOCTYPE domain [<!ATTLIST graphics listen CDATA '192.0.2.2'>]>\n" +
			withDevice(t, "<graphics type='vnc' port='-1' autoport='yes'/>"), "a <!DOCTYPE> is not allowed"},
		// a namespace declaration named like an attribute: encoding/xml reads it as that attribute,
		// libvirt as a declaration, and so applies the attribute's default (a disk, KiB, domain 0)
		"xmlns:device": {withDevice(t, disk("<disk type='file' xmlns:device='cdrom'>",
			"file='/mnt/hdd/backups/nvme/x.img'")), "<disk> declares xmlns:device"},
		"xmlns:dev": {withDevice(t, disk("<disk type='block' device='disk'>",
			"xmlns:dev='/dev/zvol/nvme/vms/puck/disk1'")), "<source> declares xmlns:dev"},
		"xmlns:domain": {strings.Replace(puckFull(t), "<address domain='0x0000' bus='0x01' slot='0x00' function='0x0'/>",
			"<address xmlns:domain='0x0001' bus='0x01' slot='0x00' function='0x0'/>", 1), "<address> declares xmlns:domain"},
		"xmlns:unit": {strings.Replace(puckFull(t), "<memory unit='KiB'>31457280</memory>",
			"<memory xmlns:unit='GiB'>30</memory>", 1), "<memory> declares xmlns:unit"},
		"xmlns:listen": {withDevice(t, "<graphics type='vnc' port='-1' xmlns:listen='127.0.0.1'/>"), "<graphics> declares xmlns:listen"},
		// an attribute towerui reads, alone under a prefix: encoding/xml reads it by its local name,
		// libvirt's XPath (string(./memory[1]/@unit)) sees no unprefixed one and applies its default
		"unit under a prefix": {strings.Replace(puckFull(t), "<memory unit='KiB'>31457280</memory>",
			"<memory y:unit='b' xmlns:y='urn:x'>33554432</memory>", 1), "<memory> has unit under a namespace prefix"},
		"device under a prefix alone": {withDevice(t, "<disk type='file' y:device='cdrom' xmlns:y='urn:x'><target dev='hdb' bus='ide'/><readonly/></disk>"),
			"<disk> has device under a namespace prefix"},
	})
	// namespaces in the metadata, libvirt's opaque store, are fine: virt-install's libosinfo
	// metadata and the real puck.v2's metadata from its previous host (libvirt's QEMU namespace is refused for what it
	// hands QEMU: TestCheckDomainXMLRefusesTheQEMUNamespace); an attribute under a prefix of its own
	// anywhere else is no attribute towerui accepts
	refusedAsUnknown(t, "prefixed attribute", withDevice(t, disk("<disk type='file' device='disk'>", "file='/mnt/nvme/vms/puck/x.img' y:note='1' xmlns:y='urn:x'")))
	osinfo := strings.Replace(puckFull(t), "  <memory ", "  <metadata>\n    <libosinfo:libosinfo xmlns:libosinfo='http://libosinfo.org/xmlns/libvirt/domain/1.0'>\n"+
		"      <libosinfo:os id='http://microsoft.com/win/11'/>\n    </libosinfo:libosinfo>\n  </metadata>\n  <memory ", 1)
	for k, x := range map[string]string{
		"libosinfo metadata": osinfo,
		"puck.v2":            puckV2OnTowerOS(t),
	} {
		if _, err := tower.CheckDomainXML(x); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
}

// libvirt hands what its QEMU namespace holds to QEMU as it is: a qemu:commandline -drive opens
// the replica and a -vnc listens on the LAN past every disk and console rule, and qemu:override
// sets a device's properties behind them. An element in that namespace is refused wherever it
// sits and under whatever prefix declares it, since libvirt reads the namespace by its URI.
func TestCheckDomainXMLRefusesTheQEMUNamespace(t *testing.T) {
	const ns = "http://libvirt.org/schemas/domain/qemu/1.0"
	// in declares attrs on puck's <domain> and puts elems last in it
	in := func(attrs, elems string) string {
		x := strings.Replace(puckFull(t), "<domain type='kvm'>", "<domain type='kvm'"+attrs+">", 1)
		return strings.Replace(x, "</domain>", "  "+elems+"\n</domain>", 1)
	}
	qemu := " xmlns:qemu='" + ns + "'"
	refuses(t, map[string]struct{ xml, want string }{
		"commandline, -vnc on the LAN": {in(qemu, "<qemu:commandline>\n    <qemu:arg value='-vnc'/>\n    <qemu:arg value='192.0.2.2:0'/>\n  </qemu:commandline>"),
			"<commandline> is in libvirt's QEMU namespace"},
		"commandline, -drive on the replica": {in(qemu, "<qemu:commandline>\n    <qemu:arg value='-drive'/>\n    <qemu:arg value='file=/dev/zvol/hdd/backups/nvme/vms/puck/disk0,format=raw,if=virtio'/>\n  </qemu:commandline>"),
			"<commandline> is in libvirt's QEMU namespace"},
		"commandline under another prefix":     {in(" xmlns:q='"+ns+"'", "<q:commandline><q:arg value='-S'/></q:commandline>"), "<commandline> is in libvirt's QEMU namespace"},
		"commandline declared on itself":       {in("", "<q:commandline xmlns:q='"+ns+"'><q:arg value='-S'/></q:commandline>"), "<commandline> is in libvirt's QEMU namespace"},
		"commandline in the default namespace": {in("", "<commandline xmlns='"+ns+"'><arg value='-S'/></commandline>"), "<commandline> is in libvirt's QEMU namespace"},
		"override": {in(qemu, "<qemu:override><qemu:device alias='virtio-disk2'><qemu:frontend>"+
			"<qemu:property name='drive' type='string' value='replica'/></qemu:frontend></qemu:device></qemu:override>"), "<override> is in libvirt's QEMU namespace"},
		"capabilities":    {in(qemu, "<qemu:capabilities><qemu:del capability='blockdev'/></qemu:capabilities>"), "<capabilities> is in libvirt's QEMU namespace"},
		"deprecation":     {in(qemu, "<qemu:deprecation behavior='crash'/>"), "<deprecation> is in libvirt's QEMU namespace"},
		"in the metadata": {in(qemu, "<metadata><qemu:commandline><qemu:arg value='-S'/></qemu:commandline></metadata>"), "<commandline> is in libvirt's QEMU namespace"},
		"in a device":     {withDevice(t, "<qemu:commandline xmlns:qemu='"+ns+"'><qemu:arg value='-S'/></qemu:commandline>"), "<commandline> is in libvirt's QEMU namespace"},
	})
	// the declaration alone hands QEMU nothing; an element named like one of the namespace's in
	// another namespace is no part of it, and is refused as no element towerui accepts
	if _, err := tower.CheckDomainXML(in(qemu, "<!-- no qemu: element -->")); err != nil {
		t.Errorf("the declaration alone: %v", err)
	}
	refusedAsUnknown(t, "commandline in another namespace", in(" xmlns:qemu='urn:x'", "<qemu:commandline><qemu:arg value='-S'/></qemu:commandline>"))
}

// Every definition Tower held when calls.json was captured (Desktop 11, gateway, puck and puck.v2 on
// 2026-10-21) passes CheckDomainXML: none uses the QEMU namespace or anything else it refuses.
func TestCheckDomainXMLAcceptsTheRealCapture(t *testing.T) {
	path := filepath.Join("testdata", "real", "calls.json")
	calls, err := runnertest.ReadCalls(path)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skipf("no real capture at %s", path)
	}
	if err != nil {
		t.Fatal(err)
	}
	dumpxml := tower.ArgvDumpXML("")
	var vms []string
	for _, c := range calls {
		if len(c.Argv) != len(dumpxml) || !slices.Equal(c.Argv[:len(dumpxml)-1], dumpxml[:len(dumpxml)-1]) {
			continue
		}
		vm := c.Argv[len(dumpxml)-1]
		vms = append(vms, vm)
		if _, err := tower.CheckDomainXML(string(c.Result().Stdout)); err != nil {
			t.Errorf("%s: %v", vm, err)
		}
	}
	if len(vms) == 0 {
		t.Fatalf("%s holds no %s", path, strings.Join(dumpxml[:len(dumpxml)-1], " "))
	}
}

// libvirt reads an element it takes once by the first match in no namespace (string(./name[1]),
// ./os/nvram[1]) and by all the text in it; encoding/xml keeps the last match in any namespace and
// only the text directly in it. So a second <name>, <uuid>, <memory>, <vcpu>, <os> or <nvram>, an
// element towerui reads in a namespace, and an element inside one whose text towerui reads are
// refused: each would have towerui check another name, UUID, NVRAM file or size than libvirt
// defines (an edit of puck that redefines gateway, an NVRAM file on the replica).
func TestCheckDomainXMLReadsElementsAlike(t *testing.T) {
	x := puckFull(t)
	const gateway = "5a0d2d9e-1111-4e2e-8f6e-0a0a0a0a0a01" // towertest's gateway
	uuid := "<uuid>81efe34f-ffc2-47b3-acab-d6e3a5ab0430</uuid>"
	nvram := "/etc/libvirt/qemu/nvram/puck_VARS.fd</nvram>"
	memory := "<memory unit='KiB'>31457280</memory>"
	hostdevAddr := "<address domain='0x0000' bus='0x01' slot='0x00' function='0x0'/>"
	with := func(old, new string) string {
		t.Helper()
		if !strings.Contains(x, old) {
			t.Fatalf("puck's definition has no %q", old)
		}
		return strings.Replace(x, old, new, 1)
	}
	inNamespace := func(x, elem string) string {
		x = strings.Replace(x, "<"+elem+">", "<y:"+elem+" xmlns:y='urn:x'>", 1)
		return strings.Replace(x, "</"+elem+">", "</y:"+elem+">", 1)
	}
	refuses(t, map[string]struct{ xml, want string }{
		"two names on one line":       {with("<name>puck</name>", "<name>gateway</name><name>puck</name>"), "<domain> has two <name> elements"},
		"two uuids on one line":       {with(uuid, "<uuid>"+gateway+"</uuid>"+uuid), "<domain> has two <uuid> elements"},
		"a later name in a namespace": {with("<name>puck</name>", "<name>gateway</name>\n  <name xmlns='urn:x'>puck</name>"), "<name> in <domain> is in a namespace"},
		"a uuid decoy in a namespace": {with(uuid, "<uuid>"+gateway+"</uuid>\n  <y:uuid xmlns:y='urn:x'>81efe34f-ffc2-47b3-acab-d6e3a5ab0430</y:uuid>"), "<uuid> in <domain> is in a namespace"},
		"nvram on the replica, then its own in a namespace": {with("<nvram template='/usr/share/OVMF/OVMF_VARS.fd' templateFormat='raw' format='raw'>"+nvram,
			"<nvram>/mnt/hdd/backups/nvme/x_VARS.fd</nvram>\n    <y:nvram xmlns:y='urn:x'>"+strings.Replace(nvram, "</nvram>", "</y:nvram>", 1)), "<nvram> in <os> is in a namespace"},
		"two memory elements":                 {with(memory, "<memory unit='GiB'>512</memory>\n  "+memory), "<domain> has two <memory> elements"},
		"two vcpu elements":                   {with("<vcpu placement='static'>14</vcpu>", "<vcpu placement='static'>64</vcpu><vcpu placement='static'>14</vcpu>"), "<domain> has two <vcpu> elements"},
		"two os elements":                     {with("  <os>\n", "  <os>\n    <nvram>/mnt/hdd/backups/nvme/x_VARS.fd</nvram>\n  </os>\n  <os>\n"), "<domain> has two <os> elements"},
		"two nvram elements":                  {with("<nvram template=", "<nvram>/mnt/hdd/backups/nvme/x_VARS.fd</nvram>\n    <nvram template="), "<os> has two <nvram> elements"},
		"os in a namespace":                   {inNamespace(x, "os"), "<os> in <domain> is in a namespace"},
		"the domain in a namespace":           {with("<domain type='kvm'>", "<domain type='kvm' xmlns='urn:x'>"), "<domain> is in a namespace"},
		"devices in a namespace":              {inNamespace(x, "devices"), "<devices> in <domain> is in a namespace"},
		"cputune in a namespace":              {inNamespace(x, "cputune"), "<cputune> in <domain> is in a namespace"},
		"a vcpupin in a namespace":            {with("<vcpupin vcpu='0' cpuset='0'/>", "<y:vcpupin xmlns:y='urn:x' vcpu='0' cpuset='0'/>"), "<vcpupin> in <cputune> is in a namespace"},
		"a disk in a namespace":               {withDevice(t, "<y:disk xmlns:y='urn:x' type='file' device='disk'><source file='/mnt/hdd/backups/nvme/x.img'/><target dev='vdb' bus='virtio'/></y:disk>"), "<disk> in <devices> is in a namespace"},
		"a disk's target in a namespace":      {withDevice(t, "<disk type='file' device='disk'><source file='/mnt/nvme/vms/puck/x.img'/><y:target xmlns:y='urn:x' dev='vdb' bus='virtio'/></disk>"), "<target> in <disk> is in a namespace"},
		"a listen in a namespace":             {withDevice(t, "<graphics type='vnc' port='-1' listen='127.0.0.1'><y:listen xmlns:y='urn:x' type='address' address='127.0.0.1'/></graphics>"), "<listen> in <graphics> is in a namespace"},
		"a hostdev's source in a namespace":   {inNamespace(x, "source"), "<source> in <hostdev> is in a namespace"},
		"a hostdev's address in a namespace":  {with(hostdevAddr, "<y:address xmlns:y='urn:x'"+strings.TrimPrefix(hostdevAddr, "<address")), "<address> in <source> is in a namespace"},
		"two targets in a disk":               {with("<target dev='hdc' bus='virtio'/>", "<target dev='hdc' bus='virtio'/>\n      <target dev='vdz' bus='virtio'/>"), "<disk> has two <target> elements"},
		"two sources in a hostdev":            {with("</source>\n", "</source>\n      <source>\n        <address domain='0x0000' bus='0x02' slot='0x00' function='0x0'/>\n      </source>\n"), "<hostdev> has two <source> elements"},
		"two addresses in a hostdev's source": {with(hostdevAddr, hostdevAddr+"\n        <address domain='0x0000' bus='0x02' slot='0x00' function='0x0'/>"), "<source> has two <address> elements"},
		// libvirt reads all the text in the element, towerui only what is directly in it
		"an element in the nvram's text":  {with(nvram, "/<x>mnt/hdd/backups/nvme/</x>etc/libvirt/qemu/nvram/puck_VARS.fd</nvram>"), "<nvram> holds an element"},
		"an element in the memory's text": {with(memory, "<memory unit='KiB'>3<x>00</x>1457280</memory>"), "<memory> holds an element"},
		"an element in the name":          {with("<name>puck</name>", "<name>puck<x>.v2</x></name>"), "<name> holds an element"},
		"an element in the uuid":          {with(uuid, strings.Replace(uuid, "</uuid>", "<x/></uuid>", 1)), "<uuid> holds an element"},
		"an element in the vcpu":          {with("<vcpu placement='static'>14</vcpu>", "<vcpu placement='static'>1<x>6</x>4</vcpu>"), "<vcpu> holds an element"},
	})
	// read alike: elements named like one towerui reads where it reads none (metadata is
	// libvirt's opaque store), a second <devices> (both read every disk in either), and every
	// definition the tests and the towertest scene hold
	metadata := with("  <memory ", "  <metadata>\n    <name>gateway</name>\n    <name>puck</name>\n    <y:uuid xmlns:y='urn:x'>"+gateway+"</y:uuid>\n  </metadata>\n  <memory ")
	devices := strings.Replace(x, "    <memballoon model='none'/>\n  </devices>\n", "  </devices>\n  <devices>\n    <memballoon model='none'/>\n  </devices>\n", 1)
	allowed := map[string]string{
		"names in the metadata": metadata,
		"a second devices":      devices,
		"puck":                  x,
		"puck.v2":               puckV2OnTowerOS(t),
		"blank":                 tower.BlankXML(tower.BlankSpec{Name: "x", MemoryGiB: 1, VCPUs: 1}),
		"blank with an ISO":     tower.BlankXML(tower.BlankSpec{Name: "x", MemoryGiB: 1, VCPUs: 1, ISO: "/mnt/hdd/isos/u.iso"}),
	}
	for vm, d := range towertest.DumpXML { // trimmed to what towerui reads: the emulator put back
		allowed["towertest "+vm] = strings.Replace(d, "<devices>\n", "<devices>\n    <emulator>"+tower.Emulator+"</emulator>\n", 1)
	}
	for k, x := range allowed {
		if _, err := tower.CheckDomainXML(x); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
}

// A disk's source is cleaned once, where it is read, so that every rule placing it on a dataset
// sees where the path leads; an empty CD-ROM keeps its empty source.
func TestParseDomainXMLCleansDiskSources(t *testing.T) {
	x := withDevice(t, "<disk type='file' device='disk'><source file='/mnt/nvme/vms/../data/small.img'/><target dev='vdb' bus='virtio'/></disk>\n"+
		"    <disk type='file' device='disk'><source file='/mnt/hdd//tank/./x.img'/><target dev='vdc' bus='virtio'/></disk>\n"+emptyCDROM)
	x = strings.Replace(x, "<source dev='/dev/zvol/nvme/vms/puck/disk0'/>", "<source dev='/dev/zvol/nvme/vms/puck/../puck/disk0'/>", 1)
	vm, err := tower.ParseDomainXML([]byte(x))
	if err != nil {
		t.Fatal(err)
	}
	want := []tower.Disk{
		{Device: "disk", Source: "/dev/zvol/nvme/vms/puck/disk0", Target: "hdc"},
		{Device: "disk", Source: "/mnt/nvme/data/small.img", Target: "vdb"},
		{Device: "disk", Source: "/mnt/hdd/tank/x.img", Target: "vdc"},
		{Device: "cdrom", Source: "", Target: "hda", Empty: true},
	}
	if !slices.Equal(vm.Disks, want) {
		t.Fatalf("disks %+v, want %+v", vm.Disks, want)
	}
}

// A device that reaches the network past the console listen rule is refused: a character device
// of a network type (tcp, udp, or any type towerui does not know as local) whose <source> names a
// host other than 127.0.0.1, ::1 or localhost, or none (a bind with no host listens on every
// address); a D-Bus display on an address that is not a unix: socket; and a port forward on
// another address or none, which forwards on every address. None of Tower's VMs has one: their
// character devices are pty and unix (TestCheckDomainXMLAcceptsTheRealCapture).
func TestCheckDomainXMLRefusesNetworkFacingDevices(t *testing.T) {
	for k, c := range map[string]struct{ dev, want string }{
		"tcp serial bind on 0.0.0.0":    {"<serial type='tcp'><source mode='bind' host='0.0.0.0' service='2445'/><target port='1'/></serial>", "0.0.0.0 is not allowed"},
		"tcp serial bind on ::":         {"<serial type='tcp'><source mode='bind' host='::' service='2445'/><target port='1'/></serial>", `a <serial> of type "tcp" reaches ::`},
		"tcp serial bind on 0":          {"<serial type='tcp'><source mode='bind' host='0' service='2445'/><target port='1'/></serial>", `a <serial> of type "tcp" reaches 0`},
		"tcp serial bind on no host":    {"<serial type='tcp'><source mode='bind' service='2445'/><target port='1'/></serial>", `a <serial> of type "tcp" has a <source> with no host`},
		"tcp serial with no source":     {"<serial type='tcp'><target port='1'/></serial>", `a <serial> of type "tcp" has no <source>`},
		"tcp serial on a LAN address":   {"<serial type='tcp'><source mode='bind' host='192.0.2.2' service='2445'/><target port='1'/></serial>", `a <serial> of type "tcp" reaches 192.0.2.2`},
		"tcp serial, loopback then LAN": {"<serial type='tcp'><source mode='connect' host='127.0.0.1' service='1'/><source mode='bind' host='192.0.2.2' service='2'/></serial>", "reaches 192.0.2.2"},
		"udp serial":                    {"<serial type='udp'><source mode='bind' host='127.0.0.1' service='1234'/><source mode='connect' host='192.0.2.4' service='1234'/></serial>", `a <serial> of type "udp" reaches 192.0.2.4`},
		"udp serial, no bind host":      {"<serial type='udp'><source mode='bind' service='1234'/><source mode='connect' host='127.0.0.1' service='1234'/></serial>", `a <serial> of type "udp" has a <source> with no host`},
		"telnet serial":                 {"<serial type='tcp'><source mode='bind' host='192.0.2.2' service='2445'/><protocol type='telnet'/><target port='1'/></serial>", "reaches 192.0.2.2"},
		"telnets console":               {"<console type='tcp'><source mode='bind' host='192.0.2.2' service='2445'/><protocol type='telnets'/><target type='serial' port='1'/></console>", `a <console> of type "tcp" reaches 192.0.2.2`},
		"tls channel":                   {"<channel type='tcp'><source mode='bind' service='2445' tls='yes'/><protocol type='tls'/><target type='virtio' name='x'/></channel>", `a <channel> of type "tcp" has a <source> with no host`},
		"parallel":                      {"<parallel type='tcp'><source mode='connect' host='192.0.2.4' service='9100'/><target port='0'/></parallel>", `a <parallel> of type "tcp" reaches 192.0.2.4`},
		"usb redirection":               {"<redirdev bus='usb' type='tcp'><source mode='connect' host='192.0.2.4' service='4000'/></redirdev>", `a <redirdev> of type "tcp" reaches 192.0.2.4`},
		"smartcard passthrough":         {"<smartcard mode='passthrough' type='tcp'><source mode='bind' service='2001'/><protocol type='raw'/></smartcard>", `a <smartcard> of type "tcp" has a <source> with no host`},
		"rng egd":                       {"<rng model='virtio'><backend model='egd' type='udp'><source mode='bind' service='1234'/><source mode='connect' host='127.0.0.1' service='1234'/></backend></rng>", `an <rng>'s <backend> of type "udp" has a <source> with no host`},
		"a type towerui does not know":  {"<serial type='telnet'><source mode='bind' service='2445'/><target port='1'/></serial>", `a <serial> of type "telnet" has a <source> with no host`},
		"dbus display on tcp":           {"<graphics type='dbus' address='tcp:host=192.0.2.2,port=5555'/>", `<graphics type='dbus'> has the address "tcp:host=192.0.2.2,port=5555"`},
		"dbus display, unix then tcp":   {"<graphics type='dbus' address='unix:path=/run/d.sock;tcp:host=192.0.2.2,port=5555'/>", "<graphics type='dbus'> has the address"},
		"dbus display on unixexec":      {"<graphics type='dbus' address='unixexec:path=/bin/sh'/>", "<graphics type='dbus'> has the address"},
		"port forward without address":  {"<interface type='user'><backend type='passt'/><portForward proto='tcp'><range start='2022' to='22'/></portForward><model type='virtio'/></interface>", "an <interface>'s <portForward> has no address"},
		"port forward on the LAN":       {"<interface type='user'><backend type='passt'/><portForward proto='tcp' address='192.0.2.2'><range start='2022' to='22'/></portForward></interface>", "an <interface>'s <portForward> listens on 192.0.2.2"},
		"loopback forward, then none":   {"<interface type='user'><backend type='passt'/><portForward proto='tcp' address='127.0.0.1'><range start='2022' to='22'/></portForward><portForward proto='udp'><range start='53'/></portForward></interface>", "has no address"},
		// read alike: a host libvirt reads and towerui would not, or the other way round
		"host under a prefix":          {"<serial type='tcp'><source mode='bind' y:host='192.0.2.2' xmlns:y='urn:x' service='2445'/></serial>", "<source> has host under a namespace prefix"},
		"two host attributes":          {"<serial type='tcp'><source mode='bind' host='127.0.0.1' y:host='192.0.2.2' xmlns:y='urn:x' service='2445'/></serial>", "<source> has two host attributes"},
		"a source in a namespace":      {"<serial type='tcp'><y:source xmlns:y='urn:x' mode='bind' host='192.0.2.2' service='2445'/><source mode='connect' host='127.0.0.1' service='1'/></serial>", "<source> in <serial> is in a namespace"},
		"a second rng backend":         {"<rng model='virtio'><backend model='random'>/dev/urandom</backend><backend model='egd' type='tcp'><source mode='connect' host='192.0.2.4' service='1'/></backend></rng>", "<rng> has two <backend> elements"},
		"a portForward in a namespace": {"<interface type='user'><backend type='passt'/><y:portForward xmlns:y='urn:x' proto='tcp' address='127.0.0.1'/></interface>", "<portForward> in <interface> is in a namespace"},
	} {
		if _, err := tower.CheckDomainXML(withDevice(t, c.dev)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error containing %q", k, err, c.want)
		}
	}
	for k, dev := range map[string]string{
		"pty serial, no type": "<serial><target port='1'/></serial>",
	} {
		if _, err := tower.CheckDomainXML(withDevice(t, dev)); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	// these stay on loopback, but none is a device towerui writes: the allowlist refuses them
	for k, dev := range map[string]string{
		"unix channel":                  "<channel type='unix'><source mode='bind' path='/run/libvirt/qemu/x.sock'/><target type='virtio' name='org.qemu.guest_agent.0'/></channel>",
		"tcp serial on 127.0.0.1":       "<serial type='tcp'><source mode='bind' host='127.0.0.1' service='2445'/><protocol type='telnet'/><target port='1'/></serial>",
		"tcp console to localhost":      "<console type='tcp'><source mode='connect' host='localhost' service='2445'/><target type='serial' port='1'/></console>",
		"udp on ::1 both ways":          "<serial type='udp'><source mode='bind' host='::1' service='1'/><source mode='connect' host='::1' service='2'/><target port='1'/></serial>",
		"spice usb redirection":         "<redirdev bus='usb' type='spicevmc'/>",
		"host smartcard":                "<smartcard mode='host'/>",
		"loopback smartcard":            "<smartcard mode='passthrough' type='tcp'><source mode='connect' host='127.0.0.1' service='2001'/></smartcard>",
		"random rng":                    "<rng model='virtio'><backend model='random'>/dev/urandom</backend></rng>",
		"loopback rng":                  "<rng model='virtio'><backend model='egd' type='tcp'><source mode='connect' host='127.0.0.1' service='708'/></backend></rng>",
		"dbus display on a unix socket": "<graphics type='dbus' address='unix:path=/run/towerui/d.sock'/>",
		"dbus display, no address":      "<graphics type='dbus'/>",
		"dbus display, peer to peer":    "<graphics type='dbus' p2p='yes'/>",
		"port forward on 127.0.0.1":     "<interface type='user'><backend type='passt'/><portForward proto='tcp' address='127.0.0.1'><range start='2022' to='22'/></portForward></interface>",
		"port forward on ::1":           "<interface type='user'><backend type='passt'/><portForward proto='tcp' address='::1'><range start='2022' to='22'/></portForward></interface>",
		"user network, no forward":      "<interface type='user'><backend type='passt'/><model type='virtio'/></interface>",
	} {
		refusedAsUnknown(t, k, withDevice(t, dev))
	}
}

// A <filesystem>'s host path is the attribute its type names in its first <source>, as libvirt
// reads it (dir for a mount, libvirt's default, or a bind filesystem, as virtiofs and 9p share;
// file, dev or name for libvirt's others; none for ram or a type towerui does not place), and the
// <os>'s kernel, initrd and dtb are read as written; each is cleaned as a disk's source is.
func TestParseDomainXMLReadsHostPaths(t *testing.T) {
	x := strings.Replace(withDevice(t, strings.Join([]string{
		"<filesystem type='mount' accessmode='passthrough'><driver type='virtiofs'/><source dir='/mnt/hdd/tank/../studio//Frames/'/><target dir='frames'/></filesystem>",
		"<filesystem accessmode='mapped'><source dir='/mnt/hdd/tank' file='/mnt/hdd/backups/x.img'/><target dir='tank'/></filesystem>",
		"<filesystem type='bind'><source dir='/mnt/hdd/isos'/><target dir='/isos'/></filesystem>",
		"<filesystem type='file'><driver type='loop' format='raw'/><source file='/mnt/hdd/tank/fs.img' dir='/'/><target dir='/img'/></filesystem>",
		"<filesystem type='block'><source dev='/dev/zvol/nvme/vms/puck/disk0'/><target dir='/blk'/></filesystem>",
		"<filesystem type='template'><source name='tpl'/><target dir='/'/></filesystem>",
		"<filesystem type='ram'><source usage='1024' units='KiB'/><target dir='/ram'/></filesystem>",
		"<filesystem type='volume'><source pool='backups' volume='x' dir='/mnt/hdd/tank'/><target dir='/vol'/></filesystem>",
		"<filesystem type='mount'><driver type='virtiofs'/><source socket='/run/virtiofsd.sock'/><target dir='ext'/></filesystem>",
		"<filesystem type='mount'><source dir='/mnt/hdd/tank'/><source dir='/'/><target dir='first'/></filesystem>",
	}, "\n    ")), "<nvram ", "<kernel>/mnt/nvme/vms/../data/vmlinuz</kernel>\n    <initrd>/boot//initrd.img</initrd>\n    <dtb>/mnt/hdd/tank/./board.dtb</dtb>\n    <nvram ", 1)
	vm, err := tower.ParseDomainXML([]byte(x))
	if err != nil {
		t.Fatal(err)
	}
	want := []tower.Filesystem{
		{Type: "mount", Source: "/mnt/hdd/studio/Frames", Target: "frames"},
		{Type: "", Source: "/mnt/hdd/tank", Target: "tank"},
		{Type: "bind", Source: "/mnt/hdd/isos", Target: "/isos"},
		{Type: "file", Source: "/mnt/hdd/tank/fs.img", Target: "/img"},
		{Type: "block", Source: "/dev/zvol/nvme/vms/puck/disk0", Target: "/blk"},
		{Type: "template", Source: "tpl", Target: "/"},
		{Type: "ram", Source: "", Target: "/ram"},
		{Type: "volume", Source: "", Target: "/vol"},
		{Type: "mount", Source: "", Target: "ext"},
		{Type: "mount", Source: "/mnt/hdd/tank", Target: "first"},
	}
	if !slices.Equal(vm.Filesystems, want) {
		t.Fatalf("filesystems %+v\nwant %+v", vm.Filesystems, want)
	}
	if vm.Kernel != "/mnt/nvme/data/vmlinuz" || vm.Initrd != "/boot/initrd.img" || vm.DTB != "/mnt/hdd/tank/board.dtb" {
		t.Fatalf("boot files %q %q %q", vm.Kernel, vm.Initrd, vm.DTB)
	}
	// every path the dataset rules place: the disks (a CD-ROM is not one), the filesystems but a
	// ram one, then the boot files
	paths := []tower.HostPath{
		{Kind: "disk", Target: "hdc", Path: "/dev/zvol/nvme/vms/puck/disk0"},
		{Kind: "filesystem", Target: "frames", Path: "/mnt/hdd/studio/Frames", Folder: true},
		{Kind: "filesystem", Target: "tank", Path: "/mnt/hdd/tank", Folder: true},
		{Kind: "filesystem", Target: "/isos", Path: "/mnt/hdd/isos", Folder: true},
		{Kind: "filesystem", Target: "/img", Path: "/mnt/hdd/tank/fs.img"},
		{Kind: "filesystem", Target: "/blk", Path: "/dev/zvol/nvme/vms/puck/disk0"},
		{Kind: "filesystem", Target: "/", Path: "tpl"},
		{Kind: "filesystem", Target: "/vol"},
		{Kind: "filesystem", Target: "ext", Folder: true},
		{Kind: "filesystem", Target: "first", Path: "/mnt/hdd/tank", Folder: true},
		{Kind: "kernel", Path: "/mnt/nvme/data/vmlinuz"},
		{Kind: "initrd", Path: "/boot/initrd.img"},
		{Kind: "dtb", Path: "/mnt/hdd/tank/board.dtb"},
	}
	if got := vm.HostPaths(); !slices.Equal(got, paths) {
		t.Fatalf("host paths %+v\nwant %+v", got, paths)
	}
	for p, want := range map[tower.HostPath]string{paths[0]: "disk /dev/zvol/nvme/vms/puck/disk0", paths[7]: "filesystem /vol", paths[10]: "kernel /mnt/nvme/data/vmlinuz"} {
		if p.String() != want {
			t.Errorf("%+v names itself %q, want %q", p, p.String(), want)
		}
	}
	// a kernel is read as libvirt reads it, the text as written: one wrapped in spaces is a
	// relative path, which the policy refuses
	vm, err = tower.ParseDomainXML([]byte(strings.Replace(puckFull(t), "<nvram ", "<kernel> /boot/vmlinuz</kernel>\n    <nvram ", 1)))
	if err != nil || vm.Kernel != " /boot/vmlinuz" {
		t.Fatalf("spaced kernel %q: %v", vm.Kernel, err)
	}
}

// A filesystem towerui cannot place is refused as a disk is: one of a type with no host path but
// ram (a volume, a type towerui does not know), one whose <source> lacks the attribute its type
// names (a virtiofsd socket towerui did not start), and one with a second <source>. A second
// kernel, initrd or dtb, one in a namespace or holding an element, would be read two ways.
func TestCheckDomainXMLFilesystems(t *testing.T) {
	refuses(t, map[string]struct{ xml, want string }{
		"volume":             {withDevice(t, "<filesystem type='volume'><source pool='backups' volume='x'/><target dir='vol'/></filesystem>"), `filesystem vol is type="volume"`},
		"unknown type":       {withDevice(t, "<filesystem type='nfs'><source dir='/mnt/hdd/tank'/><target dir='x'/></filesystem>"), `filesystem x is type="nfs"`},
		"socket only":        {withDevice(t, "<filesystem type='mount'><driver type='virtiofs'/><source socket='/run/v.sock'/><target dir='ext'/></filesystem>"), "filesystem ext has no <source dir=...>"},
		"no source":          {withDevice(t, "<filesystem><target dir='x'/></filesystem>"), "filesystem x has no <source dir=...>"},
		"file with a dir":    {withDevice(t, "<filesystem type='file'><source dir='/mnt/hdd/tank'/><target dir='x'/></filesystem>"), "filesystem x has no <source file=...>"},
		"two sources":        {withDevice(t, "<filesystem type='mount'><source dir='/mnt/hdd/tank'/><source dir='/'/><target dir='x'/></filesystem>"), "filesystem x has 2 <source> elements"},
		"a source in a ns":   {withDevice(t, "<filesystem type='mount'><y:source xmlns:y='urn:x' dir='/'/><source dir='/mnt/hdd/tank'/><target dir='x'/></filesystem>"), "<source> in <filesystem> is in a namespace"},
		"dir under a prefix": {withDevice(t, "<filesystem type='mount'><source y:dir='/' xmlns:y='urn:x'/><target dir='x'/></filesystem>"), "<source> has dir under a namespace prefix"},
		"name under a prefix": {withDevice(t, "<filesystem type='template'><source y:name='tpl' xmlns:y='urn:x'/><target dir='x'/></filesystem>"),
			"<source> has name under a namespace prefix"},
		"two targets":       {withDevice(t, "<filesystem type='mount'><source dir='/mnt/hdd/tank'/><target dir='a'/><target dir='b'/></filesystem>"), "<filesystem> has two <target> elements"},
		"two kernels":       {strings.Replace(puckFull(t), "<nvram ", "<kernel>/boot/vmlinuz</kernel>\n    <kernel>/mnt/hdd/backups/vmlinuz</kernel>\n    <nvram ", 1), "<os> has two <kernel> elements"},
		"two initrds":       {strings.Replace(puckFull(t), "<nvram ", "<initrd>/boot/i</initrd><initrd>/mnt/hdd/backups/i</initrd>\n    <nvram ", 1), "<os> has two <initrd> elements"},
		"a kernel in a ns":  {strings.Replace(puckFull(t), "<nvram ", "<y:kernel xmlns:y='urn:x'>/boot/vmlinuz</y:kernel>\n    <nvram ", 1), "<kernel> in <os> is in a namespace"},
		"an element in dtb": {strings.Replace(puckFull(t), "<nvram ", "<dtb>/<x>mnt/hdd/backups/</x>b.dtb</dtb>\n    <nvram ", 1), "<dtb> holds an element"},
	})
	for k, x := range map[string]string{
		"virtiofs":         withDevice(t, "<filesystem type='mount' accessmode='passthrough'><driver type='virtiofs' queue='1024'/><binary xattr='on'/><source dir='/mnt/hdd/tank'/><target dir='tank'/></filesystem>"),
		"9p, default type": withDevice(t, "<filesystem accessmode='mapped'><source dir='/mnt/hdd/tank'/><target dir='tank'/><readonly/></filesystem>"),
		"bind":             withDevice(t, "<filesystem type='bind'><source dir='/mnt/hdd/tank'/><target dir='/tank'/></filesystem>"),
		"file":             withDevice(t, "<filesystem type='file'><source file='/mnt/hdd/tank/fs.img'/><target dir='/img'/></filesystem>"),
		"ram":              withDevice(t, "<filesystem type='ram'><source usage='1024' units='KiB'/><target dir='/ram'/></filesystem>"),
		"boot files":       strings.Replace(puckFull(t), "<nvram ", "<kernel>/boot/vmlinuz</kernel>\n    <initrd>/boot/initrd.img</initrd>\n    <cmdline>console=ttyS0</cmdline>\n    <dtb>/boot/b.dtb</dtb>\n    <nvram ", 1),
	} {
		// the filesystem rules pass these, but towerui writes no filesystem or boot file: the
		// allowlist refuses them, and the policy places those of a VM defined by hand
		refusedAsUnknown(t, k, x)
	}
}

// The NVRAM file is the one libvirt reads: the <nvram>'s text, or for a typed <nvram> its first
// <source>'s file (type file) or dev (type block), cleaned as every path is; a typed one towerui
// cannot read is named by its type, never read as none. CheckDomainXML refuses the typed form, an
// element inside an <nvram> read by its text.
func TestParseDomainXMLReadsTheNVRAM(t *testing.T) {
	line := "<nvram template='/usr/share/OVMF/OVMF_VARS.fd' templateFormat='raw' format='raw'>/etc/libvirt/qemu/nvram/puck_VARS.fd</nvram>"
	for nvram, want := range map[string]string{
		line: "/etc/libvirt/qemu/nvram/puck_VARS.fd",
		"<nvram>/etc/libvirt/qemu/nvram//old_VARS.fd</nvram>":                                           "/etc/libvirt/qemu/nvram/old_VARS.fd",
		"<nvram> /etc/libvirt/qemu/nvram/x/../puck_VARS.fd\n</nvram>":                                   "/etc/libvirt/qemu/nvram/puck_VARS.fd",
		"<nvram type='file'><source file='/etc/libvirt/qemu/nvram/gateway_VARS.fd'/></nvram>":           "/etc/libvirt/qemu/nvram/gateway_VARS.fd",
		"<nvram type='file'>/etc/libvirt/qemu/nvram/puck_VARS.fd<source file='/x//y_VARS.fd'/></nvram>": "/x/y_VARS.fd",
		"<nvram type='block'><source dev='/dev/zvol/nvme/vms/puck/disk0'/></nvram>":                     "/dev/zvol/nvme/vms/puck/disk0",
		"<nvram type='network'><source protocol='nbd' name='x'><host name='h'/></source></nvram>":       "<nvram type='network'>",
		"<nvram type='file'/>": "<nvram type='file'>",
		"":                     "",
	} {
		x := strings.Replace(puckFull(t), line, nvram, 1)
		vm, err := tower.ParseDomainXML([]byte(x))
		if err != nil || vm.NVRAM != want {
			t.Errorf("%s: NVRAM %q, %v; want %q", nvram, vm.NVRAM, err, want)
		}
		if strings.Contains(nvram, "<source") {
			if _, err := tower.CheckDomainXML(x); err == nil || !strings.Contains(err.Error(), "<nvram> holds an element (<source>)") {
				t.Errorf("%s: CheckDomainXML %v", nvram, err)
			}
		}
	}
}

// puckFw is puck's full definition with its firmware lines (the <loader> and the <nvram>) as given.
func puckFw(t *testing.T, loader, nvram string) string {
	t.Helper()
	x := puckFull(t)
	for old, new := range map[string]string{
		"<loader readonly='yes' type='pflash' format='raw'>/usr/share/OVMF/OVMF_CODE.fd</loader>":                                       loader,
		"<nvram template='/usr/share/OVMF/OVMF_VARS.fd' templateFormat='raw' format='raw'>/etc/libvirt/qemu/nvram/puck_VARS.fd</nvram>": nvram,
	} {
		if !strings.Contains(x, old) {
			t.Fatalf("puck's definition has no %q", old)
		}
		x = strings.Replace(x, old, new, 1)
	}
	return x
}

// Nothing in a definition has libvirt run a host program, QEMU write a host file, map a host file
// or device into the guest, read a host file into it, or reach the network through a socket
// netdev: libvirt and QEMU run as root on towerOS. Each element is refused by name, under a prefix
// or a namespace as well, and an unknown type fails closed.
func TestCheckDomainXMLRefusesHostAccess(t *testing.T) {
	const ovmf, vars = "<loader readonly='yes' type='pflash' format='raw'>/usr/share/OVMF/OVMF_CODE.fd</loader>",
		"<nvram template='/usr/share/OVMF/OVMF_VARS.fd' templateFormat='raw' format='raw'>/etc/libvirt/qemu/nvram/puck_VARS.fd</nvram>"
	fs := func(inner string) string {
		return "<filesystem type='mount'><driver type='virtiofs'/>" + inner + "<source dir='/mnt/hdd/tank'/><target dir='tank'/></filesystem>"
	}
	inOS := func(elem string) string { return strings.Replace(puckFull(t), "  </os>", "    "+elem+"\n  </os>", 1) }
	inDomain := func(elem string) string {
		return strings.Replace(puckFull(t), "  <features>", "  "+elem+"\n  <features>", 1)
	}
	refuses(t, map[string]struct{ xml, want string }{
		// programs run as root
		"virtiofsd binary":        {withDevice(t, fs("<binary path='/mnt/hdd/tank/virtiofsd'/>")), "filesystem tank has a <binary path=...>: libvirt would run that program as root"},
		"an empty binary path":    {withDevice(t, fs("<binary path=''/>")), "filesystem tank has a <binary path=...>"},
		"a binary in a namespace": {withDevice(t, fs("<y:binary xmlns:y='urn:x' path='/x'/>")), "<binary> in <filesystem> is in a namespace"},
		"a binary path, prefixed": {withDevice(t, fs("<binary y:path='/x' xmlns:y='urn:x'/>")), "<binary> has path under a namespace prefix"},
		"an interface script":     {withDevice(t, "<interface type='ethernet'><script path='/mnt/hdd/tank/up.sh'/></interface>"), "an <interface> has a <script>: libvirt would run it as root"},
		"an interface downscript": {withDevice(t, "<interface type='ethernet'><downscript path='/mnt/hdd/tank/down.sh'/></interface>"), "an <interface> has a <downscript>: libvirt would run it as root"},
		"a script with no path":   {withDevice(t, "<interface type='ethernet'><script/></interface>"), "an <interface> has a <script>"},
		"a script in a namespace": {withDevice(t, "<interface type='ethernet'><script xmlns='urn:x' path='/x'/></interface>"), "<script> in <interface> is in a namespace"},
		// host files written
		"file serial":         {withDevice(t, "<serial type='file'><source path='/mnt/hdd/backups/x'/><target port='1'/></serial>"), `a <serial> of type "file" has QEMU open a host file or device as root`},
		"pipe channel":        {withDevice(t, "<channel type='pipe'><source path='/tmp/p'/><target type='virtio' name='x'/></channel>"), `a <channel> of type "pipe" has QEMU open a host file or device`},
		"dev serial":          {withDevice(t, "<serial type='dev'><source path='/dev/ttyS0'/><target port='1'/></serial>"), `a <serial> of type "dev"`},
		"file console":        {withDevice(t, "<console type='file'><source path='/x'/><target type='serial' port='1'/></console>"), `a <console> of type "file"`},
		"file parallel":       {withDevice(t, "<parallel type='file'><source path='/x'/><target port='0'/></parallel>"), `a <parallel> of type "file"`},
		"file rng backend":    {withDevice(t, "<rng model='virtio'><backend model='egd' type='file'><source path='/x'/></backend></rng>"), `an <rng>'s <backend> of type "file"`},
		"a log on a serial":   {withDevice(t, "<serial type='pty'><log file='/mnt/hdd/backups/x.log' append='on'/><target port='1'/></serial>"), "a <serial> has a <log>: QEMU would write that host file as root"},
		"a log on a console":  {withDevice(t, "<console type='pty'><log/><target type='serial' port='1'/></console>"), "a <console> has a <log>"},
		"a log in a ns":       {withDevice(t, "<serial type='pty'><log xmlns='urn:x' file='/x'/></serial>"), "<log> in <serial> is in a namespace"},
		"file audio":          {withDevice(t, "<audio id='2' type='file' path='/mnt/hdd/backups/x.wav'/>"), `an <audio> of type "file" has QEMU write a host file as root`},
		"unknown audio":       {withDevice(t, "<audio id='2' type='wav'/>"), `an <audio> of type "wav" is not one towerui knows`},
		"writable loader":     {puckFw(t, strings.Replace(ovmf, "readonly='yes'", "readonly='no'", 1), vars), "the <loader> must be readonly='yes'"},
		"loader, no readonly": {puckFw(t, strings.Replace(ovmf, "readonly='yes' ", "", 1), vars), "the <loader> must be readonly='yes'"},
		"loader, readonly prefixed": {puckFw(t, strings.Replace(ovmf, "readonly='yes'", "y:readonly='yes' xmlns:y='urn:x'", 1), vars),
			"<loader> has readonly under a namespace prefix"},
		"loader on the replica": {puckFw(t, strings.Replace(ovmf, "/usr/share/OVMF/OVMF_CODE.fd", "/mnt/hdd/backups/OVMF_CODE.fd", 1), vars), "the <loader> /mnt/hdd/backups/OVMF_CODE.fd is not under /usr/share/OVMF/"},
		"loader through ..":     {puckFw(t, strings.Replace(ovmf, "/usr/share/OVMF/OVMF_CODE.fd", "/usr/share/OVMF/../../../mnt/hdd/x.fd", 1), vars), "the <loader> /mnt/hdd/x.fd is not under"},
		"a foreign loader":      {puckFw(t, strings.Replace(ovmf, "/usr/share/OVMF/OVMF_CODE.fd", "/usr/share/qemu/ovmf-x64/OVMF_CODE-pure-efi-tpm.fd", 1), vars), "is not under /usr/share/OVMF/"},
		"a loader with no path": {puckFw(t, "<loader readonly='yes' type='pflash'/>", vars), "the <loader> has no path: only firmware under /usr/share/OVMF/"},
		"two loaders":           {puckFw(t, ovmf+"\n    <loader readonly='no'>/mnt/hdd/x.fd</loader>", vars), "<os> has two <loader> elements"},
		"unix socket on the replica": {withDevice(t, "<channel type='unix'><source mode='bind' path='/mnt/hdd/backups/x.sock'/><target type='virtio' name='x'/></channel>"),
			`a <channel> of type "unix" uses the socket /mnt/hdd/backups/x.sock: only one under /run/libvirt/ or /var/lib/libvirt/qemu/`},
		"unix socket through ..": {withDevice(t, "<serial type='unix'><source mode='connect' path='/run/libvirt/../docker.sock'/><target port='1'/></serial>"), "uses the socket /run/docker.sock"},
		"a relative unix socket": {withDevice(t, "<channel type='unix'><source mode='bind' path='x.sock'/><target type='virtio' name='x'/></channel>"), "uses the socket x.sock"},
		"a path under a prefix":  {withDevice(t, "<channel type='unix'><source mode='bind' y:path='/x.sock' xmlns:y='urn:x'/><target type='virtio' name='x'/></channel>"), "<source> has path under a namespace prefix"},
		// host files or devices mapped into the guest
		"nvdimm": {withDevice(t, "<memory model='nvdimm'><source><path>/mnt/hdd/backups/x</path></source><target><size unit='KiB'>524288</size><node>0</node></target></memory>"),
			"a <memory> device maps the host path /mnt/hdd/backups/x into the guest"},
		"virtio-pmem":            {withDevice(t, "<memory model='virtio-pmem' access='shared'><source><path>/tmp/pmem</path></source><target><size unit='KiB'>524288</size></target></memory>"), "maps the host path /tmp/pmem"},
		"a memory path in a ns":  {withDevice(t, "<memory model='nvdimm'><source><y:path xmlns:y='urn:x'>/x</y:path></source></memory>"), "<path> in <source> is in a namespace"},
		"evdev input":            {withDevice(t, "<input type='evdev'><source dev='/dev/input/event1' grab='all'/></input>"), `an <input> of type "evdev" is not a mouse, keyboard or tablet`},
		"passthrough input":      {withDevice(t, "<input type='passthrough' bus='virtio'><source evdev='/dev/input/event1'/></input>"), `an <input> of type "passthrough"`},
		"a mouse with a source":  {withDevice(t, "<input type='mouse' bus='virtio'><source dev='/dev/input/event1'/></input>"), "an <input> with a <source> hands a host device to the guest"},
		"unknown input":          {withDevice(t, "<input type='joystick' bus='usb'/>"), `an <input> of type "joystick"`},
		"tpm passthrough":        {withDevice(t, "<tpm model='tpm-tis'><backend type='passthrough'><device path='/dev/tpm0'/></backend></tpm>"), `a <tpm> backend of type "passthrough" hands over a host TPM or socket`},
		"tpm external":           {withDevice(t, "<tpm model='tpm-crb'><backend type='external'><source type='unix' mode='connect' path='/tmp/swtpm.sock'/></backend></tpm>"), `a <tpm> backend of type "external"`},
		"a tpm with no backend":  {withDevice(t, "<tpm model='tpm-tis'/>"), `a <tpm> backend of type ""`},
		"usb hostdev":            {withDevice(t, "<hostdev mode='subsystem' type='usb'><source><vendor id='0x1234'/><product id='0xbeef'/></source></hostdev>"), `a <hostdev> of mode "subsystem" and type "usb" is not allowed: only PCI passthrough`},
		"scsi hostdev":           {withDevice(t, "<hostdev mode='subsystem' type='scsi'><source><adapter name='scsi_host0'/><address bus='0' target='0' unit='0'/></source></hostdev>"), `type "scsi"`},
		"scsi_host hostdev":      {withDevice(t, "<hostdev mode='subsystem' type='scsi_host'><source protocol='vhost' wwpn='naa.50014057667280d8'/></hostdev>"), `type "scsi_host"`},
		"mdev hostdev":           {withDevice(t, "<hostdev mode='subsystem' type='mdev' model='vfio-pci'><source><address uuid='c2177883-f1bb-47f0-914d-32a22e3a8804'/></source></hostdev>"), `type "mdev"`},
		"storage capabilities":   {withDevice(t, "<hostdev mode='capabilities' type='storage'><source><block>/dev/sdf1</block></source></hostdev>"), `a <hostdev> of mode "capabilities" and type "storage"`},
		"misc capabilities":      {withDevice(t, "<hostdev mode='capabilities' type='misc'><source><char>/dev/input/event3</char></source></hostdev>"), `type "misc"`},
		"net capabilities":       {withDevice(t, "<hostdev mode='capabilities' type='net'><source><interface>eth0</interface></source></hostdev>"), `type "net"`},
		"a pci hostdev, capable": {withDevice(t, "<hostdev mode='capabilities' type='pci'><source><address domain='0x0000' bus='0x02' slot='0x00' function='0x0'/></source></hostdev>"), `mode "capabilities" and type "pci"`},
		"lun":                    {withDevice(t, "<disk type='block' device='lun'><source dev='/dev/sdb'/><target dev='sdb' bus='scsi'/></disk>"), `device="lun"`},
		"floppy":                 {withDevice(t, "<disk type='file' device='floppy'><source file='/mnt/hdd/tank/f.img'/><target dev='fda' bus='fdc'/></disk>"), `device="floppy"`},
		// host files read into the guest
		"nvram template elsewhere": {puckFw(t, ovmf, strings.Replace(vars, "template='/usr/share/OVMF/OVMF_VARS.fd'", "template='/mnt/hdd/backups/x_VARS.fd'", 1)), "the <nvram> template /mnt/hdd/backups/x_VARS.fd is not under /usr/share/OVMF/"},
		"nvram template, prefixed": {puckFw(t, ovmf, strings.Replace(vars, "template=", "xmlns:y='urn:x' y:template=", 1)), "<nvram> has template under a namespace prefix"},
		"fw_cfg file":              {inDomain("<sysinfo type='fwcfg'><entry name='opt/com.coreos/config' file='/mnt/hdd/backups/x.ign'/></sysinfo>"), `a <sysinfo> <entry> with file="/mnt/hdd/backups/x.ign" reads a host file into the guest`},
		"fw_cfg empty file":        {inDomain("<sysinfo type='fwcfg'><entry name='opt/x' file=''/></sysinfo>"), "a <sysinfo> <entry> with file="},
		"fw_cfg file in a ns":      {inDomain("<sysinfo type='fwcfg'><y:entry xmlns:y='urn:x' name='opt/x' file='/x'/></sysinfo>"), "<entry> in <sysinfo> is in a namespace"},
		"ACPI table":               {inOS("<acpi><table type='slic'>/mnt/hdd/backups/slic.dat</table></acpi>"), "an <acpi> <table> under <os> reads a host file into the guest"},
		"ACPI table in a ns":       {inOS("<acpi><table xmlns='urn:x' type='slic'>/x</table></acpi>"), "<table> in <acpi> is in a namespace"},
		// socket netdevs
		"server, no address":     {withDevice(t, "<interface type='server'><source port='5558'/></interface>"), `an <interface> of type "server" has a <source> with no address: it would reach every address`},
		"server on the LAN":      {withDevice(t, "<interface type='server'><source address='192.0.2.2' port='5558'/></interface>"), `an <interface> of type "server" reaches 192.0.2.2`},
		"client to the LAN":      {withDevice(t, "<interface type='client'><source address='192.0.2.4' port='5558'/></interface>"), `of type "client" reaches 192.0.2.4`},
		"mcast":                  {withDevice(t, "<interface type='mcast'><source address='230.0.0.1' port='5558'/></interface>"), `of type "mcast" reaches 230.0.0.1`},
		"udp to the LAN":         {withDevice(t, "<interface type='udp'><source address='192.0.2.4' port='5555'><local address='127.0.0.1' port='5556'/></source></interface>"), `of type "udp" reaches 192.0.2.4`},
		"udp, no local address":  {withDevice(t, "<interface type='udp'><source address='127.0.0.1' port='5555'><local port='5556'/></source></interface>"), `of type "udp" has a <local> with no address`},
		"udp, no local":          {withDevice(t, "<interface type='udp'><source address='127.0.0.1' port='5555'/></interface>"), `of type "udp" has a <source> with no <local>`},
		"server with no source":  {withDevice(t, "<interface type='server'/>"), `of type "server" has no <source>`},
		"an address, prefixed":   {withDevice(t, "<interface type='server'><source y:address='192.0.2.2' xmlns:y='urn:x' port='1'/></interface>"), "<source> has address under a namespace prefix"},
		"unknown interface type": {withDevice(t, "<interface type='socket'><source address='127.0.0.1'/></interface>"), `an <interface> of type "socket" is not one towerui knows`},
	})
	for k, x := range map[string]string{
		"a pty serial":           withDevice(t, "<serial type='pty'><target port='1'/></serial>"),
		"a usb tablet":           withDevice(t, "<input type='tablet' bus='usb'/>"),
		"a pci hostdev, no mode": withDevice(t, "<hostdev type='pci' managed='yes'><source><address domain='0x0000' bus='0x02' slot='0x00' function='0x0'/></source></hostdev>"),
		"no loader":              puckFw(t, "", vars),
		"no nvram template":      puckFw(t, ovmf, "<nvram>/etc/libvirt/qemu/nvram/puck_VARS.fd</nvram>"),
		"OVMF's secure firmware": puckFw(t, strings.Replace(ovmf, "OVMF_CODE.fd", "OVMF_CODE.secboot.fd", 1), strings.Replace(vars, "OVMF_VARS.fd", "OVMF_VARS.secboot.fd", 1)),
		"the blank recipe":       tower.BlankXML(tower.BlankSpec{Name: "x", MemoryGiB: 1, VCPUs: 1, ISO: "/mnt/hdd/isos/u.iso"}),
	} {
		if _, err := tower.CheckDomainXML(x); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	// these pass the host-access rules, but none is what towerui writes: the allowlist refuses them
	for k, x := range map[string]string{
		"virtiofs, no binary path": withDevice(t, fs("<binary xattr='on'><cache mode='always'/></binary>")),
		"libvirt's own socket":     withDevice(t, "<channel type='unix'><source mode='bind' path='/var/lib/libvirt/qemu/channel/target/domain-1-puck/org.qemu.guest_agent.0'/><target type='virtio' name='org.qemu.guest_agent.0'/></channel>"),
		"a socket in /run/libvirt": withDevice(t, "<serial type='unix'><source mode='bind' path='/run/libvirt/qemu/puck.serial'/><target port='1'/></serial>"),
		"no socket path":           withDevice(t, "<channel type='unix'><source mode='bind'/><target type='virtio' name='x'/></channel>"),
		"spice audio":              withDevice(t, "<audio id='2' type='spice'/>"),
		"a dimm, no path":          withDevice(t, "<memory model='dimm'><target><size unit='KiB'>524288</size><node>0</node></target></memory>"),
		"smbios sysinfo":           inDomain("<sysinfo type='smbios'><system><entry name='manufacturer'>Fedora</entry></system></sysinfo>"),
		"fw_cfg value":             inDomain("<sysinfo type='fwcfg'><entry name='opt/com.example/name'>example value</entry></sysinfo>"),
		"server on loopback":       withDevice(t, "<interface type='server'><source address='127.0.0.1' port='5558'/></interface>"),
		"udp on loopback":          withDevice(t, "<interface type='udp'><source address='::1' port='5555'><local address='::1' port='5556'/></source></interface>"),
		"direct and user networks": withDevice(t, "<interface type='direct'><source dev='eth0' mode='bridge'/></interface>\n    <interface><model type='virtio'/></interface>"),
	} {
		refusedAsUnknown(t, k, x)
	}
	// a copy writes towerOS's firmware lines, so the puck.v2 from its previous host passes too
	for name, src := range map[string]string{"puck": puckFull(t), "puck.v2": puckV2(t)} {
		x, _, err := tower.CopyXML(tower.CopySpec{Name: "next", UUID: "u", ISO: "/mnt/hdd/isos/u.iso", SourceXML: src})
		if err == nil {
			_, err = tower.CheckDomainXML(x)
		}
		if err != nil {
			t.Errorf("a copy of %s: %v", name, err)
		}
	}
}

// blankReadBack is towerui's recipe as libvirt writes it back once defined (virsh dumpxml
// --inactive): a UUID and MAC, and the addresses it gives each device, the CD-ROM's IDE drive
// included.
func blankReadBack(iso bool) string {
	x := tower.BlankXML(tower.BlankSpec{Name: "x", MemoryGiB: 4, VCPUs: 2, ISO: map[bool]string{true: "/mnt/hdd/isos/u.iso"}[iso]})
	for old, new := range map[string]string{
		"  <name>x</name>\n":                                               "  <name>x</name>\n  <uuid>0b1c2d3e-4f50-4617-8899-aabbccddeeff</uuid>\n",
		"<memory unit='GiB'>4</memory>":                                    "<memory unit='KiB'>4194304</memory>",
		"<currentMemory unit='GiB'>4</currentMemory>":                      "<currentMemory unit='KiB'>4194304</currentMemory>",
		"      <boot order='1'/>\n":                                        "      <boot order='1'/>\n      <address type='pci' domain='0x0000' bus='0x00' slot='0x04' function='0x0'/>\n",
		"      <boot order='2'/>\n":                                        "      <boot order='2'/>\n      <address type='drive' controller='0' bus='0' target='0' unit='0'/>\n",
		"<controller type='ide' index='0'/>":                               "<controller type='ide' index='0'>\n      <address type='pci' domain='0x0000' bus='0x00' slot='0x01' function='0x1'/>\n    </controller>",
		"<controller type='virtio-serial' index='0'/>":                     "<controller type='virtio-serial' index='0'>\n      <address type='pci' domain='0x0000' bus='0x00' slot='0x05' function='0x0'/>\n    </controller>",
		"    <interface type='bridge'>\n":                                  "    <interface type='bridge'>\n      <mac address='52:54:00:12:34:56'/>\n",
		"      <driver name='vhost' queues='4'/>\n":                        "      <driver name='vhost' queues='4'/>\n      <address type='pci' domain='0x0000' bus='0x00' slot='0x03' function='0x0'/>\n",
		"      <target type='virtio' name='org.qemu.guest_agent.0'/>\n":    "      <target type='virtio' name='org.qemu.guest_agent.0'/>\n      <address type='virtio-serial' controller='0' bus='0' port='1'/>\n",
		"      <model type='vga' vram='16384' heads='1' primary='yes'/>\n": "      <model type='vga' vram='16384' heads='1' primary='yes'/>\n      <address type='pci' domain='0x0000' bus='0x00' slot='0x02' function='0x0'/>\n",
	} {
		x = strings.Replace(x, old, new, 1)
	}
	return x
}

// CheckDomainXML accepts only the elements, attributes and values towerui knows: those of Tower's
// own definitions, its recipe and its copies, and what libvirt writes back for them. Whatever
// else a definition could make libvirt or QEMU do as root (a socket to libvirtd, a <rom> file, an
// rng or TPM state on a host path, a vhost-user server socket, a passt log, a varstore, an element
// a later libvirt adds) is refused by name, so that a hazard nobody listed is refused too.
func TestCheckDomainXMLAcceptsOnlyWhatTowerUIKnows(t *testing.T) {
	accepted := map[string]string{
		"the recipe":                    tower.BlankXML(tower.BlankSpec{Name: "x", MemoryGiB: 1, VCPUs: 1}),
		"the recipe with an ISO":        tower.BlankXML(tower.BlankSpec{Name: "x", MemoryGiB: 1, VCPUs: 1, ISO: "/mnt/hdd/isos/u.iso"}),
		"the recipe, read back":         blankReadBack(false),
		"the recipe with an ISO, back":  blankReadBack(true),
		"puck":                          puckFull(t),
		"puck.v2 with towerOS firmware": puckV2OnTowerOS(t),
		"metadata holds anything":       strings.Replace(puckFull(t), "  <memory ", "  <metadata>\n    <x:anything xmlns:x='urn:x' file='/etc/shadow'><x:rom/></x:anything>\n  </metadata>\n  <memory ", 1),
		"a hostdev's ROM BAR off":       strings.Replace(puckFull(t), "<driver name='vfio'/>", "<driver name='vfio'/>\n      <rom bar='off'/>", 1),
		"a hostdev's ROM BAR on":        strings.Replace(puckFull(t), "<driver name='vfio'/>", "<driver name='vfio'/>\n      <rom bar='on'/>", 1),
		"a q35 SATA CD-ROM, read back":  withDevice(t, "<disk type='file' device='cdrom'><driver name='qemu' type='raw'/><source file='/mnt/hdd/isos/u.iso'/><target dev='sda' bus='sata'/><readonly/><address type='drive' controller='0' bus='0' target='0' unit='0'/></disk>"),
	}
	calls, err := runnertest.ReadCalls(filepath.Join("testdata", "real", "calls.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if len(c.Argv) == 4 && c.Argv[1] == "dumpxml" {
			accepted["real "+c.Argv[3]] = string(c.Result().Stdout)
			for _, iso := range []string{"", "/mnt/hdd/isos/u.iso"} {
				if x, _, err := tower.CopyXML(tower.CopySpec{Name: "next", UUID: "u", ISO: iso, SourceXML: string(c.Result().Stdout)}); err == nil {
					accepted["a copy of "+c.Argv[3]+" "+iso] = x
				}
			}
		}
	}
	for k, x := range accepted {
		if _, err := tower.CheckDomainXML(x); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	inOS := func(e string) string { return strings.Replace(puckFull(t), "  </os>", "    "+e+"\n  </os>", 1) }
	refuses(t, map[string]struct{ xml, want string }{
		// the review's hazards
		"libvirtd's socket":        {withDevice(t, "<channel type='unix'><source mode='connect' path='/run/libvirt/libvirt-sock'/><target type='virtio' name='x'/></channel>"), "<devices><channel><source> is not an element towerui accepts; edit it on Tower with virsh"},
		"virtqemud's socket":       {withDevice(t, "<channel type='unix'><source mode='connect' path='/run/libvirt/virtqemud-sock'/><target type='virtio' name='x'/></channel>"), "<devices><channel><source> is not an element towerui accepts"},
		"another VM's monitor":     {withDevice(t, "<channel type='unix'><source mode='bind' path='/var/lib/libvirt/qemu/domain-1-gateway/monitor.sock'/><target type='virtio' name='x'/></channel>"), "<devices><channel><source> is not an element"},
		"a unix serial":            {withDevice(t, "<serial type='unix'><source mode='connect' path='/run/libvirt/libvirt-sock'/><target port='1'/></serial>"), "<devices><serial> type='unix' is not a value towerui accepts"},
		"a CD-ROM of a host disk":  {withDevice(t, "<disk type='block' device='cdrom'><source dev='/dev/nvme0n1'/><target dev='hdb' bus='ide'/><readonly/></disk>"), `cdrom hdb is type="block"`},
		"a hostdev's ROM file":     {strings.Replace(puckFull(t), "<driver name='vfio'/>", "<driver name='vfio'/>\n      <rom file='/etc/shadow'/>", 1), "<devices><hostdev><rom> has file=, which towerui does not accept"},
		"a hostdev's ROM, off":     {strings.Replace(puckFull(t), "<driver name='vfio'/>", "<driver name='vfio'/>\n      <rom enabled='no'/>", 1), "<devices><hostdev><rom> has enabled=, which towerui does not accept"},
		"a hostdev's ROM BAR, odd": {strings.Replace(puckFull(t), "<driver name='vfio'/>", "<driver name='vfio'/>\n      <rom bar='maybe'/>", 1), "<devices><hostdev><rom> bar='maybe' is not a value towerui accepts"},
		"an interface's ROM":       {strings.Replace(puckFull(t), "<model type='virtio'/>", "<model type='virtio'/>\n      <rom file='/etc/shadow'/>", 1), "<devices><interface><rom> is not an element towerui accepts"},
		"a random rng of a disk":   {withDevice(t, "<rng model='virtio'><backend model='random'>/dev/nvme0n1</backend></rng>"), "<devices><rng> is not an element towerui accepts"},
		"TPM state on a file":      {strings.Replace(puckFull(t), "<profile name='default-v1'/>", "<profile name='default-v1'/>\n        <source type='file' path='/etc/shadow'/>", 1), "<devices><tpm><backend><source> is not an element towerui accepts"},
		"TPM state in a directory": {strings.Replace(puckFull(t), "<profile name='default-v1'/>", "<source type='dir' path='/mnt/hdd/backups'/>", 1), "<devices><tpm><backend><source> is not an element"},
		"a vhost-user server":      {withDevice(t, "<interface type='vhostuser'><source type='unix' path='/run/libvirt/qemu/x.sock' mode='server'/><model type='virtio'/></interface>"), "<devices><interface> type='vhostuser' is not a value towerui accepts"},
		"a passt log file":         {withDevice(t, "<interface type='user'><backend type='passt' logFile='/etc/shadow'/></interface>"), "<devices><interface> type='user' is not a value towerui accepts"},
		"a passt log on a bridge":  {strings.Replace(puckFull(t), "<model type='virtio'/>", "<model type='virtio'/>\n      <backend type='passt' logFile='/etc/shadow'/>", 1), "<devices><interface><backend> is not an element towerui accepts"},
		"a varstore":               {inOS("<varstore path='/etc/libvirt/qemu/nvram/gateway_VARS.fd'/>"), "<os><varstore> is not an element towerui accepts"},
		// what nobody listed
		"an unknown device":         {withDevice(t, "<foo/>"), "<devices><foo> is not an element towerui accepts; edit it on Tower with virsh"},
		"a later libvirt's pstore":  {withDevice(t, "<pstore backend='acpi-erst'><path>/mnt/hdd/backups/x</path><size unit='KiB'>8</size></pstore>"), "<devices><pstore> is not an element towerui accepts"},
		"a later libvirt's crypto":  {withDevice(t, "<crypto model='virtio' type='qemu'><backend model='builtin' queues='1'/></crypto>"), "<devices><crypto> is not an element"},
		"an element at the top":     {strings.Replace(puckFull(t), "  <features>", "  <seclabel type='none'/>\n  <features>", 1), "<seclabel> is not an element towerui accepts"},
		"an unknown attribute":      {strings.Replace(puckFull(t), "<disk type='block' device='disk'>", "<disk type='block' device='disk' rawio='yes'>", 1), "<devices><disk> has rawio=, which towerui does not accept; edit it on Tower with virsh"},
		"a VNC socket":              {withDevice(t, "<graphics type='vnc' socket='/run/libvirt/libvirt-sock'/>"), "<devices><graphics> has socket=, which towerui does not accept"},
		"a qcow2 disk":              {strings.Replace(puckFull(t), "<driver name='qemu' type='raw' cache='none' io='native' discard='unmap'/>", "<driver name='qemu' type='qcow2'/>", 1), "<devices><disk><driver> type='qcow2' is not a value towerui accepts"},
		"another bridge":            {strings.Replace(puckFull(t), "<source bridge='br0'/>", "<source bridge='docker0'/>", 1), "<devices><interface><source> bridge='docker0' is not a value towerui accepts"},
		"an interface with no type": {withDevice(t, "<interface><model type='virtio'/></interface>"), "<devices><interface> without type= is type='user' to libvirt, which towerui does not accept"},
		"a channel with no type":    {withDevice(t, "<channel><target type='virtio' name='x'/></channel>"), "<devices><channel> without type= is type='pty' to libvirt"},
		"a crash dump":              {strings.Replace(puckFull(t), "<on_crash>restart</on_crash>", "<on_crash>coredump-destroy</on_crash>", 1), `<on_crash> holds "coredump-destroy", which is not a value towerui accepts`},
		"an element in a namespace": {withDevice(t, "<y:watchdog xmlns:y='urn:x' model='itco' action='reset'/>"), "<devices><watchdog> is in a namespace, which towerui does not accept"},
		"a domain attribute":        {strings.Replace(puckFull(t), "<domain type='kvm'>", "<domain type='kvm' id='3'>", 1), "<domain> has id=, which towerui does not accept"},
		"another domain type":       {strings.Replace(puckFull(t), "<domain type='kvm'>", "<domain type='qemu'>", 1), "<domain> type='qemu' is not a value towerui accepts"},
	})
}

// A <varstore> (libvirt 12.3) is a file undefine --nvram deletes, as the NVRAM is: it is read,
// cleaned, and named as such when it has no path, never read as none.
func TestParseDomainXMLReadsTheVarstore(t *testing.T) {
	for varstore, want := range map[string]string{
		"<varstore path='/etc/libvirt/qemu/nvram//puck_VARS.fd'/>": "/etc/libvirt/qemu/nvram/puck_VARS.fd",
		"<varstore path='/etc/shadow'/>":                           "/etc/shadow",
		"<varstore/>":                                              "<varstore>",
		"":                                                         "",
	} {
		vm, err := tower.ParseDomainXML([]byte(strings.Replace(puckFull(t), "  </os>", "    "+varstore+"\n  </os>", 1)))
		if err != nil || vm.Varstore != want {
			t.Errorf("%s: Varstore %q, %v; want %q", varstore, vm.Varstore, err, want)
		}
	}
}

// The emulator is the program libvirt runs as root at define: it is read from the parsed
// definition, one <emulator> whose text is towerOS's QEMU, so a decoy in a comment or a CDATA
// section, beside a real one spelled <emulator >, does not pass.
func TestCheckDomainXMLReadsTheEmulator(t *testing.T) {
	x := puckFull(t)
	emu := "<emulator>/usr/bin/qemu-system-x86_64</emulator>"
	with := func(new string) string {
		t.Helper()
		if !strings.Contains(x, emu) {
			t.Fatalf("puck's definition has no %q", emu)
		}
		return strings.Replace(x, emu, new, 1)
	}
	refuses(t, map[string]struct{ xml, want string }{
		"a comment decoy, a spaced tag": {with("<!-- " + emu + " -->\n    <emulator >/tmp/evil.sh</emulator >"), "the <emulator> must be /usr/bin/qemu-system-x86_64"},
		"a CDATA decoy in the description": {strings.Replace(with("<emulator >/tmp/evil.sh</emulator >"), "<name>puck</name>", "<name>puck</name>\n  <description><![CDATA["+emu+"]]></description>", 1),
			"the <emulator> must be /usr/bin/qemu-system-x86_64"},
		"two emulators":    {with(emu + "\n    <emulator >/tmp/evil.sh</emulator>"), "2 <emulator> elements, want exactly 1"},
		"none":             {with("<!-- " + emu + " -->"), "0 <emulator> elements, want exactly 1"},
		"text around it":   {with("<emulator> /usr/bin/qemu-system-x86_64</emulator>"), "the <emulator> must be /usr/bin/qemu-system-x86_64"},
		"an element in it": {with("<emulator>/usr/bin/<x/>qemu-system-x86_64</emulator>"), "<emulator> holds an element"},
		"in a namespace":   {with("<emulator xmlns='urn:x'>/tmp/evil.sh</emulator>\n    " + emu), "<emulator> in <devices> is in a namespace"},
	})
	// a comment beside the one emulator is fine, and so is the emulator's text split by a comment
	for k, x := range map[string]string{
		"a comment beside it": with("<!-- the QEMU towerOS ships -->\n    " + emu),
		"a comment inside it": with("<emulator>/usr/bin/qemu-<!-- x -->system-x86_64</emulator>"),
		"its text in CDATA":   with("<emulator><![CDATA[/usr/bin/qemu-system-x86_64]]></emulator>"),
	} {
		if _, err := tower.CheckDomainXML(x); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
}

// libvirt builds the guest agent's socket path from the channel's target name, and QEMU reads a
// VNC keymap from a host path: the name is the guest agent's alone, and a keymap is refused, as are
// TPM profile attributes no definition carries.
func TestCheckDomainXMLRefusesNamedHostPaths(t *testing.T) {
	refuses(t, map[string]struct{ xml, want string }{
		"a channel name through ..": {withDevice(t, "<channel type='unix'><target type='virtio' name='../../../../../../../../tmp/canary'/></channel>"),
			"<devices><channel><target> name='../../../../../../../../tmp/canary' is not a value towerui accepts"},
		"another channel name": {withDevice(t, "<channel type='unix'><target type='virtio' name='org.qemu.other'/></channel>"), "name='org.qemu.other' is not a value towerui accepts"},
		"a VNC keymap":         {withDevice(t, "<graphics type='vnc' port='-1' keymap='/tmp/km-canary'/>"), "<devices><graphics> has keymap=, which towerui does not accept"},
		"a TPM profile source": {strings.Replace(puckFull(t), "<profile name='default-v1'/>", "<profile source='local:restricted'/>", 1), "<devices><tpm><backend><profile> has source=, which towerui does not accept"},
		"a TPM profile flag":   {strings.Replace(puckFull(t), "<profile name='default-v1'/>", "<profile name='default-v1' removeDisabled='check'/>", 1), "has removeDisabled=, which towerui does not accept"},
	})
}

// libvirt refuses an IDE controller on a q35 machine, so a copy of gateway (pc-q35) with an ISO gets
// its CD-ROM on SATA, at the first free sdX; an i440fx source keeps IDE's hda.
func TestCopyXMLPutsTheCDROMOnSATAForQ35(t *testing.T) {
	calls, err := runnertest.ReadCalls(filepath.Join("testdata", "real", "calls.json"))
	if err != nil {
		t.Fatal(err)
	}
	var gateway string
	for _, c := range calls {
		if slices.Equal(c.Argv, tower.ArgvDumpXML("gateway")) {
			gateway = string(c.Result().Stdout)
		}
	}
	if !strings.Contains(gateway, "machine='pc-q35-") {
		t.Fatalf("gateway's real definition is not q35:\n%s", gateway)
	}
	x, _, err := tower.CopyXML(tower.CopySpec{Name: "gw-next", UUID: "u", ISO: "/mnt/hdd/isos/u.iso", SourceXML: gateway})
	if err != nil {
		t.Fatal(err)
	}
	want := "<source file='/mnt/hdd/isos/u.iso'/>\n      <target dev='sda' bus='sata'/>"
	if !strings.Contains(x, want) || strings.Contains(x, "bus='ide'") {
		t.Fatalf("the CD-ROM is not on SATA:\n%s", x)
	}
	if _, err := tower.CheckDomainXML(x); err != nil {
		t.Fatal(err)
	}
	// a q35 source with a SATA disk on sda gets the next free one
	withSDA := strings.Replace(gateway, "<target dev='hdc' bus='virtio'/>", "<target dev='sda' bus='sata'/>", 1)
	if x, _, err := tower.CopyXML(tower.CopySpec{Name: "gw-next", UUID: "u", ISO: "/mnt/hdd/isos/u.iso", SourceXML: withSDA}); err != nil || !strings.Contains(x, "<target dev='sdb' bus='sata'/>\n      <readonly/>") {
		t.Fatalf("sda taken: %v\n%s", err, x)
	}
	// i440fx: IDE, as before
	if x, _, err := tower.CopyXML(tower.CopySpec{Name: "n", UUID: "u", ISO: "/mnt/hdd/isos/u.iso", SourceXML: puckFull(t)}); err != nil || !strings.Contains(x, "<target dev='hda' bus='ide'/>") {
		t.Fatalf("i440fx: %v\n%s", err, x)
	}
}

// libvirt's own read-backs (virsh dumpxml --inactive) of what towerui defines pass CheckDomainXML:
// the recipe with and without an ISO, captured on Tower (tower-*), and libvirt 12.3.0's in a
// container with towerOS's packages (libvirt-*) of the recipe, a q35 variant and copies of the four
// VMs with and without an ISO.
func TestCheckDomainXMLAcceptsLibvirtsReadBacks(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "real", "readback", "*.xml"))
	if err != nil || len(files) < 12 {
		t.Fatalf("read-backs %q: %v", files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tower.CheckDomainXML(string(b)); err != nil {
			t.Errorf("%s: %v", filepath.Base(f), err)
		}
	}
}
