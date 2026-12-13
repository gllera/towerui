#!/usr/bin/env bash
# deploy.sh [--ref REF] HOST — check (scripts/check.sh), cross-build towerui here and install it
# on HOST, an ssh destination, through towerui-update --from, then verify the service. About half a
# minute, against the minutes a GitHub release takes to build and come back down.
#
# The version baked in is `git describe --tags --dirty`, so an untagged build reports where it came
# from (v0.6.12-1-gabc1234, or v0.6.12-dirty). --ref builds a tag or commit as it is in git, so
# `deploy.sh --ref v0.6.12` ships exactly that release. Push the tag afterwards for the record.
#
# A build that does not serve (the service is not active, the login page at the config's listen
# address does not answer 200 over HTTPS or HTTP, or another version is running), or that
# towerui-update fails on once it has installed it, is undone at once with towerui-update
# --rollback. A failed `towerui check` leaves the build installed: it fails on Tower's state (a
# reboot, one VM that cannot be read) as readily as on the build's, so it shows its ERROR lines and
# the rollback is the operator's call.
set -euo pipefail
cd "$(dirname "$0")/.."
ref=
if [ "${1:-}" = --ref ]; then ref=${2:?--ref needs a tag or commit}; shift 2; fi
if [ $# -ne 1 ]; then echo "usage: deploy.sh [--ref REF] HOST" >&2; exit 2; fi
host=$1

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
src=.
if [ -n "$ref" ]; then
  src=$work/src
  mkdir "$src"
  git archive "$ref" | tar -x -C "$src"
  version=$(git describe --tags --always "$ref")
else
  version=$(git describe --tags --dirty --always)
fi
# against the remote-tracking branches as of the last fetch; nothing is fetched
if [ -z "$(git branch -r --contains "${ref:-HEAD}")" ]; then
  echo "deploy: warning: $(git rev-parse --short "${ref:-HEAD}^{commit}") is on no remote branch; push it for the record" >&2
fi

case $(ssh -o BatchMode=yes "$host" uname -m) in
  aarch64) arch=arm64 ;;
  x86_64) arch=amd64 ;;
  *) echo "deploy: unsupported arch on $host" >&2; exit 1 ;;
esac

echo "deploy: $version for linux/$arch to $host"
# The tree's own gate, scripts/check.sh, or in a tree older than it (--ref of an earlier tag) the
# vet and tests that were the gate then. Its output goes to a log, as go test writes the failures
# to stdout: on a failure all of it but the passing packages' summary lines is shown, on a pass only
# check's own lines, which say what it skipped.
gate='go vet ./... && go test ./...'
if [ -f "$src/scripts/check.sh" ]; then gate=scripts/check.sh; fi
if ! (cd "$src" && eval "$gate") >"$work/check.log" 2>&1; then
  grep -v -E '^(ok|\?) ' "$work/check.log" >&2 || true
  echo "deploy: the checks failed; nothing shipped" >&2
  exit 1
fi
grep '^check: ' "$work/check.log" || true
dist=$work/dist
mkdir "$dist"
(cd "$src" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath \
  -ldflags "-s -w -X main.version=$version" -o "$dist/towerui-linux-$arch" ./cmd/towerui)
# The updater is deploy tooling, so it ships from this checkout even when --ref builds an older
# tree; the unit file belongs to the build it serves.
cp deploy/towerui-update "$dist/" && cp "$src/deploy/towerui.service" "$dist/"

