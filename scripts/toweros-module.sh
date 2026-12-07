#!/usr/bin/env bash
# toweros-module.sh REPO VERSION BINARY OUT — towerui's towerOS module for one release, as a tarball: the files of
# deploy/toweros/towerui under towerui/, with module.conf's @REPO@ (owner/name on GitHub), @VERSION@ (the tag) and
# @SHA256@ (BINARY's, the release's towerui-linux-amd64) filled in. It unpacks into a towerOS site's modules dir
# (tar -xzf OUT -C sites/<name>/modules). The release workflow runs it before SHA256SUMS is written, so the tarball
# is in it too. Byte-for-byte the same for the same inputs (sorted names, root's ownership, the commit's time when in
# git, else the epoch).
set -euo pipefail
cd "$(dirname "$0")/.."
[ $# -eq 4 ] || { echo "usage: $0 REPO VERSION BINARY OUT" >&2; exit 2; }
repo=$1 version=$2 binary=$3 out=$4
[[ $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || { echo "$0: REPO '$repo' is not owner/name" >&2; exit 2; }
[[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+([.+-][0-9A-Za-z.+-]*)?$ ]] || { echo "$0: VERSION '$version' is not a vX.Y.Z tag" >&2; exit 2; }
[ -f "$binary" ] || { echo "$0: $binary: no such file" >&2; exit 2; }
sum=$(sha256sum "$binary" | cut -d' ' -f1)

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp -a deploy/toweros/towerui "$work/towerui"
sed -i -e "s|@REPO@|$repo|g" -e "s|@VERSION@|$version|g" -e "s|@SHA256@|$sum|g" "$work/towerui/module.conf"
if grep -rn '@[A-Z0-9]*@' "$work/towerui"; then
	echo "$0: a placeholder is left (above)" >&2
	exit 1
fi
mtime=$(git log -1 --format=@%ct 2> /dev/null || echo @0)
mkdir -p "$(dirname "$out")"
tar -C "$work" --sort=name --owner=0 --group=0 --numeric-owner --mode=u+rwX,go+rX,go-w --mtime="$mtime" -cf - towerui | gzip -n > "$out"
echo "$out: towerui $version, towerui-linux-amd64 $sum"
