#!/usr/bin/env bash
# Builds Goonsesh.saver: the macOS screen saver that shows, full screen, the photos Goonsesh Server
# keeps ready (see GoonseshSaverView.m). Universal (arm64 + x86_64), plain clang, no Xcode project.
#
#   scripts/goonsesh/macos-saver/build.sh <out-dir> <version>     writes <out-dir>/Goonsesh.saver
#
# package-macos.sh builds it into the app's Resources before signing the app (its codesign --deep
# signs the saver too); the server copies it to ~/Library/Screen Savers itself.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
OUT_DIR="${1:?usage: build.sh <out-dir> <version>}"
VERSION="${2:?usage: build.sh <out-dir> <version>}"
SAVER="$OUT_DIR/Goonsesh.saver"

rm -rf "$SAVER"
mkdir -p "$SAVER/Contents/MacOS" "$SAVER/Contents/Resources"

xcrun clang -bundle -fobjc-arc -O2 -Wall -Wextra -Wno-unused-parameter \
  -arch arm64 -arch x86_64 -mmacosx-version-min=11.0 \
  -framework ScreenSaver -framework Cocoa -framework QuartzCore -framework ImageIO \
  -o "$SAVER/Contents/MacOS/Goonsesh" "$HERE/GoonseshSaverView.m"

cp "$HERE/Info.plist" "$SAVER/Contents/Info.plist"
plutil -replace CFBundleShortVersionString -string "$VERSION" "$SAVER/Contents/Info.plist"
plutil -replace CFBundleVersion -string "$VERSION" "$SAVER/Contents/Info.plist"
plutil -lint -s "$SAVER/Contents/Info.plist"

echo "built $SAVER ($VERSION)"
