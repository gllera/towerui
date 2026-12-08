# checks.sh, towerui's towerOS module: the port is a TCP port; the access options come all or none, the audience tag
# is 64 lowercase hex, some login is left, and plain HTTP is only on a loopback listen; the binary runs and is the pinned version (that it is
# the pinned binary, its sha256, is the generic fetch check); the init script is executable (a site's own module's
# files are laid 0644, and perms keeps its exec bit); the config has its local mode and the [vms] render.sh
# appends; root's crontab has the health lines (SMART every 30 minutes, the report every minute without it).
# shellcheck shell=sh disable=SC2154 # OPT_*, R and M come from the engine (mod_checks)
checks() {
	case $OPT_port in
	'' | *[!0-9]*) fail "port '$OPT_port' is not a number" ;;
	*) { [ "$OPT_port" -ge 1 ] && [ "$OPT_port" -le 65535 ]; } 2> /dev/null || fail "port $OPT_port is not 1-65535" ;;
	esac
	_n=0
	for _a in "$OPT_access_team" "$OPT_access_aud" "$OPT_access_emails"; do [ -z "$_a" ] || _n=$((_n + 1)); done
	{ [ "$_n" -eq 0 ] || [ "$_n" -eq 3 ]; } || fail "the access options go together: access-team, access-aud and access-emails"
	case $OPT_access_aud in
	'') ;;
	*[!0-9a-f]*) fail "access-aud is not 64 lowercase hex digits" ;;
	????????????????????????????????????????????????????????????????) ;;
	*) fail "access-aud is not 64 lowercase hex digits" ;;
	esac
	{ [ "$OPT_password" = on ] || [ "$_n" -eq 3 ]; } || fail "no login: turn password on or give the access options"
	if [ "$OPT_tls" = off ]; then
		case $OPT_listen in
		127.*.*.*:*) ;;
		*) fail "tls off needs a loopback listen" ;;
		esac
	fi
	_v=$(sed -n 's/^version[[:space:]]*=[[:space:]]*//p' "$M/module.conf" | head -n 1)
	[ -n "$_v" ] || fail "no version in the module.conf"
	[ ! -x "$R/usr/local/bin/towerui" ] || [ "$("$R/usr/local/bin/towerui" version 2>&1)" = "$_v" ] ||
		fail "towerui version is not $_v"
	{ [ -f "$R/etc/init.d/towerui" ] && [ -x "$R/etc/init.d/towerui" ]; } ||
		fail "etc/init.d/towerui is not an executable file (its perms line: 0755 /etc/init.d/towerui)"
	_m=$(has "$R/etc/towerui/config.toml" '^mode = "local"' '^\[vms\]$' '^isos = "/') ||
		fail "etc/towerui/config.toml lacks: $_m"
	_m=$(has "$R/etc/crontabs/root" '^\*/30 \* \* \* \* .*/tower-health once \| grep "\^smart " > /run/towerui/\.smart;' \
		'^\* \* \* \* \* .*TH_BYID=/nonexistent /usr/local/bin/tower-health once \| grep -vx end ') ||
		fail "root's crontab lacks the health line: $_m"
}
