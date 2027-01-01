# clients/mygo: koto web client

Native UI written with [MyGo](https://mygo.run) (github.com/egoist/mygo, MIT,
pure Go, no cgo), compiled to js/wasm and drawn with WebGL2 in the browser.
In the browser it talks to the koto-web bridge that served the page
(`bridge/`): one-time code login (POST /auth), then the WebSocket backend
(`backend/ws`). A native build asks for the address of a koto-web too and talks to it
the same way (see "Native builds"). `?mock=1`, natively `-mock`, runs over the mock.

## Layout

- `backend/`        `Backend` interface + `Event`/`Msg`/`Group` types (shared contract v0)
- `backend/mock/`   fixture implementation incl. a streaming assistant reply
- `backend/ws/`     Backend over the bridge /ws: one socket, re-dial with
                    exponential backoff (250ms doubling to 10s, reset after a
                    frame), re-sends sub + history + list on every reconnect,
                    ignores unknown "t". Transports: browser WebSocket
                    (syscall/js) and golang.org/x/net/websocket (native, tests).
                    `secret.go` keeps the login secret (localStorage, or memory
                    when that is blocked) and sends it as the first frame;
                    `auth.go` logs in and out and probes /file (401 = logged
                    out); `video.go` gets the tickets for /video.
                    `native.go` does what a browser does for a native build: cookie,
                    Origin, https only, no redirects, the protected store.
- `player/`         plays a chat video: renews a refused ticket and goes on at
                    the same position
- `shell/`          the UI: group > session > goals tree (folded at first),
                    chat pane (messages, streaming text, collapsed tool output),
                    message bar, usage line and card (`usage.go`), status line; `login.go` the
                    login screen (QR scanner, or address and code). One subscription at a time: switching sessions
                    re-subscribes; the transcript comes in one piece
                    and is shown in one step (`transcript.go`).
                    `zoom.go` the app zoom (below), `viewzoom.go` the zoom of
                    the picture in the viewer.
- `voice/`          the sound of a voice message in plain Go: to 16 kHz, levelled,
                    silence refused. The hold on the send button is
                    `shell/voice.go`, the browser's microphone `voice_js.go`
- `qrscan/`         the QR decoder of the login screen (github.com/makiuchi-d/gozxing)
- `web/index.html`  page template: loads the hashed `wasm_exec.<hash>.js` +
                    `app.<hash>.wasm`, links the manifest, registers `sw.js`
                    (secure contexts only: https or 127.0.0.1/localhost)
- `web/sw.js`       hand-written service worker: caches the app shell
                    (index.html, hashed wasm_exec/app.wasm, manifest, icons)
                    in a cache named by the content-hash version; NEVER
                    intercepts `/ws`, `/auth`, `/logout`, `/file`, `/video` or `/voice`
                    (always network)
- `web/opusenc.js`, `web/opusenc.wasm`  the encoder of voice messages, a worker
                    with our own build of libopus. The wasm file is committed
                    and made by `voice/encoder.sh`; `node web/opusenc_test.mjs`
                    tests both without a browser
