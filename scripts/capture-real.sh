#!/usr/bin/env bash
# capture-real.sh — record Tower's real output for the replay tests with towerui's own read
# commands (read-only) into internal/tower/testdata/real/calls.json. Run it from a box with SSH to Tower; any flags
# go to towerui-capture (-addr, -user, -key, -known-hosts: go run ./cmd/towerui-capture -h).
#
# A capture whose sections failed on Tower still writes the file (what Tower printed is what a
# parser has to learn) and exits 1: the reminder to read it follows whenever this run wrote it,
# and the script exits with the capture's status.
set -euo pipefail
cd "$(dirname "$0")/.."
out=internal/tower/testdata/real
# the file as it stands: its size, mtime and checksum (a write lands in the same file, and the
# clock that stamps it is too coarse to order a write against a marker made just before)
seen() { if [ -f "$out/calls.json" ]; then stat -c '%s %y' "$out/calls.json"; cksum <"$out/calls.json"; fi; }
before=$(seen)
rc=0
go run ./cmd/towerui-capture -out "$out" "$@" || rc=$?
if [ -f "$out/calls.json" ] && [ "$(seen)" != "$before" ]; then
  echo "read $out/calls.json before committing it: it holds Tower's account names and uids, share names, smb.conf text and NFS clients"
fi
exit "$rc"