remote=$(ssh -o BatchMode=yes "$host" mktemp -d /tmp/towerui-deploy.XXXXXX)
scp -q "$dist"/* "$host:$remote/"

# serving VERSION: exit 0 when the login page answers 200, VERSION is the build installed and the
# service is active; otherwise the reason and exit 3, the build's own failure. Any other exit
# (255 is ssh's) means the host could not be asked.
serving() {
  ssh -o BatchMode=yes "$host" "want='$1'"'
    # the listen address of the config (127.0.0.1:8095, the default, when it names none; loopback
    # for one that names a port alone)
    addr=$(sed -n "s/^listen *= *\"\([^\"]*\)\".*/\1/p" ~/.config/towerui/config.toml)
    case $addr in ""|:*) addr=127.0.0.1${addr:-:8095} ;; esac
    # the service was restarted a moment ago: give it up to 5 s to listen (curl prints 000 for a
    # refused connection). HTTPS first, for a towerui that serves it itself ([tls], a certificate
    # of its own or self-signed, hence -k), then HTTP, which a TLS listener answers with 400.
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      code=$(curl -gks -o /dev/null -w "%{http_code}" "https://$addr/login")
      [ "$code" = 200 ] || code=$(curl -gs -o /dev/null -w "%{http_code}" "http://$addr/login")
      [ "$code" = 200 ] && break
      sleep 0.5
    done
    [ "$code" = 200 ] || { echo "deploy: login answered $code" >&2; exit 3; }
    v=$(~/.local/bin/towerui version)
    [ "$v" = "$want" ] || { echo "deploy: running $v, expected $want" >&2; exit 3; }
    systemctl --user is-active --quiet towerui || { echo "deploy: service not active" >&2; exit 3; }
  '
}
# rollback puts back, with towerui-update --rollback, the build and unit this install replaced,
# says which build serves now, and exits 1.
rollback() {
  local prev
  prev=$(ssh -o BatchMode=yes "$host" '"$HOME/.local/bin/towerui-update" --rollback >&2 && "$HOME/.local/bin/towerui" version') ||
    { echo "deploy: the rollback failed; $version stays installed" >&2; exit 1; }
  if serving "$prev"; then
    echo "deploy: rolled back to $prev" >&2
  else
    echo "deploy: rolled back to $prev, which does not serve either" >&2
  fi
  exit 1
}

# towerui-update says what failed, and prints $placed once it has put the new build in place. A
# failure after that line (the updater cannot install itself, the build cannot report its version,
# or the unit's update, its reload or the restart fails) is undone as a build that does not serve
# is; before it, the installed build is untouched, and a rollback would go back past it. The line
# decides, not a comparison of the shipped build with the installed one: a redeploy of the
# installed build matches it before the swap too. When ssh itself fails (255) before the line came,
# the swap may have happened unseen: that is said. rc is ssh's own status, since under pipefail the
# pipeline's is tee's when tee alone fails (a local write error) and a good install would look
# failed; and when tee failed, the line may have come without being kept here, so that is said as
# for 255.
placed='towerui-update: the new build is in place'
rc=0 teerc=0
ssh -o BatchMode=yes "$host" "bash '$remote/towerui-update' --from '$remote' && rm -rf '$remote'" | tee "$work/install.out" ||
  { rc=${PIPESTATUS[0]} teerc=${PIPESTATUS[1]}; }
if [ "$rc" != 0 ]; then
  ssh -o BatchMode=yes "$host" "rm -rf '$remote'" || true
  if grep -sqxF "$placed" "$work/install.out"; then
    echo "deploy: the install on $host failed (exit $rc) once $version was in place; rolling back" >&2
    rollback
  elif [ "$rc" = 255 ]; then
    echo "deploy: the install on $host failed (exit 255, ssh's), and whether $version is in place could not be told: ssh $host .local/bin/towerui version says, and .local/bin/towerui-update --rollback puts the previous build back" >&2
  elif [ "$teerc" != 0 ]; then
    echo "deploy: the install on $host failed (exit $rc), and whether $version is in place could not be told, as its output could not be kept here (tee exit $teerc): ssh $host .local/bin/towerui version says, and .local/bin/towerui-update --rollback puts the previous build back" >&2
  else
    echo "deploy: the install on $host failed (exit $rc) before $version was in place; nothing to roll back" >&2
  fi
  exit 1
fi

rc=0
serving "$version" || rc=$?
if [ "$rc" = 3 ]; then
  echo "deploy: $version does not serve; rolling back" >&2
  rollback
elif [ "$rc" != 0 ]; then
  echo "deploy: could not verify $version on $host (exit $rc); nothing rolled back" >&2
  exit 1
fi

# The read-only check against Tower, as the smoke test does. It fails on Tower's state as readily
# as on the build's, so a failure shows its ERROR lines and leaves the build installed.
ssh -o BatchMode=yes "$host" '
  set -e
  set -a; . ~/.config/towerui/env; set +a
  out=$(~/.local/bin/towerui check) || { printf "%s\n" "$out" | grep "^ERROR" >&2; exit 1; }
  echo "deploy: '"$version"' live on $(hostname), login 200, service active, check ok"
' || {
  echo "deploy: towerui check failed; $version stays installed (ssh $host .local/bin/towerui-update --rollback puts the previous build back)" >&2
  exit 1
}
