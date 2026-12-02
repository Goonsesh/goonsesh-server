#!/usr/bin/env bash
# Builds "Goonsesh Server.app" and dist/macos/Goonsesh-Server.dmg — the file a member downloads:
# open it, drag the app into Applications, double-click. Everything is inside the app (the server,
# the web UI, ffmpeg); nothing is downloaded or installed on the side.
#
#   scripts/goonsesh/package-macos.sh
#
# Environment:
#   FFMPEG_DIR      folder with static ffmpeg + ffprobe builds to put inside the app (release builds
#                   must set it; without, the app uses an ffmpeg it finds on the machine)
#   SIGN_IDENTITY   "Developer ID Application: …" for a signed build (default: ad-hoc, which runs
#                   on this Mac but needs right-click → Open elsewhere). Notarize the dmg afterwards
#                   for Gatekeeper.
#   ARCH            arm64 (default) or amd64
#   VERSION         version string (default: 0.1.0)
#   TARGET          production (default), preview or sim — see targets.sh
#
# Prerequisites: `make pre-ui ui` has run (the web UI is embedded), Go 1.26 (Wails v3).
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.26.9}"
export CGO_ENABLED=1
export GOOS=darwin
# Without it the C parts are compiled for THIS Mac's macOS and may not start on an older one.
export MACOSX_DEPLOYMENT_TARGET="${MACOSX_DEPLOYMENT_TARGET:-11.0}"
export CGO_CFLAGS="${CGO_CFLAGS:-} -mmacosx-version-min=$MACOSX_DEPLOYMENT_TARGET"
export CGO_LDFLAGS="${CGO_LDFLAGS:-} -mmacosx-version-min=$MACOSX_DEPLOYMENT_TARGET"
export GOARCH="${ARCH:-arm64}"
# Goonsesh Server's own version (Stash's tags describe Stash, not this app).
source scripts/goonsesh/targets.sh
OUT="dist/macos"
DMG_NAME="Goonsesh-Server${TARGET_SUFFIX}.dmg"
APP="$OUT/Goonsesh Server.app"
BUNDLE_ID="com.goonsesh.server"

rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"

echo "== building the app ($GOARCH, $VERSION)"
go build -tags "$GOONSESH_TAGS" -trimpath -ldflags "$(goonsesh_ldflags)" \
  -o "$APP/Contents/MacOS/goonsesh-server" ./cmd/goonsesh

echo "== icon"
ICONSET="$(mktemp -d)/AppIcon.iconset"
mkdir -p "$ICONSET"
for size in 16 32 128 256 512; do
  sips -z "$size" "$size" cmd/goonsesh/appicon.png --out "$ICONSET/icon_${size}x${size}.png" >/dev/null
  double=$((size * 2))
  sips -z "$double" "$double" cmd/goonsesh/appicon.png --out "$ICONSET/icon_${size}x${size}@2x.png" >/dev/null
done
iconutil -c icns "$ICONSET" -o "$APP/Contents/Resources/AppIcon.icns"

cat > "$APP/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>Goonsesh Server</string>
  <key>CFBundleDisplayName</key><string>Goonsesh Server</string>
  <key>CFBundleIdentifier</key><string>${BUNDLE_ID}</string>
  <key>CFBundleExecutable</key><string>goonsesh-server</string>
  <key>CFBundleIconFile</key><string>AppIcon</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>${VERSION}</string>
  <key>CFBundleVersion</key><string>${VERSION}</string>
  <key>LSMinimumSystemVersion</key><string>11.0</string>
  <!-- a menu-bar app: no Dock icon -->
  <key>LSUIElement</key><true/>
  <key>NSHighResolutionCapable</key><true/>
  <key>NSHumanReadableCopyright</key><string>Goonsesh Server is based on Stash (AGPL-3.0).</string>
</dict>
</plist>
PLIST

if [ -n "${FFMPEG_DIR:-}" ]; then
  echo "== bundling ffmpeg from $FFMPEG_DIR"
  mkdir -p "$APP/Contents/Resources/bin"
  cp "$FFMPEG_DIR/ffmpeg" "$FFMPEG_DIR/ffprobe" "$APP/Contents/Resources/bin/"
  chmod 755 "$APP/Contents/Resources/bin/"*
else
  echo "!! FFMPEG_DIR not set — this build has no ffmpeg inside (fine for testing, not for release)"
fi

echo "== screen saver"
scripts/goonsesh/macos-saver/build.sh "$APP/Contents/Resources" "$VERSION" "$GOARCH"
# Signed on its own: the app's --deep below does not reach a bundle in Resources, and the server
# copies the saver out of the app (to ~/Library/Screen Savers), so it needs its own signature.
codesign --force --options runtime --sign "${SIGN_IDENTITY:--}" "$APP/Contents/Resources/Goonsesh.saver"

echo "== signing (${SIGN_IDENTITY:-ad-hoc})"
codesign --force --deep --options runtime --sign "${SIGN_IDENTITY:--}" "$APP"

echo "== only code for $GOARCH inside"
case "$GOARCH" in arm64) WANT=arm64 ;; amd64) WANT=x86_64 ;; *) echo "unknown ARCH $GOARCH" >&2; exit 1 ;; esac
FOREIGN="$(find "$APP" -type f | while IFS= read -r file; do
  have="$(lipo -archs "$file" 2>/dev/null | xargs)" || continue
  [ -z "$have" ] || [ "$have" = "$WANT" ] || echo "$have: ${file#"$APP"/}"
done)"
[ -z "$FOREIGN" ] || { echo "code for another chip in the package:" >&2; echo "$FOREIGN" >&2; exit 1; }

echo "== dmg"
STAGING="$(mktemp -d)"
cp -R "$APP" "$STAGING/"
ln -s /Applications "$STAGING/Applications"
hdiutil create -quiet -volname "Goonsesh Server" -srcfolder "$STAGING" -ov -format UDZO "$OUT/$DMG_NAME"
rm -rf "$STAGING"

echo "== done: $OUT/$DMG_NAME ($(du -h "$OUT/$DMG_NAME" | cut -f1)) — target: $TARGET"
