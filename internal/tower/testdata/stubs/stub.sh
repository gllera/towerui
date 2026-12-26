#!/bin/sh
# A stand-in for virsh, zfs, mount, umount, fuser, chown, mountpoint, udevadm, testparm, smbcontrol, exportfs, pdbedit and smbpasswd in the
# script tests: logs every call to $STUB_LOG and answers from the environment. STUB_FAIL="tool:sub ..."
# fails those always, STUB_FAIL_ONCE the first time only; "tool:sub:last" fails only the calls whose last
# argument is last (zfs:destroy:nvme/data, not nvme/data@%). STUB_DOMAINS and STUB_DATASETS are
# "|"-separated existing names; STUB_XML is what dumpxml prints, STUB_DOMSTATE what domstate prints (shut off
# unless set), STUB_TYPE what zfs get type prints (volume unless set), STUB_READONLY what zfs get
# readonly prints, value and source ("off default" unless set), STUB_MOUNTPOINT what zfs get mountpoint prints (/mnt/<dataset> unless set), and
# STUB_CANMOUNT canmount (on unless set). zfs keeps towerui:sharemode:<key> per
# dataset in $STUB_LOG.sharemode.<key>.<dataset with / as _>: set records it, get -s local prints it, inherit drops it.
# STUB_MOUNTPOINTS, when set, is the "|"-separated paths (below $TOWERUI_R) that mountpoint -q calls mount points; unset,
# every path is one. STUB_HOOK="tool:sub" runs STUB_HOOK_CMD with sh -c the first time that call is made, before it
# answers (a path swapped while a script runs). rm is linked to it only by a test that makes an rm fail (stubRm):
# once the failures are checked it runs the real rm, found on PATH past the link's own directory.
# STUB_STDIN, when set, is where zfs load-key leaves the one line it reads from stdin ($STUB_STDIN.load-key), as zfs
# does, and zfs create and zfs mount all they were given there ($STUB_STDIN.create, $STUB_STDIN.mount);
# zfs create leaves its umask too ($STUB_STDIN.umask). STUB_TREE, when set, is what zfs list -r prints
# (name, encryptionroot, keystatus, mounted, tab-separated): zfs get keystatus answers from it, unavailable once
# zfs unload-key unloaded the dataset or zfs unmount -u unmounted it, an encryption root mounted at or below its
# argument (recorded in $STUB_LOG.unloaded), and mounted as the unmounts and mounts since leave it
# ($STUB_LOG.unmounted). STUB_KEYBUSY is a dataset whose zfs unmount -u is refused as zfs refuses one with a
# filesystem below it still mounted: with the message of its key, everything mounted as it was. STUB_HELD is a
# dataset another mount namespace holds read-only: zfs mount is refused without -o ro. STUB_MNT, when set, is the
# folder a dataset is mounted at: zfs unmount takes its files away (into $STUB_LOG.mnt) and leaves what lies under it,
# the empty files STUB_UNDER names ("|"-separated); zfs mount brings them back, and zfs destroy of the dataset, not of
# its snapshots, removes them and the folder if it is empty. A dataset zfs create or zfs clone made exists for
# zfs list ($STUB_LOG.made). STUB_ORIGIN is what zfs get origin prints (- unless set). STUB_LIBVIRT_HAS is what
# keeps virsh from undefining a domain: managed-save or snapshot. STUB_OPEN is the processes fuser finds (none unless set), at
# STUB_OPEN_AT only when that is set. STUB_VOLUMES is the "|"-separated volumes zfs list -t volume prints for a dataset that exists.
tool=$(basename "$0")
sub=${1:-}
for a; do last=$a; done
# a call on "." (a script that entered a folder) is logged with the folder it is in
in=; [ "${last:-}" != . ] || in=" in $(pwd -P)"
[ -n "${STUB_LOG:-}" ] && printf '%s %s%s\n' "$tool" "$*" "$in" >> "$STUB_LOG"
case "$tool $*" in "zfs unmount -u ${STUB_KEYBUSY:-/}") echo "Key unload error: '$last' is busy." >&2; exit 1 ;; esac
case "$tool $*" in "zfs mount ${STUB_HELD:-/}") echo "cannot mount '$last': mountpoint or dataset is busy" >&2; exit 1 ;; esac
case " ${STUB_FAIL:-} " in *" $tool:$sub "*|*" $tool:$sub:${last:-} "*) echo "stub: $tool $sub failed" >&2; exit 1 ;; esac
case " ${STUB_FAIL_ONCE:-} " in *" $tool:$sub "*|*" $tool:$sub:${last:-} "*)
	if [ ! -e "$STUB_LOG.once.$tool.$sub" ]; then : > "$STUB_LOG.once.$tool.$sub"; echo "stub: $tool $sub failed once" >&2; exit 1; fi ;;
