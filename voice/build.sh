#!/bin/sh
# Build koto-voice, the optional speech helper (docs/voice.md): upstream
# whisper.cpp and the decoder of libopus plus voice/main.cpp, one static binary.
#
#   voice/build.sh [outdir]      default: dist-voice/ (gitignored)
#   MODEL=1 voice/build.sh ...   also download the model
#   PIN=1 voice/build.sh ...     print a new daemon/voice.sha256 line instead of
#                                failing when the binary differs from the pin
#
# Everything that comes from outside is pinned by sha256 and checked before it
# is used: the source archives, the base image, all 34 compiler packages, the
# model. The compile step has no network. The same inputs give the same bytes,
# so the result is compared with daemon/voice.sha256, which the daemon enforces.
# A mismatch is an error. Never work around it: find out why.
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd)
OUT=${1:-$HERE/dist-voice}
CACHE=${VOICE_CACHE:-$HERE/.voicecache}
PINS=$HERE/daemon/voice.sha256
mkdir -p "$OUT" "$CACHE/rpm"
OUT=$(cd "$OUT" && pwd); CACHE=$(cd "$CACHE" && pwd)

WHISPER_VERSION=1.9.6
WHISPER_COMMIT=96ec4d9823e9d0211944172da35f9f29134af990
WHISPER_SHA256=4d46e659151f31535b3947e322a58b0c604d3cbe93dfb284294e989a19d25ad7
OPUS_VERSION=1.6.1
OPUS_SHA256=6ffcb593207be92584df15b32466ed64bbec99109f007c82205f0194572411a1
MODEL_COMMIT=5359861c739e955e79d9a303bcbc70fb988958b1
MODEL_FILE=ggml-base.en-q5_1.bin
BUILDER=docker.io/library/fedora@sha256:a7d72ba2745b100a3351087472e5ee7b2450af7cf331e7673007e3817612839c

say() { echo "[$(date -u +%H:%M:%S)] $*"; }
die() { echo "voice/build.sh: $*" >&2; exit 1; }
# fetch URL FILE SHA256: keeps the file only if the hash is right
fetch() {
  if [ ! -f "$2" ]; then
    say "download $1"
    curl -fsSL --retry 3 "$1" -o "$2.tmp.$$"
    mv "$2.tmp.$$" "$2"
  fi
  got=$(sha256sum "$2" | cut -d' ' -f1)
  [ "$got" = "$3" ] || { rm -f "$2"; die "$(basename "$2"): sha256 $got, pinned $3"; }
}
[ "$(uname -m)" = x86_64 ] || die "x86_64 only"
CONTAINER=${CONTAINER:-$(command -v docker 2>/dev/null || command -v podman 2>/dev/null || true)}
[ -n "$CONTAINER" ] || die "podman or docker is required"

fetch "https://codeload.github.com/ggml-org/whisper.cpp/tar.gz/$WHISPER_COMMIT" "$CACHE/whisper.cpp-$WHISPER_VERSION.tar.gz" "$WHISPER_SHA256"
fetch "https://downloads.xiph.org/releases/opus/opus-$OPUS_VERSION.tar.gz" "$CACHE/opus-$OPUS_VERSION.tar.gz" "$OPUS_SHA256"
if [ -n "${MODEL:-}" ]; then
  want=$(sed -n "s/  $MODEL_FILE\$//p" "$PINS")
  [ -n "$want" ] || die "no pin for $MODEL_FILE in $PINS"
  fetch "https://huggingface.co/ggerganov/whisper.cpp/resolve/$MODEL_COMMIT/$MODEL_FILE" "$OUT/$MODEL_FILE" "$want"
fi

