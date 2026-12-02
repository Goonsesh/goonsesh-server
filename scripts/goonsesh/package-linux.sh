#!/usr/bin/env bash
# Builds the Linux downloads into dist/linux/:
#
#   goonsesh-server_<version>_amd64.deb         Ubuntu / Debian / Mint etc. (22.04+ / 12+): double-click
#                                               (or `sudo apt install ./file.deb`), then "Goonsesh Server"
#                                               in the app menu — the same small setup window and tray
#                                               icon as on macOS and Windows. On a machine without a
#                                               screen it runs as a service instead (see below).
#   goonsesh-server-<version>-linux-amd64.tar.gz the server alone, for any Linux (NAS, a distro without
#                                               .deb): no window, no GTK, just `./goonsesh-server`.
#
# Without a screen, setup is done from another device's browser at http://<this machine>:9977.
#
#   scripts/goonsesh/package-linux.sh
#
# Runs anywhere Docker runs (on a Mac: colima, with Rosetta for amd64): builds inside Ubuntu 22.04, so
# the result runs on everything from 22.04 / Debian 12 on. `--in-container` is the inside half.
#
# Environment:
#   FFMPEG_DIR   folder with static Linux ffmpeg + ffprobe (default: dist/ffmpeg/linux, which
#                scripts/goonsesh/fetch-ffmpeg.sh linux fills)
#   VERSION      version string (default: 0.1.0)
#   TARGET       production (default), preview or sim — see targets.sh
#   APT_URL      where goonsesh's package source is served (default: the address in
#                scripts/goonsesh/linux/apt-url; see apt-repo.sh). The production .deb brings that
#                source along, and the system's automatic updates install newer versions by
#                themselves — the server starts them (internal/goonsesh/restart.go). APT_URL=""
#                builds a package without it: every version is then installed by hand.
#                Test builds (preview, sim) never get the source: a production version would
#                replace them.
#
# Prerequisites: `make pre-ui ui` has run (the web UI is embedded).
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
GO_VERSION="1.26.9"
FFMPEG_DIR="${FFMPEG_DIR:-dist/ffmpeg/linux}"

if [ "${1:-}" != "--in-container" ]; then
  [ -x "$FFMPEG_DIR/ffmpeg" ] || { echo "no ffmpeg in $FFMPEG_DIR — run scripts/goonsesh/fetch-ffmpeg.sh linux" >&2; exit 1; }
  # The commit is read out here: in a git worktree the container cannot (its .git points outside /src).
  # Caches survive between builds in named volumes: the Go toolchain, modules, the build cache, apt.
  exec docker run --rm --platform linux/amd64 \
    -e TARGET="${TARGET:-production}" -e VERSION="${VERSION:-0.1.0}" -e FFMPEG_DIR="$FFMPEG_DIR" \
    -e APT_URL="${APT_URL-$(tr -d '[:space:]' < scripts/goonsesh/linux/apt-url)}" \
    -e GOONSESH_GITHASH="$(git rev-parse --short HEAD)" \
    -v "$ROOT":/src -w /src \
    -v goonsesh-linux-go:/opt/go -v goonsesh-linux-gomod:/root/go/pkg/mod \
    -v goonsesh-linux-gocache:/root/.cache/go-build -v goonsesh-linux-apt:/var/cache/apt/archives \
    ubuntu:22.04 scripts/goonsesh/package-linux.sh --in-container
fi

# ---- inside Ubuntu 22.04 (amd64) ----
export DEBIAN_FRONTEND=noninteractive
echo "== build dependencies"
rm -f /etc/apt/apt.conf.d/docker-clean # keep downloaded packages in the cache volume
apt-get update -qq
apt-get install -y -qq --no-install-recommends \
  ca-certificates curl git build-essential pkg-config file dpkg-dev python3-pil \
  libgtk-3-dev libwebkit2gtk-4.1-dev >/dev/null
if [ ! -x "/opt/go/$GO_VERSION/bin/go" ]; then
  echo "== Go $GO_VERSION"
  mkdir -p "/opt/go/$GO_VERSION"
  curl -fsSL "https://go.dev/dl/go$GO_VERSION.linux-amd64.tar.gz" | tar -xz -C "/opt/go/$GO_VERSION" --strip-components=1
