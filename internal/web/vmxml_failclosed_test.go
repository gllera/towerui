package web

import (
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// The XML editor refuses a console off loopback, a disk device other than disk or cdrom, a disk
// towerui cannot place on a dataset, a path through ".." onto the replica, a disk libvirt would
// read elsewhere than towerui (a decoy attribute, a second <source>, an attribute written twice, a
// namespace declaration named like an attribute, an attribute it reads under a prefix, a DOCTYPE)
// and an element in libvirt's QEMU namespace, whose arguments reach QEMU past all of those, before
// anything runs under Tower's lock.
func TestXMLSaveRefusesConsoleAndDiskBypasses(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	answerScript(ts, "towerui-define", runner.Result{})
	dev := func(d string) string { return strings.Replace(x, "</devices>", d+"\n  </devices>", 1) }
	own := "/mnt/nvme/vms/Desktop 11/vdisk1.img"
	// qemu puts a qemu:commandline with args last in the definition
	qemu := func(args ...string) string {
		y := strings.Replace(x, "<domain type='kvm'>", "<domain type='kvm' xmlns:qemu='http://libvirt.org/schemas/domain/qemu/1.0'>", 1)
		return strings.Replace(y, "</domain>", "  <qemu:commandline><qemu:arg value='"+strings.Join(args, "'/><qemu:arg value='")+"'/></qemu:commandline>\n</domain>", 1)
	}
	disk := "<source file='" + own + "'/>"
	// onDisk rewrites Desktop 11's own disk: its type and its <source> element(s)
	onDisk := func(typ, source string) string {
		y := strings.Replace(x, "<disk type='file' device='disk'>", "<disk type='"+typ+"' device='disk'>", 1)
		return strings.Replace(y, disk, source, 1)
	}
	for k, c := range map[string]struct{ xml, want string }{
		"listen ::":              {dev("<graphics type='vnc' port='-1' listen='::'/>"), "the console listens on ::; it must listen on 127.0.0.1"},
		"listen LAN":             {dev("<graphics type='vnc' port='-1' listen='192.0.2.2'/>"), "the console listens on 192.0.2.2"},
		"listen element ::":      {dev("<graphics type='vnc' port='-1'><listen type='address' address='::'/></graphics>"), "the console listens on ::"},
		"spice LAN":              {dev("<graphics type='spice' listen='192.0.2.2'/>"), "the console listens on 192.0.2.2"},
		"network":                {dev("<graphics type='vnc' port='-1'><listen type='network' network='default'/></graphics>"), "<listen type='network'>"},
		"lun on the replica":     {dev("<disk type='block' device='lun'><source dev='/dev/zvol/hdd/backups/nvme/vms/puck/disk0'/><target dev='sdb' bus='scsi'/></disk>"), `device="lun"`},
		"floppy on the replica":  {dev("<disk type='block' device='floppy'><source dev='/dev/zvol/hdd/backups/nvme/vms/puck/disk0'/><target dev='fda' bus='fdc'/></disk>"), `device="floppy"`},
		"volume":                 {dev("<disk type='volume' device='disk'><source pool='backups' volume='x'/><target dev='vdb' bus='virtio'/></disk>"), `vdb is type="volume"`},
		"zvol by minor":          {onDisk("block", "<source dev='/dev/zd32'/>"), "/dev/zd32 is not on a known dataset"},
		"dot-dot to the replica": {strings.Replace(x, disk, "<source file='/mnt/nvme/../hdd/backups/x.img'/>", 1), "hdd/backups is under hdd/backups"},
		// a decoy beside the path libvirt reads
		"block disk, decoy file":      {onDisk("block", "<source file='"+own+"' dev='/dev/zvol/hdd/backups/nvme/vms/puck/disk0'/>"), "<source> has both file and dev"},
		"volume, decoy file":          {onDisk("volume", "<source pool='backups' volume='x' file='"+own+"'/>"), `is type="volume"`},
		"network, decoy file":         {onDisk("network", "<source protocol='nbd' name='x' file='"+own+"'><host name='192.0.2.4'/></source>"), `is type="network"`},
		"first source on the replica": {onDisk("file", "<source file='/mnt/hdd/backups/nvme/x.img'/>"+disk), "has 2 <source> elements"},
		"file under a prefix":         {onDisk("file", "<source file='/mnt/hdd/backups/nvme/x.img' y:file='"+own+"' xmlns:y='urn:x'/>"), "<source> has two file attributes"},
		"doctype listen default":      {"<!DOCTYPE domain [<!ATTLIST graphics listen CDATA '192.0.2.2'>]>\n" + dev("<graphics type='vnc' port='-1'/>"), "a <!DOCTYPE> is not allowed"},
		"xmlns:device on the replica": {dev("<disk type='file' xmlns:device='cdrom'><source file='/mnt/hdd/backups/nvme/x.img'/><target dev='hdb' bus='ide'/><readonly/></disk>"), "<disk> declares xmlns:device"},
		"unit under a prefix":         {strings.Replace(x, "<memory unit='KiB'>31457280</memory>", "<memory y:unit='b' xmlns:y='urn:x'>33554432</memory>", 1), "<memory> has unit under a namespace prefix"},
		// arguments QEMU takes as they are, past every rule above
		"qemu:commandline -vnc on the LAN":       {qemu("-vnc", "192.0.2.2:0"), "<commandline> is in libvirt's QEMU namespace"},
		"qemu:commandline -drive on the replica": {qemu("-drive", "file=/dev/zvol/hdd/backups/nvme/vms/puck/disk0,format=raw,if=virtio"), "<commandline> is in libvirt's QEMU namespace"},
	} {
		w := ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {c.xml}}, true)
		if !strings.Contains(errShown(t, w), c.want) {
			t.Errorf("%s: err %q, want %q", k, errShown(t, w), c.want)
		}
	}
	if ranUnderLock(ts) {
		t.Fatalf("a refused save ran under Tower's lock: %q", ts.fake.Calls())
	}
}

