# Guest-kernel patch on top of the pinned amzn tree

`fcguest/build-kernel.sh` applies every `*.patch` / `*.patch.xz` here, in
name order, to the pinned amzn tree (`KERNEL_TAG` / `KERNEL_COMMIT`) with
`git apply --check` + `git apply`, after the source cache is written and
before the config step. Every patch must be pinned in `KERNEL_PATCH_SHA256`
(sha256 of the decompressed patch). An unpinned, altered or non-applying
patch fails the build; nothing gets skipped.

## 0001: stable v6.1.193 merged onto amzn 56.393

Why: the operator asked for Linux 6.1.193 (kernel.org 2026-11-23) on
2026-12-02, because it closes K4-K14 of notes/security/cve-2026-12-02.md
(incl. CVE-2026-98432, AV:N/PR:N, and CVE-2026-99999, S:C). The 6-week rule
was waived for it. `git ls-remote --tags` on amazonlinux/linux (2026-12-02)
still shows `microvm-kernel-6.1.188-56.393.amzn2023` as the newest 6.1
microvm tag, so a tag bump isn't available. A vanilla kernel is not an option
either (no ACPI on Firecracker, so idle busy-poll; see
docs/kernel-amzn-vs-vanilla.md).

What: the same thing Amazon does when it rebases its microvm branch. We take a
real 3-way `git merge`. Base is vanilla v6.1.188, ours is amzn 56.393
(8785eb28), theirs is stable v6.1.193. The patch is
`git diff 8785eb28-tree..merge-tree`:

- file: `0001-stable-v6.1.188-to-v6.1.193-on-amzn-56.393.patch.xz`
- decompressed sha256 `14dfc6e6dd81aa960adc0bfbb642cfbcfebd538208544fa6cc79649f55d13c25`
  (17.4 MB, 4203 files). Applied to the pristine amzn tree, it gives tree
  `5a0257af`, the merge tree; checked.
- result: `SUBLEVEL = 193`. The build prints `Linux version 6.1.193+`. The
  asset is `vmlinux_6.1.193+_x86_64.zst`. The `+` is kbuild's "not at a clean
  tag" marker, same as the 6.1.188+ build in 1.15.2.

Inputs, verified 2026-12-02:

- `linux-6.1.188.tar` and `linux-6.1.193.tar` from cdn.kernel.org. GPG
  VALIDSIG by Greg Kroah-Hartman `647F28654894E3BD457199BE38DBBDC86092693E`.
  The key came via kernel.org WKD, and its fingerprint matches
  https://www.kernel.org/signature.html.
  - tar.xz sha256 6.1.188: `ed4d0acb1307c235230c89efc094e210e6290593f94a7e617f28b1001101a33a`
  - tar.xz sha256 6.1.193: `e47276bbbc8aa191c5421ff2f6e0da87e25073042bc242e4afb1e53ab4ddcd80`
- Cross-check: the incremental patches 188→193 match incr/sha256sums.asc.
  Applied to the signed 6.1.188 tree, they give exactly the signed 6.1.193
  tree (git tree `327f773f`).
- amzn: the cached source HEAD must equal `KERNEL_COMMIT` (8785eb28), and the
  build checks this.

Conflicts: 31 files. All were resolved by hand, and every one is listed with
its reasoning in `MERGE-RESOLUTIONS.md`. Rule: keep the stable fix semantics,
and keep amzn-only ACPI/microvm code and backports. Where amzn already
carries a newer upstream equivalent, it was kept (jitterentropy, blk-mq cached
rq, bridge/ip_output csum validation, nft hook helper, sctp cookie layout).
The auto-merge also produced some *clean* duplicates. These were found and
removed: sctp INIT validation, smb set_need_reco + reconnect loop, and the tap
xdp probe. Build: 0 compiler warnings. SCTP, CIFS, macvtap, mlx5, ceph and
arm64 are not in the x86 guest config, so those resolutions are
source-reviewed only.

Config: `make olddefconfig` against the Firecracker v1.18.0 guest config plus
koto's additions. Compared with the 56.393 build, the only change is that
`# CONFIG_NTFS_FS is not set` disappears, because stable deleted the legacy
fs/ntfs driver, which was already off. No hardening or security option
changed.

The three vsock backports carried before (CVE-2026-90138, -99213, -99123;
6.1.y commits c99d1205, f89770c7, c0a3a786) landed in 6.1.191 and are
contained in 0001. They reverse-apply on the result, so they were removed.

When to drop 0001: once an amzn microvm tag at 6.1.193 or later exists, bump
`KERNEL_TAG`/`KERNEL_COMMIT` and delete it. Follow-up: replace the committed
diff with a pinned stable commit plus the expected tree hash.
