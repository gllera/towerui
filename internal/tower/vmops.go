package tower

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/gllera/towerui/internal/runner"
)

// The VM lifecycle scripts run on Tower under the towerui lock (Locked wraps them). Each takes its
// inputs as positional parameters and reads the XML (and, when encrypting, the passphrase first)
// on stdin, so no secret and no XML is ever in argv. Every absolute path goes through R, the
// root prefix (TOWERUI_R, empty on Tower), so the tests run them against a temp dir with stub
// virsh/zfs/udevadm on PATH. Exit 2 = refused before any write; exit 1 = failed, with what was
// undone on stderr; the formats mirror tools/vm-zvol.sh in the toweros repo.
const scriptPrelude = `set -u
R=${TOWERUI_R:-}
PATH=$PATH:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
LOG=$R/var/log/toweros/vm-zvol.log
umask 077
refuse() { echo "REFUSED: $*" >&2; exit 2; }
logl() { mkdir -p "${LOG%/*}" && printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" >> "$LOG"; }
zdev() { printf '%s/dev/zvol/%s\n' "$R" "$(printf '%s' "$1" | tr ' ' +)"; }
RETRY=${TOWERUI_RETRY_SLEEP:-3}
no_ds() { # DS: zfs says it does not exist; a list that fails any other way proves nothing
	[ "$(zfs list -H -o name "$1" 2>&1)" = "cannot open '$1': dataset does not exist" ]
}
destroy_ds() { # DS: zfs destroy -r, retried while the zvol is still busy; one that does not exist is no failure
	_i=0
	while ! zfs destroy -r "$1" 2>/dev/null; do
		no_ds "$1" && return 0
		_i=$((_i + 1))
		[ "$_i" -lt 10 ] || return 1
		sleep "$RETRY"
	done
}
only_mounts_of() { # DS DIR: nothing is mounted at DIR or below it but DS, what is below DS and their snapshots; else $mnt says what is. DS may be empty
	mnt="cannot read Tower's mounts (/proc/self/mountinfo)"
	[ -r "$R/proc/self/mountinfo" ] || return 1
	[ -e "${2%/*}" ] || { mnt=; return 0; }
	_dir=$(cd "${2%/*}" && pwd -P) || return 1
	# as the kernel writes them there: no symlink in a path, and a space as \040
	_dir=$(printf '%s/%s' "${_dir%/}" "${2##*/}" | sed 's/ /\\040/g')
	_ds=$(printf '%s' "$1" | sed 's/ /\\040/g')
	only_mounts_in "$_dir"
}
only_mounts_in() { # DIR, as the kernel writes it: only_mounts_of's search, for the dataset $_ds
	_n=0
	while read -r _ _ _ _root _at _rest; do
		_n=1
		case $_at in "$1" | "$1"/*) ;; *) continue ;; esac
		_src=${_rest#* - * } _src=${_src%% *}
		# a folder of DS mounted somewhere (its root is not /) is no mount zfs undoes
		[ -z "$_ds" ] || [ "$_root" != / ] || case $_src in "$_ds" | "$_ds"/* | "$_ds"@*) continue ;; esac
		mnt="$(printf '%s is mounted at %s' "$_src" "$_at" | sed 's/\\040/ /g'): unmount it, or give it another mountpoint, first"
		return 1
	done < "$R/proc/self/mountinfo"
	[ "$_n" = 1 ] || return 1
	mnt=
}
only_own_mounts() { # after only_mounts_of DS DIR, the same wherever DS and what is below it are mounted: zfs destroys neither with another mount in it
	while read -r _ _ _ _root _own _rest; do
		[ "$_root" = / ] || continue
		_src=${_rest#* - * } _src=${_src%% *}
		case $_src in "$_ds" | "$_ds"/*) only_mounts_in "$_own" || return 1 ;; esac
	done < "$R/proc/self/mountinfo"
}
mounted_once() { # DS: refuses one mounted in two places, a folder of it bound elsewhere included: zfs unmount leaves the other, which may be busy, and zfs mounts nothing back that is still mounted
	_ds=$(printf '%s' "$1" | sed 's/ /\\040/g') _n=0 _own=
	while read -r _ _ _ _ _at _rest; do
		_n=1 _src=${_rest#* - * } _src=${_src%% *}
		[ "$_src" = "$_ds" ] || continue
		[ -z "$_own" ] || refuse "$(printf '%s is mounted at %s and at %s' "$1" "$_own" "$_at" | sed 's/\\040/ /g'): unmount one of them first"
		_own=$_at
	done < "$R/proc/self/mountinfo"
	[ "$_n" = 1 ] || refuse "cannot read Tower's mounts (/proc/self/mountinfo)"
}
open_volume() { # DS: refuses a volume that a process has open, but for udev, which reads one just written, as by a VM that stops, and is let finish
	udevadm settle -t 5 >/dev/null 2>&1
	_p=$(fuser "$(zdev "$1")" 2>/dev/null) && refuse "$1 is open (process $(echo $_p)): close it there first"
}
not_in_use() { # DS: refuses while a process has a volume of DS's open, or a file or its working directory where DS, what is below it or a snapshot of theirs is mounted
	_ds=$(printf '%s' "$1" | sed 's/ /\\040/g')
	while read -r _ _ _ _ _at _rest; do
		_src=${_rest#* - * } _src=${_src%% *}
		case $_src in "$_ds" | "$_ds"/* | "$_ds"@*) ;; *) continue ;; esac
		# of these mounts only: for a folder that is no mount, fuser -m answers for the pool it is on
		_at=$(printf '%s' "$_at" | sed 's/\\040/ /g')
		_p=$(fuser -m "$_at" 2>/dev/null) && refuse "$_at is in use (process $(echo $_p)): close what is open there first"
	done < "$R/proc/self/mountinfo"
	_v=$(zfs list -H -o name -t volume -r "$1" 2>/dev/null) || no_ds "$1" || refuse "could not list the disks in $1"
	[ -z "$_v" ] || while IFS= read -r _z; do open_volume "$_z"; done <<EOF
$_v
EOF
}
rm_tree() { # DIR: rm -rf, never into what is mounted at DIR or below it, whose files are not the VM's; $e says why not
	only_mounts_of "" "$1" || { e=$mnt; return 1; }
	e=$(rm -rf --one-file-system --preserve-root=all "$1" 2>&1)
}
read_mount() { # DS: sets its $mp, $mounted and $canmount, or refuses
	_v=$(zfs get -H -o value mountpoint,mounted,canmount "$1" </dev/null) || refuse "could not read where $1 mounts"
	{ IFS= read -r mp; read -r mounted; read -r canmount; } <<EOF
$_v
EOF
}
hides_nothing() { # PARENT AT [ADVICE]: after read_mount PARENT, refuses unless AT, where a new dataset of PARENT's mounts, is free or an empty folder
	# what a parent that is not mounted holds there does not show; one with canmount=off never is
	[ "$mounted" = yes ] || [ "$canmount" = off ] ||
		refuse "$1 is not mounted, and the new dataset could hide files it holds at $2: ${3:-mount $1 first}"
	_in=
	if [ -L "$R$2" ] || { [ -e "$R$2" ] && [ ! -d "$R$2" ]; }; then
		_in=1
	elif [ -d "$R$2" ]; then
		_in=$(ls -A "$R$2") || refuse "could not list $2"
	fi
	[ -z "$_in" ] || refuse "$2 exists and is not an empty folder: the new dataset would mount over it and hide what it holds; move that away or choose another name"
	only_mounts_of "" "$R$2" || refuse "$mnt" # an empty dataset's
}
wait_dev() { # DEV: up to 30 s for udev to make the zvol node
	_i=0
	while [ "$_i" -lt 30 ]; do
		udevadm settle -t 5 >/dev/null 2>&1
		[ -e "$1" ] && return 0
		sleep 1
		_i=$((_i + 1))
	done
	[ -e "$1" ]
}
`

