// Package towertest holds synthetic Tower command outputs (same shapes as the real ones,
// captured 2026-10-10) and a Fake runner that answers tower.Gather with them; ReplayReal answers
// from a capture of the real Tower instead.
//
// The scene: gateway and puck.v2 running, Desktop 11 shut off; puck.v2 and Desktop 11 pass through
// the same three devices (trioXML: a GPU, its audio function and a USB controller);
// nvme is scrubbing; Desktop 11's dataset has @cutover then @ui-20261010-1200; puck is shut off on
// the encrypted zvol nvme/vms/puck/disk0, whose key is not loaded.
package towertest

import (
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
	"github.com/gllera/towerui/internal/tower"
)

// HostOut is `cat /proc/meminfo /proc/spl/kstat/zfs/arcstats /etc/toweros-manifest /proc/uptime /sys/devices/system/cpu/online`.
const HostOut = `MemTotal:       65580884 kB
MemFree:         1234567 kB
MemAvailable:   15440360 kB
Buffers:               0 kB
13 1 0x01 147 39984 3920472851 2381432883862
name                            type data
hits                            4    123456
size                            4    8399689760
c_min                           4    1073741824
c_max                           4    8395767808
TOWEROS_ID=toweros-20261007.2
TOWEROS_BUILD_DATE=2026-10-07T19:34:36Z
173865.41 5425660.06
0-19
`

// ZpoolListOut is `zpool list -Hp`.
const ZpoolListOut = "hdd\t23983097380864\t7539624185856\t16443473195008\t-\t-\t0\t31\t1.00\tONLINE\t-\n" +
	"nvme\t5995774345216\t1969083654144\t4026690691072\t-\t-\t40\t32\t1.00\tONLINE\t-\n"

// ZpoolStatusOut is `zpool status -p`: hdd idle, nvme scrubbing.
const ZpoolStatusOut = "  pool: hdd\n" +
	" state: ONLINE\n" +
	"status: Some supported and requested features are not enabled on the pool.\n" +
	"\tThe pool can still be used, but some features are unavailable.\n" +
	"action: Enable all features using 'zpool upgrade'. Once this is done,\n" +
	"\tthe pool may no longer be accessible by software that does not support\n" +
	"\tthe features. See zpool-features(7) for details.\n" +
	"  scan: scrub repaired 0B in 07:32:17 with 0 errors on Tue Oct  6 09:36:01 2026\n" +
	"config:\n\n" +
	"\tNAME                              STATE     READ WRITE CKSUM\n" +
	"\thdd                               ONLINE       0     0     0\n" +
	"\t  mirror-0                        ONLINE       0     0     0\n\n" +
	"errors: No known data errors\n\n" +
	"  pool: nvme\n" +
	" state: ONLINE\n" +
	"  scan: scrub in progress since Sat Oct 10 10:00:00 2026\n" +
	"\t1311419616848 / 1969083654144 scanned at 1073741824/s, 655709808424 / 1969083654144 issued at 536870912/s\n" +
	"\t0 repaired, 33.30% done, 00:40:46 to go\n" +
	"config:\n\n" +
	"\tNAME                                 STATE     READ WRITE CKSUM\n" +
	"\tnvme                                 ONLINE       0     0     0\n\n" +
	"errors: No known data errors\n"

// ZpoolStatusResilverOut is a degraded mirror resilvering (a shape Tower has not printed lately).
const ZpoolStatusResilverOut = "  pool: hdd\n" +
	" state: DEGRADED\n" +
	"status: One or more devices is currently being resilvered.  The pool will\n" +
	"\tcontinue to function, possibly in a degraded state.\n" +
	"action: Wait for the resilver to complete.\n" +
	"  scan: resilver in progress since Wed Oct  7 01:10:00 2026\n" +
	"\t3000000000000 / 7539624185856 scanned at 200000000/s, 2000000000000 / 7539624185856 issued at 150000000/s\n" +
	"\t1990000000000 resilvered, 26.53% done, 10:15:00 to go\n" +
	"config:\n\n" +
	"\tNAME                              STATE     READ WRITE CKSUM\n" +
	"\thdd                               DEGRADED     0     0     0\n" +
	"\t  mirror-0                        DEGRADED     0     0     0\n" +
	"\t    wwn-0x5000c50000000001-part1  ONLINE       0     0     0\n" +
	"\t    wwn-0x5000c50000000002-part1  ONLINE       0     0     0  (resilvering)\n\n" +
	"errors: No known data errors\n"

