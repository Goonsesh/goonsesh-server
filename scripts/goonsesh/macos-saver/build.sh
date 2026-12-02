#!/usr/bin/env bash
# Builds Goonsesh.saver: the macOS screen saver that shows, full screen, the photos Goonsesh Server
# keeps ready (see GoonseshSaverView.m). Plain clang, no Xcode project. Built for ONE chip, the one of
# the package it goes into, so a package carries no code the Mac it is for does not run.
#
#   scripts/goonsesh/macos-saver/build.sh <out-dir> <version> <arm64|amd64>
#                                                                 writes <out-dir>/Goonsesh.saver
#
# package-macos.sh builds it into the app's Resources before signing the app (its codesign --deep
# signs the saver too); the server copies it to ~/Library/Screen Savers itself.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
USAGE="usage: build.sh <out-dir> <version> <arm64|amd64>"
OUT_DIR="${1:?$USAGE}"
VERSION="${2:?$USAGE}"
case "${3:?$USAGE}" in
  arm64) CLANG_ARCH=arm64 ;;
  amd64) CLANG_ARCH=x86_64 ;;
  *) echo "$USAGE" >&2; exit 1 ;;
esac
SAVER="$OUT_DIR/Goonsesh.saver"

rm -rf "$SAVER"
mkdir -p "$SAVER/Contents/MacOS" "$SAVER/Contents/Resources"

xcrun clang -bundle -fobjc-arc -O2 -Wall -Wextra -Wno-unused-parameter \
  -arch "$CLANG_ARCH" -mmacosx-version-min=11.0 \
  -framework ScreenSaver -framework Cocoa -framework QuartzCore -framework ImageIO \
  -o "$SAVER/Contents/MacOS/Goonsesh" "$HERE/GoonseshSaverView.m"

cp "$HERE/Info.plist" "$SAVER/Contents/Info.plist"
plutil -replace CFBundleShortVersionString -string "$VERSION" "$SAVER/Contents/Info.plist"
plutil -replace CFBundleVersion -string "$VERSION" "$SAVER/Contents/Info.plist"
plutil -lint -s "$SAVER/Contents/Info.plist"

echo "built $SAVER ($VERSION)"