esac
case " ${STUB_HOOK:-} " in *" $tool:$sub "*)
	if [ ! -e "$STUB_LOG.hook" ]; then : > "$STUB_LOG.hook"; sh -c "$STUB_HOOK_CMD"; fi ;;
esac
if [ "$tool" = rm ]; then
	PATH=${PATH#"${0%/*}":}
	exec rm "$@"
fi
case "$tool $sub" in
"zfs create") [ -z "${STUB_STDIN:-}" ] || { cat > "$STUB_STDIN.create"; umask > "$STUB_STDIN.umask"; } ;;
"zfs load-key") [ -z "${STUB_STDIN:-}" ] || { IFS= read -r l; printf '%s\n' "$l" > "$STUB_STDIN.load-key"; } ;;
"zfs mount") [ -z "${STUB_STDIN:-}" ] || cat > "$STUB_STDIN.mount" ;;
esac
case "$tool $sub" in
"zfs create" | "zfs clone") [ -z "${STUB_LOG:-}" ] || printf '%s\n' "$last" >> "$STUB_LOG.made" ;;
esac
# a define records the domain, so that later dominfo/undefine behave as libvirt does
defined() { [ -n "${STUB_LOG:-}" ] && [ -e "$STUB_LOG.defined.$1" ]; }
sharemodefile() { printf '%s.sharemode.%s.%s' "${STUB_LOG:-/dev/null}" "$1" "$(printf '%s' "$2" | tr / _)"; }
case "$tool $sub" in
"zfs set") case "$2" in towerui:sharemode:*=*) k=${2#towerui:sharemode:}; [ -z "${STUB_LOG:-}" ] || printf '%s\n' "${k#*=}" > "$(sharemodefile "${k%%=*}" "$last")" ;; esac ;;
"zfs inherit") case "$2" in towerui:sharemode:*) [ -z "${STUB_LOG:-}" ] || rm -f "$(sharemodefile "${2#towerui:sharemode:}" "$last")" ;; esac ;;
"zfs mount") if [ -n "${STUB_LOG:-}" ] && [ -e "$STUB_LOG.unmounted" ]; then
	grep -vxF "$last" "$STUB_LOG.unmounted" > "$STUB_LOG.unmounted.new"; mv "$STUB_LOG.unmounted.new" "$STUB_LOG.unmounted"; fi ;;
"zfs unload-key") [ -z "${STUB_LOG:-}" ] || printf '%s\n' "$last" >> "$STUB_LOG.unloaded" ;;
"zfs unmount") [ -z "${STUB_LOG:-}" ] || printf '%s' "${STUB_TREE:-}" |
	awk -F "$(printf '\t')" -v d="$last" '($1 == d || index($1, d "/") == 1) && $4 == "yes" { print $1 }' >> "$STUB_LOG.unmounted"
	case " $* " in *" -u "*) [ -z "${STUB_LOG:-}" ] || printf '%s' "${STUB_TREE:-}" |
	awk -F "$(printf '\t')" -v d="$last" '($1 == d || index($1, d "/") == 1) && $2 == $1 && $4 == "yes" { print $1 }' >> "$STUB_LOG.unloaded" ;; esac ;;