fi
export PATH="/opt/go/$GO_VERSION/bin:$PATH" GOTOOLCHAIN=local CGO_ENABLED=1 GOOS=linux GOARCH=amd64
# From "/": in a git worktree /src/.git points outside the container, and git dies on that in any
# command run there. The build takes its commit from GOONSESH_GITHASH, so Go must not ask git either.
(cd / && git config --global --add safe.directory /src) || true
export GOFLAGS=-buildvcs=false

source scripts/goonsesh/targets.sh
OUT="dist/linux"
mkdir -p "$OUT"
WORK="$(mktemp -d)"

echo "== building the app (linux/amd64, $VERSION)"
# gtk3: GTK 3 + WebKitGTK 4.1, which every supported distro has (Wails' default GTK 4 is too new for
# Ubuntu 22.04).
go build -tags "$GOONSESH_TAGS gtk3" -trimpath -ldflags "$(goonsesh_ldflags)" -o "$WORK/app" ./cmd/goonsesh
echo "== building the server alone"
go build -tags "$GOONSESH_TAGS goonsesh_headless" -trimpath -ldflags "$(goonsesh_ldflags)" -o "$WORK/server" ./cmd/goonsesh

# ---- the .deb ----
DEB_VERSION="${VERSION//-/\~}" # 0.1.0-preview → 0.1.0~preview (a "-" would be a Debian revision)
PKG="$WORK/deb"
install -d "$PKG/DEBIAN" "$PKG/opt/goonsesh-server" "$PKG/usr/bin" "$PKG/usr/share/applications" \
  "$PKG/usr/lib/systemd/user" "$PKG/usr/share/doc/goonsesh-server"
install -m 755 "$WORK/app" "$PKG/opt/goonsesh-server/goonsesh-server"
install -m 755 "$FFMPEG_DIR/ffmpeg" "$FFMPEG_DIR/ffprobe" "$PKG/opt/goonsesh-server/"
ln -s /opt/goonsesh-server/goonsesh-server "$PKG/usr/bin/goonsesh-server"
for size in 32 48 64 128 256 512; do
  install -d "$PKG/usr/share/icons/hicolor/${size}x${size}/apps"
done
python3 - "$PKG" <<'PY'
import sys
from PIL import Image
icon = Image.open("cmd/goonsesh/appicon.png").convert("RGBA")
for size in (32, 48, 64, 128, 256, 512):
    icon.resize((size, size), Image.LANCZOS).save(f"{sys.argv[1]}/usr/share/icons/hicolor/{size}x{size}/apps/goonsesh-server.png")
PY
install -m 644 scripts/goonsesh/linux/goonsesh-server.desktop "$PKG/usr/share/applications/"
install -m 644 scripts/goonsesh/linux/goonsesh-server.service "$PKG/usr/lib/systemd/user/"
install -m 644 LICENSE "$PKG/usr/share/doc/goonsesh-server/copyright"

# ---- goonsesh's package source: newer versions install themselves ----
# Three small files. The first two are conffiles: a member who edits or deletes one keeps it that way.
APT_KEYRING="scripts/goonsesh/linux/goonsesh-server.gpg"
if [ -n "${APT_URL:-}" ] && [ "$TARGET" = "production" ]; then
  [ -s "$APT_KEYRING" ] || { echo "APT_URL is set but there is no $APT_KEYRING — run scripts/goonsesh/apt-repo.sh new-key" >&2; exit 1; }
  install -d "$PKG/etc/apt/sources.list.d" "$PKG/etc/apt/apt.conf.d" "$PKG/usr/share/keyrings"
  install -m 644 "$APT_KEYRING" "$PKG/usr/share/keyrings/goonsesh-server.gpg"
  cat > "$PKG/etc/apt/sources.list.d/goonsesh-server.sources" <<SOURCE
# Goonsesh Server's own package source: newer versions arrive with this computer's updates.
# Delete this file to install every version yourself.
Types: deb
URIs: ${APT_URL%/}
Suites: stable
Components: main
Architectures: amd64
Signed-By: /usr/share/keyrings/goonsesh-server.gpg
SOURCE
  cat > "$PKG/etc/apt/apt.conf.d/52goonsesh-server" <<'CONF'
