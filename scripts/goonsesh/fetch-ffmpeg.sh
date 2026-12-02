#!/usr/bin/env bash
# Downloads the static ffmpeg + ffprobe that ship inside Goonsesh Server into dist/ffmpeg/<os>/ — the
# FFMPEG_DIR the package scripts take. Windows and macOS: from the same places Stash's own ffmpeg
# download uses (pkg/ffmpeg/downloader.go). macOS (ARCH=arm64|amd64, default arm64, into
# dist/ffmpeg/macos-<arch>/) and Linux: one fixed release with its checksums written here — a newer
# release means new addresses AND new sums.
#
#   scripts/goonsesh/fetch-ffmpeg.sh windows|linux|macos
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
OS="${1:?windows, linux or macos}"
OUT="$ROOT/dist/ffmpeg/$OS"
[ "$OS" = macos ] && OUT="$OUT-${ARCH:-arm64}"
DL="$OUT/download"
rm -rf "$OUT"
mkdir -p "$DL"

case "$OS" in
  windows)
    url="https://www.gyan.dev/ffmpeg/builds/ffmpeg-release-essentials.zip"
    curl -fsSL -o "$DL/ffmpeg.zip" "$url"
    expected="$(curl -fsSL "$url.sha256" | tr -d '[:space:]')"
    actual="$(shasum -a 256 "$DL/ffmpeg.zip" | cut -d' ' -f1)"
    [ "$expected" = "$actual" ] || { echo "checksum mismatch: $actual != $expected" >&2; exit 1; }
    unzip -q -j "$DL/ffmpeg.zip" '*/bin/ffmpeg.exe' '*/bin/ffprobe.exe' -d "$OUT"
    ;;
  linux)
    # A fixed release of BtbN's GPL build, 9.1 like on macOS and Windows. Not ffbinaries' 6.1, which
    # Stash's own download takes: it lacks every security fix since 2023. Not martin-riedl.de's either:
    # its Linux build is --enable-nonfree, which nobody may pass on. A month's last build stays online
    # for two years; a newer one means a new address AND a new sum.
    name="ffmpeg-n9.1-7-gb19b76de55-linux64-gpl-9.1"
    expected="1baa4ab43583a6c9882e7c7e61ed3bf16f8f09254c9a4265d616c30fe1fdf173"
    curl -fsSL -o "$DL/ffmpeg.tar.xz" "https://github.com/BtbN/FFmpeg-Builds/releases/download/autobuild-2026-11-30-12-45/$name.tar.xz"
    actual="$(shasum -a 256 "$DL/ffmpeg.tar.xz" | cut -d' ' -f1)"
    [ "$expected" = "$actual" ] || { echo "checksum mismatch: $actual != $expected" >&2; exit 1; }
    tar -xJf "$DL/ffmpeg.tar.xz" -C "$OUT" --strip-components=2 "$name/bin/ffmpeg" "$name/bin/ffprobe"
    chmod 755 "$OUT/ffmpeg" "$OUT/ffprobe"
    ;;
  macos)
    # The same build pkg/ffmpeg/downloader.go names for a Mac without ffmpeg.
    case "${ARCH:-arm64}" in
      arm64) base="https://ffmpeg.martin-riedl.de/download/macos/arm64/1795207104_9.1"
             sums="1f66e9a690a7f1c9e60b012379f8869c11818d1797f45b21dbb2f2564ba61ae1 6ef2df5f575042923a28537ab37adf936f28bf3e7b85de23a1447ed447ec1dbd" ;;
      amd64) base="https://ffmpeg.martin-riedl.de/download/macos/amd64/1795212433_9.1"
             sums="35b3d82cccc2c1d644d49d15f5e57eb913a08ef68f798042c90eecec62c51f1e 41ca7b7cba7992e33f1da3f1bf54db8ec103a4d387b1bfac3162062e8b1074ad" ;;
      *) echo "unknown ARCH ${ARCH}" >&2; exit 1 ;;
    esac
    set -- $sums
    for tool in ffmpeg ffprobe; do
      curl -fsSL -o "$DL/$tool.zip" "$base/$tool.zip"
      actual="$(shasum -a 256 "$DL/$tool.zip" | cut -d' ' -f1)"
      [ "$1" = "$actual" ] || { echo "checksum mismatch for $tool: $actual != $1" >&2; exit 1; }
      shift
      unzip -q -j "$DL/$tool.zip" "$tool" -d "$OUT"
    done
    chmod 755 "$OUT/ffmpeg" "$OUT/ffprobe"
    ;;
  *) echo "unknown OS $OS" >&2; exit 1 ;;
esac
rm -rf "$DL"
ls -la "$OUT"
