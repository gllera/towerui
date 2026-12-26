package tower

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gllera/towerui/internal/runner"
)

// LockPath serialises every towerui mutation on Tower; BusyExit is flock's exit when it is held.
const (
	LockPath = "/run/towerui.lock"
	BusyExit = 75
)

var ErrBusy = errors.New("another action is running on Tower; try again when it finishes")

// ErrRestarting and ErrPoweringOff are ErrBusy while Tower goes down: after a restart or a power
// off the power script leaves a holder of the lock and its marker, which a refused lock prints.
var (
	ErrRestarting  error = goingDown("Tower is restarting; try again when it is back")
	ErrPoweringOff error = goingDown("Tower is powering off; it stays off until its power button is pressed")
)

// goingDown is a busy refusal worded for a Tower on its way down; errors.Is takes it for ErrBusy.
type goingDown string

func (e goingDown) Error() string      { return string(e) }
func (goingDown) Is(target error) bool { return target == ErrBusy }

// busy words a refused lock by the marker it printed, the command the power script ran.
func busy(stderr []byte) error {
	switch strings.TrimSpace(string(stderr)) {
	case "reboot":
		return ErrRestarting
	case "poweroff":
		return ErrPoweringOff
	}
	return ErrBusy
}

// lockTake takes Tower's BusyBox flock in its FD form (BusyBox has no -E) and exits 75 when it is
// held, after printing the power script's marker, @DIR@/going-down, if there is one.
const lockTake = `exec 9>>@LOCK@ && flock -n 9 || { cat @DIR@/going-down >&2 2>/dev/null; exit @BUSY@; }`

// lockTmpl takes the lock, then execs the operation, which arrives only as positional parameters.
const lockTmpl = lockTake + `; exec "$@"`

// lockScriptFor is the lock wrapper for lock, with dir the job directory that holds the marker.
func lockScriptFor(lock, dir string) string { return replacer(dir, lock).Replace(lockTmpl) }

var lockScript = lockScriptFor(LockPath, JobDir)

// Locked wraps argv so it runs under Tower's towerui lock.
func Locked(argv []string) []string { return lockedAt(lockScript, argv) }

func lockedAt(script string, argv []string) []string {
	return append([]string{"sh", "-c", script, "towerui-lock"}, argv...)
}

// runResult maps a finished run to an error: transport error, exit 75 -> ErrBusy (worded by busy),
// non-zero -> CmdError.
func runResult(res runner.Result, err error, argv []string) error {
	switch {
	case err != nil:
		return err
	case res.Exit == BusyExit:
		return busy(res.Stderr)
	case res.Exit != 0:
		return cmdError(argv, res)
	}
	return nil
}

// Mutate runs argv under Tower's towerui lock.
func Mutate(ctx context.Context, r runner.Runner, argv []string) (runner.Result, error) {
	return mutate(ctx, r, argv, nil)
}

// mutate is Mutate with stdin for argv.
func mutate(ctx context.Context, r runner.Runner, argv []string, stdin []byte) (runner.Result, error) {
	res, err := r.Run(ctx, Locked(argv), stdin)
	return res, runResult(res, err, argv)
}

func ArgvLoadKey(ds string) []string   { return []string{"zfs", "load-key", ds} }
func ArgvUnloadKey(ds string) []string { return []string{"zfs", "unload-key", ds} }