// ZfsListOut is `zfs list -Hp -t filesystem,volume,snapshot -o name,used,avail,refer,creation,mountpoint,keystatus,encryptionroot,mounted`. nvme/vms is canmount=off on Tower: a mountpoint, not mounted.
const ZfsListOut = "nvme\t1311419616848\t2557431614496\t2465293600\t1733504891\t/mnt/nvme\t-\t-\tyes\n" +
	"nvme@cutover\t141856\t-\t2465293600\t1791412002\t-\t-\t-\t-\n" +
	"nvme/sys\t409200\t2557431614496\t130944\t1791191865\tlegacy\t-\t-\tno\n" +
	"nvme/sys/libvirt\t278256\t2557431614496\t278256\t1791191865\tlegacy\t-\t-\tyes\n" +
	"nvme/vms\t1308631835456\t2557431614496\t130944\t1791328473\t/mnt/nvme/vms\t-\t-\tno\n" +
	"nvme/vms@cutover\t0\t-\t130944\t1791412002\t-\t-\t-\t-\n" +
	"nvme/vms/Desktop 11\t324042380992\t2557431614496\t324042380992\t1791329449\t/mnt/nvme/vms/Desktop 11\t-\t-\tyes\n" +
	"nvme/vms/Desktop 11@cutover\t0\t-\t324042380992\t1791412002\t-\t-\t-\t-\n" +
	"nvme/vms/Desktop 11@ui-20261010-1200\t0\t-\t324042380992\t1791633600\t-\t-\t-\t-\n" +
	"nvme/vms/gateway\t417644884096\t2557431614496\t415107604032\t1791331103\t/mnt/nvme/vms/gateway\t-\t-\tyes\n" +
	"nvme/vms/gateway@cutover\t2537280064\t-\t415100642176\t1791412002\t-\t-\t-\t-\n" +
	"nvme/vms/puck.v2\t566944439424\t2557431614496\t533392843808\t1791330233\t/mnt/nvme/vms/puck.v2\t-\t-\tyes\n" +
	"nvme/vms/puck.v2@cutover\t33551595616\t-\t533392276384\t1791412002\t-\t-\t-\t-\n" +
	"nvme/vms/puck\t151473389408\t2557431614496\t163680\t1791733958\t/mnt/nvme/vms/puck\t-\t-\tyes\n" +
	"nvme/vms/puck/disk0\t151473225728\t2557431614496\t151473225728\t1791733958\t-\tunavailable\tnvme/vms/puck/disk0\t-\n" +
	"hdd\t7539624185856\t16306034241536\t114688\t1791159946\t/mnt/hdd\t-\t-\tyes\n" +
	"hdd/studio\t2000000000000\t16306034241536\t2000000000000\t1791159950\t/mnt/hdd/studio\t-\t-\tyes\n" +
	"hdd/tank\t500000000000\t16306034241536\t500000000000\t1791159951\t/mnt/hdd/tank\t-\t-\tyes\n" +
	"hdd/backups\t3030189109248\t16306034241536\t1917031092224\t1791159963\t/mnt/hdd/backups\t-\t-\tyes\n" +
	"hdd/backups/nvme\t1113157918720\t16306034241536\t845201408\t1791331317\tnone\t-\t-\tno\n" +
	"hdd/backups/nvme@p0\t11554816\t-\t844861440\t1791331307\t-\t-\t-\t-\n" +
	"hdd/backups/nvme@ui-20261001-0000\t0\t-\t845201408\t1791412000\t-\t-\t-\t-\n" +
	"hdd/backups/nvme@cutover\t0\t-\t845201408\t1791412002\t-\t-\t-\t-\n"

