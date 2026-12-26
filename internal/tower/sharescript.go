package tower

import (
	"context"
	"strings"

	"github.com/gllera/towerui/internal/runner"
)

// Mode values for the share script's $8: what to do with the folder's mode.
const (
	ModeKeep     = ""         // leave it
	ModeWritable = "writable" // keep the current mode in towerui:sharemode:<key> (first time) and make it 0777
	ModeRestore  = "restore"  // put the kept mode back and drop towerui:sharemode:<key>
)

// folderShareScript is the share script for folder shares (shares tab design, decisions 4, 5, 8).
// $1 proto, $2 holder (the dataset that carries the record) or "" (file only: no folder, no
// property), $3 key (the share's name, the property's suffix), $4 value or "" (unshare), $5 the
// rendered file's path, $6 the folder, $7 the holder's mount point, $8 the mode action (ModeKeep,
// ModeWritable, ModeRestore), $9 "1" to create a missing folder, $10 the owner as uid:gid for a
// created folder, $11 for SMB the shares whose clients are cut off, a "/" between two (no name has
// one), or "", $12 for NFS "1" to put the previous file back when exportfs rejects the new one.
// stdin: the file's text.
//
// Order, with a holder and a value: the path check (walk: the folder is the mount point or below
// it, no existing component from / is a symlink or not a directory, and none strictly below the
// mount point is a mount point, where another dataset would hold the folder), the folder's creation
// (each missing component below the mount point: mkdir, chown to the owner, chmod 0775; refused
// unless $9 says create; the whole run is refused unless the mount point is a mountpoint, so
// nothing lands on the RAM root under an unmounted holder), the record (towerui:share:<key> on the
// holder), the mode (the folder's mode kept in towerui:sharemode:<key> the first time, then 0777;
// restore puts it back and drops the property, or warns why it cannot and goes on, so that access
// taken away ends whatever happens to the mode; a kept mode must be octal, and a failing zfs get
// never reads as "none kept"), then, for NFS only while nfsd is up (threads
// above 0; towerOS mounts /var/lib/nfs only then; with it down the run ends there and the sweep
// writes the file once it is up), the file, checked by testparm for SMB, and the daemon told.
//
// Nothing of the folder is changed through its path: the script enters it (cd, then pwd -P must
// name it, else it moved since the walk) and chowns or chmods ".", and a folder being made is
// entered one component at a time from the mount point down, so a component swapped for a symlink
// after the walk is never followed (final review I1).
//
// An unshare (value "") restores the kept mode only with ModeRestore and only on a folder that is
// there: its holder mounted, and the walk and the cd as above passing (a symlink, a non-directory
// or a mount point on the way counts as not there). Otherwise it inherits towerui:sharemode:<key>
// too, so a later share of the same key does not inherit a stale mode, and with ModeRestore says
// why in a NOTE. The temporary and previous copies sit beside the file, never in /etc/exports.d.
//
// exportfs -ra takes every export it can and exits 1 when it complains of one (a client given twice
// for a folder, by its name and its address say). An unshare, or the sweep, keeps the new file then
// and passes the complaint on as a WARN: with the previous one back, a share would stay exported
// after its unshare because of another's fault. A share made or edited ($12) is rejected: the
// previous file is put back and re-exported, or, with none before, the header alone (the exports
// file is never removed: towerOS links /etc/exports.d/shares.exports to it, and exportfs -r fails
// on a dangling link). It is rejected only for a complaint of its own: one the previous file has
// too is another share's, and must not hold up this one. A client it cannot resolve is exported to
// nobody and exportfs exits 0: that is a WARN too, and rejects nothing. Any other exit of exportfs is a run that
// broke off: the previous file is back whoever asked, so the sweep still sees it differ and retries.
//
// A reload changes nothing for a client that has the share open: smbd goes on serving it under the
// old rules, even once the share is gone. So a write that takes access away names its shares in
// $11, and close-share disconnects its clients once smbd has the new file; one that may still use
// it connects again by itself. close-denied-share would not do: it leaves a client writing to a
// share made read-only, and takes everyone off a share with valid users, one user more included
// (Samba 4.23.15).
// Exit 2 refused, 1 failed with what stands.
const folderShareScript = `set -u
PATH=$PATH:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
refuse() { echo "REFUSED: $*" >&2; exit 2; }
fail() { echo "FAILED: $*" >&2; exit 1; }
# the root prefix resolved, so that pwd -P below compares like with like (empty on Tower)
R=${TOWERUI_R:-}
[ -z "$R" ] || R=$(cd "$R" && pwd -P) || refuse "TOWERUI_R $TOWERUI_R"
PROTO=$1 HOLDER=$2 KEY=$3 VALUE=$4 FILE=$R$5 FOLDER=$6 BASE=$7 MODE=$8 CREATE=$9 OWNER=${10} CUTOFF=${11} BACK=${12}
oldifs=$IFS
case "$PROTO" in smb|nfs) ;; *) refuse "protocol '$PROTO'" ;; esac
case "$MODE" in ""|writable|restore) ;; *) refuse "mode action '$MODE'" ;; esac
[ -n "$5" ] || refuse "no file"
if [ -n "$HOLDER" ]; then
	case "$KEY" in ""|*[!A-Za-z0-9:._-]*) refuse "share key '$KEY'" ;; esac
	# an unshare goes without them: the holder may have no mount point (none, legacy)
	[ -z "$VALUE" ] || { [ -n "$FOLDER" ] && [ -n "$BASE" ]; } || refuse "a share needs its folder and the holder's mount point"
	[ -n "$VALUE" ] || [ "$MODE" != writable ] || refuse "an unshare does not make a folder writable"
	PROP=towerui:share:$KEY MPROP=towerui:sharemode:$KEY
	# an unmounted holder's mount point is an empty directory on the RAM root: nothing may be made or chmod-ed there
	mounted=1
	[ -n "$BASE" ] && mountpoint -q "$R$BASE" >/dev/null 2>&1 || mounted=
	[ -n "$VALUE" ] && [ -z "$mounted" ] && refuse "$BASE is not a mount point ($HOLDER is not mounted)"
elif [ -n "$MODE" ]; then
	refuse "a mode action needs the holder"
fi
# walk sets why to what keeps the folder from being a share's folder ("" when nothing does), and
# missing to 1 when a component does not exist: the shape, then each component from /, which must
# be a real directory and, below BASE, no mount point (another dataset would hold the folder)
walk() {
	why='' missing='' cur=''
	for p in "$FOLDER" "$BASE"; do
		case "$p" in /*) ;; *) why="$p is not an absolute path"; return ;; esac
		case "$p/" in *//*|*/./*|*/../*) why="$p has an empty, . or .. component"; return ;; esac
	done
	case "$FOLDER" in "$BASE"|"$BASE"/*) ;; *) why="$FOLDER is not in $BASE"; return ;; esac
	[ -d "$R$BASE" ] || { why="$BASE does not exist"; return; }
	set -f
	IFS=/
	for c in ${FOLDER#/}; do
		IFS=$oldifs
		cur=$cur/$c
		if [ -L "$R$cur" ]; then why="$cur is a symlink"
		elif [ ! -e "$R$cur" ]; then missing=1
		elif [ ! -d "$R$cur" ]; then why="$cur is not a directory"
		elif [ "${#cur}" -gt "${#BASE}" ] && mountpoint -q "$R$cur" >/dev/null 2>&1; then why="$cur is a mount point (another dataset is mounted on the way)"
		fi
		IFS=/
		[ -z "$why" ] || break
	done
	IFS=$oldifs
	set +f
}
# enter makes $1 the working directory and checks that it is $1, reached without a symlink
enter() { cd "$R$1" 2>/dev/null && [ "$(pwd -P)" = "$R$1" ]; }
if [ -n "$HOLDER" ] && [ -n "$VALUE" ]; then
	walk
	[ -z "$why" ] || refuse "$why"
	if [ -n "$missing" ]; then
		[ "$CREATE" = 1 ] || refuse "$FOLDER does not exist"
		case "$OWNER" in [0-9]*:[0-9]*) ;; *) refuse "owner '$OWNER' is not uid:gid" ;; esac
		case "$OWNER" in *[!0-9:]*|*:*:*) refuse "owner '$OWNER' is not uid:gid" ;; esac
		enter "$BASE" || refuse "$BASE moved while it was checked"
		# from the mount point down: each missing component made in the directory entered last, then entered
		made=
		cur=$BASE
		set -f
		IFS=/
		for c in ${FOLDER#"$BASE"/}; do
			IFS=$oldifs
			cur=$cur/$c
			new=
			if [ ! -e "./$c" ] && [ ! -L "./$c" ]; then
				mkdir "./$c" || fail "mkdir $cur"
				made=1 new=1
			fi
			if ! enter "$cur"; then
				[ -z "$made" ] || fail "$cur moved while it was made (what was made above it stays)"
				refuse "$cur moved while it was checked"
			fi
			if [ -n "$new" ]; then
				chown "$OWNER" . || fail "chown $OWNER $cur (the folder is made)"
				chmod 0775 . || fail "chmod 0775 $cur (the folder is made)"
			fi
			IFS=/
		done
		IFS=$oldifs
		set +f
	else
		enter "$FOLDER" || refuse "$FOLDER moved while it was checked"
	fi
fi
# an unshare's restore needs the folder there: its holder mounted, the walk passing, and entered
there=
if [ -n "$HOLDER" ] && [ -z "$VALUE" ] && [ "$MODE" = restore ]; then
	if [ -z "$mounted" ]; then
		why="$HOLDER is not mounted"
	else
		walk
		[ -n "$why" ] || [ -z "$missing" ] || why="$FOLDER does not exist"
		[ -n "$why" ] || enter "$FOLDER" || why="$FOLDER moved while it was checked"
	fi
	[ -n "$why" ] || there=1
fi
if [ -n "$HOLDER" ]; then
	if [ -n "$VALUE" ]; then
		e=$(zfs set "$PROP=$VALUE" "$HOLDER" 2>&1 >/dev/null) || fail "zfs set $PROP on $HOLDER: $e"
	else
		e=$(zfs inherit "$PROP" "$HOLDER" 2>&1 >/dev/null) || refuse "zfs inherit $PROP on $HOLDER: $e"
		if [ -z "$there" ]; then
			# no restore asked, or nothing to restore the mode on: the kept mode goes with the share
			e=$(zfs inherit "$MPROP" "$HOLDER" 2>&1 >/dev/null) || echo "WARN: zfs inherit $MPROP on $HOLDER: $e" >&2
			[ "$MODE" != restore ] || echo "NOTE: $why; the kept mode is dropped"
			MODE=
		fi
	fi
fi
# with a mode action the folder is the working directory, entered and checked above
# -s local prints nothing, and exits 0, when the property is unset: a failure is not "nothing kept"
if [ "$MODE" = writable ]; then
	kept=$(zfs get -H -o value -s local "$MPROP" "$HOLDER") || fail "zfs get $MPROP on $HOLDER (the property is written)"
	if [ -z "$kept" ]; then
		cur=$(stat -c %a .) || fail "stat $FOLDER (the property is written)"
		zfs set "$MPROP=$cur" "$HOLDER" || fail "zfs set $MPROP on $HOLDER (the property is written)"
	fi
	chmod 0777 . || fail "chmod 0777 $FOLDER (the property is written)"
elif [ "$MODE" = restore ]; then
	# trouble here is a WARN: the record is written, or gone, and a run that stopped would leave the
	# file as it was, and whoever has the share open in it
	why=
	kept=$(zfs get -H -o value -s local "$MPROP" "$HOLDER") || why="zfs get $MPROP on $HOLDER failed"
	case "$why$kept" in
	"") ;;
	[0-7][0-7][0-7]|[0-7][0-7][0-7][0-7]) e=$(chmod "$kept" . 2>&1) || why="chmod $kept: $e" ;;
	*) why=${why:-$MPROP on $HOLDER is not a mode: $kept} ;;
	esac
	[ -z "$why" ] || echo "WARN: $FOLDER does not get back its mode from before: $why" >&2
	# an edit that could not put the mode back keeps it for the next one; after an unshare there is none
	if [ -n "$why$kept" ] && { [ -z "$why" ] || [ -z "$VALUE" ]; }; then
		e=$(zfs inherit "$MPROP" "$HOLDER" 2>&1 >/dev/null) || echo "WARN: zfs inherit $MPROP on $HOLDER: $e" >&2
	fi
fi
# nfs's init mounts nvme/sys/nfs on /var/lib/nfs at start and unmounts it at stop: with nfsd down
# the file would land on the RAM root under the mountpoint, and no client could mount it anyway.
# Up means threads run: /proc/fs/nfsd stays mounted after a stop, or a failed start, with 0 threads.
if [ "$PROTO" = nfs ] && ! [ "$(cat "$R/proc/fs/nfsd/threads" 2>/dev/null || echo 0)" -gt 0 ] 2>/dev/null; then
	echo "DONE: nfsd is down; the exports file is left to the sweep"
	exit 0
fi
tmp=$FILE.tmp
mkdir -p "${FILE%/*}" && umask 022 && cat > "$tmp" && chmod 0644 "$tmp" || fail "cannot write $tmp (the property is written)"
# a Tower without Samba has neither testparm nor an smbd to tell; the file is written all the same,
# or it would still have an unshared share when Samba comes
if [ "$PROTO" = smb ] && command -v testparm >/dev/null; then
	e=$(testparm -s "$tmp" 2>&1 >/dev/null) || { rm -f "$tmp"; fail "testparm rejects the rendered shares (the property is written, the file is unchanged): $e"; }
fi
prev=$FILE.prev
rm -f "$prev"
[ ! -f "$FILE" ] || cp -p "$FILE" "$prev" || fail "cannot keep a copy of $FILE (the property is written)"
mv "$tmp" "$FILE" || fail "cannot install $FILE (the property is written)"
if [ "$PROTO" = smb ]; then
	rm -f "$prev"
	command -v smbcontrol >/dev/null || { echo "DONE: smb shares written to $FILE; there is no Samba to tell"; exit 0; }
	smbcontrol smbd reload-config >/dev/null 2>&1 || echo "WARN: smbd not reloaded (not running?); it re-reads the file on its next connection" >&2
	set -f
	IFS=/
	for n in $CUTOFF; do
		smbcontrol smbd close-share "$n" >/dev/null 2>&1 || echo "WARN: the clients of $n are not cut off (smbd not running?)" >&2
	done
	IFS=$oldifs
	set +f
else
	e=$(exportfs -ra 2>&1)
	rc=$?
	if [ "$rc" -gt 1 ] || { [ "$rc" = 1 ] && [ -n "$BACK" ]; }; then
		mv "$FILE" "$tmp"
		# never no file: towerOS links /etc/exports.d/shares.exports here, and exportfs fails on a dangling link
		if [ -f "$prev" ]; then mv "$prev" "$FILE"; else printf '%s' '` + fileHeader + `' > "$FILE"; fi
		# the new file is rejected unless the previous one draws every complaint it does
		# (a client that does not resolve is no failure to exportfs, so it rejects nothing here either)
		if was=$(exportfs -ra 2>&1) || [ "$rc" -gt 1 ] || printf '%s\n' "$e" | grep -v '^exportfs: Failed to resolve ' | grep -qvxF -e "$was"; then
			rm -f "$tmp"
			fail "exportfs -ra rejected the new exports ($FILE is back as it was, the header alone if it was absent): $e"
		fi
		mv "$tmp" "$FILE"
		exportfs -ra >/dev/null 2>&1
	fi
	rm -f "$prev"
	[ -z "$e" ] || echo "WARN: exportfs -ra complains of the exports, and took the rest: $e" >&2
fi
echo "DONE: $PROTO shares written to $FILE"
`