// lockFSScript locks $1, a filesystem that is an encryption root, mounted or not, in two steps,
// from one list of the datasets at or below it (name, encryptionroot, keystatus, mounted, mountpoint).
//  1. Every filesystem mounted at or below $1 is unmounted: $1 when it is mounted, else each
//     top-most filesystem mounted below it (one with no mounted filesystem between it and $1),
//     each with zfs unmount -u, which unmounts the filesystems below it too and unloads the keys of
//     the encryption roots it unmounts. Never -f: while something on Tower holds a file open there
//     (or a shell sits in it) zfs refuses, and the script stops there, before any other key is
//     unloaded. zfs refuses the key too, as busy, when it comes to unload it before it has unmounted
//     every filesystem below that uses it: it goes by mountpoint, and one below may have its own
//     anywhere. The two are then done apart, zfs unmount and zfs unload-key.
//  2. The key of every encryption root at or below $1 that was loaded and still is ($1's, one that
//     was not mounted: canmount=off or noauto, a mountpoint of none or legacy; a volume) is
//     unloaded, each tried even when zfs refused one before it.
//
// When $1 is not locked in the end (an unmount refused, or its key: a volume below is open, a clone
// elsewhere is mounted), what was mounted is mounted back. A filesystem below with a key of its own
// that is unloaded by then, as zfs does before it refuses the one above, stays locked and is named.
//
// Whatever it reports is a line on stderr, a message on one line, and exit 3: "UNLISTED<TAB><zfs's
// message>" when the list fails (nothing done); "UNMOUNT<TAB><dataset><TAB><zfs's message>" for
// the unmount zfs refused, or the key with it; "KEPT<TAB><dataset><TAB><zfs's message>" for each
// unload-key zfs refused; and "UNMOUNTED<TAB><dataset>" for each one not mounted back.
const lockFSScript = `tab=$(printf '\t')
nl='
'
top=$1
oneline() { printf '%s' "$1" | tr '\t\n' '  '; }
above() { # LIST DS: a dataset of LIST (names, each between newlines) is above DS
	p=$2
	while :; do
		case $p in */*) p=${p%/*} ;; *) return 1 ;; esac
		case $1 in *"$nl$p$nl"*) return 0 ;; esac
	done
}
back() { # mounts back what was mounted, a mountpoint before those inside it, and names what is not
	um=$nl
	while IFS=$tab read -r d _ _ was _; do
		[ "$was" = yes ] && [ "$(zfs get -H -o value mounted "$d" 2>/dev/null </dev/null)" != yes ] || continue
		# not below one that stays locked: its folder would be made where that one mounts later
		if above "$um" "$d" || ! zfs mount "$d" >/dev/null 2>&1 </dev/null; then
			um=$um$d$nl
			printf 'UNMOUNTED\t%s\n' "$d" >&2
		fi
	done <<BACK
$(printf '%s\n' "$l" | sort -t "$tab" -k5)
BACK
}
if ! l=$(zfs list -H -r -t filesystem,volume -o name,encryptionroot,keystatus,mounted,mountpoint "$top" 2>&1 </dev/null); then
	printf 'UNLISTED\t%s\n' "$(oneline "$l")" >&2
	exit 3
fi
m=$nl # the filesystems mounted at or below $top, each between newlines
while IFS=$tab read -r n root key mnt mp; do
	[ "$mnt" != yes ] || m=$m$n$nl
done <<EOF
$l
EOF
while IFS=$tab read -r n root key mnt mp; do
	[ "$mnt" = yes ] && ! above "$m" "$n" || continue
	e=$(zfs unmount -u "$n" 2>&1 >/dev/null </dev/null) && continue
	case $e in *"Key unload error"*)
		if e=$(zfs unmount "$n" 2>&1 >/dev/null </dev/null); then
			[ "$root" = "$n" ] || continue
			e=$(zfs unload-key "$n" 2>&1 >/dev/null </dev/null) && continue
		fi ;;
	esac
	back
	printf 'UNMOUNT\t%s\t%s\n' "$n" "$(oneline "$e")" >&2
	exit 3
done <<EOF
$l
EOF
rc=0 kept=
while IFS=$tab read -r n root key mnt mp; do
	[ "$root" = "$n" ] && [ "$key" = available ] || continue
	[ "$(zfs get -H -o value keystatus "$n" 2>/dev/null </dev/null)" != unavailable ] || continue
	if ! e=$(zfs unload-key "$n" 2>&1 >/dev/null </dev/null); then
		printf 'KEPT\t%s\t%s\n' "$n" "$(oneline "$e")" >&2
		rc=3
		[ "$n" != "$top" ] || kept=1
	fi
done <<EOF
$l
EOF
[ -z "$kept" ] || back
exit $rc
`

