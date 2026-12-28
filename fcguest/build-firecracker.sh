#!/bin/sh
# build-firecracker.sh — obtain the microVM monitor.
#
# Firecracker is the most privileged binary koto runs: it opens /dev/kvm and IS
# the boundary the trust model rests on.
#
# DEFAULT: build it from a pinned COMMIT, in upstream's own build container.
# Everything else koto ships is built from source in a container — the daemon,
# the TUI, the guest kernel, the guest rootfs — and the VMM being the one
# downloaded binary was the odd one out, in the place where it matters most.
# Building takes ~3 minutes and gives source you can read and patch.
#
# The container is needed because a plain Rust image cannot do it: Firecracker
# links libseccomp and runs bindgen, so a musl-static build (mandatory — see
# the ldd check below) needs musl-built C deps. Debian ships no musl
# libseccomp; on Alpine bindgen cannot dlopen libclang, musl having no dynamic
# loading in a static build script. fcuvm has both.
#
# FC_PREBUILT=1 is the escape hatch: fetch upstream's release and verify it
# against the SHA256 pinned below. It exists so a broken upstream toolchain
# image cannot block an install, and because it is genuinely a fine way to get
# the binary — the checksum closes the integrity gap either way. What building
# adds is sovereignty, not a smaller trust set: source-building swaps "trust
# one signed 3.4MB binary" for "trust a multi-GB CI image plus the source",
# and a compromised toolchain injects into output that reads as clean.
# (The fetch used to have NO verification at all — bare curl then chmod +x.
# TLS proves you reached GitHub, not that you got the right bytes.)
#
# Output: fcassets/firecracker (static musl binary, as upstream ships).
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd)
# KOTO_FCASSETS_OUT: see the note in build-rootfs.sh.
OUT="${KOTO_FCASSETS_OUT:-$HERE/fcassets}"
mkdir -p "$OUT"

# DELIBERATE EXCEPTION to the project's 6-week dependency-lag rule: track the
# LATEST Firecracker release, not one aged six weeks. The lag rule exists so a
# compromised or broken upstream is noticed before we adopt it, which is the
# right trade for an ordinary library. Firecracker is not one — it IS the
# isolation boundary, so running a six-week-old VMM after a security fix ships
# means deliberately running known-vulnerable boundary code. Promptness beats
# soak time for this one dependency.
#
# The checksum is only consulted on the FC_PREBUILT=1 path. To bump it, take
# it from upstream's OWN published file rather than from whatever you happened
# to download —
#   curl -fsSL "$FC_REPO_URL/$V/firecracker-$V-x86_64.tgz.sha256.txt"
FC_VERSION="${FC_VERSION:-v1.19.0}"   # latest release as of 2026-12-19
FC_SHA256="${FC_SHA256:-400ed33374acad0ab938d0462bfcc4b86a972ea0ae36c8caaab2cf9dc9df5d4a}"
FC_REPO_URL="https://github.com/firecracker-microvm/firecracker/releases/download"
ARCH=$(uname -m)                      # x86_64

# --- source build (the default; FC_PREBUILT=1 fetches instead) --------------
# The COMMIT is the real pin: a tag can be moved, a commit cannot, so the build
# verifies HEAD and refuses on a mismatch. Dereference the ANNOTATED tag when
# refreshing it — ls-remote on the bare ref gives the tag OBJECT, not the
# commit, and pinning that fails the check every time:
#   git ls-remote "$FC_GIT" "refs/tags/vX.Y.Z^{}"
FC_COMMIT="${FC_COMMIT:-2877ca690fcb45557ec9322bd5cca36a5883d941}"
FC_GIT="${FC_GIT:-https://github.com/firecracker-microvm/firecracker}"
# Upstream's build container, pinned by DIGEST. The tag tracks the Firecracker
# release: tools/devtool in v1.19.0 pins DEVCTR_IMAGE_TAG=v96, so bump both
# together. We invoke cargo in it directly rather than running devtool, which
# is itself a docker wrapper and would nest engines for no gain.
DEVCTR="${DEVCTR:-public.ecr.aws/firecracker/fcuvm@sha256:43cc3d871138fd6d651c649f9b257572db1bdc2eb0bc4b09794cf33302d26734}"
FC_TARGET=x86_64-unknown-linux-musl
# Firecracker's Cargo.lock at FC_COMMIT, moved forward to the newest
# semver-compatible crates while the VMM release stays put (upstream v1.19.0
# already carries serde_json 1.0.157 and rustix 1.1.6, the fixes the v1.18.0
# lock needed). 2026-12-19: aws-lc-rs 1.20.0, aws-lc-sys 0.48.0, rand 0.10.5,
# cc 1.15.0, indexmap 2.15.0, tracing 0.1.45 and 15 smaller bumps; fs_extra
# and once_cell dropped out. 2026-12-22: rustix 1.1.7, libc 0.2.192,
# glam 0.34.4. Generated from upstream's lock with cargo 1.100.1
# (the toolchain rust-toolchain.toml pins at FC_COMMIT) via
#   cargo update
# and committed, so the build never resolves anything itself: the file is
# checked against FC_LOCK_SHA256, copied over upstream's, and cargo runs
# --locked. Re-running `cargo update` at build time would instead pick up
# whatever transitive versions are newest that day. Regenerate (or drop, if
# upstream's lock already has the fixes) when FC_COMMIT moves. The
# FC_PREBUILT=1 path ships upstream's binary and so upstream's lock.
FC_LOCK="$HERE/fcguest/firecracker/Cargo.lock"
FC_LOCK_SHA256="${FC_LOCK_SHA256:-f2162e2bd1a6f28941dcf46852587fc1a4386bfbd234ba04bd92f01d0dfdf67a}"