// A new VM's XML passes the same disk checks: checkNewXML's "exactly one disk, on the new zvol"
// reads the path libvirt would open, so a decoy naming the new zvol does not get the create
// script to run.
func TestNewVMCreateRefusesDiskDecoys(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	answerScript(ts, "towerui-create", runner.Result{Stdout: []byte("DONE\n")})
	open, source := "<disk type='block' device='disk'>", "<source dev='/dev/zvol/nvme/vms/ui-test/disk0'/>"
	edit := func(typ, src string) string {
		y := strings.Replace(blank(false), open, "<disk type='"+typ+"' device='disk'>", 1)
		return strings.Replace(y, source, src, 1)
	}
	for k, c := range map[string]struct{ xml, want string }{
		"volume, decoy dev":           {edit("volume", "<source pool='backups' volume='x' dev='/dev/zvol/nvme/vms/ui-test/disk0'/>"), `is type="volume"`},
		"first source on the replica": {edit("block", "<source dev='/dev/zvol/hdd/backups/nvme/vms/puck/disk0'/>"+source), "has 2 <source> elements"},
		"file disk, decoy dev":        {edit("file", "<source file='/mnt/hdd/backups/nvme/x.img' dev='/dev/zvol/nvme/vms/ui-test/disk0'/>"), "<source> has both file and dev"},
	} {
		f := url.Values{}
		for k, v := range newForm {
			f[k] = v
		}
		f.Set("xml", c.xml)
		w := ts.do("POST", "/vm/new", f, true)
		if !strings.Contains(errShown(t, w), c.want) {
			t.Errorf("%s: err %q, want %q", k, errShown(t, w), c.want)
		}
	}
	if n := len(scriptCalls(ts, "towerui-create")); n != 0 {
		t.Fatalf("a refused create ran the create script under Tower's lock (%d times)", n)
	}
}

// libvirt reads the first <name> and <uuid> in no namespace, encoding/xml the last in any: an edit
// of puck whose first name and UUID are gateway's would redefine gateway, which is protected and
// running, from puck's editor. It is refused before anything runs under Tower's lock.
func TestXMLSaveRefusesAnotherVMsNameAndUUIDFirst(t *testing.T) {
	ts := newTestServer(t)
	answerScript(ts, "towerui-define", runner.Result{})
	b, err := os.ReadFile("../tower/testdata/dumpxml-puck-full.xml")
	if err != nil {
		t.Fatal(err)
	}
	gateway, puck := tower.DomainUUID(towertest.DumpXML["gateway"]), tower.DomainUUID(towertest.DumpXML["puck"])
	own := "<uuid>81efe34f-ffc2-47b3-acab-d6e3a5ab0430</uuid>" // the full definition's: towertest's puck has its own
	for k, c := range map[string]struct{ name, uuid, want string }{
		"on one line":        {"<name>gateway</name><name>puck</name>", "<uuid>" + gateway + "</uuid><uuid>" + puck + "</uuid>", "<domain> has two <name> elements"},
		"puck in namespaces": {"<name>gateway</name>\n  <name xmlns='urn:x'>puck</name>", "<uuid>" + gateway + "</uuid>\n  <y:uuid xmlns:y='urn:x'>" + puck + "</y:uuid>", "<name> in <domain> is in a namespace"},
	} {
		x := strings.Replace(strings.Replace(string(b), "<name>puck</name>", c.name, 1), own, c.uuid, 1)
		w := ts.do("POST", "/vm/puck/xml", url.Values{"xml": {x}}, true)
		if !strings.Contains(errShown(t, w), c.want) {
			t.Errorf("%s: err %q, want %q", k, errShown(t, w), c.want)
		}
	}
	if ranUnderLock(ts) {
		t.Fatalf("a refused save ran under Tower's lock: %q", ts.fake.Calls())
	}
}

// A new VM's XML is read alike too: a blank recipe whose first <name> and <uuid> are gateway's
// (the later empty <uuid> in a namespace passing towerui's "no <uuid>" rule) would be gateway to
// libvirt, and the create script would redefine it.
func TestNewVMCreateRefusesAnotherVMsNameFirst(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	answerScript(ts, "towerui-create", runner.Result{Stdout: []byte("DONE\n")})
	x := strings.Replace(blank(false), "<name>ui-test</name>", "<name>gateway</name><name>ui-test</name>\n  <uuid>"+
		tower.DomainUUID(towertest.DumpXML["gateway"])+"</uuid><y:uuid xmlns:y='urn:x'/>", 1)
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", x)
	w := ts.do("POST", "/vm/new", f, true)
	if !strings.Contains(errShown(t, w), "<domain> has two <name> elements") || ranUnderLock(ts) {
		t.Fatalf("err %q calls %q", errShown(t, w), ts.fake.Calls())
	}
}