// lockFSReport is lockFSScript's exit when it reports on stderr.
const lockFSReport = 3

// ArgvUnmountUnload locks the filesystem ds, an encryption root, mounted or not: every filesystem
// mounted at or below it is unmounted, then its key and the key of every encryption root below it
// still loaded are unloaded (lockFSScript).
func ArgvUnmountUnload(ds string) []string {
	return []string{"sh", "-c", lockFSScript, "towerui-lockfs", ds}
}

// loadMountScript loads $1's key, the passphrase read from stdin as zfs load-key reads it, then
// mounts $1 and every filesystem below it that mounts on its own (zfs mount -R leaves out quietly
// one with canmount=off or noauto, a mountpoint of none or legacy, or a key of its own not
// loaded). It is not zfs mount -l -R, which loads a key only as it mounts: a root it does not mount
// would keep its key unloaded while zfs exits 0, and a dataset below with a key of its own would
// read the spent stdin for it and fail the unlock of a root that is unlocked and mounted. The mount
// gets no stdin: the passphrase reaches load-key alone.
//
// zfs mount -R goes on past a filesystem it cannot mount and fails at the end, with the key loaded
// and the others mounted. That is reported on stderr, with exit 3: "UNMOUNTED<TAB><dataset>" for
// each filesystem that should be mounted and is not (zfs's message names a path, not a dataset),
// then "MOUNT<TAB><zfs's message, on one line>".
const loadMountScript = `zfs load-key "$1" || exit
e=$(zfs mount -R "$1" </dev/null 2>&1 >/dev/null) && exit
tab=$(printf '\t')
zfs list -H -r -t filesystem -o name,canmount,mountpoint,keystatus,mounted "$1" 2>/dev/null </dev/null |
	while IFS=$tab read -r n can mp key mnt; do
		case $can,$mnt,$key,$mp in
		on,no,unavailable,*) ;;
		on,no,*,/*) printf 'UNMOUNTED\t%s\n' "$n" ;;
		esac
	done >&2
printf 'MOUNT\t%s\n' "$(printf '%s' "$e" | tr '\t\n' '  ')" >&2
exit 3
`

// loadMountReport is loadMountScript's exit when the key is loaded and a filesystem did not mount.
const loadMountReport = 3

// ArgvLoadMount unlocks the filesystem ds: its key loaded from stdin, then mounted with the
// filesystems below it (loadMountScript).
func ArgvLoadMount(ds string) []string {
	return []string{"sh", "-c", loadMountScript, "towerui-unlock", ds}
}

// ArgvLock locks the encryption root d: a volume (a VM's disk) has its key unloaded; a filesystem,
// mounted or not, has every filesystem mounted at or below it unmounted, since zfs unload-key
// refuses a key a mounted one uses, and then its key and those of the encryption roots below it
// unloaded (ArgvUnmountUnload).
func ArgvLock(d Dataset) []string {
	if d.Volume {
		return ArgvUnloadKey(d.Name)
	}
	return ArgvUnmountUnload(d.Name)
}

// ArgvUnlock unlocks the encryption root d, the passphrase read from stdin: a volume has its key
// loaded; a filesystem is mounted too, with the filesystems below it.
func ArgvUnlock(d Dataset) []string {
	if d.Volume {
		return ArgvLoadKey(d.Name)
	}
	return ArgvLoadMount(d.Name)
}

// datasetBusy is a lock zfs refused because something on Tower holds the dataset open (EBUSY): a
// file open, or a shell sitting, in the filesystem or one below it, or the zvol open. It keeps
// zfs's own line, which names what is busy, and unwraps to the command's *CmdError.
type datasetBusy struct {
	ds  string
	err *CmdError
}

func (e *datasetBusy) Error() string { return busyWords(e.ds, e.err.Stderr) }

func (e *datasetBusy) Unwrap() error { return e.err }

// busyWords is zfs's refusal line for ds, which something on Tower holds open, in words.
func busyWords(ds, line string) string {
	return fmt.Sprintf("%s is busy: something on Tower holds it open; close it and try again (%s)", ds, line)
}

