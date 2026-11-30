#!/usr/bin/env bash
# Builds dist/windows/Goonsesh-Server-Setup.exe — the file a member downloads on Windows: double-click,
# it installs for this user (no admin prompt), starts the app and is gone. The app then opens its
# setup window; afterwards it lives in the system tray and starts with Windows. Everything is inside
# (the server, the web UI, ffmpeg); WebView2 is installed only if Windows lacks it (Windows 11 and
# current Windows 10 have it).
#
#   scripts/goonsesh/package-windows.sh
#
# Runs on macOS or Linux (cross-compiles): needs mingw-w64 (x86_64-w64-mingw32-gcc, -windres) —
# `brew install mingw-w64` — and Python 3 with Pillow for the icon. The installer is compiled by
# Ubuntu's NSIS in Docker (on a Mac: colima), because Homebrew's makensis 3.13 dies with bad_alloc on
# any Unicode installer; on Linux with NSIS installed (`apt install nsis`) it runs directly.
#
# Environment:
#   FFMPEG_DIR   folder with ffmpeg.exe + ffprobe.exe (default: dist/ffmpeg/windows, which
#                scripts/goonsesh/fetch-ffmpeg.sh windows fills)
#   VERSION      version string (default: 0.1.0)
#   TARGET       production (default), preview or sim — see targets.sh
#
# Prerequisites: `make pre-ui ui` has run (the web UI is embedded), Go 1.26 (Wails v3). Unsigned: the
# first start shows SmartScreen's "Windows protected your PC" until we sign with a code-signing cert.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.26.9}"
export CGO_ENABLED=1
export GOOS=windows
export GOARCH=amd64
export CC=x86_64-w64-mingw32-gcc
export CXX=x86_64-w64-mingw32-g++
source scripts/goonsesh/targets.sh
FFMPEG_DIR="${FFMPEG_DIR:-dist/ffmpeg/windows}"
OUT="dist/windows"
STAGE="$OUT/stage"
SYSO="cmd/goonsesh/rsrc_windows_amd64.syso"
WAILS_DIR="$(go list -m -f '{{.Dir}}' github.com/wailsapp/wails/v3)"

for tool in "$CC" x86_64-w64-mingw32-windres; do
  command -v "$tool" >/dev/null || { echo "missing $tool — brew install mingw-w64" >&2; exit 1; }
done
[ -f "$FFMPEG_DIR/ffmpeg.exe" ] || { echo "no ffmpeg.exe in $FFMPEG_DIR — run scripts/goonsesh/fetch-ffmpeg.sh windows" >&2; exit 1; }

rm -rf "$STAGE"
mkdir -p "$STAGE"

echo "== icon + version resource"
RES="$(mktemp -d)"
python3 scripts/goonsesh/windows/make_ico.py cmd/goonsesh/appicon.png "$RES/app.ico"
# Windows wants four numbers; "0.1.0-preview" → 0,1,0,0.
IFS=. read -r V1 V2 V3 <<<"${VERSION%%-*}"
sed -e "s/@V1@/${V1:-0}/g; s/@V2@/${V2:-0}/g; s/@V3@/${V3:-0}/g; s/@VERSION@/$VERSION/g" \
  scripts/goonsesh/windows/app.rc.in > "$RES/app.rc"
cp scripts/goonsesh/windows/app.manifest "$RES/"
(cd "$RES" && x86_64-w64-mingw32-windres -O coff -o app.syso app.rc)
cp "$RES/app.syso" "$SYSO"
trap 'rm -f "$ROOT/$SYSO"' EXIT

echo "== building the app (windows/amd64, $VERSION)"
# -H windowsgui: a tray app, no console window.
go build -tags "$GOONSESH_TAGS" -trimpath -ldflags "$(goonsesh_ldflags) -H windowsgui" \
  -o "$STAGE/Goonsesh Server.exe" ./cmd/goonsesh

echo "== building the screen saver"
# Pure Go, no cgo. The app copies it to %APPDATA%\Goonsesh Server\screensaver\Goonsesh.scr.
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui" \
  -o "$STAGE/goonsesh-saver.exe" ./cmd/goonsesh-saver

cp "$FFMPEG_DIR/ffmpeg.exe" "$FFMPEG_DIR/ffprobe.exe" "$STAGE/"
cp "$RES/app.ico" "$OUT/app.ico"
# (Go's module cache is read-only; the copy must not be.)
install -m 644 "$WAILS_DIR/internal/commands/webview2/MicrosoftEdgeWebview2Setup.exe" "$OUT/"

echo "== installer"
INSTALLER="Goonsesh-Server${TARGET_SUFFIX}-Setup.exe"
NSIS_ARGS=(-V2 -NOCD -DVERSION="$VERSION" -DVERSION4="${V1:-0}.${V2:-0}.${V3:-0}.0"
  -DSTAGE="$STAGE" -DOUTDIR="$OUT" -DOUTFILE="$INSTALLER" scripts/goonsesh/windows/installer.nsi)
if [ "$(uname)" = "Linux" ] && command -v makensis >/dev/null; then
  makensis "${NSIS_ARGS[@]}"
else
  docker run --rm --platform linux/amd64 -v "$ROOT":/src -w /src -v goonsesh-nsis-apt:/var/cache/apt/archives ubuntu:22.04 \
    bash -c 'rm -f /etc/apt/apt.conf.d/docker-clean; apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq nsis >/dev/null && makensis "$@"' \
    makensis "${NSIS_ARGS[@]}"
fi
rm -rf "$STAGE" "$OUT/app.ico" "$OUT/MicrosoftEdgeWebview2Setup.exe"

echo "== done: $OUT/$INSTALLER ($(du -h "$OUT/$INSTALLER" | cut -f1)) — target: $TARGET"
