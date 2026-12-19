#!/bin/sh
# build-kernel.sh — guest vmlinux for Firecracker groups.
#
# Source = VANILLA kernel.org STABLE (newest release of the current mainline
# series, moniker "stable" in kernel.org/releases.json — NOT an -rc): the
# release tarball linux-$KERNEL_VERSION.tar.xz, pinned by sha256 AND verified
# against the detached signature (linux-$KERNEL_VERSION.tar.sign, over the
# uncompressed tar) of a stable maintainer key checked in under
# fcguest/kernel-keys/ (Greg Kroah-Hartman
# 647F28654894E3BD457199BE38DBBDC86092693E, Sasha Levin
# E27E5D8A3403A2EF66873BBCDEA66FF797772CDC; fingerprints from
# kernel.org/signature.html, asserted below — the build refuses any other key).
# kernel.org's sha256sums.asc is signed by the kernel.org autosigner
# (B8868C80BA62A1FFFAF5FDA9632D3A06589DA6B1), not a maintainer: use it only
# to cross-check KERNEL_TARBALL_SHA256 when bumping, never as authenticity.
#
# Config = Firecracker's own 6.18 guest config
# (resources/guest_configs/microvm-kernel-ci-x86_64-6.18.config at FC_VERSION,
# sha256-pinned) — FC publishes no 7.x guest config — brought forward with
# `make olddefconfig` (symbols new since 6.18 take their Kconfig defaults; the
# build prints them via listnewconfig into vmlinux.newconfig for review), then
# the options koto needs (CONFIG_TUN for L3 TAP + rootless podman pasta,
# FUSE_FS + NF_TABLES for rootless podman storage/net, KVM for the kvm=yes
# nested-virtualization profile, IKCONFIG for verification) + the hardening
# overrides (MODULES off, HARDENED_USERCOPY on by default, DEVMEM off,
# LOCKDOWN in confidentiality mode, Yama, no multicast routing, no
# io_uring). A guard fails the build if any of them is not in the
# final .config as intended.
#
# WHY 7.x STABLE, not the 6.18 LTS (operator decision 2026-12-06): the stable
# series carries fixes the LTS had not yet received (all four HIGH CVEs found
# open in 6.18.y by the kcve-gap check are fixed in 7.3.8). This is a
# deliberate exception to the six-week age rule — a stable release is pinned
# the day it ships, because the point is the fixes. The price:
# - Firecracker officially supports only 6.1 and 6.18 guests. A 7.x guest is
#   outside its test matrix, so koto's own boot/regression smoke (ACPI, vsock,
#   agent turn, steer/interrupt, TUN, rootless podman + bridge, kvm yes/no,
#   lockdown/yama) IS the release gate for every bump.
# - A stable series lives ~3 months. UPDATE PATH: bump to the newest stable
#   release (same series while it is maintained), and move to the next series
#   BEFORE the pinned one is marked EOL in releases.json.
#   .github/workflows/kernel-watch.yml opens an issue when a newer stable
#   exists, and a separate, louder one when the pinned series goes EOL.
#
# Removed attack surface no koto feature uses (kcve-gap, 2026-12-06):
# IP_MROUTE / IPV6_MROUTE (multicast routing — guests never route multicast)
# and IO_URING (operator decision 2026-12-06). io_uring goes entirely because
# its zero-copy-RX part cannot be cut alone: IO_URING_ZCRX is a promptless
# "def_bool y" on IO_URING+PAGE_POOL+INET+NET_RX_BUSY_POLL, and VIRTIO_NET
# selects PAGE_POOL. Nothing koto runs in a guest needs io_uring: fc-agent
# (Go) never uses it, node's libuv falls back to its thread pool on ENOSYS,
# podman/crun/conmon/netavark/pasta/dnf don't use it, and Firecracker's
# io_uring block engine runs in the HOST kernel. Guest workloads that insist
# on io_uring (liburing, tokio-uring) get ENOSYS. Guarded off below.
#
# LOCKDOWN + YAMA (koto 1.16, operator decision 2026-12-06): FC's config names
# lockdown and yama in CONFIG_LSM but compiles neither in, so the string was
# silently ignored. Now built in and guarded:
# - SECURITY_LOCKDOWN_LSM(+_EARLY) with LOCK_DOWN_KERNEL_FORCE_CONFIDENTIALITY:
#   guest root can neither modify the running kernel nor read kernel memory
#   (/dev/mem, /proc/kcore, kprobes, BPF kernel reads, perf kernel sampling,
#   hibernation, raw ioport/MSR access, debugfs, kexec). Not reversible from
#   inside the guest: lockdown can only be raised, never lowered.
# - SECURITY_YAMA: the daemon sets ptrace_scope=3 (no ptrace at all) on the
#   kernel command line (sysctl.kernel.yama.ptrace_scope=3, daemon/fc.go),
#   applied by do_sysctl_args() before init runs, and Yama locks the value
#   once it reaches 3 — guest root can't lower it.
# Trade-off: no kprobes/kcore/BPF kernel tracing (bpftrace, perf -a kernel
# symbols) and no ptrace in guests at all — strace -p, gdb attach, gdb/strace
# of a child (PTRACE_TRACEME is denied too), criu, rr. Agents debugging their
# own code inside a group lose strace/gdb.
#
# Why vanilla kernel.org and not the amzn tree (since koto 1.16):
# - Through 1.15 the guest was amazonlinux/linux microvm-kernel 6.1 (+ a
#   hand-merged stable patch), because vanilla 6.1 could not parse
#   Firecracker's ACPI tables -> acpi=off -> no LAPIC timer -> every idle
#   microVM busy-polled a host CPU (~100%). Vanilla 6.18 on FC v1.18.0 boots
#   WITHOUT acpi=off (0 ACPI errors, clockevent lapic-deadline, clocksource
#   kvm-clock); the smoke re-checks this for every 7.x bump.
# - Firecracker builds its 6.18 guests from the general AL2023 kernel6.18 tags
#   with NO microvm patches (resources/patches/ only covers 5.10/6.1), so the
#   amzn tree carries nothing microVM-specific; amzn tags also lag kernel.org
#   by 2-4 weeks, and there is no amzn 7.x at all.
# Full history and numbers: docs/kernel-amzn-vs-vanilla.md.
#
# Bumping: change KERNEL_VERSION and KERNEL_TARBALL_SHA256 below (cross-check
# the sha against https://cdn.kernel.org/pub/linux/kernel/v7.x/sha256sums.asc),
# rebuild (`make kernel`), re-run the boot smoke. The signature check needs no
# change while the same maintainers sign stable releases. When FC_VERSION
# moves, re-pin FC_CONFIG_SHA256 and re-diff the config.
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

