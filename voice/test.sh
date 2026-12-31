#!/bin/sh
# Bad input for the Opus half of koto-voice (voice/decode.h, docs/voice.md): every
# limit, a recording cut at every byte, and random and damaged recordings, with
# AddressSanitizer and UndefinedBehaviorSanitizer over it and libopus. Then the
# test itself is tested: a decoder without one of its limits has to fail it.
#
#   voice/test.sh [rounds]     default 3000. Run voice/build.sh first: it fetches
#                              the sources and the compiler.
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd)
CACHE=${VOICE_CACHE:-$HERE/.voicecache}
SAN=${VOICE_SAN:-$CACHE/san}
OPUS=opus-$(sed -n 's/^OPUS_VERSION=//p' "$HERE/voice/build.sh").tar.gz
BUILDER=$(sed -n 's/^BUILDER=//p' "$HERE/voice/build.sh")
CONTAINER=${CONTAINER:-$(command -v docker 2>/dev/null || command -v podman 2>/dev/null || true)}
[ -n "$CONTAINER" ] || { echo "podman or docker is required" >&2; exit 1; }
[ -f "$CACHE/$OPUS" ] || { echo "no $CACHE/$OPUS: run voice/build.sh first" >&2; exit 1; }
if ! (cd "$SAN" && sha256sum --quiet -c "$HERE/voice/sanitizers.sha256") >/dev/null 2>&1; then
  mkdir -p "$SAN"
  "$CONTAINER" run --rm --security-opt label=disable -v "$SAN:/rpm" -v "$HERE/voice/sanitizers.sha256:/want:ro" "$BUILDER" \
    sh -euc 'dnf -y --repo=fedora download --destdir=/rpm $(sed "s/^[0-9a-f]*  //; s/\.rpm\$//" /want)'
  (cd "$SAN" && sha256sum --quiet -c "$HERE/voice/sanitizers.sha256") || { echo "a package does not match its pin" >&2; exit 1; }
fi
# LeakSanitizer cannot run in such a container.
exec "$CONTAINER" run --rm -i --network none --security-opt label=disable -e ASAN_OPTIONS=detect_leaks=0 \
  -e ROUNDS="${1:-3000}" -e OPUS="$OPUS" -e JOBS="${JOBS:-2}" \
  -v "$CACHE:/cache:ro" -v "$SAN:/san:ro" -v "$HERE/voice:/voice:ro" "$BUILDER" sh -eu <<'EOF'
cp /cache/rpm/*.rpm /san/*.rpm /tmp/ && cd /tmp
sha256sum --quiet -c /voice/toolchain.sha256 && sha256sum --quiet -c /voice/sanitizers.sha256
rpm -U --oldpackage --replacepkgs --quiet /tmp/*.rpm
mkdir /opus && tar -xzf "/cache/$OPUS" -C /opus --strip-components=1
F="-fPIE -U_FORTIFY_SOURCE -D_GLIBCXX_ASSERTIONS -fno-omit-frame-pointer -fsanitize=address,undefined -fno-sanitize-recover=all"
cmake -S /opus -B /obj -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF "-DCMAKE_C_FLAGS=$F" \
  -DOPUS_BUILD_PROGRAMS=OFF -DOPUS_BUILD_TESTING=OFF -DOPUS_DISABLE_INTRINSICS=ON -DOPUS_INSTALL_PKG_CONFIG_MODULE=OFF >/dev/null
cmake --build /obj --target opus -j "$JOBS" >/dev/null 2>&1
build() { # DIR with decode.h, OUT. The test lies next to it: it takes the header beside it.
  cp /voice/decode_test.cpp "$1/"
  g++ -O1 -g -std=c++17 -Wall -Wextra $F -static-libasan -static-libubsan -static-libstdc++ -static-libgcc \
    -I"$1" -I/opus/include "$1/decode_test.cpp" /obj/libopus.a -o "$2"
}
mkdir /real && cp /voice/decode.h /real/ && build /real /tmp/real
for seed in 1 2; do /tmp/real $seed "$ROUNDS"; done
without() { # NAME, sed script that takes the limit out
  mkdir "/m-$1" && sed "$2" /voice/decode.h >"/m-$1/decode.h"
  if [ "$(sha256sum </voice/decode.h)" = "$(sha256sum <"/m-$1/decode.h")" ]; then echo "FAIL: '$1' takes nothing out"; exit 1; fi
  build "/m-$1" /tmp/mutant 2>/dev/null
  if /tmp/mutant 1 500 >/tmp/log 2>&1; then echo "FAIL: not noticed: $1"; exit 1; fi
  grep -aqE 'FAIL|ERROR|runtime error' /tmp/log || { echo "FAIL: '$1' failed for another reason"; exit 1; }
  echo "noticed: $1"
}
without packet-limit 's/if (++packets > kMaxPackets) return kTooLong;//'
without sample-limit 's/ && out.size() < kMaxSamples//'
without end-check 's/ || len > n - at) return/) return/'
without length-field-check 's/if (n - at < 2) return kBad;//'
# Two lines refuse a packet that is not 20 ms, and either is enough.
without frame-size 's/opus_packet_get_nb_samples(pkt, opus_int32(len), kRate) != kFrame/false/; s/kFrame, 0) != kFrame) return kBad/kFrame, 0) < 0) return kBad/'
echo "the decoder: all as it should be"
EOF
