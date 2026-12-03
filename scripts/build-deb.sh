#!/usr/bin/env bash
# Builds a .deb from a compiled Linux binary.
# Usage: scripts/build-deb.sh VERSION ARCH BINARY OUTDIR   (ARCH: amd64 or arm64)
set -euo pipefail
VERSION="$1"; ARCH="$2"; BINARY="$3"; OUT="$4"
cd "$(dirname "$0")/.."
debver="${VERSION#v}"
[[ "$debver" =~ ^[0-9] ]] || debver="0.0.0~${debver}"
root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT
chmod 0755 "$root"
install -D -m 0755 "$BINARY" "$root/usr/bin/gsagent"
install -d "$root/usr/share/doc/gsagent"
cp README.md LICENSE docs/*.md "$root/usr/share/doc/gsagent/"
install -d "$root/DEBIAN"
install -m 0755 packaging/deb/postinst packaging/deb/prerm "$root/DEBIAN/"
size=$(du -sk "$root/usr" | cut -f1)
cat > "$root/DEBIAN/control" <<CONTROL
Package: gsagent
Version: ${debver}
Architecture: ${ARCH}
Maintainer: Game Server System <noreply@users.noreply.github.com>
Installed-Size: ${size}
Depends: ca-certificates
Section: games
Priority: optional
Homepage: https://github.com/chezokid44/game-server-system
Description: Game Server Agent: run and manage dedicated game servers
 Installs, runs and monitors dedicated game servers (Minecraft, OpenTTD and
 others through templates) with an admin web panel, save uploads, and
 private networking through Tailscale, NetBird or a VPS relay so nothing
 needs to be exposed from a home network.
CONTROL
dpkg-deb --root-owner-group -Zxz --build "$root" "$OUT/gsagent_${debver}_${ARCH}.deb" >/dev/null
echo "$OUT/gsagent_${debver}_${ARCH}.deb"
