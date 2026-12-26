#!/bin/sh
# deploy/toweros/module.test.sh: towerui's towerOS module under towerOS's own module engine. Run by
# scripts/test-toweros-module.sh in Tower's userland as root (the engine chowns and chroots), with a towerOS tree at
# /t and, at /m, the module packaged as a release packages it (module.tar.gz) and the binary its [fetch] pins.
# shellcheck shell=sh disable=SC1091,SC2016,SC2034,SC2317 # sourced engine; literal $2; the init script's variables and OpenRC stubs
fails=0
check() { _d=$1; shift; if "$@"; then echo "ok   $_d"; else echo "FAIL $_d"; fails=$((fails + 1)); fi; }
eq() { [ "$1" = "$2" ] || { printf '     got  %s\n     want %s\n' "$1" "$2"; return 1; }; }
W=$(mktemp -d)
TW_SYSCONF_AWK=/t/rootfs/usr/lib/toweros/sysconf.awk
export TW_SYSCONF_AWK
. /t/rootfs/usr/lib/toweros/site.sh
. /t/rootfs/usr/lib/toweros/sections.sh
. /t/rootfs/usr/lib/toweros/modules.sh
mkdir -p "$W/site"
tar -xzf /m/module.tar.gz -C "$W/site"
MODS="/t/modules $W/site"
M=$W/site/towerui

# recs NAME 'MODULE KEYS': a static-address site with [module towerui] and its keys, parsed into $W/NAME
recs() {
	printf '[host]\nname = tower\nip4 = 198.51.100.10/24\n[nic lan0]\nmac = 02:00:00:00:00:01\n[bridge br0]\nports = lan0\n[module towerui]\n%s\n' "$2" > "$W/$1.conf"
	sc_parse "$W/$1.conf" > "$W/$1"
}
valid() { # NAME: the schema's and the module's declarations accept it
	mod_resolve "$W/$1" "$MODS" > "$W/$1.mods" &&
		mod_decls /t/rootfs/usr/share/toweros/system.schema "$W/$1.mods" > "$W/$1.decls" &&
		sc_validate "$W/$1" "$W/$1.decls" system.conf > "$W/$1.val" 2>&1
}
invalid() { ! valid "$1"; }
mkroot() { # DIR: a BusyBox root to chroot into, with the base's crontab
	mkdir -p "$1/bin" "$1/sbin" "$1/usr/bin" "$1/usr/sbin" "$1/lib" "$1/etc/crontabs" "$1/tmp" "$1/dev" "$1/proc"
	cp "$(readlink -f "$(command -v busybox)")" "$1/bin/busybox"
	for _ld in /lib/ld-musl-*.so.1; do [ -e "$_ld" ] && cp "$_ld" "$1/lib/"; done
	chmod 1777 "$1/tmp"
	chroot "$1" /bin/busybox --install -s
	printf '# the base\n0\t4\t1\t*\t*\t/usr/local/sbin/tower-stick-check\n' > "$1/etc/crontabs/root"
	chmod 0600 "$1/etc/crontabs/root"
}
apply() { # NAME ROOT: the module applied as layer-build applies a site's own module (plain: every file 0644 but
	# what its perms sets, as from a stick's FAT), then the binary where its [fetch] puts it
	mkroot "$2" && mod_apply "$W/$1" towerui "$M" "$2" 1700000000 plain > "$W/$1.apply" 2>&1 &&
		mkdir -p "$2/usr/local/bin" && cp /m/towerui-linux-amd64 "$2/usr/local/bin/towerui" && chmod 0755 "$2/usr/local/bin/towerui"
}

# ------------------------------------------------------------------------------------------- declarations
recs ok 'port = 9443
protected = gateway
protected = win "11"'
check 'a site with [module towerui] validates' valid ok || cat "$W/ok.val"
recs defaults ''
check 'every option has a default or is optional' valid defaults || cat "$W/defaults.val"
recs badport 'port = 94x3'
check 'a port that is no number is refused' invalid badport
# a live switch (towerOS R177) that changes the config restarts towerui (its init script offers no reload), and one
# that changes the init script, what its start reads, restarts it in full
check 'the manifest records' eq "$(mod_records towerui "$M")" "service default towerui
restart towerui towerui /etc/towerui/config.toml
restart-full towerui towerui /etc/init.d/towerui
fetch towerui v0.0.0-module /usr/local/bin/towerui $(sha256sum /m/towerui-linux-amd64 | cut -d' ' -f1) -"

