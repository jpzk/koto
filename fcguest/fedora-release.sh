#!/bin/sh
# The release half of the Fedora image (docs/images.md), used by the Makefile:
#
#   fcguest/fedora-release.sh have DIR                 is the pinned image in DIR?
#   fcguest/fedora-release.sh pack DIR DIST VER ARCH   write the release assets into DIST
#   fcguest/fedora-release.sh lines DIST VER ARCH      print their lines for SHA256SUMS
#   fcguest/fedora-release.sh check DIST VER ARCH      refuse a release that is not whole
#
# The one truth is daemon/ociimage/fedora.sha256, which is compiled into koto.
# SHA256SUMS lists the assets in comment lines, because install.sh up to 1.21.0
# stops at an asset it does not know. Comments are signed as well.
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd)
PINS=$HERE/daemon/ociimage/fedora.sha256
# A release brings the updates of its day: an older image is not packed.
MAX_AGE_HOURS=${FEDORA_MAX_AGE_HOURS:-48}

die() { echo "fcguest/fedora-release.sh: $*" >&2; exit 1; }
same() { # FILE
  want=$(sed -n 's/^\([0-9a-f]\{64\}\)  fedora\.oci$/\1/p' "$PINS")
  [ -n "$want" ] && [ -f "$1" ] && [ ! -L "$1" ] && [ "$(sha256sum <"$1" | cut -d' ' -f1)" = "$want" ]
}
names() { # VER ARCH
  ver=${1#v}
  zimage=koto-fedora_${ver}_$2.zst list=koto-fedora-packages_$ver.txt
}

cmd=${1:-}
[ $# -eq 0 ] || shift
case "$cmd" in
have) same "$1/fedora.oci" && [ -s "$1/fedora-packages.txt" ] ;;
pack)
  names "$3" "$4"
  same "$1/fedora.oci" || die "$1/fedora.oci is not the one in daemon/ociimage/fedora.sha256 (make fedora PIN=1, commit, then build koto)"
  built=$(sed -n '1s/^# Packages of .* built \([0-9TZ:-]*\)$/\1/p' "$1/fedora-packages.txt")
  [ -n "$built" ] || die "$1/fedora-packages.txt does not say when the image was built"
  # Without the T and the Z, which the date of busybox does not know.
  at=$(date -u -d "$(echo "$built" | tr TZ '  ' | sed 's/ $//')" +%s) || die "$1/fedora-packages.txt has a bad date"
  age=$((($(date +%s) - at) / 3600))
  [ "$age" -le "$MAX_AGE_HOURS" ] || die "the image was built $age hours ago, build a new one (make fedora PIN=1) or set FEDORA_MAX_AGE_HOURS"
  rm -f "$2"/koto-fedora*
  zstd -19 -T0 -q -f -o "$2/$zimage" "$1/fedora.oci"
  cp "$1/fedora-packages.txt" "$2/$list"
  ;;
lines)
  names "$2" "$3"
  cd "$1"
  sha256sum "$zimage" | sed 's/^/# fedora: /'
  sha256sum "$list" | sed 's/^/# fedora-packages: /'
  ;;
check)
  names "$2" "$3"
  cd "$1"
  got=$(sed -n 's/^# fedora: [0-9a-f]\{64\}  //p' SHA256SUMS)
  [ "$got" = "$zimage" ] || die "SHA256SUMS should list exactly $zimage as a '# fedora:' line"
  got=$(sed -n 's/^# fedora-packages: [0-9a-f]\{64\}  //p' SHA256SUMS)
  [ "$got" = "$list" ] || die "SHA256SUMS should list exactly $list as a '# fedora-packages:' line"
  ! grep -v '^#' SHA256SUMS | grep -q koto-fedora || die "the Fedora image is a plain SHA256SUMS entry: older installers would refuse the release"
  sed -n 's/^# fedora\(-packages\)\{0,1\}: //p' SHA256SUMS | sha256sum -c - >/dev/null || die "a Fedora asset does not match SHA256SUMS"
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  zstd -qdf "$zimage" -o "$tmp/fedora.oci" || die "$zimage does not unpack"
  same "$tmp/fedora.oci" || die "$zimage does not hold the image of daemon/ociimage/fedora.sha256"
  ;;
*) sed -n '2,7s/^# \{0,1\}//p' "$0" >&2; exit 2 ;;
esac