# The compiler packages: exactly the versions in toolchain.sha256.
if ! (cd "$CACHE/rpm" && sha256sum --quiet -c "$HERE/voice/toolchain.sha256") >/dev/null 2>&1; then
  say "download the compiler packages"
  rm -f "$CACHE"/rpm/*.rpm
  "$CONTAINER" run --rm --security-opt label=disable -v "$CACHE/rpm:/rpm" -v "$HERE/voice/toolchain.sha256:/want:ro" "$BUILDER" \
    sh -euc 'dnf -y --repo=fedora download --destdir=/rpm $(sed "s/^[0-9a-f]*  //; s/\.rpm\$//" /want)'
  (cd "$CACHE/rpm" && sha256sum --quiet -c "$HERE/voice/toolchain.sha256") || die "a compiler package does not match its pin"
fi

say "compile (no network)"
# Everything is mounted read only, the binary comes back on stdout: no owner or
# mode questions between docker, podman and rootless podman.
"$CONTAINER" run --rm -i --network none --security-opt label=disable \
  -v "$CACHE:/cache:ro" -v "$HERE/voice:/voice:ro" -e JOBS="${JOBS:-2}" -e SRC="whisper.cpp-$WHISPER_VERSION.tar.gz" -e OPUS="opus-$OPUS_VERSION.tar.gz" \
  "$BUILDER" sh -eu >"$OUT/koto-voice.tmp" <<'EOF'
exec 3>&1 1>&2
cp /cache/rpm/*.rpm /tmp/ && cd /tmp && sha256sum --quiet -c /voice/toolchain.sha256
rpm -U --oldpackage --replacepkgs --quiet /tmp/*.rpm
g++ --version | head -1
mkdir /src /obj /opus && tar -xzf "/cache/$SRC" -C /src --strip-components=1
tar -xzf "/cache/$OPUS" -C /opus --strip-components=1
export SOURCE_DATE_EPOCH=0 LC_ALL=C
# Each function in a section of its own, so that the link drops what nothing calls.
F="-ffunction-sections -fdata-sections -fstack-protector-strong -fPIE -U_FORTIFY_SOURCE -D_FORTIFY_SOURCE=3 -D_GLIBCXX_ASSERTIONS"
cmake -S /src -B /obj -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF \
  "-DCMAKE_C_FLAGS=$F" "-DCMAKE_CXX_FLAGS=$F" \
  -DWHISPER_BUILD_TESTS=OFF -DWHISPER_BUILD_SERVER=OFF -DWHISPER_BUILD_EXAMPLES=OFF \
  -DGGML_NATIVE=OFF -DGGML_AVX=ON -DGGML_AVX2=ON -DGGML_FMA=ON -DGGML_F16C=ON -DGGML_BMI2=ON \
  -DGGML_OPENMP=OFF -DGGML_CCACHE=OFF
cmake --build /obj --target whisper -j "$JOBS"
cmake -S /opus -B /opus/obj -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF "-DCMAKE_C_FLAGS=$F" \
  -DOPUS_BUILD_PROGRAMS=OFF -DOPUS_BUILD_TESTING=OFF -DOPUS_DISABLE_INTRINSICS=ON -DOPUS_INSTALL_PKG_CONFIG_MODULE=OFF
cmake --build /opus/obj --target opus -j "$JOBS"
g++ -O2 -std=c++17 -Wall -Wextra $F -I/src/include -I/src/ggml/include -I/opus/include -static-pie -Wl,--gc-sections,-z,relro,-z,now \
  -o /tmp/koto-voice.sym /voice/main.cpp \
  $(find /obj -name libwhisper.a) $(find /obj -name libggml.a) $(find /obj -name libggml-cpu.a) $(find /obj -name libggml-base.a) /opus/obj/libopus.a -lpthread
# ggml can load backends from shared libraries: from the directory of the
# program and from GGML_BACKEND_PATH. Nothing here calls that, so the link has
# to have dropped it. This proves it, on the binary before its names are gone.
# (dlopen itself stays: glibc puts its own into every static program.)
nm -C /tmp/koto-voice.sym >/tmp/names
grep -q ' whisper_full$' /tmp/names || { echo "no symbols to check"; exit 1; }
if grep -E ' (dl_load_library|dl_get_sym|ggml_backend_load|ggml_backend_registry::load)' /tmp/names || grep -a -q GGML_BACKEND_PATH /tmp/koto-voice.sym; then
  echo "the binary can load backends from shared libraries"; exit 1
fi
# Only the decoder of libopus is in it.
if grep -E ' opus_encode' /tmp/names; then echo "the encoder of libopus is in the binary"; exit 1; fi
echo "checked: no code that loads backends from shared libraries"
strip -o /tmp/koto-voice /tmp/koto-voice.sym
cat /tmp/koto-voice >&3
EOF
chmod 0755 "$OUT/koto-voice.tmp"
mv "$OUT/koto-voice.tmp" "$OUT/koto-voice"
got=$(sha256sum "$OUT/koto-voice" | cut -d' ' -f1)
want=$(sed -n 's/  koto-voice$//p' "$PINS")
say "koto-voice $got"
if [ "$got" != "$want" ]; then
  [ -n "${PIN:-}" ] || die "the binary differs from daemon/voice.sha256 ($want)"
  echo "$got  koto-voice"
fi