// freeVMFolder is the part of a script (after scriptPrelude, with VM set) that refuses to make the
// dataset of a VM over a folder that holds anything: zfs would mount it there and hide that, and the
// VM's delete would remove it once the dataset is gone.
const freeVMFolder = `mounted= canmount=off # a fresh towerOS has no nvme/vms yet, and gets one that is never mounted
no_ds nvme/vms || read_mount nvme/vms
# mounted, it would lie over the folders of all the VMs, whose datasets are mounted by themselves
hides_nothing nvme/vms "/mnt/nvme/vms/$VM" "run zfs set canmount=off nvme/vms first, as towerOS makes it (mounted, it would hide the VMs' folders)"
`

// createScript: $1 name, $2 bytes, $3 encrypt (0/1), $4 ISO path or "", $5 the disk: "new" (a
// sparse zvol made here) or "existing" (the one Restore made at nvme/vms/<name>/disk0, which this
// script never creates, changes or destroys). stdin: [passphrase line] XML.
const createScript = scriptPrelude + `VM=$1 BYTES=$2 ENC=$3 ISO=$4 DISK=${5:-new}
ds=nvme/vms/$VM
zv=$ds/disk0
dev=$(zdev "$zv")
dir=$R/mnt/nvme/vms/$VM
nv=/etc/libvirt/qemu/nvram/${VM}_VARS.fd
TMPL=/usr/share/OVMF/OVMF_VARS.fd
KF=$R/run/towerui.key.$$
virsh dominfo "$VM" >/dev/null 2>&1 && refuse "a domain '$VM' exists"
if [ "$DISK" = existing ]; then
	[ "$ENC" = 0 ] || refuse "an existing disk keeps its own encryption"
	zfs list -H -o name "$zv" >/dev/null 2>&1 || refuse "no $zv"
	[ "$(zfs get -H -o value type "$zv" 2>/dev/null)" = volume ] || refuse "$zv is not a zvol"
	[ -e "$dir/create.xml" ] && refuse "$dir/create.xml exists"
else
	zfs list -H -o name "$ds" >/dev/null 2>&1 && refuse "$ds exists"
` + freeVMFolder + `fi
[ -e "$R$nv" ] && refuse "$nv exists"
[ -s "$R$TMPL" ] || refuse "no OVMF VARS template ($TMPL)"
[ -z "$ISO" ] || [ -f "$R$ISO" ] || refuse "no ISO $ISO"
KEY=
if [ "$ENC" = 1 ]; then
	IFS= read -r KEY || refuse "no passphrase on stdin"
	[ -n "$KEY" ] || refuse "empty passphrase"
fi
XML=$(cat; echo x)
XML=${XML%x}
[ -n "$XML" ] || refuse "no XML on stdin"
stage=0
undo() {
	trap - EXIT HUP INT TERM PIPE
	u=
	if [ "$stage" -ge 2 ]; then
		# only a defined domain is undefined: libvirt fails an undefine of an unknown one. Never with
		# --tpm: a VM never started has no vTPM state of its own, and the state under a kept <uuid>
		# is the operator's, restored to bring the VM back
		if virsh dominfo "$VM" >/dev/null 2>&1; then
			virsh undefine --nvram "$VM" >/dev/null 2>&1 || u="$u; virsh undefine $VM FAILED"
		fi
		rm -f "$R$nv"
	fi
	rm -f "$KF"
	if [ "$DISK" = existing ]; then
		rm -f "$dir/create.xml"
	elif [ "$stage" -ge 1 ]; then
		if destroy_ds "$ds"; then rm_tree "$dir" || u="$u; rm -rf $dir FAILED ($e)"; else u="$u; zfs destroy -r $ds FAILED"; fi
	fi
	if [ -n "$u" ]; then u=${u#; }; elif [ "$DISK" = existing ]; then u="nothing defined, $zv kept"; elif [ "$stage" -ge 1 ]; then u="nothing defined, $ds destroyed"; else u="nothing created"; fi
	logl "$VM CREATE FAILED $1 (undone: $u)"
	echo "FAILED: $1; undone: $u" >&2
	exit 1
}
trap 'undo interrupted' HUP INT TERM PIPE
trap 'undo "unexpected exit"' EXIT
if [ "$DISK" = existing ]; then
	# a locked disk (an encrypted copy, its key not loaded) has no device node until Unlock, and
	# libvirt defines a VM without opening its disk
	if [ "$(zfs get -H -o value keystatus "$zv" 2>/dev/null)" != unavailable ]; then
		wait_dev "$dev" || undo "no $dev after 30 s"
	fi
else
# a fresh towerOS has no VMs' tree yet: the first VM makes it, not mounted itself (as on Tower), so
# that each VM's dataset mounts at /mnt/nvme/vms/<name>; it stays if this VM is undone
if ! zfs list -H -o name nvme/vms >/dev/null 2>&1; then
	zfs create -o canmount=off nvme/vms || undo "zfs create nvme/vms"
	logl "nvme/vms CREATED canmount=off, for $VM"
fi
zfs create -o "toweros:new=$(date -u +%F)" "$ds" || undo "zfs create $ds"
stage=1
if [ "$ENC" = 1 ]; then
	mkdir -p "${KF%/*}" && printf '%s\n' "$KEY" > "$KF" || undo "cannot write the key file"
	KEY=
	zfs create -s -V "$BYTES" -o volblocksize=16K -o compression=lz4 -o encryption=aes-256-gcm -o keyformat=passphrase -o "keylocation=file://$KF" "$zv" || undo "zfs create $zv"
	rm -f "$KF"
	zfs set keylocation=prompt "$zv" || undo "zfs set keylocation=prompt"
else
	zfs create -s -V "$BYTES" -o volblocksize=16K -o compression=lz4 "$zv" || undo "zfs create $zv"
fi
wait_dev "$dev" || undo "no $dev after 30 s"
fi
mkdir -p "$dir" && printf '%s' "$XML" > "$dir/create.xml" || undo "cannot write $dir/create.xml"
stage=2
# a fresh towerOS has no NVRAM directory yet (libvirt makes its own elsewhere): the first VM makes it
mkdir -p -m 0700 "$R${nv%/*}" && cp "$R$TMPL" "$R$nv" && chmod 0600 "$R$nv" || undo "cannot write $nv"
e=$(virsh define "$dir/create.xml" 2>&1 >/dev/null) || undo "virsh define: $e"
trap - EXIT HUP INT TERM PIPE
if [ "$DISK" = existing ]; then
	logl "$VM CREATED on its existing disk $zv iso=${ISO:-none}"
else
	logl "$VM CREATED size=$BYTES enc=$ENC iso=${ISO:-none}"
fi
echo "DONE: '$VM' defined on $zv"
`

