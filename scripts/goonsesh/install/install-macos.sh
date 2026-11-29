#!/bin/bash
# Installs Goonsesh Server on a Mac from the Terminal:
#
#   curl -fsSL https://goonsesh.com/server/install.sh | bash
#
# Why a command and not only the .dmg: the app is not signed with an Apple Developer ID, and a file
# a BROWSER downloads is marked "from the internet" — macOS then refuses to open the app until the
# member allows it in System Settings. A file curl downloads carries no such mark, so the app simply
# opens. Running the command again installs the newest version over the old one; the library is
# not touched.
#
# What it does, and nothing else: reads the current version's address and checksum from goonsesh.com,
# downloads the .dmg, checks it, copies "Goonsesh Server.app" into Applications and opens it. No sudo.
#
# ASCII only below, and ${NAME} in messages: macOS ships bash 3.2, which reads a byte above 127
# right after $NAME as part of the name ("VERSION?: unbound variable").
#
# For testing: GOONSESH_MANIFEST (another manifest URL), GOONSESH_APP_DIR (another folder than
# /Applications), GOONSESH_NO_OPEN=1 (do not start the app).
set -euo pipefail

MANIFEST="${GOONSESH_MANIFEST:-https://goonsesh.com/goonsesh-server.json}"
APP_NAME="Goonsesh Server.app"

say() { printf '\033[1m%s\033[0m\n' "$*"; }
fail() { printf 'Goonsesh Server was not installed: %s\n' "$*" >&2; exit 1; }

[ "$(uname -s)" = "Darwin" ] || fail "this command is for macOS. Linux and Windows: https://goonsesh.com/mylibrary/connect"
case "$(uname -m)" in
  arm64) ARCH=arm64 ;;
  x86_64) ARCH=amd64 ;;
  *) fail "unknown processor $(uname -m)" ;;
esac

WORK="$(mktemp -d)"
MOUNT=""
cleanup() {
  [ -n "$MOUNT" ] && hdiutil detach -quiet "$MOUNT" 2>/dev/null || true
  rm -rf "$WORK"
}
trap cleanup EXIT

curl -fsSL "$MANIFEST" -o "$WORK/manifest.json" || fail "goonsesh.com did not answer"
# plutil reads JSON and is on every Mac (python and jq are not).
field() { plutil -extract "$1" raw -o - "$WORK/manifest.json" 2>/dev/null || true; }
VERSION="$(field version)"
URL="$(field "downloads.macos-$ARCH")"
SUM="$(field "sha256.macos-$ARCH")"
[ -n "$URL" ] || fail "there is no download for this Mac (${ARCH}) yet"
[ -n "$SUM" ] || fail "the download has no checksum"

say "Downloading Goonsesh Server ${VERSION}..."
curl -fL --progress-bar "$URL" -o "$WORK/app.dmg" || fail "the download failed"
[ "$(shasum -a 256 "$WORK/app.dmg" | cut -d' ' -f1)" = "$SUM" ] || fail "the download is damaged (checksum differs)"

MOUNT="$WORK/volume"
hdiutil attach -quiet -nobrowse -readonly -mountpoint "$MOUNT" "$WORK/app.dmg" || fail "the disk image did not open"
[ -d "$MOUNT/$APP_NAME" ] || fail "the disk image has no app in it"

# /Applications is writable for an administrator account; anyone else gets their own Applications.
DEST="${GOONSESH_APP_DIR:-/Applications}"
if [ ! -w "$DEST" ]; then
  DEST="$HOME/Applications"
  mkdir -p "$DEST"
fi

# An update: the running app holds its library open.
if pgrep -xq goonsesh-server; then
  say "Stopping the running Goonsesh Server..."
  osascript -e 'tell application id "com.goonsesh.server" to quit' >/dev/null 2>&1 || true
  for _ in 1 2 3 4 5 6 7 8 9 10; do pgrep -xq goonsesh-server || break; sleep 1; done
  pkill -x goonsesh-server 2>/dev/null || true
fi

say "Installing into ${DEST}..."
rm -rf "$DEST/$APP_NAME"
ditto "$MOUNT/$APP_NAME" "$DEST/$APP_NAME"
# Nothing here was marked by a browser; this only matters if the folder itself passes a mark on.
xattr -dr com.apple.quarantine "$DEST/$APP_NAME" 2>/dev/null || true

if [ -z "${GOONSESH_NO_OPEN:-}" ]; then
  open "$DEST/$APP_NAME"
  say "Goonsesh Server ${VERSION} is installed and starting: look for its icon in the menu bar."
else
  say "Goonsesh Server ${VERSION} is installed in ${DEST}."
fi
echo "To remove it: quit it from the menu bar and delete \"$DEST/${APP_NAME}\"."