// lockFailure is lockFSScript's report of a lock it did not complete: the list failed (unlisted,
// zfs's message, nothing done); zfs refused to unmount a filesystem, or its key with it (unmount); or
// it refused the unload-key of each one kept. Those in unmounted were not mounted back. It unwraps to the script's *CmdError.
type lockFailure struct {
	root      string
	unlisted  string
	unmounted []string
	unmount   *keptKey
	kept      []keptKey
	err       *CmdError
}

type keptKey struct{ ds, why string }

func (e *lockFailure) Error() string {
	switch {
	case e.unlisted != "":
		return fmt.Sprintf("%s is not locked: the datasets at or below it could not be listed (%s)", e.root, e.unlisted)
	case e.unmount != nil:
		msg := "zfs refused to unmount " + e.unmount.ds + " (" + e.unmount.why + ")"
		if strings.Contains(e.unmount.why, "is busy") {
			msg = busyWords(e.unmount.ds, e.unmount.why)
		}
		return msg + e.left()
	}
	var own string
	var below []string
	for _, k := range e.kept {
		busy := strings.Contains(k.why, "is busy")
		switch {
		case k.ds == e.root && busy:
			own = busyWords(k.ds, k.why)
		case k.ds == e.root:
			own = fmt.Sprintf("%s is not locked: zfs refused to unload its key (%s)", k.ds, k.why)
		case busy:
			below = append(below, fmt.Sprintf("the key of %s is still loaded: %s", k.ds, busyWords(k.ds, k.why)))
		default:
			below = append(below, fmt.Sprintf("the key of %s is still loaded: zfs refused to unload it (%s)", k.ds, k.why))
		}
	}
	switch {
	case own == "":
		return fmt.Sprintf("%s is locked, but below it %s", e.root, strings.Join(below, "; "))
	case len(below) == 0:
		return own + e.left()
	}
	return own + "; below it " + strings.Join(below, "; ") + e.left()
}

// left names the filesystems not mounted back, "" for none.
func (e *lockFailure) left() string {
	switch n := len(e.unmounted); n {
	case 0:
		return ""
	case 1:
		return "; " + e.unmounted[0] + ", unmounted before it, stays unmounted"
	default:
		return "; " + strings.Join(e.unmounted[:n-1], ", ") + " and " + e.unmounted[n-1] + ", unmounted before it, stay unmounted"
	}
}

func (e *lockFailure) Unwrap() error { return e.err }

// parseLockFailure reads lockFSScript's report from a run of it that exited lockFSReport; nil when
// it printed none, so that the exit is any other failure.
func parseLockFailure(root string, ce *CmdError) *lockFailure {
	e := &lockFailure{root: root, err: ce}
	for l := range strings.SplitSeq(ce.Stderr, "\n") {
		f := strings.Split(l, "\t")
		switch {
		case len(f) == 2 && f[0] == "UNLISTED":
			e.unlisted = f[1]
		case len(f) == 2 && f[0] == "UNMOUNTED":
			e.unmounted = append(e.unmounted, f[1])
		case len(f) == 3 && f[0] == "UNMOUNT":
			e.unmount = &keptKey{ds: f[1], why: f[2]}
		case len(f) == 3 && f[0] == "KEPT":
			e.kept = append(e.kept, keptKey{ds: f[1], why: f[2]})
		}
	}
	if e.unlisted == "" && e.unmount == nil && len(e.kept) == 0 {
		return nil
	}
	return e
}

// Lock locks the encryption root d under Tower's lock (ArgvLock). A refusal from zfs because
// something holds d, or a filesystem below it, open is worded as such, naming that dataset, and so
// is a key left loaded, naming each dataset and why; each is a failure like any other, not ErrBusy.
func Lock(ctx context.Context, r runner.Runner, d Dataset) error {
	_, err := Mutate(ctx, r, ArgvLock(d))
	var ce *CmdError
	if !errors.As(err, &ce) {
		return err
	}
	if ce.Exit == lockFSReport && !d.Volume { // a filesystem's lock runs lockFSScript, which reports
		if lf := parseLockFailure(d.Name, ce); lf != nil {
			return lf
		}
	}
	if strings.Contains(ce.Stderr, "is busy") {
		return &datasetBusy{ds: d.Name, err: ce}
	}
	return err
}