// diskArg is the create and undo scripts' word for the disk: "existing" or "new".
func diskArg(existing bool) string {
	if existing {
		return "existing"
	}
	return "new"
}

// undoCreateScript undoes a create towerui cannot read back: $1 the name, $2 the disk ("new" or
// "existing", as for createScript). The VM never ran, so it is undefined with its NVRAM file but
// never --tpm: the vTPM state under a kept <uuid> is the operator's. A new disk's tree is destroyed;
// an existing one (Restore's) is kept, and only the create.xml written beside it goes.
const undoCreateScript = scriptPrelude + `VM=$1 DISK=$2
ds=nvme/vms/$VM
dir=$R/mnt/nvme/vms/$VM
nv=/etc/libvirt/qemu/nvram/${VM}_VARS.fd
trap '' HUP PIPE
fail() { logl "$VM CREATE UNDO FAILED: $1"; echo "FAILED: $1" >&2; exit 1; }
state=$(virsh domstate "$VM")
[ "$state" = "shut off" ] || refuse "$VM is not shut off${state:+ ($state)}"
[ "$DISK" = existing ] || only_mounts_of "$ds" "$dir" || refuse "$mnt"
e=$(virsh undefine --nvram "$VM" 2>&1 >/dev/null) || fail "virsh undefine $VM: $e"
rm -f "$R$nv" || fail "rm -f $nv"
if [ "$DISK" = existing ]; then
	rm -f "$dir/create.xml" || fail "rm -f $dir/create.xml"
	u="$ds/disk0 kept"
else
	destroy_ds "$ds" || fail "zfs destroy -r $ds"
	rm_tree "$dir" || fail "rm -rf $dir: $e"
	u="$ds destroyed"
fi
logl "$VM CREATE UNDONE ($u)"
`