# Pins. kernel.org 7.3.10 (moniker "stable") was released 2026-12-19 and pinned
# the same day (see WHY 7.x STABLE above). Read by scripts/supplychain/sbomagg (SBOM) and
# .github/workflows/kernel-watch.yml — keep the KEY="${KEY:-value}" shape.
KERNEL_VERSION="${KERNEL_VERSION:-7.3.10}"
# sha256 of linux-$KERNEL_VERSION.tar.xz (as listed in kernel.org's
# autosigner-signed sha256sums.asc). The signature is over the uncompressed
# tar, so both are checked: this pin for the exact bytes, the .sign for who released them.
KERNEL_TARBALL_SHA256="${KERNEL_TARBALL_SHA256:-42d0e97a7573f377b98f372b69a71c4e7551c9694937917134f076d4961030a1}"
FC_VERSION="${FC_VERSION:-v1.18.0}"                          # guest-config source tag
# sha256 of FC's microvm-kernel-ci-x86_64-6.18.config at FC_VERSION. The source
# is verified by sha + signature; this config decides what it becomes — a
# tampered one could re-enable vsock loopback (see the guard below). Refresh
# deliberately when FC_VERSION moves:  curl -fsSL "$FC_CONFIG_URL" | sha256sum
FC_CONFIG_SHA256="${FC_CONFIG_SHA256:-ba22401a0c7292a4c024ebcd10a562d4a1f1bfd2faed671406d3b159c0cf5215}"
# Pinned by DIGEST: the builder image decides the compiler that produces
# vmlinux, so a moving tag means a moving kernel binary. Deliberately still
# the fedora:44 digest after the guest base moved to 45: bumping it changes
# the compiler, so it moves only with a deliberate kernel rebuild.
BUILDER="${BUILDER:-docker.io/library/fedora@sha256:15da97ed9aa94dd3d92c3925eb89520f6c80e07ea7ee24cba848d1f8b6912b3e}"
KERNEL_URL="https://cdn.kernel.org/pub/linux/kernel/v${KERNEL_VERSION%%.*}.x/linux-${KERNEL_VERSION}.tar.xz"
FC_CONFIG_URL="https://raw.githubusercontent.com/firecracker-microvm/firecracker/${FC_VERSION}/resources/guest_configs/microvm-kernel-ci-x86_64-6.18.config"
# The only keys allowed to sign the tarball (primary-key fingerprints).
KERNEL_SIGNERS="647F28654894E3BD457199BE38DBBDC86092693E E27E5D8A3403A2EF66873BBCDEA66FF797772CDC"

