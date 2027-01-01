# pi install: overrides

`package.json` `overrides` on top of upstream pi 1.12.0's installer root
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
shows only the pinned versions; pi 1.11.0 starts (`pi --version`) with them.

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

2026-12-22 (update-all, operator waived the 6-week rule): pi 1.10.0 ->
**1.11.0** (npm `latest`, GitHub release v1.11.0 published 2026-12-21T22:24:09Z,
not a prerelease). Installer root taken from the release assets
(pi-coding-agent-install-package.json sha256 d01c1896…a4783c,
pi-coding-agent-install-package-lock.json d78e1cc0…b2def), both checked against
the release SHA256SUMS and the GitHub API asset digests. The eight
@earendil-works/* 1.11.0 entries upstream left without an integrity got their
registry dist.integrity (each equal to the tarball's own sha512). Upstream
still locks undici 8.12.4 and brace-expansion 5.0.12, so no override for them.
Overrides: `minimatch` 11.0.19 -> **11.0.21** (newest); protobufjs 8.8.1, ws
8.23.4, cross-spawn 8.0.0 and semver 7.8.6 already newest. Lock regenerated
with `npm install --package-lock-only --ignore-scripts` under node 22.24.0 /
npm 12.2.3 in the pinned fedora base; 10 entries changed, each verified
lock integrity == registry == tarball sha512. `npm ci` + `pi --version`
(1.11.0) work, no package has install scripts. PI_LOCK_SHA256 = 76cfb8eb… in
all three places.

2026-12-31 (CVE fixes, operator request; younger than 6 weeks for that reason only):
`minimatch` 11.0.21 -> **11.0.25** (2026-12-25), `@isaacs/nonrecursive-glob-match`
1.1.9 -> **1.1.13** (2026-12-25) and `brace-expansion` 5.0.12 -> **5.1.6**
(2026-12-17), the last two because 11.0.25 needs them. GHSA-p9q2-3w37-w9wr /
CVE-2026-162207 and GHSA-69rp-mmxg-f33g / CVE-2026-162208. Same maintainers, npm
provenance, no install scripts, no new dependencies.

**pi starts from `dist/cli.js` now, not from `dist/bundle/cli.js`.** The bundle has
its own copies of these packages, so no override ever reached the code that ran.
With upstream's regression triggers the bundle of pi 1.11.0, and of 1.12.0, is
affected by both CVEs; `dist/cli.js` with this lock is not. It costs about 2 s more
CPU per start of pi. Go back to the bundle only when it is shown to be fixed.
`cross-spawn` has no override any more: upstream's 7.1.2 has the fixes for
CVE-2026-137197, -137198 and -137199, and pi's own code cannot load 8.0.0.
PI_LOCK_SHA256 = 619d9996… in all three places.

2027-01-01 (#321, operator waived the 6-week rule): pi 1.11.0 -> **1.12.0** (npm
`latest`, 2026-12-25). Installer root from the release assets (package.json sha256
2d29ee73…85007a0, lock 723aded7…740b85), both == its SHA256SUMS. The eight
@earendil-works/* entries without an integrity were filled in as before. Overrides:
`minimatch` 11.0.25 -> **11.0.33** and `@isaacs/nonrecursive-glob-match` 1.1.13 ->
**1.1.15**; the others are already the newest. `semver` equals upstream's now. undici
8.12.4 and cross-spawn 7.1.2 stay as pi pins them. Lock regenerated with node 24.24.0 /
npm 12.2.3 in the pinned fedora base; 12 entries changed, each lock integrity ==
registry == tarball sha512. `npm ci` and `pi --version` (1.12.0, from `dist/cli.js`)
work, no package has install scripts. PI_LOCK_SHA256 = 23d55901… in all three places.