// ArgvUndoCreate runs undoCreateScript for the VM name, made on a new disk or on its existing one.
func ArgvUndoCreate(name string, existing bool) []string {
	return []string{"sh", "-c", undoCreateScript, "towerui-undo-create", name, diskArg(existing)}
}

// UndoCreate undoes the create of name under Tower's lock (see undoCreateScript).
func UndoCreate(ctx context.Context, r runner.Runner, name string, existing bool) error {
	_, err := Mutate(ctx, r, ArgvUndoCreate(name, existing))
	return err
}

// CreateSpec is a blank VM to make: the rendered (possibly edited) XML and the disk.
type CreateSpec struct {
	Name       string
	Existing   bool   // on the disk already at nvme/vms/<name>/disk0 (Restore's), not a new one
	Bytes      uint64 // the new zvol's size
	Encrypt    bool
	ISO        string // full path or ""
	XML        string
	Passphrase string // only read when Encrypt
}

func boolArg(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func ArgvCreateVM(c CreateSpec) []string {
	return []string{"sh", "-c", createScript, "towerui-create", c.Name, strconv.FormatUint(c.Bytes, 10), boolArg(c.Encrypt), c.ISO, diskArg(c.Existing)}
}

// CreateStdin is what the create script reads: the passphrase line when encrypting, then the XML.
func CreateStdin(c CreateSpec) []byte {
	if c.Encrypt {
		return []byte(c.Passphrase + "\n" + c.XML)
	}
	return []byte(c.XML)
}

// CreateVM makes the VM under Tower's lock. Exit 2 (refused) and 1 (failed, undone) both arrive
// as a CmdError carrying the script's stderr.
func CreateVM(ctx context.Context, r runner.Runner, c CreateSpec) error {
	_, err := mutate(ctx, r, ArgvCreateVM(c), CreateStdin(c))
	return err
}

// copyScript: $1 src, $2 name, $3 src dataset (the zvol, or the filesystem holding the image),
// $4 "zvol"|"file", $5 snapshot name, $6 src uuid, $7 new uuid. stdin: the rewritten XML.
const copyScript = scriptPrelude + `SRC=$1 VM=$2 SDS=$3 KIND=$4 SNAP=$5 SUUID=$6 UUID=$7
ds=nvme/vms/$VM
dir=$R/mnt/nvme/vms/$VM
nv=/etc/libvirt/qemu/nvram/${VM}_VARS.fd
snv=/etc/libvirt/qemu/nvram/${SRC}_VARS.fd
TPM=$R/var/lib/libvirt/swtpm
virsh dominfo "$SRC" >/dev/null 2>&1 || refuse "no domain '$SRC' to copy"
zfs list -H -o name "$SDS" >/dev/null 2>&1 || refuse "no dataset $SDS"
virsh dominfo "$VM" >/dev/null 2>&1 && refuse "a domain '$VM' exists"
zfs list -H -o name "$ds" >/dev/null 2>&1 && refuse "$ds exists"
` + freeVMFolder + `[ -e "$R$nv" ] && refuse "$nv exists"
[ -f "$R$snv" ] || refuse "no NVRAM file $snv for $SRC"
[ -z "$SUUID" ] || [ ! -e "$TPM/$UUID" ] || refuse "$TPM/$UUID exists"
XML=$(cat; echo x)
XML=${XML%x}
[ -n "$XML" ] || refuse "no XML on stdin"
stage=0
undo() {
	trap - EXIT HUP INT TERM PIPE
	u=
	if [ "$stage" -ge 3 ]; then
		if virsh dominfo "$VM" >/dev/null 2>&1; then
			virsh undefine --nvram --tpm "$VM" >/dev/null 2>&1 || u="$u; virsh undefine $VM FAILED"
		fi
		rm -f "$R$nv"
		[ -z "$SUUID" ] || rm_tree "$TPM/$UUID" || u="$u; rm -rf $TPM/$UUID FAILED ($e)"
	fi
	w=
	# a clone that failed may have found a dataset made meanwhile: ours is the one with our origin
	if [ "$stage" -ge 2 ] || [ "$(zfs get -H -o value origin "$ds" 2>/dev/null)" = "$SDS@$SNAP" ]; then
		w="$ds and "
		if destroy_ds "$ds"; then rm_tree "$dir" || u="$u; rm -rf $dir FAILED ($e)"; else u="$u; zfs destroy -r $ds FAILED"; fi
	fi
	if [ "$stage" -ge 1 ]; then
		w=", $w$SDS@$SNAP destroyed"
		zfs destroy "$SDS@$SNAP" 2>/dev/null || u="$u; zfs destroy $SDS@$SNAP FAILED"
	fi
	if [ -n "$u" ]; then u=${u#; }; else u="nothing defined$w"; fi
	logl "$VM COPY FAILED $1 (undone: $u)"
	echo "FAILED: $1; undone: $u" >&2
	exit 1
}
trap 'undo interrupted' HUP INT TERM PIPE
trap 'undo "unexpected exit"' EXIT
zfs snapshot "$SDS@$SNAP" || undo "zfs snapshot $SDS@$SNAP"
stage=1
if [ "$KIND" = zvol ]; then
	zfs create -o "toweros:new=$(date -u +%F)" "$ds" || undo "zfs create $ds"
	stage=2
	zfs clone "$SDS@$SNAP" "$ds/disk0" || undo "zfs clone"
	wait_dev "$(zdev "$ds/disk0")" || undo "no zvol device after 30 s"
else
	zfs clone "$SDS@$SNAP" "$ds" || undo "zfs clone"
	stage=2
fi
mkdir -p "$dir" && printf '%s' "$XML" > "$dir/create.xml" || undo "cannot write $dir/create.xml"
stage=3
cp "$R$snv" "$R$nv" && chmod 0600 "$R$nv" || undo "cannot copy $snv"
if [ -n "$SUUID" ] && [ -d "$TPM/$SUUID" ]; then
	cp -a "$TPM/$SUUID" "$TPM/$UUID" || undo "cannot copy the TPM state"
fi
e=$(virsh define "$dir/create.xml" 2>&1 >/dev/null) || undo "virsh define: $e"
trap - EXIT HUP INT TERM PIPE
logl "$VM COPIED like=$SRC snap=$SNAP kind=$KIND uuid=$UUID"
echo "DONE: '$VM' defined as a copy of '$SRC'"
`

// CopyArgs is a copy to make: the source's disk dataset is snapshotted and cloned.
type CopyArgs struct {
	Src, Name  string
	SrcDataset string // nvme/vms/<src>/disk0 (zvol) or nvme/vms/<src> (the image's filesystem)
	FileDisk   bool   // SrcDataset is the filesystem: clone it whole, no zvol wait
	Snap       string // the ui-* snapshot to take
	SrcUUID    string // "" when the source has no <uuid> (then no TPM state is copied)
	UUID       string // the copy's, already in XML
	XML        string
}

func ArgvCopyVM(a CopyArgs) []string {
	kind := "zvol"
	if a.FileDisk {
		kind = "file"
	}
	return []string{"sh", "-c", copyScript, "towerui-copy", a.Src, a.Name, a.SrcDataset, kind, a.Snap, a.SrcUUID, a.UUID}
}

func CopyVM(ctx context.Context, r runner.Runner, a CopyArgs) error {
	_, err := mutate(ctx, r, ArgvCopyVM(a), []byte(a.XML))
	return err
}

// defineScript: $1 name, $2 stamp. stdin: the new XML. It keeps the current definition (with
// --security-info) as /mnt/nvme/vms/<name>/towerui-<stamp>.xml, defines the new text, and on a
// libvirt refusal defines the kept copy back. Prints the backup path on success.
const defineScript = scriptPrelude + `VM=$1 STAMP=$2
dir=$R/mnt/nvme/vms/$VM
backup=/mnt/nvme/vms/$VM/towerui-$STAMP.xml
new=$dir/towerui-$STAMP-new.xml
virsh dominfo "$VM" >/dev/null 2>&1 || refuse "no domain '$VM'"
[ -e "$R$backup" ] && refuse "$backup exists"
XML=$(cat; echo x)
XML=${XML%x}
[ -n "$XML" ] || refuse "no XML on stdin"
mkdir -p "$dir" || refuse "cannot make $dir"
virsh dumpxml --inactive --security-info "$VM" > "$R$backup" || { rm -f "$R$backup"; refuse "cannot read the current definition of '$VM'"; }
printf '%s' "$XML" > "$new" || { rm -f "$R$backup" "$new"; refuse "cannot write $new"; }
if ! e=$(virsh define "$new" 2>&1 >/dev/null); then
	r=restored
	virsh define "$R$backup" >/dev/null 2>&1 || r="NOT restored: define the kept copy by hand"
	logl "$VM DEFINE FAILED ($r) backup=$backup"
	echo "FAILED: virsh define: $e; $r" >&2
	exit 1
fi
logl "$VM DEFINED backup=$backup"
echo "$backup"
`

func ArgvDefineVM(name, stamp string) []string {
	return []string{"sh", "-c", defineScript, "towerui-define", name, stamp}
}

// restoreScript: $1 name, $2 the stamp of the define whose kept copy it defines again, $3 why, on
// one line. It is the editor's undo of a definition libvirt accepted but towerui refused on
// read-back (or could not read back): it defines /mnt/nvme/vms/<name>/towerui-<stamp>.xml again
// and logs "<name> RESTORED backup=<file> after <why>" in vm-zvol.log, or RESTORE FAILED with
// libvirt's error on stderr, as defineScript logs a define. Exit 1 = failed.
const restoreScript = scriptPrelude + `VM=$1 STAMP=$2 WHY=$3
backup=/mnt/nvme/vms/$VM/towerui-$STAMP.xml
if ! e=$(virsh define "$R$backup" 2>&1 >/dev/null); then
	logl "$VM RESTORE FAILED backup=$backup after $WHY"
	echo "FAILED: virsh define: $e" >&2
	exit 1
fi
logl "$VM RESTORED backup=$backup after $WHY" || : # the definition is restored either way
`

// ArgvRestoreVM defines again the copy of name's definition that the define stamped stamp kept
// (restoreScript), with why for vm-zvol.log; a control character in why, which would split its line
// there, becomes a space.
func ArgvRestoreVM(name, stamp, why string) []string {
	why = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, why)
	return []string{"sh", "-c", restoreScript, "towerui-restore", name, stamp, why}
}