// Unlock unlocks the encryption root d under Tower's lock (ArgvUnlock). The passphrase goes to zfs
// on stdin (keylocation=prompt reads one line there when stdin is not a terminal); it is never part
// of argv, so neither the audit line nor Tower's process list ever sees it. One that zfs refuses is a
// *WrongPassphrase; a key loaded for a filesystem that did not mount whole, a *NotMounted.
func Unlock(ctx context.Context, r runner.Runner, d Dataset, passphrase string) error {
	_, err := mutate(ctx, r, ArgvUnlock(d), []byte(passphrase+"\n"))
	var ce *CmdError
	if errors.As(err, &ce) && strings.Contains(ce.Stderr, "Incorrect key provided") {
		return &WrongPassphrase{DS: d.Name, Err: err}
	}
	if ce != nil && ce.Exit == loadMountReport && !d.Volume { // a filesystem's unlock runs loadMountScript
		if nm := parseNotMounted(d.Name, ce); nm != nil {
			return nm
		}
	}
	return err
}

// NotMounted is an unlock that loaded DS's key and could not mount every filesystem at or below it:
// Datasets are the ones that did not mount, none when they could not be listed, and Why is zfs's
// message. It unwraps to the script's *CmdError.
type NotMounted struct {
	DS       string
	Datasets []string
	Why      string
	err      *CmdError
}

func (e *NotMounted) Error() string {
	if len(e.Datasets) == 0 {
		return fmt.Sprintf("%s is unlocked, but not everything on it is mounted (%s)", e.DS, e.Why)
	}
	return fmt.Sprintf("%s is unlocked, but %s did not mount (%s)", e.DS, strings.Join(e.Datasets, " and "), e.Why)
}

func (e *NotMounted) Unwrap() error { return e.err }

// parseNotMounted reads loadMountScript's report from a run of it that exited loadMountReport; nil
// when it printed none, so that the exit is any other failure.
func parseNotMounted(ds string, ce *CmdError) *NotMounted {
	e := &NotMounted{DS: ds, err: ce}
	for l := range strings.SplitSeq(ce.Stderr, "\n") {
		switch what, rest, _ := strings.Cut(l, "\t"); what {
		case "UNMOUNTED":
			e.Datasets = append(e.Datasets, rest)
		case "MOUNT":
			e.Why = rest
		}
	}
	if e.Why == "" {
		return nil
	}
	return e
}

// DatasetProps are the properties a new dataset may set rather than inherit from its parent ("" is
// inherit): its compression and its record size (1M suits photos and video, 16K a database).
type DatasetProps struct {
	Compression string
	RecordSize  string
}

// The values New dataset offers; nothing else reaches zfs's argv.
var (
	DatasetCompressions = []string{"lz4", "zstd", "off"}
	DatasetRecordSizes  = []string{"16K", "64K", "128K", "1M"}
)

// Valid refuses a value New dataset does not offer.
func (p DatasetProps) Valid() error {
	if p.Compression != "" && !slices.Contains(DatasetCompressions, p.Compression) {
		return fmt.Errorf("compression %q is not one towerui offers (%s)", p.Compression, strings.Join(DatasetCompressions, ", "))
	}
	if p.RecordSize != "" && !slices.Contains(DatasetRecordSizes, p.RecordSize) {
		return fmt.Errorf("record size %q is not one towerui offers (%s)", p.RecordSize, strings.Join(DatasetRecordSizes, ", "))
	}
	return nil
}

