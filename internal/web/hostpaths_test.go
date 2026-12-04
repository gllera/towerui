package web

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// The XML editor refuses a device that reaches the network past the console listen rule (a
// network character device off loopback or with no host, a D-Bus display off a unix: socket, a
// port forward off loopback or on every address) before anything runs under Tower's lock.
func TestXMLSaveRefusesNetworkFacingDevices(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	answerScript(ts, "towerui-define", runner.Result{})
	dev := func(d string) string { return strings.Replace(x, "</devices>", d+"\n  </devices>", 1) }
	for k, c := range map[string]struct{ xml, want string }{
		"tcp serial bind on 0.0.0.0":   {dev("<serial type='tcp'><source mode='bind' host='0.0.0.0' service='2445'/><target port='1'/></serial>"), "0.0.0.0 is not allowed"},
		"tcp serial bind on no host":   {dev("<serial type='tcp'><source mode='bind' service='2445'/><target port='1'/></serial>"), `a <serial> of type "tcp" has a <source> with no host`},
		"tcp serial on a LAN address":  {dev("<serial type='tcp'><source mode='bind' host='192.0.2.2' service='2445'/><target port='1'/></serial>"), `a <serial> of type "tcp" reaches 192.0.2.2`},
		"udp serial":                   {dev("<serial type='udp'><source mode='bind' host='127.0.0.1' service='1'/><source mode='connect' host='192.0.2.4' service='1'/></serial>"), `a <serial> of type "udp" reaches 192.0.2.4`},
		"telnet serial":                {dev("<serial type='tcp'><source mode='bind' host='192.0.2.2' service='23'/><protocol type='telnet'/></serial>"), "reaches 192.0.2.2"},
		"usb redirection":              {dev("<redirdev bus='usb' type='tcp'><source mode='connect' host='192.0.2.4' service='4000'/></redirdev>"), `a <redirdev> of type "tcp" reaches 192.0.2.4`},
		"smartcard passthrough":        {dev("<smartcard mode='passthrough' type='tcp'><source mode='bind' service='2001'/></smartcard>"), `a <smartcard> of type "tcp" has a <source> with no host`},
		"rng egd":                      {dev("<rng model='virtio'><backend model='egd' type='tcp'><source mode='connect' host='192.0.2.4' service='708'/></backend></rng>"), `an <rng>'s <backend> of type "tcp" reaches 192.0.2.4`},
		"dbus display on tcp":          {dev("<graphics type='dbus' address='tcp:host=192.0.2.2,port=5555'/>"), "<graphics type='dbus'> has the address"},
		"port forward without address": {dev("<interface type='user'><backend type='passt'/><portForward proto='tcp'><range start='2022' to='22'/></portForward></interface>"), "an <interface>'s <portForward> has no address"},
		"port forward on the LAN":      {dev("<interface type='user'><backend type='passt'/><portForward proto='tcp' address='192.0.2.2'><range start='2022' to='22'/></portForward></interface>"), "listens on 192.0.2.2"},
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

// The same devices on loopback stay off the LAN, but none is a device towerui writes: the
// allowlist refuses them too, before anything runs under Tower's lock.
func TestXMLSaveRefusesLoopbackDevicesTowerUIDoesNotWrite(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	answerScript(ts, "towerui-define", runner.Result{})
	for k, d := range map[string]string{
		"a tcp serial on loopback":    "<serial type='tcp'><source mode='bind' host='127.0.0.1' service='2445'/><protocol type='telnet'/><target port='1'/></serial>",
		"a D-Bus display on a socket": "<graphics type='dbus' address='unix:path=/run/d.sock'/>",
		"a port forward on loopback":  "<interface type='user'><backend type='passt'/><portForward proto='tcp' address='127.0.0.1'><range start='2022' to='22'/></portForward></interface>",
	} {
		w := ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {strings.Replace(x, "</devices>", d+"\n  </devices>", 1)}}, true)
		if !strings.Contains(errShown(t, w), "is not a value towerui accepts; edit it on Tower with virsh") {
			t.Errorf("%s: err %q", k, errShown(t, w))
		}
	}
	if ranUnderLock(ts) {
		t.Fatalf("a refused save ran under Tower's lock: %q", ts.fake.Calls())
	}
}

