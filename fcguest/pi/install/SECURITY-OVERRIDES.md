# pi install: overrides

`package.json` `overrides` on top of upstream pi 1.10.0's installer root
(upstream itself only overrides `protobufjs` to 7.6.6). Refreshed in the
bump-1172 pass 2026-12-13 (before that bump-latest 2026-12-10): every
override is at the newest npm release, majors included. NOT age-gated:
operator override 2026-12-13 (the 6-week minimum dependency age rule does
not apply to this bump).

- `protobufjs` 7.6.6 -> **8.8.1** (exact, major; published 2026-10-11).
  Replaces upstream's own 7.6.6 override; 8.x drops the `@protobufjs/*`
  helper packages and `@types/node` from the tree.
- `ws` 8.21.0 -> **8.23.2** (exact; 2026-12-09). GHSA-37g9-w4hg-h9qr /
  CVE-2026-140009, CVSS3.1 7.5 DoS, fixed in 8.23.0. Pulled by @google/genai
  and openai (`^8.21.0`).
- `minimatch` 11.0.9 -> **11.0.13** (exact; 2026-12-12). GHSA-cf2h-pxjq-68xw /
  CVE-2026-140008 (fixed 11.0.7), GHSA-c859-jr93-m5j4 / CVE-2026-140006 and
  GHSA-hqmv-qgp3-jx75 / CVE-2026-140007 (fixed 11.0.8). Needs
  `@isaacs/nonrecursive-glob-match ^1.1.0` (lock has 1.1.0).
- `cross-spawn` 7.1.2 -> **8.0.0** (exact, major; 2026-11-29).
  GHSA-ghv9-86vm-4v8m / CVE-2026-137199 (Windows-only; unreachable in the
  Linux guest). 8.x pulls `path-key` 4.0.0 and drops `which`/`isexe`.
  Pinned exactly by pi-coding-agent and pi-mcp upstream.

Lockfile: regenerated with `npm install --package-lock-only --ignore-scripts`
(no `npm update`) under node 22.24.0 / npm 12.2.3 (sha-pinned as in
Dockerfile.guest) inside docker.io/library/fedora@sha256:a7d72ba2…; only the
four overridden packages and their dependency trees changed, every entry keeps
a registry SHA-512 integrity. `npm ls ws minimatch cross-spawn protobufjs`
shows only the pinned versions; pi 1.10.0 starts (`pi --version`) with them.

Drop an override once upstream pi's own lock resolves an equal or newer
version. Remember PI_LOCK_SHA256 in Dockerfile.guest, Dockerfile.rootfs and
verify-rootfs.sh.

2026-12-15: `semver` 7.8.5 -> **7.8.6** (exact; npm 2026-11-02, 43 days, inside
the 6-week age rule). GHSA-rfgr-cjwv-66j6 / CVE-2026-137201, CVSS 6.2 ReDoS in
range parsing (published 2026-12-15, failed the sbom osv gate). Pinned exactly
by pi-coding-agent 1.10.0. Lock entry edited by hand (semver has no
dependencies): version, resolved and the registry SHA-512 integrity, checked
against the downloaded tarball. PI_LOCK_SHA256 updated in all three places.

2026-12-19 (chore/deps-latest, operator waived the 6-week rule): pi stays
1.10.0 (still the npm `latest`). Overrides refreshed to the newest npm release:
`ws` 8.23.2 -> **8.23.4** (exact; 2026-12-18) and `minimatch` 11.0.13 ->
**11.0.19** (exact; 2026-12-19), which raises its
`@isaacs/nonrecursive-glob-match` floor to ^1.1.8 (lock: 1.1.9). protobufjs
8.8.1, cross-spawn 8.0.0 and semver 7.8.6 are already the newest. undici 8.12.4
and brace-expansion 5.0.12 stay as pi pins them (no override). Lock regenerated
with `npm install --package-lock-only --ignore-scripts` under node 22.24.0 / npm
12.2.3 in the pinned fedora base: only those three entries changed. Each new
tarball's sha512 matches its lock integrity, none has install scripts, and
`npm ci` + `pi --version` (1.10.0) work. PI_LOCK_SHA256 = 84ff0822… in all three
places.