// RestoreVM runs ArgvRestoreVM under Tower's lock.
func RestoreVM(ctx context.Context, r runner.Runner, name, stamp, why string) error {
	_, err := Mutate(ctx, r, ArgvRestoreVM(name, stamp, why))
	return err
}

// DefineVM redefines a VM from xml under Tower's lock and returns the backup's path on Tower.
func DefineVM(ctx context.Context, r runner.Runner, name, stamp, xml string) (backup string, err error) {
	res, err := mutate(ctx, r, ArgvDefineVM(name, stamp), []byte(xml))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(res.Stdout)), nil
}

// Delete: the promotes and prunes run one by one under the lock from DeleteVM, then deleteScript.

// deleteChecks is the part of a script (after scriptPrelude, with VM, DS, DIR and TPM set) that
// refuses a delete before it changes anything. It refuses unless the domain is shut off: the policy
// checked that on a fresh read, but towerui's in-process lock does not keep out a VM started by
// hand or by another towerui instance meanwhile, and undefining a running domain only makes it
// transient. It refuses what virsh would not undefine: a domain with a managed save image or a
// snapshot of libvirt's. It refuses while anything that is not the VM's is mounted in its directory
// or its TPM state's, whose files the removal would take, or in a dataset of its own mounted
// elsewhere, which zfs would then not destroy, and when the TPM state's is a link, since virsh
// undefine --tpm empties what it points to. It refuses too while the nightly backup runs, and keeps
// it from starting until the script ends: zfs destroys no snapshot being sent, so the domain would
// go and its disk stay, and promotes no clone of a dataset with one. Last, it refuses while a
// process has a file, its working directory or a disk of the VM's datasets open: zfs would find
// them busy once the domain is gone.
const deleteChecks = `state=$(virsh domstate "$VM")
[ "$state" = "shut off" ] || refuse "$VM is not shut off${state:+ ($state)}; shut it off and delete it again"
virsh dominfo "$VM" 2>/dev/null | grep -q '^Managed save: *yes' && refuse "$VM has a managed save image, with which virsh does not undefine it; start and shut down $VM, or remove the image (virsh managedsave-remove), first"
[ -z "$(virsh snapshot-list --name "$VM" 2>/dev/null)" ] || refuse "$VM has libvirt snapshots, with which virsh does not undefine it; delete them (virsh snapshot-delete) first"
only_mounts_of "$DS" "$R$DIR" && only_own_mounts || refuse "$mnt"
[ -z "$TPM" ] || [ ! -L "$R$TPM" ] || refuse "$TPM is a link, and virsh undefine would empty the directory it points to; replace it with that directory, or remove it, first"
[ -z "$TPM" ] || only_mounts_of "" "$R$TPM" || refuse "$mnt"
` + notDuringBackup + `not_in_use "$DS"
`