// ArgvShareFolder runs the folder share script: proto smb|nfs; holder "" for a file-only repair;
// key the share's name; value "" unshares; file the rendered file's path; folder the shared path
// and base the holder's mount point; mode ModeKeep, ModeWritable or ModeRestore; create makes a
// missing folder, owned by owner (uid:gid); cutOff is the SMB shares whose clients are
// disconnected, a "/" between two, "" for none; back puts the previous exports file back when
// exportfs rejects the new one.
func ArgvShareFolder(proto, holder, key, value, file, folder, base, mode string, create bool, owner, cutOff string, back bool) []string {
	flag := func(b bool) string {
		if b {
			return "1"
		}
		return ""
	}
	return []string{"sh", "-c", folderShareScript, "towerui-share", proto, holder, key, value, file, folder, base, mode, flag(create), owner, cutOff, flag(back)}
}

// ShareFolder sets (or unsets) a share's record, creates its folder when asked, and installs the
// rendered file, under Tower's lock. warn is what a run that passed warns of (its WARN lines), on
// one line, "" for nothing.
func ShareFolder(ctx context.Context, r runner.Runner, proto, holder, key, value, file, folder, base, mode string, create bool, owner, cutOff string, back bool, text string) (warn string, err error) {
	res, err := mutate(ctx, r, ArgvShareFolder(proto, holder, key, value, file, folder, base, mode, create, owner, cutOff, back), []byte(text))
	if err == nil {
		_, warn, _ = strings.Cut(string(res.Stderr), "WARN: ")
		warn = strings.ReplaceAll(warn, "\nWARN: ", "; ")
	}
	return strings.Join(strings.Fields(warn), " "), err
}