echo "==> building guest vmlinux (kernel.org linux-$KERNEL_VERSION, FC $FC_VERSION 6.18 config + olddefconfig)"

# Either engine, docker first when both are present — same resolution as the
# Makefile and build-rootfs.sh, so one host never builds half its assets with
# one engine and half with the other.
CONTAINER="${CONTAINER:-$(command -v docker 2>/dev/null || command -v podman 2>/dev/null || true)}"
[ -n "$CONTAINER" ] || { echo "podman or docker is required to build the guest kernel"; exit 1; }
"$CONTAINER" run --rm -i --security-opt label=disable \
  -e KERNEL_VERSION="$KERNEL_VERSION" \
  -e KERNEL_TARBALL_SHA256="$KERNEL_TARBALL_SHA256" \
  -e KERNEL_URL="$KERNEL_URL" \
  -e KERNEL_SIGNERS="$KERNEL_SIGNERS" \
  -e FC_CONFIG_URL="$FC_CONFIG_URL" \
  -e FC_CONFIG_SHA256="$FC_CONFIG_SHA256" \
  -v "$OUT:/out" \
  -v "$CACHE:/cache" \
  -v "$HERE/fcguest/kernel-keys:/keys:ro" \
  "$BUILDER" bash -eu <<'EOF'
# Fedora equivalents of the Debian set: build-essential -> gcc/make,
# libelf-dev -> elfutils-libelf-devel, libssl-dev -> openssl-devel,
# xz-utils -> xz. dwarves supplies pahole, which the kernel's BTF generation
# needs. diffutils/findutils/perl are implicit on Ubuntu but not in the
# minimal Fedora image, and the kernel build shells out to all three.
# gnupg2 verifies the tarball signature.
dnf install -y --setopt=install_weak_deps=False --quiet \
  gcc make bc bison flex elfutils-libelf-devel openssl-devel dwarves \
  xz tar curl ca-certificates gzip zstd diffutils findutils perl gnupg2 \
  >/dev/null
# The digest-pinned image ships zstd 1.5.7, but the live F44 repo upgrades
# libzstd (1.6.0) as a dependency of the -devel set above while leaving the
# already-installed zstd binary alone, and zstd refuses to run against a
# mismatched library. Bring the binary to the library version dnf just
# installed (no-op when they already match).
dnf upgrade -y --setopt=install_weak_deps=False --quiet zstd >/dev/null

# Source: cached or downloaded tarball, accepted only if it matches the pin.
TB="/cache/linux-${KERNEL_VERSION}.tar.xz"
if [ ! -f "$TB" ]; then
  echo "    download $KERNEL_URL"
  # Write-then-rename (per-process tmp name): a failed or concurrent download
  # must not leave or clobber a truncated tarball.
  curl -fsSL "$KERNEL_URL" -o "$TB.tmp.$$"
  mv "$TB.tmp.$$" "$TB"
fi
got=$(sha256sum "$TB" | cut -d' ' -f1)
[ "$got" = "$KERNEL_TARBALL_SHA256" ] || { echo "!! linux-$KERNEL_VERSION.tar.xz sha256 $got != pinned $KERNEL_TARBALL_SHA256"; exit 1; }
echo "    tarball sha256 $got (pinned)"

