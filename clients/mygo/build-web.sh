#!/bin/sh
# POSIX sh (the pinned golang image is Alpine, no bash).
# Builds the browser target into dist/web: index.html, Go's wasm_exec.js and
# app.wasm. Plain go toolchain only (no node, no mygo CLI). Run from
# clients/mygo, inside the pinned golang container (see README.md).
set -euo pipefail
cd "$(dirname "$0")"
out=dist/web
rm -rf "$out"
mkdir -p "$out"
GOWORK=off CGO_ENABLED=0 GOOS=js GOARCH=wasm \
  go build -trimpath -ldflags=-s -tags mygo_noinspector -o "$out/app.wasm" .
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$out/"
cp web/index.html "$out/"
ls -l "$out"
gzip -9 -c "$out/app.wasm" | wc -c | awk '{printf "app.wasm gzip -9: %d bytes\n", $1}'
