#!/usr/bin/env bash
# check.sh — the gate a build passes before it ships: golangci-lint with the committed
# .golangci.yml (go vet's analyzers among its linters), under which the tree has no issue so that
# any new one fails, every test under the race detector, and the tower, web and runner tests in
# Tower's own userland (scripts/test-toweros.sh) when docker answers; without it those are skipped,
# and the last line says so. Lint goes first, as it takes seconds and the tests do not. deploy.sh
# runs it on the tree it builds and the release workflow before it builds. The first step that
# fails stops it and is named.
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
step go test -race ./...
if docker info >/dev/null 2>&1; then
  step scripts/test-toweros.sh
  echo "check: lint, tests under -race and Tower's userland passed (${SECONDS}s)"
else
  echo "check: SKIPPED the tests in Tower's userland: docker is not available" >&2
  echo "check: lint and tests under -race passed; Tower's userland was not tested (${SECONDS}s)"
fi