// ArgvPromote promotes clone, made from a snapshot of the VM name that is being deleted (uuid as in
// ArgvDeleteTail). It makes the tail's checks first: the prune after a promote destroys the VM's
// older snapshots, and a VM that the tail alone refused to delete would have lost them.
func ArgvPromote(clone, name, uuid string) []string {
	return []string{"sh", "-c", scriptPrelude + `CLONE=$1 VM=$2 DS=$3 DIR=$4 TPM=$5
` + deleteChecks + `exec zfs promote "$CLONE"
`, "towerui-promote", clone, name, VMDataset(name), VMDir(name), TPMStateDir(uuid)}
}

// destroyScript deletes the dataset $1 with its snapshots. zfs destroy -r destroys those before it
// finds the dataset busy (a file open in it, something mounted in it), so a mounted one is unmounted
// first: a busy one stops there and keeps all it had. One that zfs does not destroy even so is
// mounted back, as mergeScript does. zfs unmount takes no legacy mount: umount does it, and mount
// puts it back with the options it had. A volume has nothing to unmount, so one that a process has
// open is refused. No signal stops it, or it could leave the dataset unmounted and say nothing.
// Exit 2 = refused, 1 = failed.
const destroyScript = scriptPrelude + `DS=$1 at= kept="nothing deleted"
trap '' HUP INT TERM PIPE
failed() { echo "FAILED: $*; $kept" >&2; exit 1; }
snaps() { zfs list -H -o name -t snapshot -d 1 "$DS"; }
read_mount "$DS"
[ "$mounted" != yes ] || mounted_once "$DS"
had=$(snaps) || refuse "could not list the snapshots of $DS"
case $mounted:$mp in
-:*) open_volume "$DS" ;;
yes:legacy | yes:none)
	while read -r _src _at _ _opts _; do
		[ "$_src" != "$_ds" ] || at=$(printf '%s' "$_at" | sed 's/\\040/ /g') opts=$_opts # $_ds is mounted_once's
	done < "$R/proc/mounts"
	e=$(umount "$at" 2>&1) || failed "umount $at: $e" ;;
yes:*) e=$(zfs unmount "$DS" 2>&1) || failed "zfs unmount $DS: $e" ;;
esac
e=$(zfs destroy -r "$DS" 2>&1) && exit 0
[ "$(snaps)" = "$had" ] || kept="snapshots of it are destroyed; the dataset and its files stay"
if [ -n "$at" ]; then
	mount -t zfs -o "$opts" "$DS" "$at" 2>/dev/null || kept="$kept; mount -t zfs $DS $at failed"
elif [ "$mounted" = yes ]; then
	zfs mount "$DS" 2>/dev/null || zfs mount -o ro "$DS" 2>/dev/null || kept="$kept; zfs mount $DS failed"
fi
failed "zfs destroy -r $DS: $e"
`

// ArgvDestroyRecursive deletes a dataset with its snapshots.
func ArgvDestroyRecursive(ds string) []string {
	return []string{"sh", "-c", destroyScript, "towerui-destroy", ds}
}

