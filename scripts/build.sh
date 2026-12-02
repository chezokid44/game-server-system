#!/usr/bin/env bash
# Cross-compiles gsagent for Windows and Linux into dist/: one archive per
# platform (program, install script, docs), .deb packages and SHA256SUMS.
# Usage: scripts/build.sh v1.0.0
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
    cp packaging/windows/install.ps1 packaging/windows/install.cmd "$dir/"
    (cd dist && zip -qr "${name}.zip" "$name")
  else
    cp packaging/linux/install.sh "$dir/"
    chmod 0755 "$dir/install.sh" "$dir/$exe"
    tar -C dist -czf "dist/${name}.tar.gz" "$name"
    if command -v dpkg-deb >/dev/null; then
      scripts/build-deb.sh "$VERSION" "$arch" "$dir/$exe" dist >/dev/null
    fi
  fi
  rm -rf "$dir"
done
(cd dist && sha256sum *.zip *.tar.gz $(ls *.deb 2>/dev/null) > SHA256SUMS)
ls -l dist
