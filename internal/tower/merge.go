package tower

// mergeScript deletes a dataset but keeps its files in the parent: $1 dataset, $2 its mountpoint,
// $3 the parent's mountpoint. It runs as the background job (the copy of a big tree takes a
// while even when every file is a block clone). The dataset is read-only from before the copy, so
// that what is destroyed is what was copied. The copy goes to a hidden sibling first and is
// checked entry for entry and byte for byte against the source; only then is the dataset
// unmounted, which must leave an empty folder (else files of the parent's lie under it), and
// destroyed, its snapshots first, and the copy renamed to the dataset's old path, which is a plain
// directory of the parent from then on. Any failure before the snapshots' destroy, or a signal before
// the unmount, removes the copy again and leaves the dataset as it was, mounted and writable; a
// failure between that and the dataset's destroy says which snapshots are gone (some or all) and that
// the dataset and its files stay; one after it says where the files are. Exit 2 = refused, 1 = failed.
const mergeScript = scriptPrelude + `DS=$1 SRC=$R$2 DST=$R$3
NAME=${DS##*/} PDS=${DS%/*}
final=$DST/$NAME
tmp=$DST/.towerui-merge-$NAME
kept="nothing deleted" frozen= unmounted=
num() { case "${1:-}" in ""|*[!0-9]*) return 1 ;; esac; }
measure() { # DIR -> "entries bytes" within this filesystem only
	_n=$(find "$1" -xdev -mindepth 1 | wc -l); _b=$(du -sxb "$1" | cut -f1)
	num "$_n" && num "$_b" || return 1
	echo "$_n $_b"
}
undo_copy() { # MSG: the copy goes again, and the dataset is mounted back or writable again
	trap '' HUP INT TERM
	rm -rf "$tmp"
	if [ -n "$unmounted" ] && zfs mount "$DS" 2>/dev/null; then
		frozen= # it mounts as its own readonly property says
	elif [ -n "$unmounted" ] && ! zfs mount -o ro "$DS"; then # one that another mount namespace holds, read-only, mounts only so
		set -- "$*; zfs mount $DS failed"
		frozen=
	fi
	[ -z "$frozen" ] || zfs mount -o remount,rw "$DS" || set -- "$*; $DS stays read-only: zfs mount -o remount,rw $DS failed"
	echo "FAILED: $*; $kept" >&2
	exit 1
}
[ "$(zfs get -H -o value mounted "$DS")" = yes ] || refuse "$DS is not mounted"
mounted_once "$DS"
[ "$(zfs get -H -o value mounted "$PDS")" = yes ] || refuse "$PDS is not mounted"
[ "$(zfs get -H -o value snapdir "$DS")" = hidden ] || refuse "$DS shows its snapshots under .zfs; set snapdir=hidden first"
[ -d "$SRC" ] || refuse "no directory $SRC"
[ -d "$DST" ] || refuse "no directory $DST"
[ -e "$tmp" ] && refuse "${tmp#$R} exists, left by a delete that was cut short: it may be the only copy of those files, so look before you remove it"
[ "$SRC" = "$final" ] || [ ! -e "$final" ] || refuse "$final exists already"
# The mount is made read-only, not the property, which a stopped script would leave set. The kernel
# refuses it while a file is open for writing, where zfs set readonly=on would cut the writer off.
# "on temporary" is a mount left so by a run that was killed, not the dataset's own setting.
trap 'undo_copy interrupted' HUP INT TERM
case $(zfs get -H -o value,source readonly "$DS" | tr '\t' ' ') in
"off "* | "on temporary")
	frozen=1
	zfs mount -o remount,ro "$DS" || refuse "$DS could not be made read-only for the copy: close what has a file in it open for writing, and try again" ;;
"on "*) ;;
*) refuse "could not read whether $DS is read-only" ;;
esac
before=$(measure "$SRC") || undo_copy "could not measure $SRC"
echo "copying ${before% *} entries, ${before#* } bytes, from $SRC into $DST (cloned rather than copied where the pool allows)"
cp -ax --reflink=auto "$SRC/." "$tmp" || undo_copy "copy into $tmp"
after=$(measure "$tmp") || undo_copy "could not measure the copy"
[ "$before" = "$after" ] || undo_copy "the copy differs (${after% *} entries, ${after#* } bytes)"
echo "verified: ${before% *} entries, ${before#* } bytes"
# From here on it takes seconds, and the copy may be all there is: a signal does not stop it half way.
trap '' HUP INT TERM
# Unmounted first, so a busy dataset (a file or a working directory open in it) stops the delete
# here, before anything is destroyed.
zfs unmount "$DS" || undo_copy "zfs unmount $DS; the copy was removed again"
unmounted=1
# What the parent has under the mountpoint shows now, and would stand in the way of the files.
if [ -e "$SRC" ]; then
	under=$(ls -A "$SRC") || undo_copy "could not list what is under $DS; the copy was removed again"
	[ -z "$under" ] || undo_copy "${SRC#$R} holds files of $PDS's own under $DS, hidden while it is mounted ($(printf '%s\n' "$under" |
		awk 'NR <= 5 { printf "%s%s", (NR > 1 ? ", " : ""), $0 } END { if (NR > 5) printf " and %d more", NR - 5 }')): unmount it in a shell and move them away first; the copy was removed again"
fi
# Snapshots first, then the dataset alone: never -r, so a child made meanwhile stops the destroy.
snaps() { zfs list -H -o name -t snapshot -d 1 "$DS"; }
had=$(snaps)
if [ -n "$had" ]; then
	zfs destroy "$DS@%" || {
		# zfs destroys them one by one and stops at one that is held or cloned: some may be gone
		[ "$(snaps)" = "$had" ] || kept="some of its snapshots are destroyed; the dataset and its files stay"
		undo_copy "zfs destroy $DS@% (its snapshots); the copy was removed again"
	}
	kept="its snapshots are destroyed; the dataset and its files stay"
fi
_i=0
while ! zfs destroy "$DS"; do
	_i=$((_i + 1))
	[ "$_i" -lt 5 ] || undo_copy "zfs destroy $DS; the copy was removed again"
	sleep "$RETRY"
done
if [ -d "$final" ]; then rmdir "$final" || { echo "FAILED: $final is not empty after the destroy; the files are at ${tmp#$R}" >&2; exit 1; }; fi
mv "$tmp" "$final" || { echo "FAILED: mv $tmp $final; the files are at ${tmp#$R}" >&2; exit 1; }
echo "DONE: $DS deleted; its files are at ${final#$R}"
`

// ArgvDatasetMerge runs mergeScript for ds, mounted at src, whose parent is mounted at dst.
func ArgvDatasetMerge(ds, src, dst string) []string {
	return []string{"sh", "-c", mergeScript, "towerui-merge", ds, src, dst}
}
