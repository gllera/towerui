# The userland the shell towerui sends to Tower runs in: towerOS is Alpine 3.24 with BusyBox 1.37
# (ash, sed, awk, find, grep, flock) and GNU coreutils 9.11, the versions in towerOS's package list
# (toweros docs/facts/packages.md). scripts/test-toweros.sh builds this once and tags it by this
# file's hash, so moving a pin builds a new image. Move the pins when towerOS moves. busybox is
# the base image's own build, so its revision holds; coreutils comes from the repository, which
# keeps only its latest revision, so it is pinned to 9.11 whatever Alpine's revision of it.
FROM alpine:3.24.2
RUN apk add --no-cache busybox=1.37.0-r31 coreutils~9.11