// MountsOut is `cat /proc/mounts`: a space in a name is \040, and the legacy nvme/sys/libvirt is
// mounted where towerOS puts it, not at a mountpoint property.
const MountsOut = "none / tmpfs rw,relatime 0 0\n" +
	"nvme /mnt/nvme zfs rw,relatime,xattr,posixacl,casesensitive 0 0\n" +
	"nvme/vms/Desktop\\04011 /mnt/nvme/vms/Desktop\\04011 zfs rw,relatime,xattr,posixacl,casesensitive 0 0\n" +
	"nvme/vms/gateway /mnt/nvme/vms/gateway zfs rw,relatime,xattr,posixacl,casesensitive 0 0\n" +
	"nvme/vms/puck.v2 /mnt/nvme/vms/puck.v2 zfs rw,relatime,xattr,posixacl,casesensitive 0 0\n" +
	"nvme/vms/puck /mnt/nvme/vms/puck zfs rw,relatime,xattr,posixacl,casesensitive 0 0\n" +
	"nvme/sys/libvirt /var/lib/libvirt zfs rw,relatime,xattr,posixacl,casesensitive 0 0\n" +
	"hdd /mnt/hdd zfs rw,noatime,xattr,posixacl,casesensitive 0 0\n" +
	"hdd/studio /mnt/hdd/studio zfs rw,noatime,xattr,posixacl,casesensitive 0 0\n" +
	"hdd/tank /mnt/hdd/tank zfs rw,noatime,xattr,posixacl,casesensitive 0 0\n" +
	"hdd/backups /mnt/hdd/backups zfs rw,noatime,xattr,posixacl,casesensitive 0 0\n" +
	"tmpfs /run tmpfs rw,nosuid,nodev,mode=755 0 0\n"

// VirshListOut is `virsh list --all --name`.
const VirshListOut = "gateway\npuck.v2\nDesktop 11\npuck\n\n"

// ShareRecordsOut is `zfs get -H -s local -t filesystem -o name,property,value all` for the folder
// shares: tank shared both ways from the top of hdd/tank, Frames over SMB from a folder of hdd/studio.
const ShareRecordsOut = "hdd/tank\ttowerui:share:tank\tname=tank path=. smb=guest-ro users=studio nfs=rw clients=192.0.2.0/24\n" +
	"hdd/studio\ttowerui:share:frames\tname=Frames path=Gallery%20Frames smb=guest-rw\n"

// ShareFolders is the folders ShareRecordsOut resolves to, each after its holder's mount point, in
// record (key) order: what Gather asks Tower about, and FoldersOut its answer.
var ShareFolders = []tower.FolderAt{{Base: "/mnt/hdd/studio", Folder: "/mnt/hdd/studio/Gallery Frames"}, {Base: "/mnt/hdd/tank", Folder: "/mnt/hdd/tank"}}

const FoldersOut = "dir /mnt/hdd/studio/Gallery Frames\ndir /mnt/hdd/tank\n"

// ShareProbeOut is the shares probe: smb.conf includes towerui's file, defines global and studio
// and names studio in studio's own lists, the passdb has studio, the accounts are studio (uid 1002, in
// users) and nobody, no NFS server, and both rendered files match the folder shares of
// ShareRecordsOut.
const ShareProbeOut = "smb-include=1\nsection=global\nsection=studio\nimageuser=studio\nimagepath=studio:/mnt/hdd/studio\nuser=studio\n" +
	"account=studio:1002:100:users\naccount=nobody:65534:65534:nobody\nnfs-tools=0\nnfs=0\n" +
	"== smb\n" + SMBFileText + "== nfs\n" + NFSFileText

const SMBFileText = "# towerui writes this file from the towerui:share:* properties of the folder shares; do not edit.\n" +
	"[Frames]\n\tpath = /mnt/hdd/studio/Gallery Frames\n\tforce user = nobody\n\tforce group = users\n\tguest ok = yes\n\tread only = no\n" +
	"[tank]\n\tpath = /mnt/hdd/tank\n\tforce user = nobody\n\tforce group = users\n\tguest ok = yes\n\tread only = yes\n\twrite list = studio\n"

