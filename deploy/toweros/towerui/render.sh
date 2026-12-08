# render.sh, towerui's towerOS module: runs in the chroot (LAYER=/) with OPT_* (a list, one value per line). Edits the
# template's own tables in place, so a site that gives none of listen, tls, password and access-* gets the template as
# it is: listen replaces the listen line; tls off drops [tls]; password off makes [password] enabled = false with no
# hash_file. Appends [access] (when access-team is given: enabled, team, aud, emails, each a TOML basic string) and
# [vms] to etc/towerui/config.toml, each value a TOML basic string (\ and " escaped), protected
# only when the site gives one (else towerui's default); and to etc/crontabs/root the health report's two lines, each
# under flock -n (a slow run is skipped, never stacked). Every 30 minutes, tower-health once's smart lines into
# /run/towerui/smart; every minute, tower-health once with TH_BYID at no directory (it lists no disk, so it runs no
# smartctl), those cached smart lines added before its end line, into /run/towerui by a rename, so towerui never reads
# half a report. SMART is read no more often than tower-health stream reads it (TH_SMART_EVERY, 1800 s): smartctl -n
# standby leaves a sleeping disk alone, but a read of an idle one loads its heads, and one every minute would keep a
# disk that spins down after some quiet minutes from ever reaching standby. With smart = off there is no 30-minute
# line and no cache: the minute line writes the report without SMART and adds nothing, so no line runs smartctl. The crontab is made 0600 when missing.
# Exit 0 done, 1 failed.
# shellcheck shell=sh disable=SC2154 # OPT_* come from the engine
f=$LAYER/etc/towerui/config.toml
c=$LAYER/etc/crontabs/root
q() { printf '"%s"' "$(printf '%s' "$1" | sed 's/[\\"]/\\&/g')"; }
# edit SED-ARGS: sed over the config, in place by a temporary file
edit() { sed "$@" "$f" > "$f.new" && mv "$f.new" "$f"; }
[ -z "$OPT_listen" ] || edit "s|^listen = .*|listen = $(q "$OPT_listen")|" || exit 1
[ "$OPT_tls" != off ] || edit '/^\[tls\]$/,/^$/d' || exit 1
[ "$OPT_password" != off ] || edit '/^\[password\]$/,/^$/{/^hash_file = /d;s/^enabled = true/enabled = false/;}' || exit 1
e=
while IFS= read -r v; do
	[ -n "$v" ] || continue
	e="${e:+$e, }$(q "$v")"
done <<EOV
$OPT_access_emails
EOV
l=
while IFS= read -r v; do
	[ -n "$v" ] || continue
	l="${l:+$l, }$(q "$v")"
done <<EOV
$OPT_protected
EOV
{
	[ -z "$OPT_access_team" ] || printf '[access]\nenabled = true\nteam = %s\naud = %s\nemails = [%s]\n\n' \
		"$(q "$OPT_access_team")" "$(q "$OPT_access_aud")" "$e"
	printf '[vms]\nisos = %s\n' "$(q "$OPT_isos")"
	[ -z "$l" ] || printf 'protected = [%s]\n' "$l"
} >> "$f" || exit 1
r=/run/towerui
h=/usr/local/bin/tower-health
[ -f "$c" ] || { : > "$c" && chmod 0600 "$c" || exit 1; }
if [ "$OPT_smart" = off ]; then
	{
		printf '%s\n' '# towerui (its towerOS module): the health report its overview shows, every minute, without SMART (smart = off).'
		printf '*\t*\t*\t*\t*\t%s\n' "mkdir -p $r && flock -n $r/health.lock sh -c 'TH_BYID=/nonexistent $h once | grep -vx end > $r/.tower-health.report && echo end >> $r/.tower-health.report && mv $r/.tower-health.report $r/tower-health.report'"
	} >> "$c" || exit 1
else
	{
		printf '%s\n' '# towerui (its towerOS module): the health report its overview shows, every minute, without SMART;' \
			'# its smart lines are read every 30 minutes, as tower-health stream reads them, and added from /run/towerui/smart.'
		printf '*/30\t*\t*\t*\t*\t%s\n' "mkdir -p $r && flock -n $r/smart.lock sh -c '$h once | grep \"^smart \" > $r/.smart; mv $r/.smart $r/smart'"
		printf '*\t*\t*\t*\t*\t%s\n' "mkdir -p $r && flock -n $r/health.lock sh -c 'TH_BYID=/nonexistent $h once | grep -vx end > $r/.tower-health.report && { cat $r/smart 2> /dev/null; echo end; } >> $r/.tower-health.report && mv $r/.tower-health.report $r/tower-health.report'"
	} >> "$c" || exit 1
fi
