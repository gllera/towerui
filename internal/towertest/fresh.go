package towertest

import (
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
	"github.com/gllera/towerui/internal/tower"
)

// The fresh scene is towerOS as it first boots, with only what it needs: the pool nvme and the
// nvme/sys datasets its state lives on. There is no hdd pool, so nothing staged in
// /mnt/hdd/backups/toweros, no /mnt/hdd/isos and no nfsd (towerOS starts it after hdd imports);
// there is no VM and no nvme/vms, no share, and Samba's smb.conf includes towerui's file, which
// does not exist yet.

// FreshZpoolListOut is `zpool list -Hp` with nvme alone.
const FreshZpoolListOut = "nvme\t1000204886016\t2000000000\t998204886016\t-\t-\t0\t0\t1.00\tONLINE\t-\n"

// FreshZpoolStatusOut is `zpool status -p` with nvme alone, never scrubbed.
const FreshZpoolStatusOut = `  pool: nvme
 state: ONLINE
config:

	NAME        STATE     READ WRITE CKSUM
	nvme        ONLINE       0     0     0
	  nvme0n1   ONLINE       0     0     0

errors: No known data errors
`

// FreshZfsListOut is the datasets towerOS makes: nvme, and its state under nvme/sys (legacy
// mounts, made by tower-state).
const FreshZfsListOut = "nvme\t2000000000\t966000000000\t200000\t1791191865\t/mnt/nvme\t-\t-\tyes\n" +
	"nvme/sys\t1243968\t966000000000\t130944\t1791191865\tlegacy\t-\t-\tno\n" +
	"nvme/sys/libvirt\t278256\t966000000000\t278256\t1791191865\tlegacy\t-\t-\tyes\n" +
	"nvme/sys/log\t278256\t966000000000\t278256\t1791191865\tlegacy\t-\t-\tyes\n" +
	"nvme/sys/qemu\t278256\t966000000000\t278256\t1791191865\tlegacy\t-\t-\tyes\n" +
	"nvme/sys/samba\t278256\t966000000000\t278256\t1791191865\tlegacy\t-\t-\tyes\n"

// FreshMountsOut is `cat /proc/mounts` on the fresh scene.
const FreshMountsOut = "none / tmpfs rw,relatime 0 0\n" +
	"nvme /mnt/nvme zfs rw,relatime,xattr,posixacl,casesensitive 0 0\n" +
	"nvme/sys/libvirt /var/lib/libvirt zfs rw,relatime 0 0\n" +
	"nvme/sys/log /var/log zfs rw,relatime 0 0\n" +
	"nvme/sys/qemu /etc/libvirt/qemu zfs rw,relatime 0 0\n" +
	"nvme/sys/samba /var/lib/samba zfs rw,relatime 0 0\n"

// FreshShareProbeOut is the shares probe: the include, smb.conf's [global] alone, nobody the only
// account, no Samba user, exportfs installed but nfsd down, and neither rendered file.
const FreshShareProbeOut = "smb-include=1\nsection=global\naccount=nobody:65534:65534:nobody\nnfs-tools=1\nnfs=0\n== smb\n== nfs\n"

// The rebuilt scene is the fresh one on a new nvme with the old hdd imported again: the nightly
// copies towerOS's tower-vm-backup made of the VM disks are there to restore from, gw's
// (unencrypted, two bk- snapshots) and Desktop 11's (encrypted, its key not loaded; a name New VM
// refuses, for its space), each a zvol under hdd/backups/vms.

// RebuiltZpoolListOut is `zpool list -Hp` with hdd and the new nvme.
const RebuiltZpoolListOut = "hdd\t23983097380864\t7539624185856\t16443473195008\t-\t-\t0\t31\t1.00\tONLINE\t-\n" + FreshZpoolListOut

// RebuiltZfsListOut is the fresh datasets and hdd's backups tree with the two copies.
const RebuiltZfsListOut = FreshZfsListOut +
	"hdd\t7539624185856\t16306034241536\t196608\t1733504891\t/mnt/hdd\t-\t-\tyes\n" +
	"hdd/backups\t135291469824\t16306034241536\t196608\t1791159963\t/mnt/hdd/backups\t-\t-\tyes\n" +
	"hdd/backups/vms\t135291469824\t16306034241536\t196608\t1796342400\t/mnt/hdd/backups/vms\t-\t-\tyes\n" +
	"hdd/backups/vms/Desktop 11\t91268055040\t16306034241536\t196608\t1796342400\t/mnt/hdd/backups/vms/Desktop 11\t-\t-\tyes\n" +
	"hdd/backups/vms/Desktop 11/disk0\t91267858432\t16306034241536\t91267858432\t1796342400\t-\tunavailable\thdd/backups/vms/Desktop 11/disk0\t-\n" +
	"hdd/backups/vms/Desktop 11/disk0@bk-20261204-013000\t0\t-\t91267858432\t1796347800\t-\t-\t-\t-\n" +
	"hdd/backups/vms/gw\t44023414784\t16306034241536\t196608\t1796342400\t/mnt/hdd/backups/vms/gw\t-\t-\tyes\n" +
	"hdd/backups/vms/gw/disk0\t44023218176\t16306034241536\t42949672960\t1796342400\t-\t-\t-\t-\n" +
	"hdd/backups/vms/gw/disk0@bk-20261203-013000\t1073545216\t-\t41875931136\t1796261400\t-\t-\t-\t-\n" +
	"hdd/backups/vms/gw/disk0@bk-20261204-013000\t0\t-\t42949672960\t1796347800\t-\t-\t-\t-\n"

