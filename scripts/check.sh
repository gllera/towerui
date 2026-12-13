#!/usr/bin/env bash
# check.sh — the gate a build passes before it ships: golangci-lint with the committed
# .golangci.yml (go vet's analyzers among its linters), under which the tree has no issue so that
# any new one fails, every test under the race detector, and the tower, web and runner tests in
# Tower's own userland (scripts/test-toweros.sh) when docker answers, run alongside the race tests;
# without docker those are skipped, and the last line says so. Lint goes first, as it takes seconds
# and the tests do not. deploy.sh runs it on the tree it builds and the release workflow before it
# builds. A failing step is named, and lint failing stops it before the tests.
set -euo pipefail
cd "$(dirname "$0")/.."
step() {
  "$@" || { echo "check: FAIL: $* (${SECONDS}s)" >&2; exit 1; }
}
# The release lints with the golangci-lint release.yml pins: another version can report other
# issues, so a difference is told here, though it fails nothing.
pinned=$(sed -n 's/.*golangci-lint@v\([0-9][0-9.]*\).*/\1/p' .github/workflows/release.yml | head -n 1)
if have=$(golangci-lint --version 2>/dev/null); then
  have=$(printf '%s\n' "$have" | sed -n 's/^golangci-lint has version v\{0,1\}\([0-9][0-9.]*\) .*/\1/p')
  if [ "$have" != "$pinned" ]; then
    echo "check: WARNING: golangci-lint here is ${have:-a build that prints no version}, release.yml pins ${pinned:-none}: the release may report other issues" >&2
  fi
fi
step golangci-lint run ./...
# Tower's userland runs alongside the race tests: each is its own process, so the gate takes the
# longer of the two. The userland's output is kept and shown once both are done, so the two do not
# interleave, and a failure of either fails the gate.
userland_pid=
if docker info >/dev/null 2>&1; then
  userland=$(mktemp)
  scripts/test-toweros.sh >"$userland" 2>&1 &
  userland_pid=$!
  # An interrupt stops the userland run too, with TERM: a background job of a script ignores INT.
  trap 'kill "$userland_pid" 2>/dev/null || true; wait "$userland_pid" 2>/dev/null || true; rm -f "$userland"; exit 130' INT TERM
  trap 'rm -f "$userland"' EXIT
fi
race_rc=0 userland_rc=0
go test -race ./... || race_rc=$?
if [ -n "$userland_pid" ]; then
  wait "$userland_pid" || userland_rc=$?
  cat "$userland"
fi
[ "$race_rc" = 0 ] || { echo "check: FAIL: go test -race ./... (${SECONDS}s)" >&2; exit 1; }
[ "$userland_rc" = 0 ] || { echo "check: FAIL: scripts/test-toweros.sh (${SECONDS}s)" >&2; exit 1; }
if [ -n "$userland_pid" ]; then
  echo "check: lint, tests under -race and Tower's userland passed (${SECONDS}s)"
else
  echo "check: SKIPPED the tests in Tower's userland: docker is not available" >&2
  echo "check: lint and tests under -race passed; Tower's userland was not tested (${SECONDS}s)"
fi
