# Carried guest-kernel security backports

`fcguest/build-kernel.sh` applies every `*.patch` here, in name order, to the
pinned amzn tree (`KERNEL_TAG`) with `git apply --check` + `git apply`, after
the source cache is written and before the config step. A patch that stops
applying fails the build; it does not get skipped.

Why they exist: the 2026-12-02 CVE scan
(notes/security/cve-2026-12-02.md, tier 2) found three guest-kernel vsock
fixes that landed upstream in 6.1.191 but are not in
`microvm-kernel-6.1.188-56.393.amzn2023`. That is still the newest amzn 6.1
microvm tag (`git ls-remote --tags` on 2026-12-02), so a tag bump is not
possible. vsock is the host-guest channel fc-agent uses.

Each file is the verbatim `linux-6.1.y` stable commit, fetched from
`https://git.kernel.org/stable/p/<commit>`. They are applied oldest first,
in the order they went into 6.1.191:

- 0001: CVE-2026-90138, "vsock: don't check the listener's sk_err in vsock_accept()"
  - 6.1.y commit c99d12052f663d9914bc944302fee5a1d50d8ca5 (upstream b8c899cf5e7b)
  - sha256 de0186a407e1fd20fd372115c1b6100c4951add90bc18d51e74dc38c6dbf8a9a
- 0002: CVE-2026-99213, "vsock: treat TCP_CLOSING as once-established"
  - 6.1.y commit f89770c7365748d9d6a2ae07d1c23497ca21ec07 (upstream 4f6ac74fa594)
  - sha256 4776d306bda2424183e05b4eecf66b18756e731f0fe217a7b711f8f2f7a5d215
- 0003: CVE-2026-99123, "vsock/virtio: validate packet source for connected sockets"
  - 6.1.y commit c0a3a786a5e8b5007d6a3c34721ab052399ab2ad (upstream dee44f41f206)
  - sha256 974795a4c4245e23f2ecfd36dbc1ae4694ffccb6177ccc7efb965649b1ed1559

The patches change no Kconfig, so the kernel `.config` is unchanged.

When to drop them: once an amzn microvm tag at 6.1.191 or later (or one that
backports these subjects) exists, bump `KERNEL_TAG`/`KERNEL_COMMIT` and
delete the patches. If one is already in the new tree, `git apply --check`
fails, which is the signal to delete it.

Not covered here: the other 11 tier-3 kernel fixes from the same scan
(overlayfs x3, nft_ct, af_unix, tcp, ipv4, net/sched, bpf, io_uring and
others; see the report). They are
guest-internal, with no host-guest boundary involved, and are left for the
next amzn tag instead of growing a private patch stack.