const NFSFileText = "# towerui writes this file from the towerui:share:* properties of the folder shares; do not edit.\n" +
	"\"/mnt/hdd/tank\" 192.0.2.0/24(rw,sync,no_subtree_check,all_squash,anonuid=65534,anongid=100)\n"

// UpdatesOut is tower.ArgvUpdates' listing of /mnt/hdd/backups/toweros.
const UpdatesOut = "toweros-20261007.2/\ntoweros-20261012.1/\ntoweros-20261015.1/\n"

// Dominfo is `virsh dominfo <vm>`.
var Dominfo = map[string]string{
	"gateway": "Id:             1\nName:           gateway\nOS Type:        hvm\nState:          running\nCPU(s):         30\n" +
		"Max memory:     20971520 KiB\nPersistent:     yes\nAutostart:      enable\nAutostart Once: disable\nMessages:       tainted: running with undesirable elevated privileges\n\n",
	"puck.v2": "Id:             2\nName:           puck.v2\nState:          running\nCPU(s):         14\n" +
		"Max memory:     31457280 KiB\nPersistent:     yes\nAutostart:      disable\nAutostart Once: disable\n\n",
	"Desktop 11": "Id:             -\nName:           Desktop 11\nState:          shut off\nCPU(s):         8\n" +
		"Max memory:     16777216 KiB\nPersistent:     yes\nAutostart:      disable\nAutostart Once: disable\n\n",
	"puck": "Id:             -\nName:           puck\nState:          shut off\nCPU(s):         4\n" +
		"Max memory:     4194304 KiB\nPersistent:     yes\nAutostart:      disable\nAutostart Once: disable\n\n",
}

const trioXML = `
    <hostdev mode='subsystem' type='pci' managed='yes'>
      <driver name='vfio'/>
      <source>
        <address domain='0x0000' bus='0x01' slot='0x00' function='0x0'/>
      </source>
    </hostdev>
    <hostdev mode='subsystem' type='pci' managed='yes'>
      <driver name='vfio'/>
      <source>
        <address domain='0x0000' bus='0x01' slot='0x00' function='0x1'/>
      </source>
    </hostdev>
    <hostdev mode='subsystem' type='pci' managed='yes'>
      <driver name='vfio'/>
      <source>
        <address domain='0x0000' bus='0x00' slot='0x14' function='0x0'/>
      </source>
    </hostdev>`

// DumpXML is `virsh dumpxml --inactive <vm>` (trimmed to the elements towerui reads).
var DumpXML = map[string]string{
	"gateway": `<domain type='kvm'>
  <name>gateway</name>
  <uuid>5a0d2d9e-1111-4e2e-8f6e-0a0a0a0a0a01</uuid>
  <memory unit='KiB'>20971520</memory>
  <vcpu placement='static'>30</vcpu>
  <cputune>
    <vcpupin vcpu='0' cpuset='0'/>
    <vcpupin vcpu='1' cpuset='1'/>
  </cputune>
  <devices>
    <disk type='file' device='disk'>
      <driver name='qemu' type='raw' cache='writeback' discard='unmap'/>
      <source file='/mnt/nvme/vms/gateway/vdisk1.img'/>
      <target dev='hdc' bus='virtio'/>
    </disk>
  </devices>
</domain>
`,
	"puck.v2": `<domain type='kvm'>
  <name>puck.v2</name>
  <uuid>c3babe45-e935-538a-c19c-b6502fd810c3</uuid>
  <memory unit='KiB'>31457280</memory>
  <vcpu placement='static'>14</vcpu>
  <cputune>
    <vcpupin vcpu='0' cpuset='0'/>
    <vcpupin vcpu='1' cpuset='1'/>
  </cputune>
  <devices>
    <disk type='file' device='disk'>
      <source file='/mnt/nvme/vms/puck.v2/vdisk1.img'/>
      <target dev='hdc' bus='virtio'/>
    </disk>
    <disk type='file' device='cdrom'>
      <target dev='hda' bus='ide'/>
    </disk>` + trioXML + `
  </devices>
</domain>
`,
	"Desktop 11": `<domain type='kvm'>
  <name>Desktop 11</name>
  <uuid>81efe34f-ffc2-47b3-acab-d6e3a5ab0430</uuid>
  <memory unit='GiB'>16</memory>
  <vcpu placement='static'>8</vcpu>
  <devices>
    <disk type='file' device='disk'>
      <source file='/mnt/nvme/vms/Desktop 11/vdisk1.img'/>
      <target dev='hdc' bus='virtio'/>
    </disk>` + trioXML + `
  </devices>
</domain>
`,
	"puck": `<domain type='kvm'>
  <name>puck</name>
  <uuid>5a0d2d9e-1111-4e2e-8f6e-0a0a0a0a0a04</uuid>
  <memory unit='KiB'>4194304</memory>
  <vcpu placement='static'>4</vcpu>
  <devices>
    <disk type='block' device='disk'>
      <driver name='qemu' type='raw' cache='none' io='native' discard='unmap'/>
      <source dev='/dev/zvol/nvme/vms/puck/disk0'/>
      <target dev='vda' bus='virtio'/>
    </disk>
  </devices>
</domain>
`,
}

