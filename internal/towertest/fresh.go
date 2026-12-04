package towertest

import (
	"github.com/gllera/towerui/internal/runner"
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

// NewFreshFake returns a Fake that answers tower.Gather, the updates listing and the ISO listing
// as the fresh scene does. Anything else exits 127.
func NewFreshFake() *runner.Fake {
	f := &runner.Fake{}
	ok := func(out string, argv ...string) { f.Set(runner.Result{Stdout: []byte(out)}, argv...) }
	ok(HostOut, tower.ArgvHost...)
	ok(FreshZpoolListOut, tower.ArgvZpoolList...)
	ok(FreshZpoolStatusOut, "zpool", "status", "-p")
	ok(FreshZfsListOut, "zfs", "list", "-Hp", "-t", "filesystem,volume,snapshot", "-o", "name,used,avail,refer,creation,mountpoint,keystatus,encryptionroot,mounted")
	ok("\n", "virsh", "list", "--all", "--name") // virsh ends its list with a blank line
	ok("", tower.ArgvUpdates...)
	f.Set(runner.Result{Stderr: []byte("ls: /mnt/hdd/isos: No such file or directory\n"), Exit: 2}, tower.ArgvListISOs("/mnt/hdd/isos")...)
	ok(FreshMountsOut, tower.ArgvMounts...)
	ok("", tower.ArgvShareRecords...)
	ok(FreshShareProbeOut, tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile)...)
	return f
}
