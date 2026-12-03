#!/bin/sh
# build-kernel.sh — guest vmlinux for Firecracker groups.
#
# Source = the SAME tree Firecracker builds its guest kernels from: the
# Amazon Linux kernel repo (github.com/amazonlinux/linux) at a pinned
# `microvm-kernel-*.amzn2023` tag (this is what resources/rebuild.sh does:
# `git clone amazonlinux/linux` + `git checkout $(get_tag …)`). We add the
# options koto needs on top of FC's guest config: CONFIG_TUN (L3 TAP +
# rootless-podman pasta), FUSE_FS + NF_TABLES (rootless podman storage/net),
# KVM (the kvm=yes nested-virtualization profile), IKCONFIG (verification).
#
# Why NOT kernel.org vanilla: a vanilla kernel can't parse Firecracker's ACPI
# tables (AE_BAD_PARAMETER at boot), which forced an `acpi=off` workaround —
# and acpi=off leaves the guest with no local APIC / no LAPIC timer, so every
# idle microVM busy-polls a full host CPU (~100%). The amzn tree boots WITH
# ACPI, so the LAPIC timer works and idle is ~0% — and we drop acpi=off.
# See docs/kernel-amzn-vs-vanilla.md for the full argument.
#
# Output: fcassets/vmlinux (gitignored). Rebuild via `make kernel`.
# Containerized so the host needs no toolchain. The builder is Fedora, matching
# the rest of koto's images rather than Firecracker's CI (which uses Ubuntu).
# The builder image chooses the COMPILER that produces vmlinux, so this is a
# real pin, not a cosmetic one: a different gcc is a different kernel binary,
# and divergence from upstream's toolchain means a boot bug here may not
# reproduce for them. Pinned by digest, and the boot is verified after a
# rebuild — `cgroup=on` plus a group actually starting is the check that
# matters, since the failure mode is a kernel that builds cleanly and panics.
set -eu
HERE=$(cd "$(dirname "$0")/.." && pwd)
# KOTO_FCASSETS_OUT: see fetch-assets.sh. The source cache stays in the clone
# either way — it is a build artifact, not state.
OUT="${KOTO_FCASSETS_OUT:-$HERE/fcassets}"
CACHE="$HERE/.kernelcache"
mkdir -p "$OUT" "$CACHE"

