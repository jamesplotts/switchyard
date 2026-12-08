#!/usr/bin/env bash
set -euo pipefail

VERSION="${1:-0.1.0}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DIST="$ROOT/dist"

rm -rf "$DIST"
mkdir -p "$DIST"

build() {
  local goos="$1"
  local goarch="$2"
  local ext="$3"
  local extra_ld="$4"
  local out="$DIST/switchyard-${VERSION}-${goos}-${goarch}${ext}"
  echo "Building $out ..."
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -C "$ROOT" -trimpath \
    -ldflags "-s -w -X main.version=${VERSION} ${extra_ld}" \
    -o "$out" .
}

# Windows uses -H=windowsgui so double-clicking opens the browser cleanly without a black console window.
build windows amd64 ".exe" "-H=windowsgui"
build windows arm64 ".exe" "-H=windowsgui"
build linux   amd64 ""     ""
build linux   arm64 ""     ""
build darwin  amd64 ""     ""
build darwin  arm64 ""     ""

echo "Packaging release archives..."
(
  cd "$DIST"
  for f in switchyard-*-linux-* switchyard-*-darwin-*; do
    tar -czf "${f}.tar.gz" "$f"
  done
  if command -v zip >/dev/null 2>&1; then
    for f in switchyard-*-windows-*.exe; do
      zip -q "${f%.exe}.zip" "$f"
    done
  fi
)

echo "Done! Artifacts in $DIST:"
ls -lh "$DIST"
