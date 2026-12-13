#!/usr/bin/env bash
# test-toweros.sh — run the tower, web and runner tests in Tower's own userland: BusyBox ash,
# sed, awk, find, grep and flock plus GNU coreutils, at the versions scripts/toweros-test.Dockerfile
# pins, as root, rather than this box's dash and GNU tools, since the shell those packages send to
# Tower runs there. The tests are built here as static binaries; each runs in a container with no
# network, from its package directory, the tree mounted read-only.
#
# The image comes from scripts/toweros-test.Dockerfile, built the first time (apk needs the network
# then) and kept under a tag that follows the file's content.
set -euo pipefail
cd "$(dirname "$0")/.."
dockerfile=scripts/toweros-test.Dockerfile
image=towerui-toweros-test:$(sha256sum "$dockerfile" | cut -c1-12)
if ! docker image inspect "$image" >/dev/null 2>&1; then
  echo "test-toweros: building $image"
  docker build -q -t "$image" - <"$dockerfile" >/dev/null
fi
bins=$(mktemp -d)
trap 'rm -rf "$bins"' EXIT
# one binary per package, named <package>.test; the three run at once, and as with go test a
# package's output is shown only when it fails
CGO_ENABLED=0 go test -c -o "$bins/" ./internal/tower ./internal/web ./internal/runner
declare -A pid
# An interrupt ends the three docker clients, which pass the signal on to their containers (--rm
# removes them).
trap 'kill "${pid[@]}" 2>/dev/null || true; wait; exit 130' INT TERM
for p in tower web runner; do
  docker run --rm --network none --user 0:0 -v "$PWD:/src:ro" -v "$bins:/bins:ro" \
    -w "/src/internal/$p" "$image" "/bins/$p.test" >"$bins/$p.log" 2>&1 &
  pid[$p]=$!
done
failed=
for p in tower web runner; do
  if wait "${pid[$p]}"; then
    echo "test-toweros: ok   internal/$p"
  else
    cat "$bins/$p.log" >&2
    echo "test-toweros: FAIL internal/$p" >&2
    failed="$failed $p"
  fi
done
if [ -n "$failed" ]; then
  echo "test-toweros: failed under Tower's userland:$failed (${SECONDS}s)" >&2
  exit 1
fi
echo "test-toweros: all passed under Tower's userland (${SECONDS}s)"
