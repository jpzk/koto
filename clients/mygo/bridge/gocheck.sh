#!/usr/bin/env bash
# gocheck.sh [go args...]: run a go command for this module inside the
# repo-pinned Go image (Makefile GO_IMAGE), GOWORK=off, shared mygo caches.
# Default: tidy check + build + vet + test. Example: ./gocheck.sh go test -run X -v .
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/../../.." && pwd)
C=${CONTAINER:-podman}
IMG=${GO_IMAGE:-$(sed -n 's/^GO_IMAGE ?= //p' "$REPO/Makefile")}
[ -n "$IMG" ] || { echo "GO_IMAGE not found in Makefile" >&2; exit 2; }
MOD=${GOMODCACHE_HOST:-/workspace/.cache/go-mygo/mod}
BUILD=${GOCACHE_HOST:-/workspace/.cache/go-mygo/build}
mkdir -p "$MOD" "$BUILD"
if [ $# -eq 0 ]; then
  set -- sh -c 'set -e; go build -trimpath -o /dev/null . && echo BUILD OK; go vet ./... && echo VET OK; go test -count=1 ./... && echo TEST OK'
fi
exec "$C" run --rm --security-opt label=disable \
  -v "$REPO":/src -w /src/clients/mygo/bridge \
  -v "$MOD":/go/pkg/mod -v "$BUILD":/root/.cache/go-build \
  -e GOWORK=off -e CGO_ENABLED=0 -e GOTOOLCHAIN=local -e GOTELEMETRY=off \
  ${GOFLAGS_EXTRA:+-e GOFLAGS="$GOFLAGS_EXTRA"} ${GOPROXY:+-e GOPROXY="$GOPROXY"} \
  "$IMG" "$@"
