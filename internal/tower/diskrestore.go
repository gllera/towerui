package tower

import (
	"regexp"
	"strings"
)

// backupSnapRe is the name tower-vm-backup gives the nightly copy of a VM disk: bk-<UTC
// yyyymmdd-HHMMSS>, so that the names sort as the copies were made.
var backupSnapRe = regexp.MustCompile(`^bk-[0-9]{8}-[0-9]{6}$`)

// NewestBackup is d's newest nightly copy (tower-vm-backup's bk- snapshot with the latest stamp);
// false when d has none.
func NewestBackup(d Dataset) (Snapshot, bool) {
	var best Snapshot
	for _, s := range d.Snapshots {
		if backupSnapRe.MatchString(s.Name) && strings.Compare(s.Name, best.Name) > 0 {
			best = s
		}
	}
	return best, best.Name != ""
}

// BackupLock is the lock tower-vm-backup holds while it snapshots a VM disk, sends it and prunes
// the copies' snapshots.
const BackupLock = "/run/toweros/vm-backup.lock"

// notDuringBackup is the part of a script (after scriptPrelude) that takes BackupLock for the rest of
// it, or refuses while the nightly backup has it. A Tower without that backup gets the file.
// A shell exits at an exec whose redirection fails, before any ||: the file is opened in a subshell first.
const notDuringBackup = `mkdir -p "$R/run/toweros" 2>/dev/null && (exec 8> "$R` + BackupLock + `") 2>/dev/null || refuse "cannot open ` + BackupLock + `"
exec 8> "$R` + BackupLock + `"
flock -n 8 || refuse "the nightly VM backup (tower-vm-backup) is running; try again when it ends"
`

// diskRestoreScript: $1 the nightly copy (a zvol under hdd/backups), $2 its bk- snapshot, $3 the
// VM's name. It runs as the job: a copy of hundreds of GB from the hdd pool takes an hour. It
// receives the snapshot raw into nvme/vms/<name>/disk0, so an encrypted disk stays encrypted under
// its own key (Unlock loads it) and keeps the bk- snapshot, from which the next nightly run sends
// incrementally. The copy was received read-only with volmode=none; neither travels in the stream,
// and both are cleared in case one did. compression=lz4, as towerui's own disks have, is for what
// the VM writes next; a disk zfs keeps without it is still whole.
const diskRestoreScript = scriptPrelude + `REP=$1 SNAP=$2 VM=$3
ds=nvme/vms/$VM
zv=$ds/disk0
virsh dominfo "$VM" >/dev/null 2>&1 && refuse "a domain '$VM' exists"
zfs list -H -o name "$ds" >/dev/null 2>&1 && refuse "$ds exists"
` + freeVMFolder + `zfs list -H -o name "$REP@$SNAP" >/dev/null 2>&1 || refuse "no $REP@$SNAP on Tower"
# the nightly backup prunes the copies' snapshots and snapshots the disks it copies: not meanwhile
` + notDuringBackup + `stage=0
undo() {
	trap - EXIT HUP INT TERM PIPE
	u="nothing created"
	if [ "$stage" -ge 1 ]; then
		if destroy_ds "$ds"; then u="$ds destroyed"; else u="zfs destroy -r $ds FAILED"; fi
	fi
	logl "$VM DISK RESTORE FAILED $1 (undone: $u)"
	echo "FAILED: $1; undone: $u" >&2
	exit 1
}
trap 'undo interrupted' HUP INT TERM PIPE
trap 'undo "unexpected exit"' EXIT
if ! zfs list -H -o name nvme/vms >/dev/null 2>&1; then
	zfs create -o canmount=off nvme/vms || undo "zfs create nvme/vms"
	logl "nvme/vms CREATED canmount=off, for $VM"
fi
zfs create -o "toweros:new=$(date -u +%F)" "$ds" || undo "zfs create $ds"
stage=1
echo "receiving $REP@$SNAP into $zv"
rc=$R/run/towerui.disk-restore.$$
{ zfs send -w -v "$REP@$SNAP"; echo $? > "$rc"; } | zfs recv -u "$zv"
rr=$?
sr=$(cat "$rc" 2>/dev/null)
rm -f "$rc"
[ "$sr" = 0 ] || undo "zfs send $REP@$SNAP: rc ${sr:-?}"
[ "$rr" = 0 ] || undo "zfs recv $zv: rc $rr"
zfs inherit readonly "$zv" && zfs inherit volmode "$zv" || undo "cannot clear the copy's readonly and volmode on $zv"
zfs set compression=lz4 "$zv" || echo "towerui: zfs set compression=lz4 $zv failed: compression stays as inherited" >&2
trap - EXIT HUP INT TERM PIPE
logl "$VM DISK RESTORED from $REP@$SNAP"
echo "DONE: $zv restored from $REP@$SNAP; make the VM in New VM, on the disk already there"
`

// ArgvRestoreDisk restores the nightly copy replica@snap as the disk of a new VM named name
// (diskRestoreScript), to be run as the job.
func ArgvRestoreDisk(replica, snap, name string) []string {
	return []string{"sh", "-c", diskRestoreScript, "towerui-disk-restore", replica, snap, name}
}
