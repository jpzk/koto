#!/bin/sh
# Build clients/mygo/web/opusenc.wasm, the encoder of libopus that koto web runs
# in the browser (docs/voice.md): upstream libopus plus voice/opusenc.c.
#
#   voice/encoder.sh           build it and compare with the committed file
#   PIN=1 voice/encoder.sh     write the committed file, for a deliberate change
#
# The file is committed, so that a build of the web client needs no C compiler.
# The same inputs give the same bytes: source, base image and compiler packages are
# pinned by sha256, and the compile step has no network. Run it after any change
# of voice/opusenc.c, of the version of libopus in voice/build.sh, or of the packages.
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd)
CACHE=${VOICE_CACHE:-$HERE/.voicecache}
CLANG=${VOICE_CLANG:-$CACHE/clang}
WASM=$HERE/clients/mygo/web/opusenc.wasm
pin() { sed -n "s/^$1=//p" "$HERE/voice/build.sh"; }
VERSION=$(pin OPUS_VERSION) SHA256=$(pin OPUS_SHA256) BUILDER=$(pin BUILDER)
CONTAINER=${CONTAINER:-$(command -v docker 2>/dev/null || command -v podman 2>/dev/null || true)}
die() { echo "voice/encoder.sh: $*" >&2; exit 1; }
[ -n "$CONTAINER" ] || die "podman or docker is required"
[ -n "$VERSION" ] && [ -n "$SHA256" ] && [ -n "$BUILDER" ] || die "no pins in voice/build.sh"
mkdir -p "$CACHE" "$CLANG"
SRC=$CACHE/opus-$VERSION.tar.gz
if [ ! -f "$SRC" ]; then
  curl -fsSL --retry 3 "https://downloads.xiph.org/releases/opus/opus-$VERSION.tar.gz" -o "$SRC.tmp.$$"
  mv "$SRC.tmp.$$" "$SRC"
fi
[ "$(sha256sum "$SRC" | cut -d' ' -f1)" = "$SHA256" ] || die "$SRC does not match its pin"
if ! (cd "$CLANG" && sha256sum --quiet -c "$HERE/voice/clang.sha256") >/dev/null 2>&1; then
  "$CONTAINER" run --rm --security-opt label=disable -v "$CLANG:/rpm" -v "$HERE/voice/clang.sha256:/want:ro" "$BUILDER" \
    sh -euc 'dnf -y --repo=fedora download --destdir=/rpm $(sed "s/^[0-9a-f]*  //; s/\.rpm\$//" /want)'
  (cd "$CLANG" && sha256sum --quiet -c "$HERE/voice/clang.sha256") || die "a compiler package does not match its pin"
fi
TMP=$(mktemp)
trap 'rm -f "$TMP"' EXIT
"$CONTAINER" run --rm -i --network none --security-opt label=disable \
  -v "$SRC:/opus.tar.gz:ro" -v "$CLANG:/rpm:ro" -v "$HERE/voice:/voice:ro" "$BUILDER" sh -eu >"$TMP" <<'EOF'
exec 3>&1 1>&2
cd /rpm && sha256sum --quiet -c /voice/clang.sha256
rpm -U --oldpackage --replacepkgs --quiet $(sed 's/^[0-9a-f]*  //' /voice/clang.sha256)
clang --version | head -1
mkdir /opus && tar -xzf /opus.tar.gz -C /opus --strip-components=1 && cd /opus
cat >config.h <<'C'
#define OPUS_BUILD 1
#define VAR_ARRAYS 1
#define HAVE_LRINT 1
#define HAVE_LRINTF 1
#define HAVE_STDINT_H 1
#define FLOAT_APPROX 1
#define DISABLE_DEBUG_FLOAT 1
#define ENABLE_HARDENING 1
#define PACKAGE_VERSION "1.6.1"
C
grep -q '^PACKAGE_VERSION="1.6.1"' package_version || { echo "config.h names another version"; exit 1; }
S=$(awk '/^(CELT_SOURCES|SILK_SOURCES|SILK_SOURCES_FLOAT|OPUS_SOURCES|OPUS_SOURCES_FLOAT) *[+]?=/{p=1} p{for(i=1;i<=NF;i++) if($i~/\.c$/) print $i} p&&!/\\$/{p=0}' celt_sources.mk silk_sources.mk opus_sources.mk)
clang --target=wasm32-wasi --sysroot=/usr/wasm32-wasi -O2 -DHAVE_CONFIG_H -I. -Iinclude -Icelt -Isilk -Isilk/float \
  -ffunction-sections -fdata-sections -nostartfiles -Wl,--no-entry,--gc-sections,-s,-z,stack-size=524288 \
  /voice/opusenc.c $S -nodefaultlibs -lm -lc -o /tmp/opusenc.wasm
cat /tmp/opusenc.wasm >&3
EOF
got=$(sha256sum "$TMP" | cut -d' ' -f1)
echo "opusenc.wasm $got, $(wc -c <"$TMP") bytes"
if [ -n "${PIN:-}" ]; then
  cat "$TMP" >"$WASM"
elif ! cmp -s "$TMP" "$WASM"; then
  die "it differs from the committed clients/mygo/web/opusenc.wasm"
fi
