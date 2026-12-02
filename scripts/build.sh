#!/usr/bin/env bash
# Cross-compiles gsagent for Windows and Linux into dist/.
# Usage: scripts/build.sh v0.1.0
set -euo pipefail
VERSION="${1:-dev}"
cd "$(dirname "$0")/.."
rm -rf dist && mkdir -p dist
for target in linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  os="${target%/*}"; arch="${target#*/}"
  name="gsagent-${VERSION}-${os}-${arch}"
  dir="dist/${name}"
  mkdir -p "$dir"
  exe="gsagent"; [ "$os" = windows ] && exe="gsagent.exe"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X main.version=${VERSION}" -o "$dir/$exe" ./cmd/gsagent
  cp README.md LICENSE "$dir/"
  cp -r docs "$dir/docs"
  if [ "$os" = windows ]; then
    (cd dist && zip -qr "${name}.zip" "$name")
  else
    tar -C dist -czf "dist/${name}.tar.gz" "$name"
  fi
  rm -rf "$dir"
done
(cd dist && sha256sum *.zip *.tar.gz > SHA256SUMS)
ls -l dist