# ------------------------------------------------------------------------------------------- apply and checks
R=$W/root
check 'mod_apply' apply ok "$R" || cat "$W/ok.apply"
check 'config: listen on the host address and port' grep -qx 'listen = "198.51.100.10:9443"   # a DHCP host has no address here, so towerui listens on every address' "$R/etc/towerui/config.toml"
check 'config: [vms] last, isos the default, protected quoted' eq "$(sed -n '/^\[vms\]$/,$p' "$R/etc/towerui/config.toml")" '[vms]
isos = "/mnt/hdd/isos"
protected = ["gateway", "win \"11\""]'
check 'config: 0644 root' eq "$(stat -c '%a %u:%g' "$R/etc/towerui/config.toml")" '644 0:0'
check 'init script: 0755 root' eq "$(stat -c '%a %u:%g' "$R/etc/init.d/towerui")" '755 0:0'
check 'init script: in the default runlevel' eq "$(readlink "$R/etc/runlevels/default/towerui")" /etc/init.d/towerui
check "root's crontab: the base's lines kept, the health lines added, 0600" eq "$(grep -c . "$R/etc/crontabs/root") $(stat -c %a "$R/etc/crontabs/root")" '6 600'
# SMART no more often than every 1800 s (as tower-health stream caches it): a SMART read wakes an idle disk's heads,
# so one every minute would keep a disk that spins down after 15 quiet minutes from ever reaching standby
check "root's crontab: SMART every 30 minutes into a cache, the report every minute without SMART, the cache added" \
	eq "$(grep -v '^#' "$R/etc/crontabs/root" | tail -n 2)" "*/30	*	*	*	*	mkdir -p /run/towerui && flock -n /run/towerui/smart.lock sh -c '/usr/local/bin/tower-health once | grep \"^smart \" > /run/towerui/.smart; mv /run/towerui/.smart /run/towerui/smart'