# Pins. microvm-kernel tag from amazonlinux/linux (6.1.188 base, 56.393,
# tagged 2026-10-08).
#
# This one is a DELIBERATE EXCEPTION to the six-week dependency lag, taken for
# 1.0.0. The lag exists so a broken or compromised release is noticed before we
# adopt it; the trade here runs the other way. The previous pin (6.1.176, tagged
# 2026-07-02) was eleven stable point releases behind 6.1 upstream by the time
# 1.0.0 was cut, and shipping a release with a knowingly stale guest kernel is
# the thing the rule is meant to prevent, not an instance of following it.
#
# Two things make the exception cheap. This is the GUEST kernel, behind the KVM
# boundary: a bug here escalates inside a VM the trust model already allows to
# run root (root=yes is a supported profile), not on the host. And the amzn tree
# is what Amazon Linux 2023 ships to production, so a tag has been exercised at
# a scale no six-week soak here would add to.
#
# NOT 6.18. microvm-kernel-6.18.25-57.115.amzn2023 exists and carries a higher
# version, but it was tagged 2026-05-20 and sits ~26 point releases behind its
# own 6.18 longterm branch — newer number, older and staler code. 6.1 is also
# the series docs/kernel-amzn-vs-vanilla.md reasons about.
#
# deps-2026-10 (CVE audit, 6-week age gate <= 2026-09-06) held 6.1.186: the
# audit wants >= 6.1.190 (kernel.org 2026-10-15) and no amzn 6.1.189/190 tag
# exists. deps-nogate (age gate lifted, stacked on that PR): bump to the
# first amzn 6.1.188 tag, 6.1.188-56.385 (tagged 2026-09-29), which fixes
# 24 of the 51 audited kernel CVEs. NOT vanilla 6.1.189/190: the ACPI /
# acpi=off busy-poll regression above. Same Firecracker guest config, same
# builder digest. The remaining 6.1.189/190 fixes wait for an amzn tag.
# chore/bump-all: 6.1.188-56.385 -> 6.1.188-56.393 (newest amzn 6.1 microvm
# tag; still no 6.1.189+). FC guest config v1.16.1 -> v1.18.0: CRIU/landlock/
# TUN/VXLAN/GENEVE/PCI hotplug on, DEVMEM off; vsock loopback still off.
# fix/cve-2026-12 (CVE scan 2026-12-02): 56.393 is still the newest amzn 6.1
# microvm tag, so the 3 vsock fixes from 6.1.191 (CVE-2026-90138, -99213,
# -99123) are carried as verbatim 6.1.y stable patches in
# fcguest/kernel-patches/ (see its README); drop them on the next tag bump.
# feat/kernel-6.1.193 (operator 2026-12-02, 6-week lag waived for it): still
# no amzn tag past 6.1.188 (`git ls-remote --tags` 2026-12-02), so we do what
# Amazon does when it rebases its microvm branch: merge the linux-6.1.y stable
# release v6.1.193 into the pinned amzn 56.393 commit. Stable inputs verified
# against Greg KH's signature (linux-6.1.188.tar + linux-6.1.193.tar,
# 647F28654894E3BD457199BE38DBBDC86092693E, fingerprint from
# kernel.org/signature.html). 31 conflicts, resolved by hand: stable fix
# semantics kept, amzn-only ACPI/microvm/backport code kept. The result ships
# as ONE pinned diff (amzn 8785eb28 -> merge tree 5a0257af),
# kernel-patches/0001-stable-v6.1.188-to-v6.1.193-on-amzn-56.393.patch.xz,
# whose decompressed sha256 is pinned in KERNEL_PATCH_SHA256 below. It closes
# K4-K14 of notes/security/cve-2026-12-02.md (incl. CVE-2026-98432, AV:N/PR:N,
# and CVE-2026-99999, S:C) and contains the 3 vsock fixes from 6.1.191, so
# those patches are gone. The amzn tree is unmodified otherwise: ACPI still
# parses, no acpi=off. Full log: kernel-patches/README.md.
# Tested 2026-12-02 (isolated daemon, FC v1.18.0, develop guest.img + fedora
# base, same host and run as the 56.393 baseline): Linux version 6.1.193+,
# ACPI tables parsed (RSDP/XSDT/APIC/MCFG), clockevent lapic-deadline, LOC
# ticking; idle firecracker 5.66% of one host CPU over 60s vs 5.16% for
# 56.393 (steal 1.3% / 2.5%); agent up in 11s; L3 curl 200; rootless podman
# (pasta, nft bridge, fuse-overlayfs) runs alpine; pi turn PASS. olddefconfig
# delta vs 56.393: only the removed legacy NTFS_FS symbol (was off).
KERNEL_TAG="${KERNEL_TAG:-microvm-kernel-6.1.188-56.393.amzn2023}"
# The commit the annotated tag dereferences to (git checkout resolves HEAD to
# this, not the f3260b2… tag-object sha from `git ls-remote refs/tags/…`).
# The tag resolves to this commit, verified independently against the GitHub API
# rather than taken from the clone — a pin the clone supplies proves nothing.
# annotated tag a9ea02bac2b0d3906e5ca32dd91fd0d406eb4951 -> commit below.
KERNEL_COMMIT="${KERNEL_COMMIT:-8785eb28815fdac7e6743bb6fad34ef67dc24b26}"
FC_VERSION="${FC_VERSION:-v1.18.0}"                          # guest-config source tag
# Stable level the carried patch brings the tree to (= the vB of the
# stable-vA-to-vB patch). Read by .github/workflows/kernel-watch.yml, which
# opens an issue when kernel.org 6.1.y moves past it. Bump with the patch.
KERNEL_STABLE_VERSION="6.1.193"
# Every file in kernel-patches/ must be pinned here ("<sha256>  <name>", the
# sha256 of the DECOMPRESSED patch for *.patch.xz). An unpinned or altered
# patch fails the build: the patch is part of the kernel source, so it gets
# the same pin as KERNEL_COMMIT.
KERNEL_PATCH_SHA256="${KERNEL_PATCH_SHA256:-14dfc6e6dd81aa960adc0bfbb642cfbcfebd538208544fa6cc79649f55d13c25  0001-stable-v6.1.188-to-v6.1.193-on-amzn-56.393.patch.xz}"
# Pinned by DIGEST: the builder image decides the compiler that produces
# vmlinux, so a moving tag means a moving kernel binary. Deliberately still
# the fedora:44 digest after the guest base moved to 45: bumping it changes
# the compiler, so it moves only with a deliberate kernel rebuild.
BUILDER="${BUILDER:-docker.io/library/fedora@sha256:15da97ed9aa94dd3d92c3925eb89520f6c80e07ea7ee24cba848d1f8b6912b3e}"
FC_CONFIG_URL="https://raw.githubusercontent.com/firecracker-microvm/firecracker/${FC_VERSION}/resources/guest_configs/microvm-kernel-ci-x86_64-6.1.config"