// The XML editor refuses a folder a VM shares and a kernel, which towerui does not write (the
// allowlist; the policy places those of a VM defined by hand), a filesystem it cannot place by the
// shape rule's clearer words, and a CD-ROM off the datasets, before anything runs under Tower's
// lock.
func TestXMLSaveRefusesHostPathsOffTheirDatasets(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	answerScript(ts, "towerui-define", runner.Result{})
	dev := func(d string) string { return strings.Replace(x, "</devices>", d+"\n  </devices>", 1) }
	folder := func(dir string) string {
		return dev("<filesystem type='mount' accessmode='passthrough'><driver type='virtiofs'/><source dir='" + dir + "'/><target dir='share'/></filesystem>")
	}
	boot := func(elem string) string { return strings.Replace(x, "<nvram ", elem+"\n    <nvram ", 1) }
	for k, c := range map[string]struct{ xml, want string }{
		"folder on the replica":      {folder("/mnt/hdd/backups/x"), "<devices><filesystem> is not an element towerui accepts"},
		"folder holding the replica": {folder("/mnt/hdd"), "<devices><filesystem> is not an element towerui accepts"},
		"towerOS's state":            {folder("/var/lib/libvirt"), "<devices><filesystem> is not an element towerui accepts"},
		"Tower's root":               {folder("/"), "<devices><filesystem> is not an element towerui accepts"},
		"off any dataset":            {folder("/srv/x"), "<devices><filesystem> is not an element towerui accepts"},
		"another VM's tree":          {folder("/mnt/nvme/vms/puck"), "<devices><filesystem> is not an element towerui accepts"},
		"a volume filesystem":        {dev("<filesystem type='volume'><source pool='backups' volume='x'/><target dir='vol'/></filesystem>"), `filesystem vol is type="volume"`},
		"a virtiofsd socket":         {dev("<filesystem type='mount'><driver type='virtiofs'/><source socket='/run/v.sock'/><target dir='ext'/></filesystem>"), "filesystem ext has no <source dir=...>"},
		"kernel on the replica":      {boot("<kernel>/mnt/hdd/backups/vmlinuz</kernel>"), "<os><kernel> is not an element towerui accepts"},
		"kernel by a zvol's minor":   {boot("<kernel>/dev/zd32</kernel>"), "<os><kernel> is not an element towerui accepts"},
		"a CD-ROM of a host file":    {dev("<disk type='file' device='cdrom'><source file='/etc/shadow'/><target dev='hdd' bus='ide'/><readonly/></disk>"), "the XML's cdrom /etc/shadow is not on a known dataset"},
		"a CD-ROM of a host disk":    {dev("<disk type='file' device='cdrom'><source file='/dev/nvme0n1'/><target dev='hdd' bus='ide'/><readonly/></disk>"), "the XML's cdrom /dev/nvme0n1 is a device"},
		"kernel through /proc":       {boot("<kernel>/proc/self/root/mnt/hdd/backups/vmlinuz</kernel>"), "<os><kernel> is not an element towerui accepts"},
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

// withDevices makes vm's definition in the status reads carry devs as well.
func withDevices(ts *testServer, vm, devs string) {
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.DumpXML[vm], "  </devices>", "    "+devs+"\n  </devices>", 1))}, tower.ArgvDumpXML(vm)...)
}

// A hand-defined VM whose disk towerui cannot place (/dev/zd32 could be any zvol) may boot from
// any dataset: a dataset is not deleted, nor deleted keeping its files, while one is defined, and a
// key is not unloaded while one is not shut off. Nothing runs under Tower's lock.
func TestDatasetDeleteMergeAndLockRefusedBesideADiskTowerUICannotPlace(t *testing.T) {
	ts := newTestServer(t)
	addDataset(ts)
	ds := "nvme/data"
	ts.fake.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo(ds, "ui-20261010-1100")...)
	withDevices(ts, "puck", "<disk type='block' device='disk'><source dev='/dev/zd32'/><target dev='vdb' bus='virtio'/></disk>")
	want := "towerui cannot place puck's disk /dev/zd32 on a dataset, so puck may use nvme/data; point it at a path on a dataset towerui knows (a zvol as /dev/zvol/<dataset>), or change it by hand on Tower (virsh edit)"
	w := ts.do("POST", "/dataset/delete", url.Values{"dataset": {ds}, "confirm": {ds}}, true)
	if errOf(t, w) != want {
		t.Fatalf("delete: %q", errOf(t, w))
	}
	launch := tower.ArgvStartJob(tower.ArgvDatasetMerge(ds, "/mnt/nvme/data", "/mnt/nvme"))
	w = ts.do("POST", "/dataset/delete", url.Values{"dataset": {ds}, "confirm": {ds}, "keep": {"on"}}, true)
	if errOf(t, w) != want || calledAny(ts, launch) {
		t.Fatalf("delete keeping the files: %q", errOf(t, w))
	}

	// lock: puck's own disk, with puck shut off and puck.v2, running, on /dev/zd32
	withDevices(ts, "puck", "")
	withDevices(ts, "puck.v2", "<disk type='block' device='disk'><source dev='/dev/zd32'/><target dev='vdb' bus='virtio'/></disk>")
	setKey(ts, "available")
	w = ts.do("POST", "/dataset/lock", url.Values{"dataset": {"nvme/vms/puck/disk0"}}, true)
	if errOf(t, w) != "puck.v2 is running and towerui cannot place its disk /dev/zd32 on a dataset, so it may use nvme/vms/puck/disk0; shut it off before locking nvme/vms/puck/disk0" {
		t.Fatalf("lock: %q", errOf(t, w))
	}
	if ranUnderLock(ts) {
		t.Fatalf("a refusal ran under Tower's lock: %q", ts.fake.Calls())
	}
	// shut off, it no longer stands in the way of the lock
	setDominfo(ts, "puck.v2", "shut off")
	ts.fake.Set(runner.Result{}, locked(tower.ArgvUnloadKey("nvme/vms/puck/disk0")...)...)
	if w := ts.do("POST", "/dataset/lock", url.Values{"dataset": {"nvme/vms/puck/disk0"}}, true); errOf(t, w) != "" || !ran(ts, tower.ArgvUnloadKey("nvme/vms/puck/disk0")...) {
		t.Fatalf("lock with puck.v2 shut off: %q", errOf(t, w))
	}
}