- `web/manifest.webmanifest` PWA manifest (standalone, theme #1e1e2e)
- `cmd/genicons`    writes the PWA icons with image/png (no external tools):
                    icon-192, icon-512, icon-maskable-512, apple-touch-icon
- `build-web.sh`    builds `dist/web/` (POSIX sh; dist/ is gitignored):
                    wasm + icons, content-hash renames, placeholder substitution

## Native builds

    go run .          # asks for the address and the code of `koto web pair`
    go run . -mock    # made-up data, no server

- The login screen takes the address and the code, or the whole pairing link in
  either field. https only, with a certificate the system trusts. There is no
  switch for that; http works for this device alone.
- The address and both halves of the login are one record in the platform's
  protected store (`mygo.Secrets`: Keychain, Credential Manager, a Secret Service on
  Linux, on Android app storage under a key of its keystore). Where there is
  none they stay in memory until the app ends, and the login screen says so.
- Not there yet: scanning the QR code, taking a photo, videos, the location, voice
  messages. The
  zoom is not kept.
- `native_test.go` runs the app against the bridge's own handler over https, in a
  process of its own (`bridge/native_serve_test.go`). `KOTO_SHOTS=<dir> go test
  -run TestNativeShots .` draws the screens to PNGs.
- An APK is not built yet.

## Zoom

The browser's page zoom does not work on the canvas: MyGo's web surface
takes every key with ctrl/cmd and every ctrl+wheel and pinch. The app
zooms its content instead (MyGo `Context.SetZoom`, sharp re-render):

- ctrl/cmd + `=` or `+` zoom in, `-` out, `0` back to 100%, through
  50 67 80 90 100 110 125 150 175 200 %. In the browser a capturing
  window listener (`zoom_js.go`) takes them by KeyboardEvent key and code
  (`shell.KeyAction`), so the numpad and non-US layouts work; native
  builds take them as shortcuts (by key, or position where the layout
  types no US key).
- ctrl+wheel and touchpad pinch (MyGo InputZoom), Safari's gestures and
  a two-finger touch pinch on the canvas zoom continuously, clamped to
  50..200 %, keeping the scrolled content under the pointer in place.
- the status line's `- 100% +`: out, reset (click the percentage), in.
- while the viewer has a picture open, pinches and ctrl+wheel are the picture's
  (`shell/viewzoom.go`) and the app zoom stays; the keys and the status line
  still change it.
- kept in `localStorage` `koto.zoom` (js build; native: memory), behind
  `shell.Store`.
- the layout breakpoint is the zoomed content width: 800 wide at 200 % is
  400 wide, the mobile layout.

## Pins

- MyGo `v0.11.1` exactly (tag 2026-12-02, newest semver release; deps-latest bump, 6-week rule waived).
  v1.0.0-beta.* are prereleases: do not move to them without reading the changelog and running the suite.
- Toolchain: the repo's pinned image
  `docker.io/library/golang@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa`
  (go 1.27.5, Alpine, `GOTOOLCHAIN=local`).
- No node/npm/bunx and no mygo CLI: plain `go build` plus Go's own
  `lib/wasm/wasm_exec.js`.
- Dependency closure with release dates: see `DEPS.md`.

## Module / workspace

This directory is its own module (`koto/clients/mygo`) and is deliberately
NOT in the root `go.work`, so the existing CI (5 modules, govulncheck, osv)
is unaffected. Run every go command here with `GOWORK=off`.

## Build and run

All commands from the repo root, inside the pinned container:

```sh
IMG=docker.io/library/golang@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa
mkdir -p "$HOME/.cache/go-mygo/mod" "$HOME/.cache/go-mygo/build"
run() {
  podman run --rm -v "$PWD":/src -w /src/clients/mygo \
    -v "$HOME/.cache/go-mygo/mod":/gomodcache -v "$HOME/.cache/go-mygo/build":/gocache \
    -e GOMODCACHE=/gomodcache -e GOCACHE=/gocache -e GOWORK=off \
    -e CGO_ENABLED=0 -e GOTOOLCHAIN=local "$IMG" "$@"
}

# headless view tests (no window needed, MyGo docs/ui/testing.md)
run go test -count=1 ./...

# web build -> clients/mygo/dist/web/{index.html,sw.js,manifest.webmanifest,icons,
#   wasm_exec.<hash>.js,app.<hash>.wasm}
run ./build-web.sh
```

Serve `dist/web` with any static file server on 127.0.0.1 and open it in a
browser with WebGL2 (the wasm must be served as `application/wasm`).
The `koto-web` bridge serves it properly (MIME types, gzip, cache headers).

Size of `app.wasm` (`-trimpath -ldflags=-s -tags mygo_noinspector`, go 1.27.5,
mygo v0.7.4): **11,758,788 bytes** (gzip -9: 3,182,063 bytes).

Note: the Alpine image lacks libgobject, so tests print a "text will not
show" warning; the test harness still resolves labels and the tests pass.

## Tests

`shell/shell_test.go`: TestTreeRender, TestTreeFoldUnfold,
TestSelectSessionSwitchesChatAndCtx, TestSendAppendsAndStreamsReply,
TestInterruptStopsTurn, TestCtxChip. `backend/mock/mock_test.go`:
TestHistoryAndUnknown.

Real-browser render check: NOT verified in this phase. headless-shell
`--screenshot` never returned (likely because the wasm render loop keeps the
page from going idle). A real-browser check (DevTools driver,
Page.captureScreenshot after a fixed delay) is done by goal mygo-mobile and
will be reused by mygo-ui.

## DESIGN: transport to the daemon (phase 2)

The browser must never hold the daemon's mTLS key or the operator token. The
options differ in where that trust boundary sits.

**A. gRPC-Web / Connect listener on the daemon.**
The daemon grows an HTTP listener that the wasm calls directly.
- + no extra process; one code path for the protocol.
- - the daemon's attack surface grows (HTTP parsing, CORS, browser auth)
  in the most privileged component.
- - browsers cannot present the existing client certs cleanly, so a second
  auth scheme (cookies/bearer tokens) lands inside the daemon.
- - needs TLS certs the browser trusts; any bind beyond loopback exposes the
  control plane.

**B. Local bridge `koto web` (CHOSEN, tailnet only).**
A separate small binary binds 127.0.0.1 (default port 7414), serves the
wasm + a JSON WebSocket, and talks to the daemon with the existing mTLS
creds dir like koto-tui. Remote access only through `tailscale serve`
(never Funnel, no public port). Contract: `goal/mygo-plan/contract.md`
(one-time code -> HttpOnly/Secure/SameSite=Strict cookie, Origin == Host
check on /ws and POSTs). Since then a login also has a secret next to the
cookie: `bridge/README.md`, "Login: cookie and secret".
- + daemon unchanged; mTLS creds stay in the bridge process, never in the
  browser.
- + loopback bind + tailnet ACLs give network-level auth before the
  cookie check; the bridge can be killed without touching the daemon.
- - one more process to ship/sign; the bridge is a confused-deputy
  target (CSRF / DNS rebinding), mitigated by Origin/Host checks, the
  cookie and the login secret.
- - anyone on the tailnet with ACL access reaches the login page; the
  one-time code (6 hex digits, dead after 5 wrong tries) is the remaining
  secret.

**C. Other: SSH tunnel / tailscale to the TUI host, or WebTransport.**
- SSH port forward to a host-local bridge: strong auth, but not usable
  from a phone browser without extra apps.
- WebTransport/HTTP3: no clear gain over WebSocket here; less mature in
  Go std, more parser surface.

Decision (operator, 2026-12-14): **B, tailnet only.**

## Images are sent without metadata

`backend.NewImage` (backend/image.go) removes the metadata of a jpeg, png,
webp or gif before the image can be sent. It is the only way to make a
`backend.Image`, and `Send` takes nothing else, so the paperclip, the camera,
a drop and any later way in all pass it. The composer's preview and the
thumbnail in the chat show the same cleaned file.

- It rewrites the container and copies the compressed picture as it is: no
  recompression, the decoded samples are the same. A large picture is then made
  smaller (`Image.Smaller`), unless the user picks "Original"; what the encoder
  writes goes through `NewImage` again.
- What stays is a list, everything else goes: jpeg frame, tables, scans, a
  plain JFIF header and how the colours are coded (Adobe); png header,
  palette, transparency, picture and animation; webp picture, alpha and
  animation; gif pictures, palettes, timing and loop count. Bytes behind the
  end of the image (a motion photo's video, a second image) go too.
- **The orientation is the only metadata kept**, alone in a new EXIF block
  when it is 2 to 8, so that a photo does not turn on its side.
- **Colours:** the colour profile goes too (it can carry a description and a
  date), as do gamma and density. Nothing is converted, so a photo in a wide
  colour space (an iPhone's Display P3) looks slightly paler.
- A file that cannot be followed to its end is not sent, and the composer
  says why.

A place is sent only by Location in the attach menu, as a line of text the
user sees first (docs/DESIGN.md, "Location").

Not covered:

- The TUI and direct gRPC callers send images as they are. A check in the
  daemon would cover them.
- Images from an agent to the client.
- What is visible in the picture, and data hidden inside its compressed
  stream, which is not decoded here.

## Videos are sent without location and device data

`backend.NewVideo` (backend/video.go) is the same rule for mp4, mov and webm, and
the only way to make a `backend.Video`. It overwrites in place: the file keeps its
length, so no table of positions has to be written anew, and the browser puts it
together from slices of the picked file without reading it into memory.

- Three kinds of box or element: needed to play (stays), known to be droppable
  (udta with ©xyz and loci, meta, uuid, tags, attachments, chapters), and anything
  else, which refuses the file.
- Tracks other than picture and sound (GPS, sensors, time code) go, and with them
  every byte of the picture data that no kept track names.
- Dates, names and the free texts of the encoder are blanked. The turn of a
  phone's video stays.
- Not covered: what is visible or audible, and data hidden inside the compressed
  picture and sound.

## End to end in a real browser

    clients/mygo/e2e/run.sh [log file]          # exits 0 and ends with E2E PASS

An isolated daemon (a test binary built from a scratch copy of the tree
with `e2e/daemon_half_test.go.txt`; never :8443 or /var/lib/koto), the
real koto-web, the client built with `-tags e2e` (KOTO_TAGS=e2e
KOTO_OUT=dist/e2e build-web.sh), and headless Chromium (pinned
chromedp/headless-shell, SwiftShader) driven by `e2e/driver` over the
DevTools protocol. The driver asserts on `window.__kotoState()` (the
`shell.Snapshot` JSON; no OCR) and acts through `window.__kotoE2E` (each
action does what its widget does): login by the QR link, then with a typed
code, tree has tg,
select, hello -> assistant reply, png -> thumbnail, one image per type
full of metadata -> the files the daemon stored have none, a location exact and
approximate -> the line in the prompt the guest got, https URL ->
OpenExternal (window.open recorded), workspace png -> viewer image (GET
/file -> ReadFile), ctrl+= twice -> zoom 1.25 (screenshot differs, the
page itself not zoomed), ctrl+0 -> 1, 390x844 -> mobile layout. Screenshots after fixed
delays go to `$E2E_OUT`. Release builds contain none of the e2e hooks.

    E2E_FCASSETS=DIR clients/mygo/e2e/video.sh  # needs /dev/kvm; ends with E2E PASS

Video transport only, with a real Firecracker guest: a WebM made inside the
VM is read back through the daemon and `/video` (sha256, ranges, peak memory,
file replaced midway, old guest image), then played and seeked in Chromium.