echo "==> building guest vmlinux ($KERNEL_TAG + stable v$KERNEL_STABLE_VERSION + CONFIG_TUN)"

# Either engine, docker first when both are present — same resolution as the
# Makefile and build-rootfs.sh, so one host never builds half its assets with
# one engine and half with the other.
CONTAINER="${CONTAINER:-$(command -v docker 2>/dev/null || command -v podman 2>/dev/null || true)}"
[ -n "$CONTAINER" ] || { echo "podman or docker is required to build the guest kernel"; exit 1; }
"$CONTAINER" run --rm -i --security-opt label=disable \
  -e KERNEL_TAG="$KERNEL_TAG" \
  -e KERNEL_COMMIT="$KERNEL_COMMIT" \
  -e KERNEL_PATCH_SHA256="$KERNEL_PATCH_SHA256" \
  -e FC_CONFIG_URL="$FC_CONFIG_URL" \
  -e DEBIAN_FRONTEND=noninteractive \
  -v "$OUT:/out" \
  -v "$CACHE:/cache" \
  -v "$HERE/fcguest/kernel-patches:/patches:ro" \
  "$BUILDER" bash -eu <<'EOF'
# Fedora equivalents of the Debian set: build-essential -> gcc/make,
# libelf-dev -> elfutils-libelf-devel, libssl-dev -> openssl-devel,
# xz-utils -> xz. dwarves supplies pahole, which the kernel's BTF generation
# needs. diffutils/findutils/perl are implicit on Ubuntu but not in the
# minimal Fedora image, and the kernel build shells out to all three.
dnf install -y --setopt=install_weak_deps=False --quiet \
  gcc make bc bison flex elfutils-libelf-devel openssl-devel dwarves \
  xz tar curl ca-certificates gzip git zstd diffutils findutils perl \
  >/dev/null
# The digest-pinned image ships zstd 1.5.7, but the live F44 repo upgrades
# libzstd (1.6.0) as a dependency of the -devel set above while leaving the
# already-installed zstd binary alone, and zstd refuses to run against a
# mismatched library. Bring the binary to the library version dnf just
# installed (no-op when they already match).
dnf upgrade -y --setopt=install_weak_deps=False --quiet zstd >/dev/null

# Source: cached amzn tree tarball, or a shallow clone of the pinned tag.
mkdir -p /tmp/src
CACHED="/cache/${KERNEL_TAG}.tar.zst"
if [ -f "$CACHED" ]; then
  echo "    using cached source $CACHED"
  tar -C /tmp/src --zstd -xf "$CACHED"
