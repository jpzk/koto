#!/bin/sh
# The release half of voice messages (docs/voice.md), used by the Makefile:
#
#   voice/release.sh have DIR                 are the pinned helper and model in DIR?
#   voice/release.sh pack DIR DIST VER ARCH   write the release assets into DIST
#   voice/release.sh lines DIST VER ARCH      print their lines for SHA256SUMS
#   voice/release.sh check DIST VER ARCH      refuse a release that is not whole
#
# The one truth is daemon/voice.sha256, which is compiled into koto: a release
# with any other bytes would ship files that its own koto refuses to run.
# SHA256SUMS lists the assets in comment lines, because install.sh of older
# versions stops at an asset it does not know. Comments are signed as well.
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd)
PINS=$HERE/daemon/voice.sha256
LICENSES=$HERE/daemon/voice-licenses.txt
HELPER=koto-voice
MODEL=ggml-base.en-q5_1.bin

die() { echo "voice/release.sh: $*" >&2; exit 1; }
# same FILE NAME: does FILE have the pinned hash of NAME?
same() {
  want=$(sed -n "s/^\([0-9a-f]\{64\}\)  $2\$/\1/p" "$PINS")
  [ -n "$want" ] && [ -f "$1" ] && [ ! -L "$1" ] && [ "$(sha256sum <"$1" | cut -d' ' -f1)" = "$want" ]
}
names() { # VER ARCH
  ver=${1#v}
  zhelper=koto-voice_${ver}_$2.zst zmodel=koto-voice-model_$ver.zst text=koto-voice-licenses_$ver.txt
}

cmd=${1:-}
[ $# -eq 0 ] || shift
case "$cmd" in
have)
  same "$1/$HELPER" "$HELPER" && same "$1/$MODEL" "$MODEL"
  ;;
pack)
  names "$3" "$4"
  same "$1/$HELPER" "$HELPER" || die "$1/$HELPER is not the one in daemon/voice.sha256 (make voice)"
  same "$1/$MODEL" "$MODEL" || die "$1/$MODEL is not the one in daemon/voice.sha256 (make voice)"
  rm -f "$2"/koto-voice*
  zstd -19 -T0 -q -f -o "$2/$zhelper" "$1/$HELPER"
  zstd -19 -T0 -q -f -o "$2/$zmodel" "$1/$MODEL"
  cp "$LICENSES" "$2/$text"
  ;;
lines)
  names "$2" "$3"
  cd "$1"
  sha256sum "$zhelper" "$zmodel" | sed 's/^/# voice: /'
  sha256sum "$text" | sed 's/^/# voice-licenses: /'
  ;;
check)
  names "$2" "$3"
  cd "$1"
  got=$(grep '^# voice:' SHA256SUMS | sed 's/^# voice: [0-9a-f]\{64\}  //' | tr '\n' ' ')
  [ "$got" = "$zhelper $zmodel " ] || die "SHA256SUMS should list exactly $zhelper and $zmodel as '# voice:' lines"
  got=$(grep '^# voice-licenses:' SHA256SUMS | sed 's/^# voice-licenses: [0-9a-f]\{64\}  //' | tr '\n' ' ')
  [ "$got" = "$text " ] || die "SHA256SUMS should list exactly $text as a '# voice-licenses:' line"
  ! grep -v '^#' SHA256SUMS | grep -q koto-voice || die "a voice asset is a plain SHA256SUMS entry: older installers would refuse the release"
  sed -n 's/^# voice\(-licenses\)\{0,1\}: //p' SHA256SUMS | sha256sum -c - >/dev/null || die "a voice asset does not match SHA256SUMS"
  cmp -s "$text" "$LICENSES" || die "$text is not daemon/voice-licenses.txt"
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  zstd -qdf "$zhelper" -o "$tmp/$HELPER" && zstd -qdf "$zmodel" -o "$tmp/$MODEL" || die "a voice asset does not unpack"
  same "$tmp/$HELPER" "$HELPER" || die "$zhelper does not hold the helper of daemon/voice.sha256"
  same "$tmp/$MODEL" "$MODEL" || die "$zmodel does not hold the model of daemon/voice.sha256"
  ;;
*) sed -n '2,8s/^# \{0,1\}//p' "$0" >&2; exit 2 ;;
esac