func ArgvListSnapTxg(ds string) []string {
	return []string{"zfs", "list", "-Hp", "-t", "snapshot", "-d", "1", "-o", "name,createtxg", ds}
}

// deleteScript is a delete's tail, once DeleteVM has promoted the clones and pruned what the
// promotes moved: $1 name, $2 its dataset, $3 its directory, $4 its NVRAM file or "-" to keep it
// (another domain names it), $5 its TPM state directory or "", all from names.go. It makes
// deleteChecks' checks again. Then it undefines the domain with its NVRAM and TPM state, removes
// what libvirt left of either (libvirt removes the state of a vTPM the definition still has, not of
// one taken out of it), destroys the dataset, if it has one, retried while the zvol is busy, and
// removes the directory if the destroy left it; it removes neither directory across a mount made
// since the checks, nor the files of a folder that the dataset was mounted over and hid, nor any
// but towerui's own XML files from one where it was not mounted. Each step is printed on stdout as
// it starts. There is no undo: a failure stops it, with "FAILED at <step>: <why>" on stderr and
// "<name> DELETE FAILED at <step>" in vm-zvol.log. A dropped link does not stop it: a mutation runs
// on after its session closes, and SIGHUP and SIGPIPE are ignored, so a step printed to a closed
// session is lost rather than fatal. Exit 2 = refused, 1 = failed.
const deleteScript = scriptPrelude + `VM=$1 DS=$2 DIR=$3 NV=$4 TPM=$5
trap '' HUP PIPE
[ -n "$VM" ] && [ -n "$DS" ] && [ -n "$DIR" ] && [ -n "$NV" ] || refuse "the name, dataset, directory and NVRAM file must all be given"
` + deleteChecks + `step=
at() { step=$1; printf '%s\n' "$1"; }
failed() { # WHY
	logl "$VM DELETE FAILED at $step"
	printf 'FAILED at %s: %s\n' "$step" "$1" >&2
	exit 1
}
at "virsh undefine $VM"
e=$(virsh undefine --nvram --tpm "$VM" 2>&1 >/dev/null) || failed "$e"
if [ "$NV" != - ] && [ -e "$R$NV" ]; then
	at "rm -f $NV"
	e=$(rm -f "$R$NV" 2>&1) || failed "$e"
fi
if [ -n "$TPM" ] && [ -e "$R$TPM" ]; then
	at "rm -rf $TPM"
	rm_tree "$R$TPM" || failed "$e"
fi
at "zfs destroy -r $DS"
was=$(stat -c %d:%i "$R$DIR" 2>/dev/null) own=1
no_ds "$DS" && own= # its directory is all it has, and goes whole
destroy_ds "$DS" || { e=$(zfs destroy -r "$DS" 2>&1 >/dev/null) || failed "$e"; }
if [ -e "$R$DIR" ] && [ "$(stat -c %d:%i "$R$DIR")" != "$was" ]; then # the folder the dataset was mounted over
	rmdir "$R$DIR" 2>/dev/null || {
		at "rmdir $DIR"
		failed "the VM and its dataset are gone, but the folder that was mounted over holds files, hidden until now, which are not the VM's: look before you remove them"
	}
elif [ -n "$own" ] && [ -d "$R$DIR" ] && [ ! -L "$R$DIR" ]; then # the dataset was not mounted here: a plain folder of the pool's
	at "rmdir $DIR"
	only_mounts_of "" "$R$DIR" || failed "$mnt"
	e=$(rm -f "$R$DIR/create.xml" "$R$DIR"/towerui-[0-9]*.xml 2>&1) || failed "$e" # what towerui puts there
	rmdir "$R$DIR" 2>/dev/null ||
		failed "the VM and its dataset are gone, but the folder holds files that are not the VM's, whose dataset was not mounted there: look before you remove them"
elif [ -e "$R$DIR" ]; then
	at "rm -rf $DIR"
	rm_tree "$R$DIR" || failed "$e"
fi
logl "$VM DELETED" || : # the VM is gone either way: a log line that could not be written changes nothing
`

// ArgvDeleteTail runs deleteScript for the VM name, with its layout from names.go: uuid names its
// TPM state, and one that is not in libvirt's form names none (libvirt's own --tpm still applies);
// keepNVRAM leaves the NVRAM path alone whatever libvirt left there.
func ArgvDeleteTail(name, uuid string, keepNVRAM bool) []string {
	nv := NVRAMPath(name)
	if keepNVRAM {
		nv = "-"
	}
	return []string{"sh", "-c", deleteScript, "towerui-delete", name, VMDataset(name), VMDir(name), nv, TPMStateDir(uuid)}
}

// DeleteRefused reports whether err is a script of the delete refusing on Tower, saying what to do
// before another delete (deleteChecks): it touched nothing of the VM, and that other delete picks up
// from there, since a clone it promoted is no longer the VM's.
func DeleteRefused(err error) bool {
	var ce *CmdError
	return errors.As(err, &ce) && ce.Exit == 2 && len(ce.Argv) > 3 && (ce.Argv[3] == "towerui-delete" || ce.Argv[3] == "towerui-promote")
}

// didNotRun is true for a command of the delete that did nothing on Tower: it refused, another
// action had Tower's lock, or it never got there.
func didNotRun(err error) bool {
	return DeleteRefused(err) || errors.Is(err, ErrBusy) || runner.NotRun(err)
}

