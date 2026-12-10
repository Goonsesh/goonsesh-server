# Which goonsesh a build talks to. Sourced by the package-*.sh scripts; reads TARGET and VERSION,
# sets GOONSESH_LDFLAGS (link-time defaults for internal/goonsesh), TARGET_SUFFIX (for file names)
# and VERSION.
#
#   production  goonsesh.com — the build members download (default)
#   preview     the REAL goonsesh backend (gs-api, sign-in, pairing), but the /mylibrary page from a
#               goonsesh dev server on http://localhost:3000 (`npm run dev:prod` in the goonsesh repo),
#               for testing before the page ships. goonsesh on this computer (localhost:9978) is that
#               dev server passed through live: a change shows at once, hot reload included.
#   sim         everything local: the simulation (functions/sim/web.sh in the goonsesh repo: API
#               127.0.0.1:27565, web localhost:3001, sign-in on the Auth emulator 127.0.0.1:27561)
TARGET="${TARGET:-production}"
VERSION="${VERSION:-0.1.0}"
GOONSESH_PKG="github.com/stashapp/stash/internal/goonsesh"
GOONSESH_LDFLAGS=""
TARGET_SUFFIX=""
case "$TARGET" in
  production) ;;
  preview)
    GOONSESH_LDFLAGS="-X '$GOONSESH_PKG.defaultWebBase=http://localhost:3000' -X '$GOONSESH_PKG.defaultWebAppLive=1'"
    TARGET_SUFFIX="-preview"
    ;;
  sim)
    GOONSESH_LDFLAGS="-X '$GOONSESH_PKG.defaultAPIBase=http://127.0.0.1:27565' -X '$GOONSESH_PKG.defaultWebBase=http://localhost:3001' -X '$GOONSESH_PKG.defaultAllowedOrigin=http://localhost:3001' -X '$GOONSESH_PKG.defaultWebAppLive=1'"
    TARGET_SUFFIX="-sim"
    ;;
  *) echo "unknown TARGET=$TARGET (production | preview | sim)" >&2; exit 1 ;;
esac
VERSION="${VERSION}${TARGET_SUFFIX}"
# Test builds share a version number, and a package manager will not install a build over the same
# version (Ubuntu's App Center calls it "installed" and offers nothing). A build time makes every one
# newer than the last: 0.1.0-preview.202610241712 (the .deb: 0.1.0~preview.202610241712).
if [ "$TARGET" != "production" ]; then
  VERSION="${VERSION}.$(date -u +%Y%m%d%H%M)"
fi

# The go build flags every platform shares.
goonsesh_ldflags() {
  echo "-s -w \
    -X 'github.com/stashapp/stash/internal/build.version=$VERSION' \
    -X 'github.com/stashapp/stash/internal/build.githash=${GOONSESH_GITHASH:-$(git rev-parse --short HEAD 2>/dev/null || echo unknown)}' \
    -X 'github.com/stashapp/stash/internal/build.buildstamp=$(date -u '+%Y-%m-%d %H:%M:%S')' \
    $GOONSESH_LDFLAGS"
}
GOONSESH_TAGS="sqlite_stat4 sqlite_math_functions goonsesh_app"
