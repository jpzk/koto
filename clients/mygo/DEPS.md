# Dependency closure (koto/clients/mygo)

Generated 2026-12-19 (deps-latest) in the pinned golang container with
`GOWORK=off go list -m -f '{{.Path}} {{.Version}} {{.Time}}' all`.
The 42-day age rule is waived by the operator for this bump (deps-latest):
every module is at the newest version `go get -u ./...` resolves.
Modules younger than 42 days: 14 (listed below with their age).

Closure (path, version, release date, age in days, direct/indirect):

- github.com/ProtonMail/go-crypto v1.4.1, 2026-03-18, 276d, indirect
- github.com/bits-and-blooms/bitset v1.24.6, 2026-07-10, 162d, indirect
- github.com/charmbracelet/colorprofile v0.4.3, 2026-03-09, 285d, indirect
- github.com/charmbracelet/ultraviolet v0.0.0-20261216112014-4a8c41abade1, 2026-12-16, 3d, direct
- github.com/charmbracelet/x/ansi v0.12.1, 2026-12-15, 4d, indirect
- github.com/charmbracelet/x/exp/ordered v0.1.0, 2024-06-17, 915d, indirect
- github.com/charmbracelet/x/term v0.2.2, 2025-10-31, 414d, indirect
- github.com/charmbracelet/x/termios v0.1.1, 2025-01-31, 687d, indirect
- github.com/charmbracelet/x/vt v0.1.2, 2026-12-04, 15d, direct
- github.com/charmbracelet/x/windows v0.2.2, 2025-08-06, 500d, indirect
- github.com/clipperhouse/displaywidth v0.11.0, 2026-02-17, 305d, indirect
- github.com/clipperhouse/stringish v0.1.1, 2025-10-14, 431d, indirect
- github.com/clipperhouse/uax29/v2 v2.7.0, 2026-02-16, 306d, indirect
- github.com/cloudflare/circl v1.6.2, 2025-12-22, 362d, indirect
- github.com/ebitengine/purego v0.11.3, 2026-11-01, 48d, indirect
- github.com/egoist/mygo v0.11.1, 2026-12-02, 17d, direct
- github.com/go-text/typesetting v0.3.5, 2026-09-04, 106d, indirect
- github.com/go-text/typesetting-utils v0.0.0-20260419141703-4ffe8874dabc, 2026-04-19, 244d, indirect
- github.com/hajimehoshi/go-mp3 v0.3.4, 2022-11-02, 1508d, indirect
- github.com/icza/bitio v1.1.0, 2021-12-07, 1838d, indirect
- github.com/jfreymuth/oggvorbis v1.0.6, 2026-11-22, 27d, indirect
- github.com/klauspost/compress v1.18.6, 2026-04-30, 233d, indirect
- github.com/lucasb-eyer/go-colorful v1.4.1, 2026-08-02, 139d, indirect
- github.com/makiuchi-d/gozxing v0.1.1, 2021-10-05, 1910d, direct (added 2026-12-28, see "mygo-scan" below)
- github.com/mattn/go-runewidth v0.0.33, 2026-12-11, 8d, indirect
- github.com/mewkiz/flac v1.0.14, 2026-08-19, 122d, indirect
- github.com/mewkiz/pkg v0.0.0-20250417130911-3f050ff8c56d, 2025-04-17, 611d, indirect
- github.com/mewpkg/term v0.0.0-20241026122259-37a80af23985, 2024-10-26, 784d, indirect
- github.com/muesli/cancelreader v0.2.2, 2022-06-22, 1641d, indirect
- github.com/rivo/uniseg v0.4.7, 2024-02-08, 1045d, indirect
- github.com/tphakala/go-aac v0.7.1, 2026-10-10, 70d, indirect
- github.com/tphakala/simd v1.11.0, 2026-09-18, 92d, indirect
- github.com/ulikunitz/xz v0.5.15, 2025-08-29, 477d, indirect
- github.com/xo/terminfo v1.3.1, 2026-11-04, 45d, indirect
- go.digitalxero.dev/rpm v0.3.4, 2026-10-09, 71d, indirect
- golang.org/x/crypto v0.61.0, 2026-12-09, 10d, indirect
- golang.org/x/exp v0.0.0-20231006140011-7918f672742d, 2023-10-06, 1170d, indirect
- golang.org/x/image v0.49.0, 2026-12-09, 10d, direct
- golang.org/x/mod v0.43.0, 2026-11-09, 40d, indirect
- golang.org/x/net v0.65.0, 2026-12-09, 10d, direct
- golang.org/x/sync v0.25.0, 2026-10-15, 65d, indirect
- golang.org/x/sys v0.51.0, 2026-12-02, 17d, indirect
- golang.org/x/term v0.49.0, 2026-12-09, 10d, indirect
- golang.org/x/text v0.45.0, 2026-12-09, 10d, indirect
- golang.org/x/tools v0.53.0, 2026-11-17, 32d, indirect
- golang.org/x/xerrors v0.0.0-20200804184101-5ec99f83aff1, 2020-08-04, 2337d, indirect (gozxing, added 2026-12-28)