*	*	*	*	*	mkdir -p /run/towerui && flock -n /run/towerui/health.lock sh -c 'TH_BYID=/nonexistent /usr/local/bin/tower-health once | grep -vx end > /run/towerui/.tower-health.report && { cat /run/towerui/smart 2> /dev/null; echo end; } >> /run/towerui/.tower-health.report && mv /run/towerui/.tower-health.report /run/towerui/tower-health.report'"
# the two lines run in a copy of the root with towerOS's own tower-health, one disk and smartctl stubbed (the disk in
# standby), as crond runs them (sh -c in the root)
H=$W/rootH
cp -a "$R" "$H"
cp /t/rootfs/usr/local/bin/tower-health "$H/usr/local/bin/tower-health" && chmod 0755 "$H/usr/local/bin/tower-health"
printf '#!/bin/sh\necho "$*" >> /tmp/smartctl.log\necho "Device is in STANDBY mode, exit(2)"\nexit 2\n' > "$H/usr/sbin/smartctl"
chmod 0755 "$H/usr/sbin/smartctl"
mkdir -p "$H/dev/disk/by-id" && ln -s ../../sda "$H/dev/disk/by-id/ata-DISK_1" && mknod -m 0666 "$H/dev/null" c 1 3
cron() { # PATTERN: the command of root's crontab line whose minute field is PATTERN and that runs tower-health, run in H
	_cmd=$(awk -F '\t' -v m="$1" '$1 == m && $6 ~ /tower-health/ { print $6 }' "$H/etc/crontabs/root")
	[ -n "$_cmd" ] || { echo "     no crontab line with minute $1"; return 1; }
	# a run's locks free first: BusyBox timeout's watcher outlives its command by up to 1 s and holds the lock's fd
	# (crond starts the lines a minute apart)
	for _l in "$H"/run/towerui/*.lock; do [ ! -e "$_l" ] || flock "$_l" true; done
	PATH=/usr/sbin:/usr/bin:/sbin:/bin chroot "$H" /bin/sh -c "$_cmd"
}
calls() { if [ -s "$H/tmp/smartctl.log" ]; then grep -c . "$H/tmp/smartctl.log"; else echo 0; fi; }
rep=$H/run/towerui/tower-health.report
check 'health, every minute, 3 runs: a complete report, no smart line, smartctl never run' \
	eq "$(cron '*' && cron '*' && cron '*' && head -n 1 "$rep") $(tail -n 1 "$rep") $(grep -c '^smart ' "$rep") $(calls)" 'tower-health 1 end 0 0'
check 'SMART, every 30 minutes: smartctl -n standby once for the one disk, its line cached' \
	eq "$(cron '*/30' && cat "$H/tmp/smartctl.log") $(sed 's/ [0-9][0-9]* / E /' "$H/run/towerui/smart")" \
	'-n standby -H -A -l selftest /dev/disk/by-id/ata-DISK_1 smart ata-DISK_1 ata E standby'
check 'health, the next minute: the cached smart line last before end, smartctl not run again' \
	eq "$(cron '*' && tail -n 2 "$rep" | sed 's/ [0-9][0-9]* / E /') $(calls)" 'smart ata-DISK_1 ata E standby
end 1'
rm -f "$H/dev/null"
mod_checks "$W/ok" towerui "$M" "$R" > "$W/ok.checks"
check 'mod_checks pass' eq "$?" 0 || cat "$W/ok.checks"
mkdir -p "$W/state"
sed "s|/var/lib/towerui|$W/state|g" "$R/etc/towerui/config.toml" > "$W/config.toml"
printf 'pw\n' | "$R/usr/local/bin/towerui" set-password --config "$W/config.toml" > "$W/setpw" 2>&1
check 'the rendered config serves: set-password writes the hash' grep -q '^\$2' "$W/state/password.hash" || cat "$W/setpw"

check 'config: a site giving no new option renders the on-box config.toml byte for byte' eq "$(cat "$R/etc/towerui/config.toml")" "$(cat /d/default.config.toml)"

# the tunnel shape: loopback, no TLS, no password, Access as the login
AUD=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
recs tunnel "port = 9443
listen = 127.0.0.1:8095
tls = off
password = off
access-team = example
access-aud = $AUD
access-emails = a@example.com
access-emails = b@example.com"
check 'the tunnel site validates' valid tunnel || cat "$W/tunnel.val"
check 'mod_apply of the tunnel site' apply tunnel "$W/rootT" || cat "$W/tunnel.apply"
check 'config: the tunnel site renders testdata/tunnel.config.toml' eq "$(cat "$W/rootT/etc/towerui/config.toml")" "$(cat /d/tunnel.config.toml)"
mod_checks "$W/tunnel" towerui "$M" "$W/rootT" > "$W/tunnel.checks"
check 'mod_checks pass for the tunnel site' eq "$?" 0 || cat "$W/tunnel.checks"
refused() { # NAME 'KEYS' MESSAGE: the site validates, applies, and mod_checks fail with MESSAGE
	recs "$1" "$2"
	valid "$1" || { cat "$W/$1.val"; return 1; }
	apply "$1" "$W/root-$1" || { cat "$W/$1.apply"; return 1; }
	mod_checks "$W/$1" towerui "$M" "$W/root-$1" > "$W/$1.checks"
	grep -q "check: FAIL module towerui: $3" "$W/$1.checks" || { cat "$W/$1.checks"; return 1; }
}
check 'mod_checks refuse access-team alone' refused partial1 'access-team = example' 'the access options go together: access-team, access-aud and access-emails'
check 'mod_checks refuse access-emails alone' refused partial2 'access-emails = a@example.com' 'the access options go together: access-team, access-aud and access-emails'
check 'mod_checks refuse an access-aud that is not 64 lowercase hex' refused badaud "access-team = example
access-aud = ${AUD}A
access-emails = a@example.com" 'access-aud is not 64 lowercase hex digits'
check 'mod_checks refuse password off without access' refused nologin 'password = off' 'no login: turn password on or give the access options'
check 'mod_checks refuse tls off on a LAN listen' refused plainlan 'tls = off
listen = 198.51.100.10:8095' 'tls off needs a loopback listen'
check 'mod_checks refuse tls off with no listen' refused plaindefault 'tls = off' 'tls off needs a loopback listen'
# towerOS's grammar has no comment after a value: one there is in the value, where a protected VM's name or an email
# then matches nothing
check 'mod_checks refuse a protected VM that took in a comment' refused cprotected 'protected = gateway
protected = my-router            # never deleted' "protected 'my-router            # never deleted' holds a #"
check 'mod_checks refuse a protected VM with a # right before a word' refused cprotected2 'protected = my-router #never deleted' \
	"protected 'my-router #never deleted' holds a #"
check 'mod_checks refuse an isos that took in a comment' refused cisos 'isos = /mnt/hdd/isos # the default' \
	"isos '/mnt/hdd/isos # the default' holds a #"
check 'mod_checks refuse an email that took in a comment' refused cemail "access-team = example
access-aud = $AUD
access-emails = a@example.com #me" "access-emails 'a@example.com #me' holds a #"
accepted() { # NAME 'KEYS': the site validates, applies and passes mod_checks
	recs "$1" "$2"
	{ valid "$1" && apply "$1" "$W/root-$1" && mod_checks "$W/$1" towerui "$M" "$W/root-$1" > "$W/$1.checks"; } ||
		{ cat "$W/$1.val" "$W/$1.apply" "$W/$1.checks"; return 1; }
}
check "mod_checks take a # that is part of a folder's name" accepted hash 'isos = /mnt/hdd/isos #2/c#'
tampered() { # LABEL NAME ROOT MESSAGE SCRIPT: a copy of ROOT (site NAME's), changed by sh -c SCRIPT run in it, fails
	# mod_checks with MESSAGE
	cp -a "$3" "$W/t-$1" && (cd "$W/t-$1" && sh -c "$5") || return 1
	mod_checks "$W/$2" towerui "$M" "$W/t-$1" > "$W/t-$1.checks"
	grep -qF "check: FAIL module towerui: $4" "$W/t-$1.checks" || { cat "$W/t-$1.checks"; return 1; }
}
check 'mod_checks refuse an init script that is not executable' tampered noexec ok "$R" \
	'etc/init.d/towerui is not an executable file (its perms line: 0755 /etc/init.d/towerui)' 'chmod 0644 etc/init.d/towerui'
check 'mod_checks refuse tls on with no [tls] table in the config' tampered notls ok "$R" \
	'tls is on, but etc/towerui/config.toml has no [tls] table' "sed -i '/^\[tls\]\$/,/^\$/d' etc/towerui/config.toml"
check 'mod_checks refuse tls off with a [tls] table in the config' tampered tlsleft tunnel "$W/rootT" \
	'tls is off, but etc/towerui/config.toml has a [tls] table' "printf '\n[tls]\nself_signed = true\n' >> etc/towerui/config.toml"
check 'mod_checks refuse the access options with no [access] table in the config' tampered noaccess tunnel "$W/rootT" \
	'the access options are given, but etc/towerui/config.toml has no [access] table with enabled = true' \
	"sed -i '/^\[access\]\$/,/^\$/d' etc/towerui/config.toml"
check 'mod_checks refuse the access options with [access] not enabled' tampered accessoff tunnel "$W/rootT" \
	'the access options are given, but etc/towerui/config.toml has no [access] table with enabled = true' \
	"sed -i 's/^enabled = true\$/enabled = false/' etc/towerui/config.toml"
check "mod_checks refuse a crontab without the SMART line" tampered nosmart ok "$R" \
	"root's crontab lacks the health line: ^\*/30" "sed -i '/^\*\/30	/d' etc/crontabs/root"
check "mod_checks refuse a crontab whose every-minute line reads SMART" tampered minsmart ok "$R" \
	"root's crontab lacks the health line: ^\* \* \* \* \* .*TH_BYID=" "sed -i 's|TH_BYID=/nonexistent ||' etc/crontabs/root"

# smart = off: a host whose SMART another monitor reads: the report has none, and no line can run smartctl
recs nosmartopt 'smart = off'
check 'smart off validates' valid nosmartopt || cat "$W/nosmartopt.val"
recs badsmart 'smart = sometimes'
check 'smart takes on or off' invalid badsmart
check 'mod_apply with smart off' apply nosmartopt "$W/rootS" || cat "$W/nosmartopt.apply"
check "smart off: root's crontab holds only the SMART-free minute line" \
	eq "$(grep -c 'tower-health' "$W/rootS/etc/crontabs/root") $(grep -c '^\*/30' "$W/rootS/etc/crontabs/root") $(grep -c 'run/towerui/smart' "$W/rootS/etc/crontabs/root")" '1 0 0'
check 'smart off: the minute line is the report without SMART and without a cache' \
	eq "$(grep -v '^#' "$W/rootS/etc/crontabs/root" | tail -n 1)" "*	*	*	*	*	mkdir -p /run/towerui && flock -n /run/towerui/health.lock sh -c 'TH_BYID=/nonexistent /usr/local/bin/tower-health once | grep -vx end > /run/towerui/.tower-health.report && echo end >> /run/towerui/.tower-health.report && mv /run/towerui/.tower-health.report /run/towerui/tower-health.report'"
mod_checks "$W/nosmartopt" towerui "$M" "$W/rootS" > "$W/nosmartopt.checks"
check 'mod_checks pass for smart off' eq "$?" 0 || cat "$W/nosmartopt.checks"
# that line, run with towerOS's own tower-health and a stubbed smartctl, writes a complete report and runs no smartctl
HS=$W/rootHS
cp -a "$W/rootS" "$HS"
cp /t/rootfs/usr/local/bin/tower-health "$HS/usr/local/bin/tower-health" && chmod 0755 "$HS/usr/local/bin/tower-health"
cp "$H/usr/sbin/smartctl" "$HS/usr/sbin/smartctl"
mkdir -p "$HS/dev/disk/by-id" && ln -s ../../sda "$HS/dev/disk/by-id/ata-DISK_1" && mknod -m 0666 "$HS/dev/null" c 1 3
smartoff_run() {
	_cmd=$(awk -F '\t' '$1 == "*" && $6 ~ /tower-health/ { print $6 }' "$HS/etc/crontabs/root")
	[ -n "$_cmd" ] || return 1
	PATH=/usr/sbin:/usr/bin:/sbin:/bin chroot "$HS" /bin/sh -c "$_cmd"
}
hsrep=$HS/run/towerui/tower-health.report
check 'smart off, every minute: a complete report, no smart line, smartctl never run' \
	eq "$(smartoff_run && head -n 1 "$hsrep") $(tail -n 1 "$hsrep") $(grep -c '^smart ' "$hsrep") $(if [ -s "$HS/tmp/smartctl.log" ]; then grep -c . "$HS/tmp/smartctl.log"; else echo 0; fi)" 'tower-health 1 end 0 0'
check "mod_checks refuse smart off with a SMART cache line in the crontab" tampered offcache nosmartopt "$W/rootS" \
	"smart is off, but root's crontab has a line that reads SMART" \
	"printf '*/30\t*\t*\t*\t*\tflock -n /run/towerui/smart.lock sh -c \"tower-health once | grep ^smart > /run/towerui/.smart\"\n' >> etc/crontabs/root"
check "mod_checks refuse smart off with the cached file appended" tampered offappend nosmartopt "$W/rootS" \
	"smart is off, but root's crontab has a line that reads SMART" "sed -i 's|echo end >>|cat /run/towerui/smart; echo end >>|' etc/crontabs/root"

recs bigport 'port = 70000'
check 'mod_apply with port 70000' apply bigport "$W/root2" || cat "$W/bigport.apply"
mod_checks "$W/bigport" towerui "$M" "$W/root2" > "$W/bigport.checks"
check 'mod_checks refuse port 70000' grep -q 'check: FAIL module towerui: port 70000 is not 1-65535' "$W/bigport.checks" || cat "$W/bigport.checks"
printf '#!/bin/sh\necho v9.9.9\n' > "$W/root2/usr/local/bin/towerui"
mod_checks "$W/bigport" towerui "$M" "$W/root2" > "$W/bigport.checks"
check 'mod_checks refuse another version' grep -q 'towerui version is not v0.0.0-module' "$W/bigport.checks" || cat "$W/bigport.checks"

# ------------------------------------------------------------------------------------------- the init script
# start_pre and stop_post under BusyBox ash, with OpenRC's helpers, lib.sh and zfs/mount/umount/mountpoint stubbed
S=$W/svc
mkdir -p "$S/bin"
for c in zfs mount umount mountpoint; do
	cat > "$S/bin/$c" <<STUB
#!/bin/sh
echo "$c \$*" >> "$S/log"
case $c in
zfs) [ -f "$S/dataset" ] ;;
mount) [ ! -f "$S/mount-fails" ] && touch "$S/mounted" ;;
umount) rm -f "$S/mounted" ;;
mountpoint) [ -f "$S/mounted" ] ;;
esac
STUB
	chmod 0755 "$S/bin/$c"
