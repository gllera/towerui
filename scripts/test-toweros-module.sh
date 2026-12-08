#!/usr/bin/env bash
# test-toweros-module.sh TOWEROS — towerui's towerOS module under towerOS's own module engine, from TOWEROS, a
# towerOS tree (a checkout, or `git archive` of one). The module is packaged as a release packages it
# (scripts/toweros-module.sh, with a binary built here); then deploy/toweros/module.test.sh runs in Tower's userland
# (scripts/toweros-test.Dockerfile's image) as root, with no network: a site's [module towerui] validated
# (mod_decls, sc_validate), applied into a BusyBox root (mod_apply as layer-build applies a site's own module, plain:
# its files 0644 but what its perms sets; the binary copied where its [fetch] puts it, render.sh run in the chroot),
# checked (mod_checks), and the init script's start_pre and stop_post run under BusyBox ash with zfs and mount stubbed.
# Not part of check.sh: it needs a towerOS tree.
set -euo pipefail
cd "$(dirname "$0")/.."
tos=$(cd "${1:?usage: $0 TOWEROS (a towerOS tree)}" && pwd)
[ -f "$tos/rootfs/usr/lib/toweros/modules.sh" ] || { echo "$0: $tos has no rootfs/usr/lib/toweros/modules.sh" >&2; exit 2; }
dockerfile=scripts/toweros-test.Dockerfile
image=towerui-toweros-test:$(sha256sum "$dockerfile" | cut -c1-12)
if ! docker image inspect "$image" >/dev/null 2>&1; then
  echo "test-toweros-module: building $image"
  docker build -q -t "$image" - <"$dockerfile" >/dev/null
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=v0.0.0-module" \
  -o "$work/towerui-linux-amd64" ./cmd/towerui
scripts/toweros-module.sh example/towerui v0.0.0-module "$work/towerui-linux-amd64" "$work/module.tar.gz" >/dev/null
docker run --rm --network none --user 0:0 -v "$tos:/t:ro" -v "$work:/m:ro" \
  -v "$PWD/deploy/toweros/testdata:/d:ro" -v "$PWD/deploy/toweros/module.test.sh:/module.test.sh:ro" "$image" sh /module.test.sh
