#!/bin/sh
# shots.sh DIR TAG WIDTH PAGE...: dump the fixture pages into DIR (an absolute path) and screenshot
# each PAGE at WIDTH as DIR/PAGE-TAG-WIDTH.png with headless Chrome in docker: CHROME_IMAGE is an
# image that has Chrome, CHROME_BIN its path in the image (default chrome); DIR is mounted at /s.
set -e
dir=$1 tag=$2 w=$3; shift 3
: "${CHROME_IMAGE:?set CHROME_IMAGE to a docker image with headless Chrome (and CHROME_BIN to its path in it)}"
cd "$(dirname "$0")/.."
TOWERUI_DUMP=$dir go test ./internal/web/ -run TestDumpPages >/dev/null
sed -i 's#/static/[a-z0-9]*/#static/#g; s#"/static/#"static/#g' "$dir"/*.html
cp -r internal/web/static/. "$dir/static/"
for p in "$@"; do
  docker run --rm -v "$dir":/s:rw -w /s --entrypoint "${CHROME_BIN:-chrome}" "$CHROME_IMAGE" \
    --headless=new --no-sandbox --disable-gpu --hide-scrollbars --window-size="$w",900 --screenshot="/s/$p-$tag-$w.png" "file:///s/$p.html" 2>/dev/null
done