if [ -x "$OUT/firecracker" ] && [ "${FC_FORCE:-}" != "1" ]; then
  "$OUT/firecracker" --version | head -1
  exit 0
fi

if [ "${FC_PREBUILT:-}" != "1" ]; then
  CONTAINER="${CONTAINER:-$(command -v docker 2>/dev/null || command -v podman 2>/dev/null || true)}"
  [ -n "$CONTAINER" ] || { echo "podman or docker is required to build firecracker (or set FC_PREBUILT=1 to fetch the release)"; exit 1; }
  # Rootless engines map container-root to us, so the artifact lands owned by
  # the invoking user and the correct chown target is 0:0. Chowning to our real
  # uid there would map it into the SUBUID range and leave a file we cannot
  # read — the mistake build-rootfs.sh made first.
  if [ "$("$CONTAINER" info --format '{{.Host.Security.Rootless}}' 2>/dev/null)" = "true" ]; then
    CHOWN_TO="0:0"
  else
    CHOWN_TO="$(id -u):$(id -g)"
  fi
  GOT=$(sha256sum "$FC_LOCK" | cut -d' ' -f1)
  if [ "$GOT" != "$FC_LOCK_SHA256" ]; then
    echo "!! $FC_LOCK sha256 $GOT != FC_LOCK_SHA256 $FC_LOCK_SHA256" >&2
    exit 1
  fi
  echo "==> building firecracker $FC_VERSION from source  [$(basename "$CONTAINER"), fcuvm]"
  mkdir -p "$HERE/.cargocache"
  "$CONTAINER" run --rm --security-opt label=disable \
    -v "$OUT:/out" -v "$HERE/.cargocache:/cargo" \
    -v "$FC_LOCK:/koto-Cargo.lock:ro" -e FC_LOCK_SHA256="$FC_LOCK_SHA256" \
    -e CARGO_HOME=/cargo -e CARGO_TARGET_DIR=/target \
    -e FC_VERSION="$FC_VERSION" -e FC_COMMIT="$FC_COMMIT" -e FC_GIT="$FC_GIT" \
    -e FC_TARGET="$FC_TARGET" -e CHOWN_TO="$CHOWN_TO" \
    "$DEVCTR" sh -eu -c '
      git clone --depth 1 --branch "$FC_VERSION" "$FC_GIT" /src 2>/dev/null
      cd /src
      HEAD=$(git rev-parse HEAD)
      if [ "$HEAD" != "$FC_COMMIT" ]; then
        echo "!! $FC_VERSION resolves to $HEAD, expected $FC_COMMIT" >&2
        echo "!! the tag moved, or this is not the repo we think it is" >&2
        exit 1
      fi
      # CARGO_TARGET_DIR is set explicitly because the upstream .cargo/config
      # redirects output to build/cargo_target, so the conventional
      # target/<triple>/release path does not exist and the install has
      # nothing to copy.
      cp /koto-Cargo.lock Cargo.lock
      echo "$FC_LOCK_SHA256  Cargo.lock" | sha256sum -c -
      cargo build --locked --release --target "$FC_TARGET" --bin firecracker
      install -m 755 "/target/$FC_TARGET/release/firecracker" /out/firecracker
      chown "$CHOWN_TO" /out/firecracker
    '
  if command -v ldd >/dev/null 2>&1 && ldd "$OUT/firecracker" 2>&1 | grep -q "=>"; then
    echo "!! built firecracker is dynamically linked; the jail chroot has no libc" >&2
    exit 1
  fi
  "$OUT/firecracker" --version | head -1
  ls -lh "$OUT/firecracker"
  echo "firecracker ready (built from $FC_COMMIT)"
  exit 0
fi

TGZ="firecracker-$FC_VERSION-$ARCH.tgz"
echo "==> fetching firecracker $FC_VERSION"
curl -fsSL -o "$OUT/$TGZ" "$FC_REPO_URL/$FC_VERSION/$TGZ"

echo "==> verifying checksum"
GOT=$(sha256sum "$OUT/$TGZ" | cut -d' ' -f1)
if [ "$GOT" != "$FC_SHA256" ]; then
  rm -f "$OUT/$TGZ"
  echo "!! checksum mismatch for $TGZ" >&2
  echo "!!   expected $FC_SHA256" >&2
  echo "!!   got      $GOT" >&2
  echo "!! refusing to install an unverified VMM — this binary opens /dev/kvm" >&2
  exit 1
fi

tar -xzf "$OUT/$TGZ" -C "$OUT"
mv "$OUT/release-$FC_VERSION-$ARCH/firecracker-$FC_VERSION-$ARCH" "$OUT/firecracker"
chmod 755 "$OUT/firecracker"
rm -rf "$OUT/$TGZ" "$OUT/release-$FC_VERSION-$ARCH"

# Static is not optional: fcjail bind-mounts ONLY this binary into an
# otherwise empty per-VM chroot (fcjail.go), so there is no libc in there to
# link against. A dynamically linked VMM would run fine here and fail at the
# first group boot, from inside the jail, where the error is hard to read.
if command -v ldd >/dev/null 2>&1 && ldd "$OUT/firecracker" 2>&1 | grep -q "=>"; then
  echo "!! firecracker is dynamically linked; the jail chroot has no libc" >&2
  exit 1
fi

"$OUT/firecracker" --version | head -1
ls -lh "$OUT/firecracker"
echo "firecracker ready (sha256 verified)"