// A dataset a VM shares a folder from is not deleted under it, and an encryption root a running
// VM shares a folder from keeps its key. Nothing runs under Tower's lock.
func TestDatasetDeleteAndLockRefusedUnderAFolderShare(t *testing.T) {
	ts := newTestServer(t)
	vault := "nvme/vault\t1024\t2557431614496\t1024\t1791733958\t/mnt/nvme/vault\tavailable\tnvme/vault\tyes\n"
	out := strings.Replace(towertest.ZfsListOut, "nvme/vms\t",
		"nvme/data\t1024\t2557431614496\t1024\t1791733958\t/mnt/nvme/data\t-\t-\tyes\n"+vault+"nvme/vms\t", 1)
	ts.fake.Set(runner.Result{Stdout: []byte(out)}, tower.ArgvZfsList...)
	withDevices(ts, "puck", "<filesystem type='mount' accessmode='passthrough'><driver type='virtiofs'/><source dir='/mnt/nvme/data'/><target dir='data'/></filesystem>")
	withDevices(ts, "puck.v2", "<filesystem type='mount' accessmode='passthrough'><driver type='virtiofs'/><source dir='/mnt/nvme/vault/docs'/><target dir='docs'/></filesystem>")
	w := ts.do("POST", "/dataset/delete", url.Values{"dataset": {"nvme/data"}, "confirm": {"nvme/data"}}, true)
	if errOf(t, w) != "puck's filesystem /mnt/nvme/data uses nvme/data; remove it in the XML editor first" {
		t.Fatalf("delete: %q", errOf(t, w))
	}
	w = ts.do("POST", "/dataset/lock", url.Values{"dataset": {"nvme/vault"}}, true)
	if errOf(t, w) != "puck.v2 is running; shut it off before locking nvme/vault" {
		t.Fatalf("lock: %q", errOf(t, w))
	}
	if ranUnderLock(ts) {
		t.Fatalf("a refusal ran under Tower's lock: %q", ts.fake.Calls())
	}
}

// New VM and Copy place the CD-ROM of their previewed XML as the editor does: one of a host file or
// a host disk is refused before the create or copy script runs under Tower's lock.
func TestNewVMAndCopyRefuseHostPathsOffTheirDatasets(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	setWinXML(ts, t)
	answerScript(ts, "towerui-create", runner.Result{Stdout: []byte("DONE\n")})
	answerScript(ts, "towerui-copy", runner.Result{})
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", strings.Replace(blank(false), "<source file='/mnt/hdd/isos/ubuntu-26.04.1-desktop-amd64.iso'/>", "<source file='/etc/shadow'/>", 1))
	if w := ts.do("POST", "/vm/new", f, true); !strings.Contains(errShown(t, w), "the XML's cdrom /etc/shadow is not on a known dataset") {
		t.Fatalf("new VM: err %q", errShown(t, w))
	}
	c, x := copyForm(t, ts, "win-next", testUUID, "/mnt/hdd/isos/virtio-win-0.1.266-1.iso")
	c.Set("iso", "virtio-win-0.1.266-1.iso")
	c.Set("xml", strings.Replace(x, "/mnt/hdd/isos/virtio-win-0.1.266-1.iso", "/dev/nvme0n1", 1))
	if w := ts.do("POST", "/vm/Desktop%2011/copy", c, true); !strings.Contains(errShown(t, w), "the XML's cdrom /dev/nvme0n1 is a device") {
		t.Fatalf("copy: err %q", errShown(t, w))
	}
	if ranUnderLock(ts) {
		t.Fatalf("a refusal ran under Tower's lock: %q", ts.fake.Calls())
	}
}

