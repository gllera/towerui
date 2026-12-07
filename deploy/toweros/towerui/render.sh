# render.sh, towerui's towerOS module: runs in the chroot (LAYER=/) with OPT_isos and OPT_protected (a list, one VM
# per line). Appends [vms] to etc/towerui/config.toml, each value a TOML basic string (\ and " escaped), protected
# only when the site gives one (else towerui's default); and to etc/crontabs/root the health report's line: every
# minute, under flock -n (a slow run is skipped, never stacked), tower-health once into /run/towerui by a rename, so
# towerui never reads half a report. The crontab is made 0600 when missing. Exit 0 done, 1 failed.
# shellcheck shell=sh disable=SC2154 # OPT_* come from the engine
f=$LAYER/etc/towerui/config.toml
c=$LAYER/etc/crontabs/root
q() { printf '"%s"' "$(printf '%s' "$1" | sed 's/[\\"]/\\&/g')"; }
l=
while IFS= read -r v; do
	[ -n "$v" ] || continue
	l="${l:+$l, }$(q "$v")"
done <<EOV
$OPT_protected
EOV
{
	printf '[vms]\nisos = %s\n' "$(q "$OPT_isos")"
	[ -z "$l" ] || printf 'protected = [%s]\n' "$l"
} >> "$f" || exit 1
r=/run/towerui
[ -f "$c" ] || { : > "$c" && chmod 0600 "$c" || exit 1; }
printf '# towerui (its towerOS module): the health report its overview shows, every minute.\n*\t*\t*\t*\t*\t%s\n' \
	"mkdir -p $r && flock -n $r/health.lock sh -c '/usr/local/bin/tower-health once > $r/.tower-health.report && mv $r/.tower-health.report $r/tower-health.report'" >> "$c" || exit 1