# Signature: kernel.org signs the UNCOMPRESSED tar. Throwaway keyring holding
# exactly the checked-in keys; assert their fingerprints before trusting it.
export GNUPGHOME=/tmp/gnupg; mkdir -m 700 "$GNUPGHOME"
gpg --batch --quiet --import /keys/*.asc 2>/dev/null
have=$(gpg --batch --with-colons --fingerprint | awk -F: '$1=="pub"{p=1;next} $1=="fpr"&&p{print $10;p=0}' | sort | tr '\n' ' ')
want=$(printf '%s\n' $KERNEL_SIGNERS | sort | tr '\n' ' ')
[ "$have" = "$want" ] || { echo "!! fcguest/kernel-keys fingerprints [$have] != [$want]"; exit 1; }
curl -fsSL "${KERNEL_URL%.xz}.sign" -o /tmp/linux.tar.sign
xz -dc "$TB" >/tmp/linux.tar
# gpg's own exit code is not the verdict (it is non-zero for e.g. an
# untrusted-but-valid key in this throwaway keyring); the GOODSIG + VALIDSIG
# fingerprint checks below are, so record the rc and decide on the status.
gpgrc=0
gpg --batch --status-fd 3 --verify /tmp/linux.tar.sign /tmp/linux.tar 3>/tmp/gpg.status 2>/dev/null || gpgrc=$?
grep -q '^\[GNUPG:\] GOODSIG ' /tmp/gpg.status || { echo "!! tarball signature not GOODSIG (gpg rc $gpgrc):"; cat /tmp/gpg.status; exit 1; }
# VALIDSIG field 12 = primary-key fingerprint of the signer.
signer=$(awk '$2=="VALIDSIG"{print $12}' /tmp/gpg.status)
case " $KERNEL_SIGNERS " in *" $signer "*) ;; *) echo "!! signed by $signer, not a pinned stable maintainer"; exit 1 ;; esac
grep '^\[GNUPG:\] VALIDSIG ' /tmp/gpg.status | sed 's/^/    /'
mkdir -p /tmp/src; tar -C /tmp/src -xf /tmp/linux.tar; rm -f /tmp/linux.tar
cd "/tmp/src/linux-$KERNEL_VERSION"
echo "    source: $(grep -E '^(VERSION|PATCHLEVEL|SUBLEVEL) =' Makefile | tr '\n' ' ')"

# FC's 6.18 guest config + only the options we add. NO acpi=off /
# CMDLINE_DEVICES workarounds: vanilla kernels since 6.18 parse FC's ACPI
# tables, so virtio is enumerated via ACPI and the LAPIC timer comes up.
curl -fsSL "$FC_CONFIG_URL" >.config
echo "$FC_CONFIG_SHA256  .config" | sha256sum -c - >/dev/null || {
  echo "!! guest kernel .config does not match its pinned sha256"; exit 1; }
# Symbols that exist in this kernel but not in FC's 6.18 config, with the
# default olddefconfig is about to give them — the review list for a series
# bump (published next to vmlinux as vmlinux.newconfig).
make listnewconfig >/tmp/newconfig.raw 2>/dev/null
sed -n '/^CONFIG_/p' /tmp/newconfig.raw >/tmp/newconfig
echo "    $(wc -l </tmp/newconfig) symbols new vs FC's 6.18 config ($(awk '/=y$/{n++} END{print n+0}' /tmp/newconfig) default y)"
# Everything built-in (=y): the guest has no module loader, so netfilter/nft
# bits can't be =m. FC's config has TUN off and only the nftables *core*; we
# add the full nftables NAT stack netavark needs for podman *bridged*
# networking (podman network create + --network), plus TUN/FUSE for L3 + podman.
# (CONFIG_NFT_COUNTER, in the 6.1 list, no longer exists since 6.18: the
# counter expression is built into nf_tables itself.)
ADD="TUN FUSE_FS NF_TABLES NF_TABLES_INET NF_TABLES_IPV4 NF_TABLES_IPV6
  NFT_NAT NFT_MASQ NFT_CT NFT_FIB_INET NFT_FIB_IPV4 NFT_FIB_IPV6 NFT_COMPAT
  NFT_REJECT NFT_REJECT_INET NF_CONNTRACK NF_NAT BRIDGE_NF_EBTABLES
  IKCONFIG IKCONFIG_PROC VIRTUALIZATION KVM KVM_INTEL KVM_AMD"
# Hardening overrides of FC's 6.18 config (posture regressions vs the 6.1 one):
# - MODULES off: nothing is =m, but MODULES=y keeps init_module/finit_module
#   reachable for guest root with no MODULE_SIG.
# - HARDENED_USERCOPY_DEFAULT_ON: FC builds HARDENED_USERCOPY but leaves it
#   disabled at boot; turn the check on.
# - DEVMEM off: no /dev/mem in a microVM guest.
# - SECURITY_LOCKDOWN_LSM(+_EARLY) + LOCK_DOWN_KERNEL_FORCE_CONFIDENTIALITY,
#   SECURITY_YAMA: see the header. The FORCE_* default is a Kconfig choice;
#   enabling CONFIDENTIALITY and clearing the other two members pins it.
# - IP_MROUTE / IPV6_MROUTE / IO_URING off: attack surface no koto feature
#   uses (see the header). IO_URING_ZCRX then has no .config line at all, so
#   it is asserted absent below rather than "not set".
ON="HARDENED_USERCOPY_DEFAULT_ON SECURITY_LOCKDOWN_LSM SECURITY_LOCKDOWN_LSM_EARLY
  LOCK_DOWN_KERNEL_FORCE_CONFIDENTIALITY SECURITY_YAMA"
OFF="MODULES DEVMEM LOCK_DOWN_KERNEL_FORCE_NONE LOCK_DOWN_KERNEL_FORCE_INTEGRITY
  IP_MROUTE IPV6_MROUTE IO_URING"
args=""
for o in $ADD $ON; do args="$args -e CONFIG_$o"; done
for o in $OFF; do args="$args -d CONFIG_$o"; done
./scripts/config --file .config $args
make olddefconfig >/dev/null

# Guard: every addition/override must survive olddefconfig as intended — a
# symbol that was renamed or lost a dependency silently drops otherwise.
bad=0
for o in $ADD $ON PVH ACPI; do
  grep -q "^CONFIG_$o=y\$" .config || { echo "!! CONFIG_$o is not =y in the final .config"; bad=1; }
done
for o in $OFF; do
  grep -q "^# CONFIG_$o is not set\$" .config || { echo "!! CONFIG_$o is not off in the final .config"; bad=1; }
done
# The guest agent RPC on vsock 10000 is unauthenticated and runs exec as
# guest root; it is safe only because nothing INSIDE the guest can reach
# vsock. Loopback vsock would let node drive it and defeat root=no (audit I1).
# IO_URING_ZCRX: promptless, can only disappear with IO_URING (see above).
ABSENT="VSOCKETS_LOOPBACK VHOST_VSOCK IO_URING_ZCRX"
for o in $ABSENT; do
  if grep -q "^CONFIG_$o=[ym]" .config; then echo "!! CONFIG_$o must stay off"; bad=1; fi
done
# CONFIG_LSM decides which built-in LSMs actually initialise: a built-in LSM
# missing from the string is silently skipped. The daemon never passes lsm=.
lsm=$(sed -n 's/^CONFIG_LSM="\(.*\)"$/\1/p' .config)
for l in lockdown yama; do
  case ",$lsm," in *",$l,"*) ;; *) echo "!! CONFIG_LSM=\"$lsm\" lacks $l"; bad=1 ;; esac
done
[ "$bad" = 0 ] || exit 1
echo "    config guards passed: =y [$ADD $ON PVH ACPI] off [$OFF] absent [$ABSENT] LSM=\"$lsm\""
# KVM for the kvm=yes profile is inert in a kvm=no guest: the daemon masks
# VMX/SVM out of its CPUID, so kvm_intel/kvm_amd decline to load and /dev/kvm
# never exists.

make -j"$(nproc)" vmlinux >/dev/null
# Check the version BEFORE publishing: /out/vmlinux is make's target, so a
# rejected kernel copied there would satisfy the next `make kernel`.
v=$(grep -a -m1 -oE 'Linux version [0-9][^ ]*' vmlinux)
echo "    built $(du -h vmlinux | cut -f1) vmlinux: $v"
[ "$v" = "Linux version $KERNEL_VERSION" ] || { echo "!! built '$v', expected 'Linux version $KERNEL_VERSION'"; exit 1; }
cp .config /out/vmlinux.config
cp /tmp/newconfig /out/vmlinux.newconfig
cp vmlinux /out/vmlinux
EOF

ls -lh "$OUT/vmlinux"
echo "vmlinux ready (kernel.org linux-$KERNEL_VERSION, signature verified, ACPI on)"