else
  echo "    git clone amazonlinux/linux @ $KERNEL_TAG (shallow)"
  git clone --depth 1 --single-branch --branch "$KERNEL_TAG" \
    https://github.com/amazonlinux/linux /tmp/src/linux
  got=$(git -C /tmp/src/linux rev-parse HEAD)
  [ "$got" = "$KERNEL_COMMIT" ] || { echo "!! commit mismatch: $got != $KERNEL_COMMIT"; exit 1; }
  # Write-then-rename: a failed write must not leave a truncated tarball
  # that the next run would take as a valid cache.
  tar -C /tmp/src --zstd -cf "$CACHED.tmp" linux
  mv "$CACHED.tmp" "$CACHED"
fi
cd /tmp/src/linux

[ "$(git rev-parse HEAD)" = "$KERNEL_COMMIT" ] || { echo "!! cached source is not $KERNEL_COMMIT"; exit 1; }
# HEAD alone says nothing about the files: the patch below must land on the
# exact pinned tree, so a modified cached worktree fails here.
git diff --quiet HEAD -- || { echo "!! cached source worktree differs from $KERNEL_COMMIT"; exit 1; }
echo "    source HEAD $KERNEL_COMMIT, worktree clean"

# Carried kernel patches (fcguest/kernel-patches/README.md): today the stable
# v6.1.193 merge onto amzn 56.393, as one pinned diff. Applied AFTER the
# cache tarball is written, so the cache stays the pristine tag. Each patch
# must match its KERNEL_PATCH_SHA256 pin. `git apply --check` first: a patch
# that no longer applies (e.g. after a KERNEL_TAG bump that already contains
# it) fails the build loudly instead of half-applying.
for p in /patches/*.patch /patches/*.patch.xz; do
  [ -e "$p" ] || continue
  n=$(basename "$p")
  case "$p" in
    *.xz) xz -dc "$p" >"/tmp/$n.plain" ;;
    *)    cp "$p" "/tmp/$n.plain" ;;
  esac
  want=$(printf '%s\n' "$KERNEL_PATCH_SHA256" | awk -v n="$n" '$2 == n { print $1 }')
  [ -n "$want" ] || { echo "!! kernel patch $n is not pinned in KERNEL_PATCH_SHA256"; exit 1; }
  got=$(sha256sum "/tmp/$n.plain" | cut -d' ' -f1)
  [ "$got" = "$want" ] || { echo "!! kernel patch $n sha256 $got != pinned $want"; exit 1; }
  git apply --check "/tmp/$n.plain" || { echo "!! kernel patch does not apply: $n"; exit 1; }
  git apply "/tmp/$n.plain"
  rm -f "/tmp/$n.plain"
  echo "    applied $n (sha256 $got)"
done
echo "    source: $(grep -E '^(VERSION|PATCHLEVEL|SUBLEVEL) =' Makefile | tr '\n' ' ')"

# FC's guest config (amzn-derived, microvm-tuned) + only the options we add.
# NO acpi=off / CMDLINE_DEVICES workarounds: the amzn tree parses FC's ACPI
# tables, so virtio is enumerated via ACPI and the LAPIC timer comes up.
curl -fsSL "$FC_CONFIG_URL" >.config
# Pinned: the kernel SOURCE is verified by commit, and this config decides
# what that source becomes — a tampered one could re-enable vsock loopback
# (see the assertion below). Refresh deliberately when FC_VERSION moves:
#   curl -fsSL "$FC_CONFIG_URL" | sha256sum
echo "${FC_CONFIG_SHA256:-153ca1b40f3312bfb40b7587b471ea548a915f98f480f0d0892a1537957a2147}  .config" | sha256sum -c - >/dev/null || {
  echo "!! guest kernel .config does not match its pinned sha256"; exit 1; }
# Everything built-in (=y): the guest has no module loader, so netfilter/nft
# bits can't be =m. FC's config has TUN off and only the nftables *core*; we
# add the full nftables NAT stack netavark needs for podman *bridged*
# networking (podman network create + --network), plus TUN/FUSE for L3 + podman.
./scripts/config --file .config \
  -e CONFIG_TUN \
  -e CONFIG_FUSE_FS \
  -e CONFIG_NF_TABLES \
  -e CONFIG_NF_TABLES_INET \
  -e CONFIG_NF_TABLES_IPV4 \
  -e CONFIG_NF_TABLES_IPV6 \
  -e CONFIG_NFT_NAT \
  -e CONFIG_NFT_MASQ \
  -e CONFIG_NFT_CT \
  -e CONFIG_NFT_FIB_INET \
  -e CONFIG_NFT_FIB_IPV4 \
  -e CONFIG_NFT_FIB_IPV6 \
  -e CONFIG_NFT_COMPAT \
  -e CONFIG_NFT_REJECT \
  -e CONFIG_NFT_REJECT_INET \
  -e CONFIG_NFT_COUNTER \
  -e CONFIG_NF_CONNTRACK \
  -e CONFIG_NF_NAT \
  -e CONFIG_BRIDGE_NF_EBTABLES \
  -e CONFIG_IKCONFIG \
  -e CONFIG_IKCONFIG_PROC \
  -e CONFIG_VIRTUALIZATION \
  -e CONFIG_KVM \
  -e CONFIG_KVM_INTEL \
  -e CONFIG_KVM_AMD
make olddefconfig >/dev/null

grep -q '^CONFIG_TUN=y'     .config || { echo "!! CONFIG_TUN missing";     exit 1; }
grep -q '^CONFIG_PVH=y'     .config || { echo "!! CONFIG_PVH missing (FC needs PVH)"; exit 1; }
grep -q '^CONFIG_FUSE_FS=y' .config || { echo "!! CONFIG_FUSE_FS missing (rootless podman)"; exit 1; }
grep -q '^CONFIG_ACPI=y'    .config || { echo "!! CONFIG_ACPI missing (needed to drop acpi=off)"; exit 1; }
# The guest agent RPC on vsock 10000 is unauthenticated and runs exec as
# guest root; it is safe only because nothing INSIDE the guest can reach
# vsock. Loopback vsock would let node drive it and defeat root=no (audit I1).
grep -q '^CONFIG_VSOCKETS_LOOPBACK=y' .config && { echo "!! CONFIG_VSOCKETS_LOOPBACK must stay off"; exit 1; }
grep -q '^CONFIG_VHOST_VSOCK=y'       .config && { echo "!! CONFIG_VHOST_VSOCK must stay off"; exit 1; }
true
grep -q '^CONFIG_NFT_NAT=y' .config || { echo "!! CONFIG_NFT_NAT missing (netavark bridged NAT)"; exit 1; }
# KVM for the kvm=yes profile (nested virtualization). Inert in a kvm=no guest:
# the daemon masks VMX/SVM out of its CPUID, so kvm_intel/kvm_amd decline to
# load and /dev/kvm never exists.
grep -q '^CONFIG_KVM_INTEL=y' .config || { echo "!! CONFIG_KVM_INTEL missing (kvm=yes)"; exit 1; }
grep -q '^CONFIG_KVM_AMD=y'   .config || { echo "!! CONFIG_KVM_AMD missing (kvm=yes)"; exit 1; }
grep -q '^CONFIG_NFT_MASQ=y' .config || { echo "!! CONFIG_NFT_MASQ missing (netavark masquerade)"; exit 1; }

make -j"$(nproc)" vmlinux >/dev/null
cp vmlinux /out/vmlinux
cp .config /out/vmlinux.config
echo "    built $(du -h /out/vmlinux | cut -f1) vmlinux: $(grep -a -m1 -oE 'Linux version [0-9][^ ]*' /out/vmlinux)"
EOF

ls -lh "$OUT/vmlinux"
echo "vmlinux ready ($KERNEL_TAG + stable v$KERNEL_STABLE_VERSION, CONFIG_TUN=y, ACPI on)"