// The boot stick, as tower-config status prints it: StickOut is the scene's, the booted version and
// the one before it, both proven. In StickTrialOut toweros-20261012.1 has been installed and runs on
// trial (HostOut's booted version set to it); in StickWaitingOut it waits for the next restart.
const (
	StickOut = "toweros-20261007.2 base toweros-20261007.2 blessed running\n" +
		"toweros-20261001.1 base toweros-20261001.1 blessed\n" +
		"site: as live\n"
	StickTrialOut = "toweros-20261012.1 base toweros-20261012.1 trial running\n" +
		"toweros-20261007.2 base toweros-20261007.2 blessed\n" +
		"site: as live\n"
	StickWaitingOut = "toweros-20261012.1 base toweros-20261012.1 trial\n" +
		"toweros-20261007.2 base toweros-20261007.2 blessed running\n" +
		"site: as live\n"
)

// MessagesOut is the end of Tower's system log, as the Logs tab reads it.
const MessagesOut = `Oct 10 10:00:12 tower syslog.info syslogd started: BusyBox v1.37.0
Oct 10 10:40:03 tower user.notice towerui: op@example.org start gateway -> ok
`

var syslogArgv = func() []string {
	argv, err := tower.ArgvLog(tower.LogMessages, "", 0)
	if err != nil {
		panic(err)
	}
	return argv
}()

// NewFake returns a Fake that answers every status command tower.Gather runs, plus the
// updates listing, with the fixtures above. Anything else exits 127.
func NewFake() *runnertest.Fake {
	f := &runnertest.Fake{}
	ok := func(out string, argv ...string) { f.Set(runner.Result{Stdout: []byte(out)}, argv...) }
	ok(HostOut, "cat", "/proc/meminfo", "/proc/spl/kstat/zfs/arcstats", "/etc/toweros-manifest", "/proc/uptime", "/sys/devices/system/cpu/online")
	ok(ZpoolListOut, "zpool", "list", "-Hp")
	ok(ZpoolStatusOut, "zpool", "status", "-p")
	ok(ZfsListOut, "zfs", "list", "-Hp", "-t", "filesystem,volume,snapshot", "-o", "name,used,avail,refer,creation,mountpoint,keystatus,encryptionroot,mounted")
	ok(VirshListOut, "virsh", "list", "--all", "--name")
	for vm := range Dominfo {
		ok(Dominfo[vm], "virsh", "dominfo", vm)
		ok(DumpXML[vm], "virsh", "dumpxml", "--inactive", vm)
	}
	ok(UpdatesOut, tower.ArgvUpdates...)
	ok(StickOut, tower.ArgvStick...)
	ok(MessagesOut, syslogArgv...)
	ok(MountsOut, tower.ArgvMounts...)
	ok(ShareRecordsOut, tower.ArgvShareRecords...)
	ok(FoldersOut, tower.ArgvFolders(ShareFolders)...)
	ok(ShareProbeOut, tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile)...)
	return f
}