## deps-latest update (2026-12-19)

- github.com/egoist/mygo v0.7.4 -> v0.11.1 (newest semver release;
  v1.0.0-beta.* are prereleases and are not picked by `go get -u`).
- github.com/charmbracelet/x/vt v0.1.0 -> v0.1.2, x/ansi v0.11.7 -> v0.12.1,
  ultraviolet 20260303 -> 20261216, x/image v0.46.0 -> v0.49.0,
  x/net v0.59.0 -> v0.65.0, x/sys v0.48.0 -> v0.51.0, x/text v0.43.0 -> v0.45.0.
- Breaking changes read (v0.8.0 .. v0.11.1 changelog): every key reaches
  HandleInput (term.go switches on named keys and ignores KeyUnknown),
  Element.Key after a state read panics in ui.Tester (no panic in the suite),
  AutoFocus takes FocusOptions (calls compile unchanged). No code change needed.
- bridge: grpc v1.85.1 -> v1.86.0, genproto/rpc 20261208 -> 20261214.

## mygo-ui update (2026-12-14)

- No new module in either closure. clients/mygo/go.mod only promotes
  golang.org/x/image v0.46.0 and golang.org/x/net v0.59.0 from indirect to
  direct (same versions, go.sum unchanged in content). The e2e driver
  (clients/mygo/e2e/driver, build tag !js) speaks CDP over
  golang.org/x/net/websocket, already in the closure.
- clients/mygo/bridge/go.mod and go.sum are unchanged from feat/mygo-bridge.
- MyGo stays github.com/egoist/mygo v0.7.4.
- Flagged (< 42 days): none.
- Tooling note: govulncheck v1.11.0 (released 2026-12-10, under 42 days) is
  the version mandated by the goal and pinned repo-wide under the operator
  waiver in .github/workflows/supplychain.yml. It is a CI tool run via
  `go run`, not a module dependency of either closure.
- Headless browser for e2e: chromedp/headless-shell pinned by digest
  (sha256:3eedf3fa...), local only, not in CI.

## mygo-scan (2026-12-28): github.com/makiuchi-d/gozxing v0.1.1

The QR decoder of the login screen's scanner (`qrscan/`), a Go port of ZXing.
Safari has no BarcodeDetector.

- Pin: v0.1.1 exactly, released 2021-10-05, 1910 days old, the newest version.
  `h1:xxqijhoedi+/lZlhINteGbywIrewVdVv2wl9r5O9S1I=`, checked against
  sum.golang.org by `go get`.
- Licence: MIT, the ZXing part Apache 2.0.
- Pulls in golang.org/x/xerrors v0.0.0-20200804184101-5ec99f83aff1 (new here)
  and golang.org/x/text, which stays at our v0.45.0 (it asks for v0.3.7).
- OSV: nothing for gozxing or xerrors; the x/text entries are fixed before
  v0.45.0.
- Source: no cgo, unsafe, network, file or process access in what is used
  (`qrcode/decoder`, `qrcode/detector`, `common`).
- Not maintained since 2021, so `qrscan` does not trust it: the size of a
  picture, the number of finder patterns and the length of the text are
  limited, and a panic is a picture without a code.
- Size: x/text's tables for Chinese, Japanese and Korean text come along,
  about 0.45 MB of the gzipped wasm.