// RebuiltMountsOut is `cat /proc/mounts` on the rebuilt scene.
const RebuiltMountsOut = FreshMountsOut +
	"hdd /mnt/hdd zfs rw,noatime,xattr,posixacl,casesensitive 0 0\n" +
	"hdd/backups /mnt/hdd/backups zfs rw,noatime,xattr,posixacl,casesensitive 0 0\n" +
	"hdd/backups/vms /mnt/hdd/backups/vms zfs rw,noatime,xattr,posixacl,casesensitive 0 0\n" +
	"hdd/backups/vms/Desktop\\04011 /mnt/hdd/backups/vms/Desktop\\04011 zfs rw,noatime,xattr,posixacl,casesensitive 0 0\n" +
	"hdd/backups/vms/gw /mnt/hdd/backups/vms/gw zfs rw,noatime,xattr,posixacl,casesensitive 0 0\n"

// NewRebuiltFake returns NewFreshFake answering the pools, datasets and mounts of the rebuilt scene.
func NewRebuiltFake() *runnertest.Fake {
	f := NewFreshFake()
	ok := func(out string, argv ...string) { f.Set(runner.Result{Stdout: []byte(out)}, argv...) }
	ok(RebuiltZpoolListOut, tower.ArgvZpoolList...)
	ok(ZpoolStatusOut, "zpool", "status", "-p")
	ok(RebuiltZfsListOut, zfsListArgv...)
	ok(RebuiltMountsOut, tower.ArgvMounts...)
	return f
}

var zfsListArgv = []string{"zfs", "list", "-Hp", "-t", "filesystem,volume,snapshot", "-o", "name,used,avail,refer,creation,mountpoint,keystatus,encryptionroot,mounted"}

// RestoredZfsListOut is the rebuilt Tower once Restore has brought gw's disk back: nvme/vms (made
// by the restore, not mounted itself), nvme/vms/gw, and its disk0 with the bk- snapshot the raw
// receive brought.
const RestoredZfsListOut = RebuiltZfsListOut +
	"nvme/vms\t42950000000\t923000000000\t196608\t1796360000\t/mnt/nvme/vms\t-\t-\tno\n" +
	"nvme/vms/gw\t42949869568\t923000000000\t196608\t1796360000\t/mnt/nvme/vms/gw\t-\t-\tyes\n" +
	"nvme/vms/gw/disk0\t42949672960\t923000000000\t42949672960\t1796360000\t-\t-\t-\t-\n" +
	"nvme/vms/gw/disk0@bk-20261204-013000\t0\t-\t42949672960\t1796347800\t-\t-\t-\t-\n"

// NewRestoredFake is NewRebuiltFake once Restore has made nvme/vms/gw/disk0, before New VM makes gw on it.
func NewRestoredFake() *runnertest.Fake {
	f := NewRebuiltFake()
	f.Set(runner.Result{Stdout: []byte(RestoredZfsListOut)}, zfsListArgv...)
	return f
}

// NewFreshFake returns a Fake that answers tower.Gather, the updates listing and the ISO listing
// as the fresh scene does. Anything else exits 127.
func NewFreshFake() *runnertest.Fake {
	f := &runnertest.Fake{}
	ok := func(out string, argv ...string) { f.Set(runner.Result{Stdout: []byte(out)}, argv...) }
	ok(HostOut, tower.ArgvHost...)
	ok(FreshZpoolListOut, tower.ArgvZpoolList...)
	ok(FreshZpoolStatusOut, "zpool", "status", "-p")
	ok(FreshZfsListOut, "zfs", "list", "-Hp", "-t", "filesystem,volume,snapshot", "-o", "name,used,avail,refer,creation,mountpoint,keystatus,encryptionroot,mounted")
	ok("\n", "virsh", "list", "--all", "--name") // virsh ends its list with a blank line
	ok("", tower.ArgvUpdates...)
	ok("toweros-20261007.2 base toweros-20261007.2 blessed running\nsite: as live\n", tower.ArgvStick...)
	f.Set(runner.Result{Stderr: []byte("ls: /mnt/hdd/isos: No such file or directory\n"), Exit: 2}, tower.ArgvListISOs("/mnt/hdd/isos")...)
	ok(FreshMountsOut, tower.ArgvMounts...)
	ok("", tower.ArgvShareRecords...)
	ok(FreshShareProbeOut, tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile)...)
	return f
}