// The editor checks libvirt's reading of the new definition with CanDefine too, against the state
// the save was decided on: once defined, a read-back whose disk towerui cannot place, whose CD-ROM
// is a host file or whose UUID is another's has the previous definition restored, as an
// unparseable one has.
func TestXMLSaveRestoresWhenTheRereadFailsCanDefine(t *testing.T) {
	backup := "/mnt/nvme/vms/Desktop 11/towerui-20261010-120000.xml"
	for k, c := range map[string]struct{ old, new, want string }{
		"a disk by a zvol's minor": {"<source file='/mnt/nvme/vms/Desktop 11/vdisk1.img'/>", "<source dev='/dev/zd32'/>", "the XML's disk /dev/zd32 is not on a known dataset"},
		"a CD-ROM of a host file": {"</devices>", "<disk type='file' device='cdrom'><source file='/etc/shadow'/><target dev='hdd' bus='ide'/><readonly/></disk>\n  </devices>",
			"the XML's cdrom /etc/shadow is not on a known dataset"},
		"another UUID": {"<uuid>81efe34f-ffc2-47b3-acab-d6e3a5ab0430</uuid>", "<uuid>5a0d2d9e-1111-4e2e-8f6e-0a0a0a0a0a01</uuid>", "the XML's <uuid> must stay 81efe34f-ffc2-47b3-acab-d6e3a5ab0430"},
	} {
		t.Run(k, func(t *testing.T) {
			ts := newTestServer(t)
			x := setWinXML(ts, t)
			readBack := strings.Replace(x, c.old, c.new, 1)
			if c.old == "<source file='/mnt/nvme/vms/Desktop 11/vdisk1.img'/>" {
				readBack = strings.Replace(readBack, "<disk type='file' device='disk'>", "<disk type='block' device='disk'>", 1)
			}
			if _, err := tower.CheckDomainXML(readBack); err != nil {
				t.Fatalf("the read-back must pass CheckDomainXML: %v", err)
			}
			// libvirt's reading differs only once the define has run: the fresh read before it is the posted XML's
			ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
				if len(argv) > 7 && argv[3] == "towerui-lock" && argv[7] == "towerui-define" {
					ts.fake.Set(runner.Result{Stdout: []byte(readBack)}, tower.ArgvDumpXML("Desktop 11")...)
					return runner.Result{Stdout: []byte(backup + "\n")}, true, nil
				}
				return runner.Result{}, false, nil
			}
			ts.fake.Set(runner.Result{Stdout: []byte(x)}, tower.ArgvDumpXML("Desktop 11")...)
			restore := tower.ArgvRestoreVM("Desktop 11", "20261010-120000", "a refused read-back")
			ts.fake.Set(runner.Result{}, locked(restore...)...)
			w := ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {x}}, true)
			e := errShown(t, w)
			if !strings.Contains(e, "as libvirt reads it, the new definition is refused ("+c.want) || !strings.Contains(e, "the previous definition was restored from "+backup) {
				t.Fatalf("err %q", e)
			}
			if !ran(ts, restore...) {
				t.Fatalf("backup not redefined: %q", ts.fake.Calls())
			}
			if !auditedPrefix(ts, "password vm-define Desktop 11 -> failed: as libvirt reads it") {
				t.Fatalf("not audited: %q", ts.fake.Calls())
			}
		})
	}
}

// The relock sweep locks again only an encryption root that holds a VM's disk (policy.HoldsVMDisk):
// one a VM uses only through a shared folder is left alone, and Storage does not promise it.
func TestFolderOnlyRootIsNotRelocked(t *testing.T) {
	ts := newTestServer(t)
	vault := "nvme/vault\t1024\t2557431614496\t1024\t1791733958\t/mnt/nvme/vault\tavailable\tnvme/vault\tyes\n"
	ts.fake.Set(runner.Result{Stdout: []byte(strings.Replace(towertest.ZfsListOut, "nvme/vms\t", vault+"nvme/vms\t", 1))}, tower.ArgvZfsList...)
	withDevices(ts, "puck.v2", "<filesystem type='mount' accessmode='passthrough'><driver type='virtiofs'/><source dir='/mnt/nvme/vault/docs'/><target dir='docs'/></filesystem>")
	setDominfo(ts, "puck.v2", "shut off")
	setJob(ts, noJob)
	unload, unmount := locked(tower.ArgvUnloadKey("nvme/vault")...), locked(tower.ArgvUnmountUnload("nvme/vault")...)
	ts.fake.Set(runner.Result{}, unload...)
	ts.fake.Set(runner.Result{}, unmount...)
	for _, d := range []time.Duration{0, 10 * time.Minute, 11 * time.Minute} {
		ts.opt.Now = func() time.Time { return sweepT0.Add(d) }
		ts.relockOnce(context.Background())
	}
	if calledAny(ts, unload) || calledAny(ts, unmount) || audits(ts, "sweep lock nvme/vault") != 0 {
		t.Fatalf("the sweep tried nvme/vault: %q", ts.fake.Calls())
	}
	if body := ts.do("GET", "/storage", nil, true).Body.String(); strings.Contains(body, "Locks again on its own") {
		t.Fatal("Storage promises a relock the sweep never makes")
	}
}

