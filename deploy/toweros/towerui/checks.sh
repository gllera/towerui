# checks.sh, towerui's towerOS module: the port is a TCP port; the binary runs and is the pinned version (that it is
# the pinned binary, its sha256, is the generic fetch check); the config has its local mode and the [vms] render.sh
# appends; root's crontab has the health line.
# shellcheck shell=sh disable=SC2154 # OPT_*, R and M come from the engine (mod_checks)
checks() {
	case $OPT_port in
	'' | *[!0-9]*) fail "port '$OPT_port' is not a number" ;;
	*) { [ "$OPT_port" -ge 1 ] && [ "$OPT_port" -le 65535 ]; } 2> /dev/null || fail "port $OPT_port is not 1-65535" ;;
	esac
	_v=$(sed -n 's/^version[[:space:]]*=[[:space:]]*//p' "$M/module.conf" | head -n 1)
	[ -n "$_v" ] || fail "no version in the module.conf"
	[ ! -x "$R/usr/local/bin/towerui" ] || [ "$("$R/usr/local/bin/towerui" version 2>&1)" = "$_v" ] ||
		fail "towerui version is not $_v"
	_m=$(has "$R/etc/towerui/config.toml" '^mode = "local"' '^\[vms\]$' '^isos = "/') ||
		fail "etc/towerui/config.toml lacks: $_m"
	grep -q 'tower-health once' "$R/etc/crontabs/root" 2> /dev/null || fail "root's crontab has no health line"
}
