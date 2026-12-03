# pi install: security overrides

`package.json` `overrides` beyond upstream's own `protobufjs 7.6.6`.
Source: koto CVE scan 2026-12-02 (osv-scanner v2.7.0 on the 1.15.1 SBOM).
Each fix version is younger than 6 weeks; taken only because it closes the
listed advisory (operator instruction 2026-12-02 + AGENTS.md security exception).

- `ws` 8.21.0 -> **8.23.1** (exact). GHSA-37g9-w4hg-h9qr / CVE-2026-140009,
  CVSS3.1 7.5 DoS, fixed in 8.23.0. Pulled by @google/genai and openai (`^8.21.0`).
- `minimatch` 11.0.3 -> **11.0.10** (exact). GHSA-cf2h-pxjq-68xw / CVE-2026-140008
  (fixed 11.0.7), GHSA-c859-jr93-m5j4 / CVE-2026-140006 and
  GHSA-hqmv-qgp3-jx75 / CVE-2026-140007 (fixed 11.0.8). pi-coding-agent 1.6.1
  pins 11.0.3 exactly (pi 1.7.0 still does). 11.0.8+ requires
  `@isaacs/nonrecursive-glob-match ^1.1.0`, so that moves 1.0.3 -> 1.1.0.
- `cross-spawn` 7.0.6 -> **7.1.0** (exact). GHSA-ghv9-86vm-4v8m / CVE-2026-137199
  (Windows-only; unreachable in the Linux guest, overridden so scanners stay clean).
  Pinned exactly by pi-coding-agent and pi-mcp 1.6.1.

Lockfile: regenerated with `npm install --package-lock-only --ignore-scripts`
(no `npm update`) under node 22.23.5 / npm 12.2.3 (sha-pinned as in
Dockerfile.guest) inside docker.io/library/fedora@sha256:a7d72ba2…; only the
four entries above changed version, every entry keeps a registry SHA-512
integrity. `npm ls ws minimatch cross-spawn` shows only the fixed versions.

Drop an override once upstream pi's own lock resolves an equal or newer
version. Remember PI_LOCK_SHA256 in Dockerfile.guest, Dockerfile.rootfs and
verify-rootfs.sh.
