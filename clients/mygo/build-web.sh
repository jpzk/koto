#!/bin/sh
# POSIX sh (the pinned golang image is Alpine, no bash).
# Builds the browser target into dist/web:
#   index.html, sw.js, manifest.webmanifest   (no-cache, stable names)
#   wasm_exec.<hash>.js, app.<hash>.wasm      (content-hashed, immutable)
#   opusenc.<hash>.js, opusenc.<hash>.wasm    (encoder of voice messages, content-hashed;
#                                             committed, made by voice/encoder.sh)
#   opusenc-LICENSES.txt                      (its licences)
#   icon-192.png, icon-512.png, icon-maskable-512.png, apple-touch-icon.png
#   app.<hash>.wasm.gz                         (gzip -9, koto-web serves it as-is)
# Plain go toolchain only (no node, no mygo CLI, no image tools: the icons
# come from ./cmd/genicons). Run from clients/mygo, inside the pinned golang
# container (see README.md).
set -euo pipefail
cd "$(dirname "$0")"
out=${KOTO_OUT:-dist/web} # KOTO_OUT: another output dir (the e2e build)
src=$(pwd)
rm -rf "$out"
mkdir -p "$out"
GOWORK=off CGO_ENABLED=0 GOOS=js GOARCH=wasm \
  go build -trimpath -ldflags "-s -X main.version=${KOTO_VERSION:-dev}" -tags "mygo_noinspector ${KOTO_TAGS:-}" -o "$out/app.wasm" .
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$out/wasm_exec.js"
GOWORK=off CGO_ENABLED=0 go run ./cmd/genicons -out "$out"
cp web/manifest.webmanifest web/opusenc-LICENSES.txt "$out/"

h() { sha256sum "$1" | cut -c1-16; }
wasm="app.$(h "$out/app.wasm").wasm"
wexec="wasm_exec.$(h "$out/wasm_exec.js").js"
mv "$out/app.wasm" "$out/$wasm"
mv "$out/wasm_exec.js" "$out/$wexec"
opusw="opusenc.$(h web/opusenc.wasm).wasm"
cp web/opusenc.wasm "$out/$opusw"
sed -e "s/__OPUS_WASM__/$opusw/g" web/opusenc.js > "$out/opusenc.js"
opusj="opusenc.$(h "$out/opusenc.js").js"
mv "$out/opusenc.js" "$out/$opusj"
# the service worker version covers every cached shell file
version=$(cd "$out" && cat "$wasm" "$wexec" "$opusj" "$opusw" manifest.webmanifest icon-*.png "$src/web/index.html" | sha256sum | cut -c1-16)
# raw byte count for the loader's progress bar: koto-web serves the wasm
# gzipped, so Content-Length is not what the stream reader counts
wsize=$(wc -c <"$out/$wasm" | tr -d ' ')
sed -e "s/__WASM_EXEC__/$wexec/g" -e "s/__APP_WASM_SIZE__/$wsize/g" -e "s/__APP_WASM__/$wasm/g" -e "s/__OPUS_WORKER__/$opusj/g" web/index.html > "$out/index.html"
sed -e "s/__WASM_EXEC__/$wexec/g" -e "s/__APP_WASM__/$wasm/g" -e "s/__OPUS_WORKER__/$opusj/g" -e "s/__OPUS_WASM__/$opusw/g" -e "s/__VERSION__/$version/g" web/sw.js > "$out/sw.js"
if grep -q '__[A-Z_]*__' "$out/index.html" "$out/sw.js" "$out/$opusj"; then
  echo "build-web: unreplaced placeholder" >&2
  exit 1
fi
ls -l "$out"
gzip -9 -c <"$out/$wasm" >"$out/$wasm.gz" # served as-is by koto-web (bridge/static.go sidecar)
wc -c <"$out/$wasm.gz" | awk '{printf "app.wasm gzip -9: %d bytes\n", $1}'
