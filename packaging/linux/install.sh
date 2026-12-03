#!/bin/sh
# Game Server Agent installer for Linux (systemd).
#
# Run it from the unpacked release folder:
#   sudo ./install.sh                 asks what this machine is for
#   sudo ./install.sh --role agent    game server machine (game servers + web panel)
#   sudo ./install.sh --role relay    VPS relay
#   sudo ./install.sh --role panel    web panel only (for agents on other machines)
#
# Other options:
#   --listen ADDR    address the service listens on, e.g. 0.0.0.0:8650 to open
#                    the panel from other computers on your network
#   --user NAME      account that runs the service (default gsagent; "root" runs
#                    it as root, which lets the panel control Tailscale/NetBird
#                    without extra setup)
#   --version vX.Y.Z download this release instead of using the gsagent file
#                    next to this script (set GSAGENT_GITHUB_TOKEN while the
#                    repository is private)
#   --uninstall      remove the services and the program, keep the data
#
# Running it again updates gsagent and keeps all settings and servers.
set -eu

REPO="${GSAGENT_UPDATE_REPO:-chezokid44/game-server-system}"
BIN=/usr/local/bin/gsagent
DATA=/var/lib/gsagent
ROLE=""
LISTEN=""
SVC_USER=gsagent
VERSION=""
UNINSTALL=0

die() { echo "error: $*" >&2; exit 1; }

if [ "$(id -u)" -ne 0 ]; then
  command -v sudo >/dev/null 2>&1 || die "run this as root"
  echo "Root rights are needed; asking sudo..."
  exec sudo -E sh "$0" "$@"
fi

while [ $# -gt 0 ]; do
  case "$1" in
    --role) ROLE="${2:-}"; shift 2 ;;
    --role=*) ROLE="${1#*=}"; shift ;;
    --listen) LISTEN="${2:-}"; shift 2 ;;
    --listen=*) LISTEN="${1#*=}"; shift ;;
    --user) SVC_USER="${2:-}"; shift 2 ;;
    --user=*) SVC_USER="${1#*=}"; shift ;;
    --version) VERSION="${2:-}"; shift 2 ;;
    --version=*) VERSION="${1#*=}"; shift ;;
    --data) DATA="${2:-}"; shift 2 ;;
    --data=*) DATA="${1#*=}"; shift ;;
    --uninstall) UNINSTALL=1; shift ;;
    -h|--help) sed -n '2,24p' "$0"; exit 0 ;;
    *) die "unknown option $1 (see --help)" ;;
  esac
done

[ -d /run/systemd/system ] || die "systemd is not running here. Use the Docker image, or run '$BIN serve' with your own init system."

if [ "$UNINSTALL" = 1 ]; then
  if [ -x "$BIN" ]; then
    "$BIN" service uninstall --all --data "$DATA" || true
    rm -f "$BIN"
  fi
  echo "Game Server Agent removed. Your data is still in $DATA; delete it to remove servers and saves."
  exit 0
fi

if [ -z "$ROLE" ]; then
  if [ -t 0 ]; then
    echo "What is this machine for?"
    echo "  1) Game server machine: runs game servers and the web panel (most people)"
    echo "  2) VPS relay: a small cloud server that forwards players to your home machine"
    echo "  3) Web panel only: manages game server machines elsewhere"
    printf "Choose 1, 2 or 3 [1]: "
    read -r answer || answer=1
    case "${answer:-1}" in
      1) ROLE=agent ;; 2) ROLE=relay ;; 3) ROLE=panel ;;
      *) die "please answer 1, 2 or 3" ;;
    esac
  else
    ROLE=agent
  fi
fi
case "$ROLE" in agent|panel|relay) ;; *) die "--role must be agent, panel or relay" ;; esac

# Find the program: next to this script, or download it.
HERE=$(cd "$(dirname "$0")" && pwd)
TMP=""
cleanup() { if [ -n "$TMP" ]; then rm -rf "$TMP"; fi; }
trap cleanup EXIT
SRC=""
if [ -z "$VERSION" ] && [ -f "$HERE/gsagent" ]; then
  SRC="$HERE/gsagent"
else
  case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *) die "unsupported CPU $(uname -m); gsagent is built for x86-64 and ARM64" ;;
  esac
  command -v curl >/dev/null 2>&1 || die "curl is needed to download gsagent"
  TOKEN="${GSAGENT_GITHUB_TOKEN:-${GITHUB_TOKEN:-}}"
  api() { # api URL ACCEPT OUT
    if [ -n "$TOKEN" ]; then
      curl -fsSL -H "Authorization: Bearer $TOKEN" -H "Accept: $2" -o "$3" "$1"
    else
      curl -fsSL -H "Accept: $2" -o "$3" "$1"
    fi
  }
  TMP=$(mktemp -d)
  if [ -n "$VERSION" ]; then
    case "$VERSION" in v*) ;; *) VERSION="v$VERSION" ;; esac
    URL="https://api.github.com/repos/$REPO/releases/tags/$VERSION"
  else
    URL="https://api.github.com/repos/$REPO/releases/latest"
  fi
  api "$URL" application/vnd.github+json "$TMP/release.json" ||
    die "could not read the release from GitHub. If the repository is private, set GSAGENT_GITHUB_TOKEN."
  TAG=$(sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' "$TMP/release.json" | head -n1)
  NAME="gsagent-$TAG-linux-$ARCH.tar.gz"
  asset_url() { # the API URL of the asset named $1
    tr -d '\n' < "$TMP/release.json" | sed 's/},/}\n/g' | grep "\"name\": *\"$1\"" | sed -n 's/.*"url": *"\([^"]*\/releases\/assets\/[0-9]*\)".*/\1/p' | head -n1
  }
  for f in "$NAME" SHA256SUMS; do
    u=$(asset_url "$f")
    [ -n "$u" ] || die "release $TAG has no $f"
    echo "Downloading $f..."
    api "$u" application/octet-stream "$TMP/$f"
  done
  (cd "$TMP" && grep " $NAME\$" SHA256SUMS | sha256sum -c - >/dev/null) || die "checksum mismatch for $NAME"
  tar -xzf "$TMP/$NAME" -C "$TMP"
  SRC="$TMP/gsagent-$TAG-linux-$ARCH/gsagent"
fi

echo "Installing $("$SRC" version) to $BIN..."
install -m 0755 "$SRC" "$BIN.new"
mv -f "$BIN.new" "$BIN"

set -- --role "$ROLE" --user "$SVC_USER" --data "$DATA"
[ -n "$LISTEN" ] && set -- "$@" --listen "$LISTEN"
"$BIN" service install "$@"

# Restart the other roles already installed here so they run the new version.
for r in agent panel relay; do
  [ "$r" = "$ROLE" ] && continue
  svc=gsagent; [ "$r" != agent ] && svc="gsagent-$r"
  if systemctl is-active --quiet "$svc" 2>/dev/null; then
    echo "Restarting $svc with the new version..."
    systemctl restart "$svc" || true
  fi
done

if [ "$ROLE" = agent ] && [ "$SVC_USER" != root ] && command -v tailscale >/dev/null 2>&1; then
  if tailscale set --operator="$SVC_USER" >/dev/null 2>&1; then
    echo "Let the $SVC_USER account control Tailscale, so the panel can connect it."
  fi
fi
if [ "$ROLE" = relay ] && command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
  ufw allow 7835/tcp >/dev/null && echo "Opened TCP port 7835 (relay tunnel) in ufw. Also open your game ports, e.g.: sudo ufw allow 25565/tcp"
fi

echo
echo "Done. See docs/INSTALL.md for the next steps."
