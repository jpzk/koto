#!/bin/sh
# build-fedora.sh: the default image of a koto release (issue #328,
# docs/images.md): the pinned official Fedora plus all updates of today.
#
#   fcguest/build-fedora.sh [OUTDIR]        default: dist-fedora
#   PIN=1 fcguest/build-fedora.sh           also write daemon/ociimage/fedora.sha256
#
# Writes OUTDIR/fedora.oci (an OCI archive with ONE layer), its list of packages
# OUTDIR/fedora-packages.txt, and OUTDIR/fedora.sha256, the two lines that are
# compiled into koto: the hash of the file and the digest of the image in it.
#
# Needs podman and a network. Env: FEDORA_CPUS (default 1.5).
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd)
OUT=${1:-$HERE/dist-fedora}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
command -v podman >/dev/null || { echo "podman is required to build the Fedora image"; exit 1; }
BASE=$(sed -n 's/^const FedoraRef = "\(docker\.io\/library\/fedora@sha256:[0-9a-f]\{64\}\)"$/\1/p' "$HERE/daemon/ociimage/known.go")
[ -n "$BASE" ] || { echo "no digest-pinned FedoraRef in daemon/ociimage/known.go"; exit 1; }
CPUS=${FEDORA_CPUS:-1.5}
QUOTA=$(awk -v c="$CPUS" 'BEGIN{printf "%d", c*100000}')
BUILD=$(date -u +%Y-%m-%dT%H:%M:%SZ)
TAG=koto-fedora-build:$$
ts() { date -u +%H:%M:%S; }
trap 'podman rmi -f "$TAG" >/dev/null 2>&1 || true; rm -rf "$OUT/.tmp"' EXIT
rm -rf "$OUT/.tmp" "$OUT/fedora.oci" "$OUT/fedora-packages.txt" "$OUT/fedora.sha256"
mkdir "$OUT/.tmp"

echo "[$(ts)] 1/4 dnf upgrade on $BASE"
podman build --squash-all --layers=false --no-cache --cpu-period=100000 --cpu-quota="$QUOTA" \
  --build-arg FEDORA="$BASE" --build-arg BUILD="$BUILD" \
  --label org.opencontainers.image.created="$BUILD" \
  -t "$TAG" -f "$HERE/fcguest/Dockerfile.fedora" "$OUT/.tmp"

echo "[$(ts)] 2/4 package list"
{ echo "# Packages of the Fedora image of koto, built $BUILD"
  echo "# from $BASE"
  podman run --rm --network=none "$TAG" rpm -qa --qf '%{NAME} %{EPOCHNUM}:%{VERSION}-%{RELEASE} %{ARCH}\n' | LC_ALL=C sort
} > "$OUT/.tmp/fedora-packages.txt"

echo "[$(ts)] 3/4 write fedora.oci"
podman push -q --compression-format gzip --compression-level 9 --force-compression \
  "$TAG" "oci-archive:$OUT/.tmp/fedora.oci:fedora"
podman rmi -f "$TAG" >/dev/null
index=$(tar -xOf "$OUT/.tmp/fedora.oci" index.json)
manifest=$(echo "$index" | grep -o 'sha256:[0-9a-f]\{64\}')
[ "$(echo "$manifest" | wc -l)" = 1 ] || { echo "index.json should name exactly one manifest: $index"; exit 1; }
layers=$(tar -xOf "$OUT/.tmp/fedora.oci" "blobs/sha256/${manifest#sha256:}" | grep -o 'image\.layer\.v1\.tar+gzip' | wc -l)
[ "$layers" = 1 ] || { echo "the image has $layers gzip layers, want 1"; exit 1; }
{ echo "$(sha256sum <"$OUT/.tmp/fedora.oci" | cut -d' ' -f1)  fedora.oci"
  echo "${manifest#sha256:}  manifest"; } > "$OUT/.tmp/fedora.sha256"
chmod 0644 "$OUT/.tmp/fedora.oci"
mv "$OUT/.tmp/fedora.oci" "$OUT/.tmp/fedora-packages.txt" "$OUT/.tmp/fedora.sha256" "$OUT/"

echo "[$(ts)] 4/4 done"
ls -l "$OUT/fedora.oci"
cat "$OUT/fedora.sha256"
echo "$(grep -vc '^#' "$OUT/fedora-packages.txt") packages in $OUT/fedora-packages.txt"
if [ "${PIN:-0}" = 1 ]; then
  cp "$OUT/fedora.sha256" "$HERE/daemon/ociimage/fedora.sha256"
  echo "daemon/ociimage/fedora.sha256 written: commit it, then build koto"
fi