// newDatasetScript is zfs create for the dataset its last parameter names, with the options before
// it. zfs mounts a new dataset over whatever its path holds, and says nothing: the files of a plain
// folder of the parent would be there no more until it is unmounted. So a path that is anything but
// free or an empty folder is refused first, here, where nothing of towerui's comes between the check
// and the create. The path is the parent's mountpoint, as zfs passes it on ("legacy" and "none"
// mount nothing). What a parent that is not mounted holds there cannot be seen, so it is refused too,
// but for one with canmount=off, which is never mounted. Only the create reads stdin, which has the passphrase. Exit 2 = refused.
const newDatasetScript = scriptPrelude + `for DS; do :; done
PDS=${DS%/*}
v=$(zfs get -H -o value mountpoint,mounted,canmount "$PDS" </dev/null) || refuse "could not read where $PDS mounts"
{ IFS= read -r mp; read -r mnt; read -r can; } <<EOF
$v
EOF
case $mp in
/*)
	at=${mp%/}/${DS##*/}
	[ "$mnt" = yes ] || [ "$can" = off ] ||
		refuse "$PDS is not mounted, and the new dataset could hide files it holds at $at: mount $PDS first"
	in=
	if [ -L "$R$at" ] || { [ -e "$R$at" ] && [ ! -d "$R$at" ]; }; then
		in=1
	elif [ -d "$R$at" ]; then
		in=$(ls -A "$R$at") || refuse "could not list $at"
	fi
	[ -z "$in" ] || refuse "$at exists and is not an empty folder: the new dataset would mount over it and hide what it holds; move that away or choose another name" ;;
esac
umask 022 # zfs makes the folder it mounts on
exec zfs create "$@"
`

// ArgvCreateDataset makes a filesystem with the properties p sets; encrypted, it is its own
// encryption root with a passphrase read from stdin (keylocation=prompt), exactly as load-key
// takes it.
func ArgvCreateDataset(ds string, encrypted bool, p DatasetProps) []string {
	argv := []string{"sh", "-c", newDatasetScript, "towerui-dataset"}
	if p.Compression != "" {
		argv = append(argv, "-o", "compression="+p.Compression)
	}
	if p.RecordSize != "" {
		argv = append(argv, "-o", "recordsize="+p.RecordSize)
	}
	if encrypted {
		argv = append(argv, "-o", "encryption=on", "-o", "keyformat=passphrase", "-o", "keylocation=prompt")
	}
	return append(argv, ds)
}

// CreateDataset creates ds under Tower's lock with the properties p sets, encrypted with
// passphrase when one is given. The passphrase travels on stdin only, never in argv, so no audit
// line or process list sees it.
func CreateDataset(ctx context.Context, r runner.Runner, ds, passphrase string, p DatasetProps) error {
	var stdin []byte
	if passphrase != "" {
		stdin = []byte(passphrase + "\n")
	}
	_, err := mutate(ctx, r, ArgvCreateDataset(ds, passphrase != "", p), stdin)
	return err
}

func ArgvStart(vm string) []string    { return []string{"virsh", "start", vm} }
func ArgvShutdown(vm string) []string { return []string{"virsh", "shutdown", vm, "--mode", "acpi"} }
func ArgvDestroy(vm string) []string  { return []string{"virsh", "destroy", vm} }

// ArgvAutostart marks vm to start with libvirt at boot (on) or not (off).
func ArgvAutostart(vm string, on bool) []string {
	if on {
		return []string{"virsh", "autostart", vm}
	}
	return []string{"virsh", "autostart", "--disable", vm}
}

func ArgvScrub(pool, action string) ([]string, error) {
	switch action {
	case "start":
		return []string{"zpool", "scrub", pool}, nil
	case "pause":
		return []string{"zpool", "scrub", "-p", pool}, nil
	case "cancel":
		return []string{"zpool", "scrub", "-s", pool}, nil
	}
	return nil, fmt.Errorf("unknown scrub action %q", action)
}

func ArgvSnapshot(ds, snap string, recursive bool) []string {
	if recursive {
		return []string{"zfs", "snapshot", "-r", ds + "@" + snap}
	}
	return []string{"zfs", "snapshot", ds + "@" + snap}
}

func ArgvDestroySnapshot(ds, snap string) []string {
	return []string{"zfs", "destroy", ds + "@" + snap}
}

