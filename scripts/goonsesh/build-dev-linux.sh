#!/usr/bin/env bash
# Fast Linux builds for a paired development machine. Same prerequisites as
# package-linux.sh (generated Go files and embedded UI), no package or media tools.
set -euo pipefail
cd "$(dirname "$0")/../.."
image=goonsesh-linux-dev
docker build --platform linux/amd64 -t "$image" - <<'DOCKERFILE'
FROM ubuntu:22.04
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends ca-certificates curl git build-essential pkg-config >/dev/null
DOCKERFILE
mkdir -p dist/dev-linux
rev=$(git rev-parse --short HEAD)
git diff --quiet HEAD -- || rev="$rev-dirty"
docker run --rm --platform linux/amd64 \
  -v "$PWD:/src:ro" -w /src -v "$PWD/dist/dev-linux:/out" \
  -v goonsesh-linux-go:/opt/go -v goonsesh-linux-gomod:/root/go/pkg/mod \
  -v goonsesh-linux-gocache:/root/.cache/go-build \
  -e GOONSESH_GITHASH="$rev" -e VERSION="${VERSION:-0.2.18}+dev.$(date -u +%Y%m%d%H%M%S)" \
  -e GO_VERSION="$(sed -n 's/^GO_VERSION="\(.*\)"/\1/p' scripts/goonsesh/package-linux.sh)" \
  "$image" bash -euo pipefail -c '
    dir="/opt/go/${GO_VERSION:?}"
    if [[ ! -x "$dir/bin/go" ]]; then
      mkdir -p "$dir"
      curl -fsSL "https://go.dev/dl/go$GO_VERSION.linux-amd64.tar.gz" | tar -xz -C "$dir" --strip-components=1
    fi
    export PATH="$dir/bin:$PATH" GOTOOLCHAIN=local CGO_ENABLED=1 GOFLAGS=-buildvcs=false
    source scripts/goonsesh/targets.sh
    go build -mod=readonly -tags "$GOONSESH_TAGS goonsesh_headless" -trimpath \
      -ldflags "$(goonsesh_ldflags)" -o /out/goonsesh-server ./cmd/goonsesh
    /out/goonsesh-server --version
  '