"zfs get") case " $* " in *" towerui:sharemode:"*) for a; do case "$a" in towerui:sharemode:*) k=${a#towerui:sharemode:} ;; esac; done; [ -z "${STUB_LOG:-}" ] || [ ! -f "$(sharemodefile "$k" "$last")" ] || cat "$(sharemodefile "$k" "$last")"; exit 0 ;; esac ;;
esac
case "$tool $sub ${STUB_LIBVIRT_HAS:-}" in
"virsh dominfo managed-save") printf 'State:          shut off\nPersistent:     yes\nManaged save:   yes\n' ;;
"virsh snapshot-list snapshot") printf 's1\n\n' ;;
"virsh undefine "?*) echo "error: Requested operation is not valid" >&2; exit 1 ;;
esac
case "$tool $sub" in
"virsh dominfo") defined "$2" && exit 0; case "|${STUB_DOMAINS:-}|" in *"|$2|"*) exit 0 ;; *) echo "error: failed to get domain '$2'" >&2; exit 1 ;; esac ;;
"virsh define") n=$(sed -n 's|.*<name>\(.*\)</name>.*|\1|p' "$2" | head -1); [ -z "${STUB_LOG:-}" ] || : > "$STUB_LOG.defined.$n" ;;
"virsh undefine") defined "$last" && exit 0; case "|${STUB_DOMAINS:-}|" in *"|$last|"*) exit 0 ;; *) echo "error: failed to get domain '$last'" >&2; exit 1 ;; esac ;;
"virsh dumpxml") printf '%s\n' "${STUB_XML:-}" ;;
"virsh domstate") printf '%s\n\n' "${STUB_DOMSTATE:-shut off}" ;; # virsh ends its output with a blank line
"zfs get") case " $* " in *" mountpoint,mounted,canmount "*) printf '%s\n' "${STUB_MOUNTPOINT:-/mnt/$last}" "${STUB_MOUNTED:-yes}" "${STUB_CANMOUNT:-on}" ;;
	*" mounted "*) if [ -n "${STUB_TREE:-}" ]; then
		if grep -qxF "$last" "$STUB_LOG.unmounted" 2>/dev/null; then echo no
		else printf '%s' "$STUB_TREE" | awk -F "$(printf '\t')" -v d="$last" '$1 == d { print $4 }'; fi
	else echo "${STUB_MOUNTED:-yes}"; fi ;; *" snapdir "*) echo "${STUB_SNAPDIR:-hidden}" ;; *" readonly "*) echo "${STUB_READONLY-off default}" | tr ' ' '\t' ;; *" type "*) echo "${STUB_TYPE:-volume}" ;;
	*" keystatus "*) if [ -n "${STUB_LOG:-}" ] && grep -qxF "$last" "$STUB_LOG.unloaded" 2>/dev/null; then echo unavailable
		else printf '%s' "${STUB_TREE:-}" | awk -F "$(printf '\t')" -v d="$last" '$1 == d { print $3; f = 1 } END { if (!f) print "available" }'; fi ;;
	*" origin "*) echo "${STUB_ORIGIN:--}" ;;
	esac ;;
"zfs unmount") if [ -n "${STUB_MNT:-}" ]; then
	mv "$STUB_MNT" "$STUB_LOG.mnt"; mkdir "$STUB_MNT"
	printf '%s' "${STUB_UNDER:-}" | tr '|' '\n' | while IFS= read -r f || [ -n "$f" ]; do : > "$STUB_MNT/$f"; done; fi ;;
"zfs mount") if [ -e "$STUB_LOG.mnt" ]; then rm -r "$STUB_MNT"; mv "$STUB_LOG.mnt" "$STUB_MNT"; fi ;;
"zfs destroy") case "$last" in *@*) ;; *) if [ -n "${STUB_MNT:-}" ]; then rm -rf "$STUB_LOG.mnt"; rmdir "$STUB_MNT" 2>/dev/null; fi ;; esac
	[ -z "${STUB_DESTROY_RM:-}" ] || rm -rf "$STUB_DESTROY_RM" ;;
"fuser "*) [ -n "${STUB_OPEN:-}" ] && [ "${STUB_OPEN_AT:-$last}" = "$last" ] || exit 1; printf '%s ' "$STUB_OPEN" ;;
"pdbedit "*) printf '%s\n' "${STUB_USERS:-studio:1002:studio}" ;;
"mountpoint -q") if [ -n "${STUB_MOUNTPOINTS+x}" ]; then
	r=; [ -z "${TOWERUI_R:-}" ] || r=$(cd "$TOWERUI_R" && pwd -P)
	case "|$STUB_MOUNTPOINTS|" in *"|${2#"$r"}|"*) exit 0 ;; *) exit 1 ;; esac
fi ;;
"zfs list") case " $* |${STUB_DATASETS:-}|" in *" -t volume "*"|$last|"*) [ -z "${STUB_VOLUMES:-}" ] || printf '%s\n' "$STUB_VOLUMES" | tr '|' '\n'; exit 0 ;; esac
	case " $* " in *" -r "*) if [ -n "${STUB_TREE+x}" ]; then printf '%s' "$STUB_TREE"; exit 0; fi ;; esac
	[ -z "${STUB_LOG:-}" ] || ! grep -qxF "$last" "$STUB_LOG.made" 2>/dev/null || { echo "$last"; exit 0; }
	case "|${STUB_DATASETS:-}|" in *"|$last|"*) echo "$last" ;; *) echo "cannot open '$last': dataset does not exist" >&2; exit 1 ;; esac ;;
esac
exit 0