// rollbackScript rolls $2 (DS@SNAP) back once $1, the VM whose disk it is, is shut off. The policy
// checked that on a fresh read, but towerui's in-process lock does not keep out a VM started by
// hand or by another towerui instance meanwhile, and zfs rolls back an open zvol under a running
// guest; so the check is made again here, as the job that holds Tower's lock. Exit 2 = refused.
const rollbackScript = scriptPrelude + `VM=$1 SNAP=$2
[ "$(virsh domstate "$VM")" = "shut off" ] || refuse "$VM is not shut off"
exec zfs rollback -r "$SNAP"
`

// ArgvRollback rolls ds back to snap (zfs rollback -r) if vm, whose disk ds is, is shut off.
func ArgvRollback(vm, ds, snap string) []string {
	return []string{"sh", "-c", rollbackScript, "towerui-rollback", vm, ds + "@" + snap}
}
func ArgvInstall(id string) []string { return []string{"tower-update", id} }
func ArgvSnapInfo(ds, snap string) []string {
	return []string{"zfs", "get", "-Hp", "-o", "value", "clones,userrefs", ds + "@" + snap}
}

// ParseSnapInfo parses ArgvSnapInfo's output: the clones line ("-" when none) and the hold count.
func ParseSnapInfo(b []byte) (clones string, userrefs int, err error) {
	l := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(l) != 2 {
		return "", 0, fmt.Errorf("zfs get clones,userrefs: %d lines", len(l))
	}
	if userrefs, err = strconv.Atoi(strings.TrimSpace(l[1])); err != nil {
		return "", 0, fmt.Errorf("zfs get userrefs: %w", err)
	}
	if clones = strings.TrimSpace(l[0]); clones == "-" {
		clones = ""
	}
	return clones, userrefs, nil
}

func SnapInfo(ctx context.Context, r runner.Runner, ds, snap string) (string, int, error) {
	out, err := read(ctx, r, ArgvSnapInfo(ds, snap)...)
	if err != nil {
		return "", 0, err
	}
	return ParseSnapInfo(out)
}

// uiSnapPrefix starts the name of every snapshot towerui takes (UISnapshotName).
const uiSnapPrefix = "ui-"

// IsUISnapshot is true for a snapshot name of towerui's own (UISnapshotName): ui-*.
func IsUISnapshot(name string) bool { return strings.HasPrefix(name, uiSnapPrefix) }

// UISnapshotName is "ui-YYYYMMDD-HHMM" in UTC, with "-2", "-3"… when that name is taken.
func UISnapshotName(now time.Time, existing []Snapshot) string {
	base := uiSnapPrefix + now.UTC().Format("20060102-1504")
	taken := map[string]bool{}
	for _, s := range existing {
		taken[s.Name] = true
	}
	name := base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

// auditLine is the one shape of an audit line, in towerui's log and in Tower's syslog alike:
// "<user> <action> <target> -> <result>". A field that holds a control character (a line break in a
// command's stderr, or one typed into a form) or a byte that is not UTF-8 (which may be a C1 control
// to whatever reads it) is written as strconv.Quote writes it, so the line stays one record and no
// field passes for another line; any other field is written as it is.
func auditLine(user, action, target, result string) string {
	return fmt.Sprintf("%s %s %s -> %s", auditField(user), auditField(action), auditField(target), auditField(result))
}

func auditField(s string) string {
	if utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0 {
		return s
	}
	return strconv.Quote(s)
}

// Audit records an action's outcome in towerui's log and in Tower's syslog (tag towerui), as
// auditLine writes it. It never fails the caller.
func Audit(ctx context.Context, r runner.Runner, user, action, target, result string) {
	line := auditLine(user, action, target, result)
	log.Print("audit: " + line)
	if res, err := r.Run(ctx, []string{"logger", "-t", "towerui", line}, nil); err != nil || res.Exit != 0 {
		log.Printf("audit: logger on Tower: %v exit %d", err, res.Exit)
	}
}