// nvramNamedElsewhere reports whether a VM other than name has name's NVRAM path as its <nvram>, or
// might have: while any other VM could not be read, the path is taken as named. name's own read
// does not count: a definition towerui cannot parse is what a create's undo deletes.
func nvramNamedElsewhere(st *State, name string) bool {
	if !st.HasRead("vms") {
		return true
	}
	for k := range st.Errors {
		if k == "vms" || IsVMKey(k) && k != VMKey(name) {
			return true
		}
	}
	nv := NVRAMPath(name)
	for _, vm := range st.VMs {
		if vm.Name != name && vm.NVRAM == nv {
			return true
		}
	}
	return false
}

type SnapTxg struct {
	Name string // the snapshot's name after the @
	Txg  uint64
}

// ParseSnapTxg parses ArgvListSnapTxg's output: "<ds>@<snap>\t<createtxg>" per line.
func ParseSnapTxg(b []byte) ([]SnapTxg, error) {
	var out []SnapTxg
	for _, l := range lines(b) {
		name, txg, ok := strings.Cut(l, "\t")
		if !ok {
			return nil, fmt.Errorf("zfs list createtxg: %q", l)
		}
		_, snap, ok := strings.Cut(name, "@")
		if !ok {
			return nil, fmt.Errorf("zfs list createtxg: not a snapshot: %q", name)
		}
		n, err := strconv.ParseUint(strings.TrimSpace(txg), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("zfs list createtxg %s: %w", name, err)
		}
		out = append(out, SnapTxg{Name: snap, Txg: n})
	}
	return out, nil
}

// listSnapTxg reads the snapshots of ds with their createtxg (ParseSnapTxg).
func listSnapTxg(ctx context.Context, r runner.Runner, ds string) ([]SnapTxg, error) {
	out, err := read(ctx, r, ArgvListSnapTxg(ds)...)
	if err != nil {
		return nil, err
	}
	return ParseSnapTxg(out)
}

// DeleteVM removes a shut-off VM: every clone of one of its snapshots is promoted first (after
// deleteChecks, so that a delete that is refused leaves the VM its snapshots) and the snapshots that
// the promote moved onto the clone (older than the clone's origin: the deleted VM's own history,
// protected ones included) are destroyed there, each command under Tower's lock on its own; then
// deleteScript, under the lock once, makes the checks again and removes the domain with its NVRAM and
// TPM state, its datasets and its directory; its NVRAM path is kept when another VM names it, which
// the delete's policy checks only for the VM's own <nvram>, so a VM with none would otherwise take
// another's UEFI variables with it. steps names what ran, in words, for the failure message, the
// script's steps as it printed them, so the failed one is last; none when nothing ran (a script
// refused, another action held Tower's lock, or Tower could not be reached, before anything was
// done). A failure stops the sequence.
func DeleteVM(ctx context.Context, r runner.Runner, st *State, name string) (steps []string, err error) {
	ds := VMDataset(name)
	uuid := ""
	if vm := st.VM(name); vm != nil {
		uuid = vm.UUID
	}
	step := func(format string, a ...any) { steps = append(steps, fmt.Sprintf(format, a...)) }
	for _, d := range st.Datasets {
		if !Within(d.Name, ds) {
			continue
		}
		for _, s := range d.Snapshots {
			clones, _, err := SnapInfo(ctx, r, d.Name, s.Name)
			if err != nil {
				step("read the clones of %s@%s", d.Name, s.Name)
				return steps, err
			}
			for _, clone := range strings.Split(clones, ",") {
				if clone = strings.TrimSpace(clone); clone == "" {
					continue
				}
				step("zfs promote %s", clone)
				if _, err := Mutate(ctx, r, ArgvPromote(clone, name, uuid)); err != nil {
					if didNotRun(err) {
						steps = steps[:len(steps)-1]
					}
					return steps, err
				}
				moved, err := listSnapTxg(ctx, r, clone)
				if err != nil {
					step("list the snapshots of %s", clone)
					return steps, err
				}
				// The promote moved clone@s.Name onto the clone: its createtxg is the origin's.
				i := slices.IndexFunc(moved, func(m SnapTxg) bool { return m.Name == s.Name })
				if i < 0 {
					step("find %s@%s after the promote", clone, s.Name)
					return steps, fmt.Errorf("%s@%s is not on %s after the promote", clone, s.Name, clone)
				}
				origin := moved[i].Txg
				for _, m := range moved {
					if m.Txg >= origin {
						continue
					}
					step("zfs destroy %s@%s", clone, m.Name)
					if _, err := Mutate(ctx, r, ArgvDestroySnapshot(clone, m.Name)); err != nil {
						if didNotRun(err) {
							steps = steps[:len(steps)-1]
						}
						return steps, err
					}
				}
			}
		}
	}
	keepNVRAM := nvramNamedElsewhere(st, name)
	res, err := Mutate(ctx, r, ArgvDeleteTail(name, uuid, keepNVRAM))
	steps = append(steps, lines(res.Stdout)...)
	var unseen *runner.Unseen
	if errors.As(err, &unseen) { // the script may have run, in part or whole
		could := []string{"virsh undefine " + name}
		if !keepNVRAM {
			could = append(could, "rm -f "+NVRAMPath(name))
		}
		if tpm := TPMStateDir(uuid); tpm != "" {
			could = append(could, "rm -rf "+tpm)
		}
		could = append(could, "zfs destroy -r "+ds)
		step("%s and rm -rf %s, some or none of them (Tower did not answer)", strings.Join(could, ", "), VMDir(name))
	}
	return steps, err
}