done
printf 'tw_log() { echo "tw_log $*" >> "%s/log"; }\n' "$S" > "$S/lib.sh"
svc() { # FUNCTION: rc, then the calls it made
	rm -f "$S/log"
	(
		PATH=$S/bin:$PATH TW_LIB=$S/lib.sh statedir=$S/state rundir=$S/run
		eerror() { echo "eerror $*" >> "$S/log"; }
		ewarn() { echo "ewarn $*" >> "$S/log"; }
		checkpath() { echo "checkpath $*" >> "$S/log"; }
		. "$R/etc/init.d/towerui"
		"$1"
		echo "rc=$?"
	)
	[ ! -f "$S/log" ] || grep -v '^mountpoint ' "$S/log"
}
rm -f "$S/dataset" "$S/mounted" "$S/mount-fails"
out=$(svc start_pre)
check 'start_pre without the dataset: refused, says how to make it, mounts nothing' eq "$out" "rc=1
zfs list -H -o name nvme/sys/towerui
eerror nvme/sys/towerui does not exist or nvme is not imported: with nvme imported, make it once (zfs create -o mountpoint=legacy nvme/sys/towerui); towerui not started on the RAM root
tw_log towerui nvme/sys/towerui does not exist or nvme is not imported; towerui not started"
touch "$S/dataset"
out=$(svc start_pre)
check 'start_pre with the dataset: mounts it, then the dirs' eq "$out" "rc=0
zfs list -H -o name nvme/sys/towerui
mount -t zfs nvme/sys/towerui $S/state
checkpath -d -m 0700 $S/state
checkpath -d -m 0755 $S/run"
out=$(svc start_pre)
check 'start_pre already mounted: no second mount' eq "$out" "rc=0
checkpath -d -m 0700 $S/state
checkpath -d -m 0755 $S/run"
out=$(svc stop_post)
check 'stop_post unmounts' eq "$out" "rc=0
umount $S/state"
# towerui set-password goes by the directory being there: left on the RAM root it would take the hash, say it is set, and
# lose it under the next mount
sed "s|/var/lib/towerui|$S/state|g" "$R/etc/towerui/config.toml" > "$S/config.toml"
setpw() { printf 'pw\n' | "$R/usr/local/bin/towerui" set-password --config "$S/config.toml" > "$S/setpw" 2>&1; }
setpw_refused() { ! setpw && [ ! -e "$S/state" ]; }
check 'set-password while towerui is stopped: refused, nothing on the RAM root' setpw_refused
out=$(svc stop_post)
check 'stop_post with nothing mounted' eq "$out" "rc=0"
touch "$S/mount-fails"
out=$(svc start_pre)
check 'start_pre when the mount fails: refused' eq "$(printf '%s\n' "$out" | head -n 1)" "rc=1"
check 'set-password after a mount that failed: refused, nothing on the RAM root' setpw_refused
rm -f "$S/mount-fails"
svc start_pre > /dev/null && check 'set-password while towerui runs: the hash on the dataset' setpw
touch "$S/state/file"
out=$(svc stop_post)
check 'stop_post with files under the mount: kept, and said' eq "$out" "rc=0
umount $S/state
ewarn towerui: $S/state holds files that are not on nvme/sys/towerui; the next start hides them"
decl=$(TW_LIB=$S/lib.sh sh -c '. "$1"; printf "%s|%s|%s" "$supervisor" "$command" "$command_args"' - "$R/etc/init.d/towerui")
check 'the init script: supervise-daemon, the fetched binary, the config' eq "$decl" 'supervise-daemon|/usr/local/bin/towerui|serve --config /etc/towerui/config.toml'

rm -rf "$W"
if [ "$fails" -eq 0 ]; then echo "module.test: all passed"; else echo "module.test: $fails FAILED"; exit 1; fi