// The XML editor refuses whatever would have libvirt run a host program, QEMU write a host file,
// map a host file or device into the guest or read one into it, or a socket netdev reach the
// network, before anything runs under Tower's lock: one row per element.
func TestXMLSaveRefusesHostAccess(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	answerScript(ts, "towerui-define", runner.Result{})
	dev := func(d string) string { return strings.Replace(x, "</devices>", d+"\n  </devices>", 1) }
	with := func(old, new string) string {
		if !strings.Contains(x, old) {
			t.Fatalf("Desktop 11's definition has no %q", old)
		}
		return strings.Replace(x, old, new, 1)
	}
	inOS := func(e string) string { return with("  </os>", "    "+e+"\n  </os>") }
	for k, c := range map[string]struct{ xml, want string }{
		"virtiofsd binary":  {dev("<filesystem type='mount'><driver type='virtiofs'/><binary path='/mnt/hdd/tank/v'/><source dir='/mnt/hdd/tank'/><target dir='t'/></filesystem>"), "filesystem t has a <binary path=...>"},
		"interface script":  {dev("<interface type='ethernet'><script path='/mnt/hdd/tank/up.sh'/></interface>"), "an <interface> has a <script>"},
		"interface down":    {dev("<interface type='ethernet'><downscript path='/x'/></interface>"), "an <interface> has a <downscript>"},
		"file serial":       {dev("<serial type='file'><source path='/mnt/hdd/backups/x'/><target port='1'/></serial>"), `a <serial> of type "file" has QEMU open a host file or device as root`},
		"pipe channel":      {dev("<channel type='pipe'><source path='/tmp/p'/><target type='virtio' name='x'/></channel>"), `a <channel> of type "pipe"`},
		"dev serial":        {dev("<serial type='dev'><source path='/dev/ttyS0'/><target port='1'/></serial>"), `a <serial> of type "dev"`},
		"chardev log":       {dev("<serial type='pty'><log file='/mnt/hdd/backups/x.log'/><target port='1'/></serial>"), "a <serial> has a <log>"},
		"file audio":        {dev("<audio id='2' type='file' path='/mnt/hdd/backups/x.wav'/>"), `an <audio> of type "file"`},
		"writable loader":   {with("<loader readonly='yes'", "<loader readonly='no'"), "the <loader> must be readonly='yes'"},
		"loader elsewhere":  {with(">/usr/share/OVMF/OVMF_CODE.fd<", ">/mnt/hdd/backups/OVMF_CODE.fd<"), "the <loader> /mnt/hdd/backups/OVMF_CODE.fd is not under /usr/share/OVMF/"},
		"unix socket":       {dev("<channel type='unix'><source mode='bind' path='/mnt/hdd/backups/x.sock'/><target type='virtio' name='x'/></channel>"), `a <channel> of type "unix" uses the socket /mnt/hdd/backups/x.sock`},
		"nvdimm":            {dev("<memory model='nvdimm'><source><path>/mnt/hdd/backups/x</path></source><target><size unit='KiB'>524288</size><node>0</node></target></memory>"), "a <memory> device maps the host path /mnt/hdd/backups/x"},
		"evdev input":       {dev("<input type='evdev'><source dev='/dev/input/event1'/></input>"), `an <input> of type "evdev"`},
		"tpm passthrough":   {dev("<tpm model='tpm-tis'><backend type='passthrough'><device path='/dev/tpm0'/></backend></tpm>"), `a <tpm> backend of type "passthrough"`},
		"usb hostdev":       {dev("<hostdev mode='subsystem' type='usb'><source><vendor id='0x1234'/><product id='0xbeef'/></source></hostdev>"), `a <hostdev> of mode "subsystem" and type "usb"`},
		"storage hostdev":   {dev("<hostdev mode='capabilities' type='storage'><source><block>/dev/sdf1</block></source></hostdev>"), `a <hostdev> of mode "capabilities" and type "storage"`},
		"lun":               {dev("<disk type='block' device='lun'><source dev='/dev/sdb'/><target dev='sdb' bus='scsi'/></disk>"), `device="lun"`},
		"floppy":            {dev("<disk type='file' device='floppy'><source file='/mnt/hdd/tank/f.img'/><target dev='fda' bus='fdc'/></disk>"), `device="floppy"`},
		"nvram template":    {with("template='/usr/share/OVMF/OVMF_VARS.fd'", "template='/mnt/hdd/backups/x_VARS.fd'"), "the <nvram> template /mnt/hdd/backups/x_VARS.fd is not under /usr/share/OVMF/"},
		"fw_cfg file":       {with("  <os>", "  <sysinfo type='fwcfg'><entry name='opt/x' file='/mnt/hdd/backups/x'/></sysinfo>\n  <os>"), `a <sysinfo> <entry> with file="/mnt/hdd/backups/x"`},
		"ACPI table":        {inOS("<acpi><table type='slic'>/mnt/hdd/backups/slic.dat</table></acpi>"), "an <acpi> <table> under <os>"},
		"server netdev":     {dev("<interface type='server'><source port='5558'/></interface>"), `an <interface> of type "server" has a <source> with no address`},
		"client netdev":     {dev("<interface type='client'><source address='192.0.2.4' port='5558'/></interface>"), `an <interface> of type "client" reaches 192.0.2.4`},
		"udp netdev":        {dev("<interface type='udp'><source address='192.0.2.4' port='5555'><local address='127.0.0.1' port='5556'/></source></interface>"), `an <interface> of type "udp" reaches 192.0.2.4`},
		"mcast netdev":      {dev("<interface type='mcast'><source address='230.0.0.1' port='5558'/></interface>"), `an <interface> of type "mcast" reaches 230.0.0.1`},
		"unknown interface": {dev("<interface type='socket'/>"), `an <interface> of type "socket" is not one towerui knows`},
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

// New VM and Copy refuse the same elements in their previewed XML, before their script runs.
func TestNewVMAndCopyRefuseHostAccess(t *testing.T) {
	ts := newTestServer(t)
	setISOs(ts)
	setWinXML(ts, t)
	answerScript(ts, "towerui-create", runner.Result{Stdout: []byte("DONE\n")})
	answerScript(ts, "towerui-copy", runner.Result{})
	f := url.Values{}
	for k, v := range newForm {
		f[k] = v
	}
	f.Set("xml", strings.Replace(blank(false), "</devices>", "<serial type='file'><source path='/mnt/hdd/backups/x'/><target port='1'/></serial>\n  </devices>", 1))
	if w := ts.do("POST", "/vm/new", f, true); !strings.Contains(errShown(t, w), `a <serial> of type "file"`) {
		t.Fatalf("new VM: err %q", errShown(t, w))
	}
	c, x := copyForm(t, ts, "win-next", testUUID, "")
	c.Set("xml", strings.Replace(x, "</devices>", "<interface type='server'><source address='192.0.2.2' port='5558'/></interface>\n  </devices>", 1))
	if w := ts.do("POST", "/vm/Desktop%2011/copy", c, true); !strings.Contains(errShown(t, w), `an <interface> of type "server" reaches 192.0.2.2`) {
		t.Fatalf("copy: err %q", errShown(t, w))
	}
	if ranUnderLock(ts) {
		t.Fatalf("a refusal ran under Tower's lock: %q", ts.fake.Calls())
	}
}

// A VM's delete and a rollback of a VM's dataset are refused while another VM has a path towerui
// cannot place, which could be the very zvol; nothing runs under Tower's lock and no job starts.
func TestDeleteAndRollbackRefusedBesideAPathTowerUICannotPlace(t *testing.T) {
	ts := newTestServer(t)
	deleteReady(ts, t)
	withDevices(ts, "puck", "<disk type='block' device='disk'><source dev='/dev/zd32'/><target dev='vdb' bus='virtio'/></disk>")
	way := "; point it at a path on a dataset towerui knows (a zvol as /dev/zvol/<dataset>), or change it by hand on Tower (virsh edit)"
	w := ts.do("POST", "/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, true)
	if errOf(t, w) != "towerui cannot place puck's disk /dev/zd32 on a dataset, so puck may use nvme/vms/Desktop 11"+way {
		t.Fatalf("delete: %q", errOf(t, w))
	}
	ds := "nvme/vms/Desktop 11"
	launch := tower.ArgvStartJob(tower.ArgvRollback("Desktop 11", ds, "cutover"))
	w = ts.do("POST", "/snapshot/rollback", url.Values{"dataset": {ds}, "snap": {"cutover"}, "confirm": {"Desktop 11"}}, true)
	if errOf(t, w) != "towerui cannot place puck's disk /dev/zd32 on a dataset, so puck may use nvme/vms/Desktop 11"+way || calledAny(ts, launch) {
		t.Fatalf("rollback: %q", errOf(t, w))
	}
	if ranUnderLock(ts) || ran(ts, "virsh", "undefine", "--nvram", "--tpm", "Desktop 11") {
		t.Fatalf("a refusal ran under Tower's lock: %q", ts.fake.Calls())
	}
}

// A hand-defined VM's floppy on a dataset uses it, as a disk does: the dataset is not deleted.
func TestDatasetDeleteRefusedUnderAFloppy(t *testing.T) {
	ts := newTestServer(t)
	addDataset(ts)
	withDevices(ts, "puck", "<disk type='file' device='floppy'><source file='/mnt/nvme/data/f.img'/><target dev='fda' bus='fdc'/></disk>")
	w := ts.do("POST", "/dataset/delete", url.Values{"dataset": {"nvme/data"}, "confirm": {"nvme/data"}}, true)
	if errOf(t, w) != "puck's floppy /mnt/nvme/data/f.img uses nvme/data; remove it in the XML editor first" || ranUnderLock(ts) {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}

// The editor's read-back passes the same rules: once defined, a reading by libvirt that opens a
// host file has the previous definition restored, as an unparseable one has.
func TestXMLSaveRestoresWhenTheRereadOpensAHostFile(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	backup := "/mnt/nvme/vms/Desktop 11/towerui-20261010-120000.xml"
	readBack := strings.Replace(x, "</devices>", "<serial type='file'><source path='/mnt/hdd/backups/x'/><target port='1'/></serial>\n  </devices>", 1)
	ts.fake.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 7 && argv[3] == "towerui-lock" && argv[7] == "towerui-define" {
			ts.fake.Set(runner.Result{Stdout: []byte(readBack)}, tower.ArgvDumpXML("Desktop 11")...)
			return runner.Result{Stdout: []byte(backup + "\n")}, true, nil
		}
		return runner.Result{}, false, nil
	}
	ts.fake.Set(runner.Result{Stdout: []byte(x)}, tower.ArgvDumpXML("Desktop 11")...)
	restore := tower.ArgvRestoreVM("Desktop 11", "20261010-120000", "an unparseable read-back")
	ts.fake.Set(runner.Result{}, locked(restore...)...)
	w := ts.do("POST", "/vm/Desktop%2011/xml", url.Values{"xml": {x}}, true)
	if e := errShown(t, w); !strings.Contains(e, `a <serial> of type "file" has QEMU open a host file or device as root`) || !strings.Contains(e, "restored from "+backup) || !ran(ts, restore...) {
		t.Fatalf("err %q calls %q", e, ts.fake.Calls())
	}
}

// The XML editor accepts only the elements, attributes and values towerui knows: each hazard the
// review found, and what nobody listed, is refused by name before anything runs under Tower's lock.
func TestXMLSaveRefusesWhatTowerUIDoesNotKnow(t *testing.T) {
	ts := newTestServer(t)
	x := setWinXML(ts, t)
	answerScript(ts, "towerui-define", runner.Result{})
	dev := func(d string) string { return strings.Replace(x, "</devices>", d+"\n  </devices>", 1) }
	with := func(old, new string) string {
		if !strings.Contains(x, old) {
			t.Fatalf("Desktop 11's definition has no %q", old)
		}
		return strings.Replace(x, old, new, 1)
	}
	for k, c := range map[string]struct{ xml, want string }{
		"libvirtd's socket":        {dev("<channel type='unix'><source mode='connect' path='/run/libvirt/libvirt-sock'/><target type='virtio' name='x'/></channel>"), "<devices><channel><source> is not an element towerui accepts; edit it on Tower with virsh"},
		"another VM's monitor":     {dev("<channel type='unix'><source mode='bind' path='/var/lib/libvirt/qemu/domain-1-gateway/monitor.sock'/><target type='virtio' name='x'/></channel>"), "<devices><channel><source> is not an element"},
		"a CD-ROM of a host disk":  {dev("<disk type='block' device='cdrom'><source dev='/dev/nvme0n1'/><target dev='hdd' bus='ide'/><readonly/></disk>"), `cdrom hdd is type="block"`},
		"a hostdev's ROM file":     {with("<driver name='vfio'/>", "<driver name='vfio'/>\n      <rom file='/etc/shadow'/>"), "<devices><hostdev><rom> has file=, which towerui does not accept"},
		"an interface's ROM":       {with("<model type='virtio'/>", "<model type='virtio'/>\n      <rom file='/etc/shadow'/>"), "<devices><interface><rom> is not an element towerui accepts"},
		"a random rng":             {dev("<rng model='virtio'><backend model='random'>/dev/nvme0n1</backend></rng>"), "<devices><rng> is not an element towerui accepts"},
		"TPM state on a file":      {with("<profile name='default-v1'/>", "<source type='file' path='/etc/shadow'/>"), "<devices><tpm><backend><source> is not an element towerui accepts"},
		"a vhost-user server":      {dev("<interface type='vhostuser'><source type='unix' path='/run/libvirt/qemu/x.sock' mode='server'/><model type='virtio'/></interface>"), "<devices><interface> type='vhostuser' is not a value towerui accepts"},
		"a passt log":              {dev("<interface type='user'><backend type='passt' logFile='/etc/shadow'/></interface>"), "<devices><interface> type='user' is not a value towerui accepts"},
		"a varstore":               {with("  </os>", "    <varstore path='/etc/libvirt/qemu/nvram/gateway_VARS.fd'/>\n  </os>"), "<os><varstore> is not an element towerui accepts"},
		"an unknown device":        {dev("<foo/>"), "<devices><foo> is not an element towerui accepts"},
		"a later libvirt's pstore": {dev("<pstore backend='acpi-erst'><path>/mnt/hdd/backups/x</path><size unit='KiB'>8</size></pstore>"), "<devices><pstore> is not an element towerui accepts"},
		"an unknown attribute":     {with("<disk type='file' device='disk'>", "<disk type='file' device='disk' rawio='yes'>"), "<devices><disk> has rawio=, which towerui does not accept"},
		"a VNC socket":             {dev("<graphics type='vnc' socket='/run/libvirt/libvirt-sock'/>"), "<devices><graphics> has socket=, which towerui does not accept"},
		"a VNC keymap":             {dev("<graphics type='vnc' port='-1' keymap='/tmp/km-canary'/>"), "<devices><graphics> has keymap=, which towerui does not accept"},
		"a spoofed emulator": {with("<emulator>/usr/bin/qemu-system-x86_64</emulator>", "<!-- <emulator>/usr/bin/qemu-system-x86_64</emulator> -->\n    <emulator >/tmp/evil.sh</emulator >"),
			"the <emulator> must be /usr/bin/qemu-system-x86_64"},
		"a channel name through ..": {dev("<channel type='unix'><target type='virtio' name='../../../../../../../../tmp/canary'/></channel>"),
			"<devices><channel><target> name='../../../../../../../../tmp/canary' is not a value towerui accepts"},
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

// A rollback rewrites the dataset under every VM that uses it: another VM's floppy there stops it
// before any job starts.
func TestRollbackRefusedUnderAnotherUser(t *testing.T) {
	ts := newTestServer(t)
	ds := "nvme/vms/Desktop 11"
	withDevices(ts, "puck", "<disk type='file' device='floppy'><source file='/mnt/nvme/vms/Desktop 11/f.img'/><target dev='fda' bus='fdc'/></disk>")
	launch := tower.ArgvStartJob(tower.ArgvRollback("Desktop 11", ds, "cutover"))
	w := ts.do("POST", "/snapshot/rollback", url.Values{"dataset": {ds}, "snap": {"cutover"}, "confirm": {"Desktop 11"}}, true)
	if errOf(t, w) != "puck's floppy /mnt/nvme/vms/Desktop 11/f.img uses nvme/vms/Desktop 11; remove it in the XML editor first" || calledAny(ts, launch) || ranUnderLock(ts) {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}

// undefine --nvram deletes a <varstore> too: Delete refuses one that is not the VM's own before
// anything runs under Tower's lock.
func TestDeleteRefusedForAForeignVarstore(t *testing.T) {
	ts := newTestServer(t)
	deleteReady(ts, t)
	x := strings.Replace(towertest.DumpXML["Desktop 11"], "  <vcpu ", "  <os>\n    <varstore path='/etc/libvirt/qemu/nvram/gateway_VARS.fd'/>\n  </os>\n  <vcpu ", 1)
	ts.fake.Set(runner.Result{Stdout: []byte(x)}, tower.ArgvDumpXML("Desktop 11")...)
	w := ts.do("POST", "/vm/Desktop%2011/delete", url.Values{"confirm": {"Desktop 11"}}, true)
	want := "Desktop 11's <varstore> is /etc/libvirt/qemu/nvram/gateway_VARS.fd, not its own (/etc/libvirt/qemu/nvram/Desktop 11_VARS.fd): undefine --nvram would delete it; change it by hand on Tower (virsh edit)"
	if errOf(t, w) != want || ranUnderLock(ts) {
		t.Fatalf("err %q calls %q", errOf(t, w), ts.fake.Calls())
	}
}