// Goonsesh Server keeps itself current: this computer's automatic updates (unattended-upgrades)
// may install its newer versions, from goonsesh's package source and nowhere else.
// Delete this file to be asked with the other updates instead.
Unattended-Upgrade::Origins-Pattern {
        "origin=Goonsesh,label=Goonsesh Server";
};
CONF
  # The source brings Goonsesh Server and nothing else: any other package it might carry (a newer
  # sudo, a libc) gets priority 1, never installed by itself, whoever signed it (2026-12-01).
  install -d "$PKG/etc/apt/preferences.d"
  cat > "$PKG/etc/apt/preferences.d/goonsesh-server" <<'PREF'
# Goonsesh's package source may bring Goonsesh Server and nothing else.
Package: goonsesh-server
Pin: release o=Goonsesh
Pin-Priority: 500

Package: *
Pin: release o=Goonsesh
Pin-Priority: 1
PREF
  chmod 644 "$PKG/etc/apt/sources.list.d/goonsesh-server.sources" "$PKG/etc/apt/apt.conf.d/52goonsesh-server" "$PKG/etc/apt/preferences.d/goonsesh-server"
  printf '%s\n' /etc/apt/sources.list.d/goonsesh-server.sources /etc/apt/apt.conf.d/52goonsesh-server /etc/apt/preferences.d/goonsesh-server > "$PKG/DEBIAN/conffiles"
  echo "== package source: ${APT_URL%/} (this package updates itself)"
else
  echo "== no package source in this package: every version is installed by hand"
  # 0.2.13 to 0.2.15 brought the source along before its address existed, so every `apt update` there
  # complains. dpkg keeps a conffile the newer package no longer has, so this package takes the older
  # one's out: an unchanged file is deleted, one the member edited is set aside as .dpkg-bak (apt does
  # not read it). A later package with the source brings the files back.
  {
    printf '#!/bin/sh\nset -e\n'
    for conffile in /etc/apt/sources.list.d/goonsesh-server.sources /etc/apt/apt.conf.d/52goonsesh-server /etc/apt/preferences.d/goonsesh-server; do
      printf 'dpkg-maintscript-helper rm_conffile %s %s~ goonsesh-server -- "$@"\n' "$conffile" "$DEB_VERSION"
    done
  } > "$PKG/DEBIAN/preinst"
  chmod 755 "$PKG/DEBIAN/preinst"
  cp -p "$PKG/DEBIAN/preinst" "$PKG/DEBIAN/postinst"
  cp -p "$PKG/DEBIAN/preinst" "$PKG/DEBIAN/postrm"
fi

cat > "$PKG/DEBIAN/control" <<CONTROL
Package: goonsesh-server
Version: $DEB_VERSION
Architecture: amd64
Maintainer: Goonsesh LLC <hello@goonsesh.com>
Depends: libc6 (>= 2.35), libgtk-3-0, libwebkit2gtk-4.1-0
Section: video
Priority: optional
Homepage: https://goonsesh.com
Installed-Size: $(du -sk "$PKG" | cut -f1)
Description: Your own video library, on goonsesh.com
 Goonsesh Server keeps your videos on this computer and lets you watch, tag and
 search them on goonsesh.com. It is based on Stash (AGPL-3.0).
CONTROL
DEB="$OUT/goonsesh-server_${DEB_VERSION}_amd64.deb"
dpkg-deb --build --root-owner-group -Zxz "$PKG" "$DEB" >/dev/null

# ---- the tarball ----
TARDIR="$WORK/goonsesh-server"
install -d "$TARDIR"
install -m 755 "$WORK/server" "$TARDIR/goonsesh-server"
install -m 755 "$FFMPEG_DIR/ffmpeg" "$FFMPEG_DIR/ffprobe" "$TARDIR/"
install -m 644 scripts/goonsesh/linux/goonsesh-server.service "$TARDIR/"
install -m 644 LICENSE "$TARDIR/"
TAR="$OUT/goonsesh-server-${VERSION}-linux-amd64.tar.gz"
tar -czf "$TAR" -C "$WORK" goonsesh-server

chown -R "$(stat -c %u:%g /src)" "$OUT"
rm -rf "$WORK"
echo "== done — target: $TARGET"
ls -lh "$DEB" "$TAR"
