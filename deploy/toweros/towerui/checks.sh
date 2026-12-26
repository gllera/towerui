# checks.sh, towerui's towerOS module: the port is a TCP port; the access options come all or none, the audience tag
# is 64 lowercase hex, some login is left, and plain HTTP is only on a loopback listen; no value took in the comment
# after it; the binary runs and is the pinned version (that it is
# the pinned binary, its sha256, is the generic fetch check); the init script is executable (a site's own module's
# files are laid 0644, and perms keeps its exec bit); the config has its local mode and the [vms] render.sh
# appends, and carries the site's choices ([tls] with tls on and none with it off, [access] enabled with the access
# options); root's crontab has the health lines (SMART every 30 minutes, the report every minute without it; with smart off, the
# report line alone and no line that reads SMART).
# shellcheck shell=sh disable=SC2154 # OPT_*, R and M come from the engine (mod_checks)
# uncommented OPTION VALUES ERE: fail on the first of VALUES (one per line) that ERE matches
uncommented() {
	_m=$(printf '%s\n' "$2" | grep -Em1 "$3") && fail "$1 '$_m' holds a #: a comment goes on a line of its own"
}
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
	# system.conf has no comment after a value: one there is in the value, and a protected VM or an email then matches
	# nothing. In a folder's name a # is legal, so there its sign is one between blanks or after two ("isos #2" passes);
	# towerui acts on no VM with a # in its name, so there any # is one; an email holds no blank, so there any # after one.
	uncommented isos "$OPT_isos" '[[:blank:]]#[[:blank:]]|[[:blank:]]{2}#'
	uncommented protected "$OPT_protected" '#'
	uncommented access-emails "$OPT_access_emails" '[[:blank:]]#'
	_v=$(sed -n 's/^version[[:space:]]*=[[:space:]]*//p' "$M/module.conf" | head -n 1)
	[ -n "$_v" ] || fail "no version in the module.conf"
	[ ! -x "$R/usr/local/bin/towerui" ] || [ "$("$R/usr/local/bin/towerui" version 2>&1)" = "$_v" ] ||
		fail "towerui version is not $_v"
	{ [ -f "$R/etc/init.d/towerui" ] && [ -x "$R/etc/init.d/towerui" ]; } ||
		fail "etc/init.d/towerui is not an executable file (its perms line: 0755 /etc/init.d/towerui)"
	_c=$R/etc/towerui/config.toml
	_m=$(has "$_c" '^mode = "local"' '^\[vms\]$' '^isos = "/') ||
		fail "etc/towerui/config.toml lacks: $_m"
	# the rendered config carries the site's choices: [tls] with tls on and none with it off; with the access options,
	# an [access] table that enables them
	if [ "$OPT_tls" = off ]; then
		! grep -qx '\[tls\]' "$_c" 2> /dev/null || fail "tls is off, but etc/towerui/config.toml has a [tls] table"
	else
		grep -qx '\[tls\]' "$_c" 2> /dev/null || fail "tls is on, but etc/towerui/config.toml has no [tls] table"
	fi
	if [ "$_n" -eq 3 ]; then
		sed -n '/^\[access\]$/,/^\[/p' "$_c" 2> /dev/null | grep -Eq '^enabled[[:space:]]*=[[:space:]]*true([[:space:]]|#|$)' ||
			fail "the access options are given, but etc/towerui/config.toml has no [access] table with enabled = true"
	fi
	if [ "$OPT_smart" = off ]; then
		# no line may read SMART: no 30-minute cache line, no cached file added to the report
		_m=$(has "$R/etc/crontabs/root" '^\* \* \* \* \* .*TH_BYID=/nonexistent /usr/local/bin/tower-health once \| grep -vx end ') ||
			fail "root's crontab lacks the health line: $_m"
		! grep -v '^#' "$R/etc/crontabs/root" 2> /dev/null | grep -Eq '^\*/30[[:space:]]|/run/towerui/smart' ||
			fail "smart is off, but root's crontab has a line that reads SMART"
	else
		_m=$(has "$R/etc/crontabs/root" '^\*/30 \* \* \* \* .*/tower-health once \| grep "\^smart " > /run/towerui/\.smart;' \
			'^\* \* \* \* \* .*TH_BYID=/nonexistent /usr/local/bin/tower-health once \| grep -vx end ') ||
			fail "root's crontab lacks the health line: $_m"
	fi
}
