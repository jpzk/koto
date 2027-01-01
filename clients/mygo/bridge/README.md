# koto-web (MyGo bridge)

HTTP + WebSocket bridge between the MyGo web UI and the koto daemon
gRPC API. It implements the contract in the mygo-plan `contract.md`
(frames `list sub history send steer interrupt` in; `groups msg delta tool
usage turn err` out). Default: it binds 127.0.0.1 and is exposed with
`tailscale serve`, never Funnel. Non-loopback binds need `-allow-remote`.

## Build

Own module, not part of `go.work`:

    cd clients/mygo/bridge
    GOWORK=off go build -o koto-web .

`./gocheck.sh` runs build + vet + test inside the pinned `GO_IMAGE` from the
repo Makefile (GOWORK=off, caches under /workspace/.cache/go-mygo).
`./gocheck.sh go test -run TestX -v .` runs any go command there.

## Run

    ./koto-web -creds /path/to/koto-creds -static /path/to/dist/web

On start (and on every SIGHUP) it prints a one-time login code to stdout.
The code is 6 hex digits (24 bits, `a3f 9c1` on a terminal): the UI takes any
case, spaces and a dash in the middle. `POST /auth` trades it for a login: the
`koto_web` cookie (256 bits, HttpOnly, Secure, SameSite=Strict) and a secret
(256 bits) in the answer's body, see "Login: cookie and secret". The code is single use,
expires after 10 minutes and dies after 5 wrong tries, whoever sent them;
`kill -HUP <pid>` prints a fresh one. With `-pair-url` a QR code of the login
link follows, with the code to type under it. Codes go to stdout only, never
to the log (stderr); do not send stdout to a file.

`kill -USR1 <pid>` logs every browser out: all sessions and an unused code are
dropped, and open sockets and videos end. Under the daemon use
`koto web logout-all`.

### Flags

- `-addr` (default `127.0.0.1:7414`): listen address, an IP literal
  (hostnames are refused). Loopback is always allowed. Anything else
  (`0.0.0.0`, `::`, `:7414`, a LAN or tailnet IP) is refused unless
  `-allow-remote` is given.
- `-allow-remote` (default off): permit a non-loopback `-addr` (operator
  decision 2026-12-14). Startup then logs a loud `WARNING` naming every
  address the socket answers on (all interface addresses for `0.0.0.0`/`::`).
- `-tls-cert`, `-tls-key` (both or neither): serve https directly (TLS 1.2+).
  The session cookie is `Secure`, and browsers drop Secure cookies over plain
  http on anything but localhost, so a remote bind without these only works
  behind an https proxy such as `tailscale serve`; koto-web starts anyway and
  warns about it.
- `-static` (default `dist/web`): directory with the built web UI, served
  publicly for GET/HEAD through os.Root (no symlink escape, no directory
  listing). MIME types are explicit (`application/wasm`,
  `application/manifest+json`, `text/javascript`); html/js/wasm/json over
  1 KiB are gzip-compressed (stdlib, once per file version, kept in memory)
  when Accept-Encoding allows; content-hashed names (`app.<16 hex>.wasm`)
  get `Cache-Control: public, max-age=31536000, immutable`, everything else
  (index.html, sw.js, manifest, icons) `no-cache`.
- `-session-ttl` (default `168h`, 7 days): how long a login lasts without use.
  A use is a request or a socket that proved cookie and secret; an open socket
  is one all the time. The cookie alone moves nothing. The cookie has the
  matching `Max-Age`, and every answer to a proved `/file` or `/video/ticket`
  request sends it again; the open app asks every 10 minutes for that, so do
  not set less than about 20 minutes. An
  expired session is rejected (401) and dropped, and a background sweep prunes
  expired sessions every 10 min.
- `-allow-host` (repeatable, default none): extra allowed `Host` header,
  `host` (any port) or `host:port` (exact). `127.0.0.1`, `localhost` and
  `[::1]` on the port the request arrived on are always allowed; with
  `-allow-remote` on a specific IP that `ip:port` is added too. Every other
  Host gets `421 Misdirected Request` on every route. Behind
  `tailscale serve` pass the tailnet name, e.g.
  `-allow-host koto-vm-koto.burro-beaufort.ts.net`.
- `-session-file` (default none): keep logins in this file (0600, hashes only),
  so a restart does not log browsers out. The daemon sets it.
  It has each login's last use, written at most about once an hour, so after a
  restart a login can end up to an hour early. A last use in the future is no
  login.
- `-voice-socket` (default none: no voice messages): absolute path of the koto
  daemon's unix socket that turns recordings into text (`voicesock.go` has the
  protocol). koto-web has no engine of its own.
- `-voice-fake` (default off): answer every recording with a made-up text.
  Development only; excludes `-voice-socket`.
- `-creds` (default `/koto-creds`): mTLS creds dir with `ca.crt`,
  `client.crt`, `client.key` (same as koto-tui).

### Environment

- `KOTO_ENDPOINT` (default `127.0.0.1:8443`): daemon gRPC address.
- `KOTO_CA`, `KOTO_CERT`, `KOTO_KEY`: override the files in `-creds`.
- `KOTO_SERVER_NAME`, `KOTO_TOKEN`: as for koto-tui.

## Expose on the tailnet

    tailscale serve --bg --https=8444 http://127.0.0.1:7414
    ./koto-web -allow-host <machine>.<tailnet>.ts.net ...

Then open `https://<machine>.<tailnet>.ts.net:8444/`. tailscale serve keeps
the client Host header, so the Origin == Host check holds behind it, and
that Host must be listed with `-allow-host` or every request gets 421.

Do not publish a guest port on the hostname browsers use for koto-web, on any
port number. Browsers do not separate cookies by port, so opening
`https://<machine>.<tailnet>.ts.net:8443/` (or `http://localhost:8080/` next to
`http://localhost:7414/`) sends the koto-web cookie to the guest behind it, and
`SameSite=Strict` does not stop that. The cookie alone opens nothing, but the
guest can delete or replace it and so log you out. Give guest apps another name.

## Login: cookie and secret

A login has two halves of one session. Everything behind the login needs both. The
page keeps the secret in localStorage, which belongs to one origin, port
included. With storage blocked it stays in memory until the page is reloaded.

- `POST /auth`: 200 with `{"secret":"<64 hex>"}`, `Cache-Control: no-store`,
  and the cookie.
- `/file`, `/logout`, `/upload`, `/video/ticket`, `/voice`: the secret in the header
  `X-Koto-Secret`. 401 if a half is missing, wrong or of another session.
- `/ws`: the first frame is `{"t":"auth","secret":"..."}`, at most 1 KiB, within
  5 s. The bridge answers `{"t":"ready"}`; otherwise it closes the socket without
  a frame. Before that it makes no daemon call and sends nothing. At most 8
  sockets of a session may wait; one more closes the oldest.
- `/video`: a media element cannot send a header and the secret must not be in a
  URL. `POST /video/ticket` with `{"group","session","path"}` gives
  `{"ticket":"..."}` for `/video?...&ticket=`, with the same three values. It
  lasts 5 min and is checked when a request starts. It dies with the session and
  with the koto-web process. 401 on `/video`: ask for a new one. 401 on
  `/video/ticket`: logged out.

`-session-file` holds SHA-256 hashes of both halves, never the values. Entries
without a secret (koto-web 1.19.0 and older) are dropped at start with one log
line, so every browser pairs once more after that update. A damaged file is
replaced by an empty one. With `-no-auth` none of this is asked for.

What this does not stop: a guest port on the same hostname still receives the
cookie, and script running in the koto-web page itself could read the secret.

## Security model

- Loopback bind by default; TLS and identity come from tailscale serve.
  `-allow-remote` opens other interfaces (loud warning); pair it with
  `-tls-cert`/`-tls-key` or an https proxy, or login cannot keep its cookie.
- Host allowlist (DNS-rebinding defence in depth): a page on an attacker
  domain that rebinds to 127.0.0.1 still sends its own Host, so it gets 421
  before any route runs, static UI and `/auth` included. Allowed: loopback
  names on the listen port plus `-allow-host` entries.
- 5 wrong codes kill the pairing code (counted under the lock of the compare,
  across all clients; malformed input is refused and not counted), so a guesser
  has at most 5 in 2^24 per code made. The price: whoever reaches the login
  page can burn a code, and you make a new one. A wrong, used, expired and
  dead code get the same 401; only the log says that a code died.
- One-time code -> cookie and secret. A missing or unknown half, or halves of
  two sessions -> 401 on `/file`, `/logout` and `/video/ticket`; `/ws` closes.
  `/video` wants the cookie and a ticket. Sessions expire after `-session-ttl`
  without use; at most 32 are live at once, a new login past that evicts the
  longest unused.
- `POST /logout` (cookie, secret and same Origin required) deletes the session
  server-side and expires the cookie; the UI's status line Menu has Log out.
- The end of a session (logout, expiry, eviction, SIGUSR1) also closes what it
  has open: WebSockets with their guest shells and subscriptions, `/video` and
  `/file` answers. Other sessions keep running.
- `/file`, `/video` and `/ws` refuse (403) a `Sec-Fetch-Site` that is not
  `same-origin`; `none`, a link opened by hand, is fine for `/file` and
  `/video`. This stops a page on another port of this hostname, which
  `SameSite` lets through. No header (old browser, script): the other checks
  decide. These two and the static files carry
  `Cross-Origin-Resource-Policy: same-origin`.
- The page carries `Cross-Origin-Opener-Policy: same-origin`: a site that opened
  it in a window cannot send that window from one wrong pairing code to the next.
- One session has at most 4 `/video` answers open, 429 above that.
- A request body, but a video's, has 10 s to arrive and an idle connection is closed after
  2 min.
- `Origin` must equal `Host` on `/auth`, `/ws` and any non-GET request
  (missing or `null` Origin refused): blocks cross-site WebSocket hijacking.
- Per-socket token bucket (20 frames/s, burst 40) and a 12 MiB max frame
  (images in `send` included). Oversized frames get an `err`, never buffered.
- Unknown frame types are ignored.
- `GET /file?group=G&path=P[&session=S][&preview=1]` reads a guest `/workspace` file
  through the daemon's ReadFile RPC (#219). gRPC NotFound -> 404,
  PermissionDenied -> 403, InvalidArgument -> 400, Unavailable (VM stopped)
  -> 503, Unimplemented -> 501. A file the daemon refuses for its content:
  over 10 MiB -> 413, not a viewable type or broken -> 415, too many pixels
  -> 422; too many reads at once -> 429, anything else -> 502. This call alone
  may receive 16 MiB from the daemon (gRPC default 4 MiB). The mime is
  passed through only if it is png/jpeg/gif/webp/text/plain/text/markdown and
  the body is <= 10 MiB (else 502). Responses carry `X-Content-Type-Options:
  nosniff`, `Cache-Control: no-store` and `Content-Security-Policy:
  default-src 'none'; sandbox`. GET and HEAD only.
- `GET /voice` answers `{"installed":bool}`: whether there is an engine for voice
  messages. `POST /voice` takes a recording, raw 16 kHz mono samples of 16 bit
  little endian, at most 30 s (960000 bytes), and answers `{"text":"..."}` or
  `{"reason":"..."}`. Cookie, secret, Host, Origin and `Sec-Fetch-Site` as for
  `/file`.
  - Reasons: `not_installed` 501, `too_long` 413, `busy` 409, `rate` 429,
    `bad_request` 400, `nothing_heard` 422, `timeout` 408 (upload, 1 min) or 504
    (engine, 90 s), `failed` 502.
  - One recording at a time and 12 a minute for each login.
  - The recording is in memory while the request runs, never in a file. Neither it
    nor the text is logged.
  - The text is not trusted: control and invisible characters are removed, it is
    one line and at most 4000 characters.
  - The page is served with `Permissions-Policy: microphone=(self)`.
- `GET /video?group=G&path=P[&session=S]` streams a guest `/workspace` video
  (mp4, webm, up to 512 MiB) for a video element, through the daemon's
  ReadFileChunk RPC. One chunk (at most 2 MiB) is in memory at a time: the
  browser's reading speed paces the RPCs and a closed connection ends them; a
  browser that takes nothing for 10 minutes is dropped. It needs the cookie and
  a ticket (above). Same Host rules and the same three headers as `/file`. GET
  and HEAD.
  - One `Range` -> 206 with `Content-Range`, out of bounds -> 416. Several
    ranges, or a unit other than bytes, are ignored: 200 with the whole file.
  - The `ETag` is the file's identity. `If-Range` resumes only on that ETag;
    a date never does, and no `Last-Modified` is sent (one second is too
    coarse to tell two versions apart).
  - If the file changes while it is sent, the connection is cut short of its
    `Content-Length`. Two versions are never mixed.
  - Errors as for `/file`, plus FailedPrecondition (not a video, too large,
    guest image too old) and Aborted (file changed) -> 409,
    ResourceExhausted -> 503 with `Retry-After`. A daemon without the RPC
    -> 501.
- `POST /upload` sends a prompt with one video (mp4, webm, up to 100 MiB) through
  the daemon's SendVideo RPC (`bridge/upload.go`). Cookie, secret and same
  Origin as for `/logout`, and the `Sec-Fetch-Site` rule; a logout ends it.
  - `multipart/form-data` with `head`, the JSON
    `{"group","session","text","mime","size"}`, then `video`, exactly `size`
    bytes. 204 when the prompt is queued. The daemon queues it only after the
    last byte, so an upload that ends early has sent nothing.
  - The head alone as `application/json` asks whether it would be taken, 204 for
    yes. Ask first: a refusal in the middle of an upload reaches a browser as a
    broken connection.
  - 256 KiB are in memory at a time and nothing is written to disk. The daemon's
    speed paces the browser. A browser that sends nothing for 30 s is dropped,
    and so is an upload after 1 h. `Content-Length` is required.
  - Two at once per login, 429 above that. Too large -> 413, another type ->
    415, broken or not the size it says -> 400, a refusal of the daemon -> 409
    with its reason, not allowed -> 403, a daemon without the RPC -> 501. 502
    after the last byte means not confirmed: look at the chat before sending
    again.

## Wire notes

- The default session is `""` on the wire; `default` and `-` are accepted
  inbound and normalized.
- `usage` is sent after `turn idle` only when the daemon has a usage sample
  for that session (no fake zeros).
- `config_get`, `config_models` and `config_set` read and change a group's
  configuration, the keys of the TUI's edit dialog (`bridge/config.go`). A set
  with any other key or a bad value is refused before the daemon sees it. The
  daemon's ACL has the last word: network, size, root, autostart, kvm, ports
  and allow need an admin credential (`config_posture`).
- `session_mode {group, session, mode}` gives one session the mode `plan`, `confirm` or
  `yolo` (`bridge/sessmode.go`) through the daemon's `Config`. The answer is a
  `session_ack` with op `mode`, the mode the daemon has now, and a `notice` when the old
  turn has not ended yet. It may take 10 s and more; then every socket gets a `groups`
  frame. A mode that the group's provider does not have (`modes` of a group) is refused
  before the daemon sees it: the daemon would stop a running turn for it. So are a goal's
  sessions. It needs an admin credential (`config_posture`).
- `stats_watch {refs:[{group, session}]}` asks for one `fleet` frame every 3 s
  with the stats of all these sessions (at most 32), until the next
  `stats_watch`; one without refs ends it. However many sessions and sockets,
  the daemon gets one `List` and one `Resources` call per tick. When it does
  not answer nothing is sent, so the client can tell that its numbers are old.
  The frame's `host` has the host's disk, the memory promised to the VMs and how
  many groups run.
- `stats`, alone or in a `fleet` frame, has next to the percentages `vm` (sizes in
  bytes, vCPUs, disk growth, the root filesystem, the cost on the host) and `info`
  (running, stalled, provider, network, allowlist, sudo), see
  `bridge/vmstats.go`. A field that is missing is unknown, not 0.
- `queue {group, session, queue, more}` is the whole list of prompts that wait in
  the subscribed session (`bridge/queue.go`): after `sub`, and on each change.
  An entry has `id, text, cut, bytes, ts, steer, image, video, by, starting`. The `msg`
  of a prompt that waited has its id as `qid` and comes before the list without
  it. When the daemon's stream ends an empty list follows. A daemon without the
  `Queue` RPC, or a role without `history`, gives no `queue` frame and no `err`.
  Sessions in `groups` have the count as `queued`.
- `send`, `steer` and `steer_queued {id, text}` (send a waiting prompt now) with a
  `req` number are answered by `sent {req, ok, msg, queued}`. Without `req` only a
  failure is told, as `err`. A steer the daemon has no room for is sent as a
  prompt; `queued` says so.
- `delta` frames share their `id` with the final assistant `msg`, so the
  client replaces the streamed text by id.

## WebSocket library

`golang.org/x/net/websocket`. x/net v0.65.0 is already the repo-wide pin
(daemon, tui, protocol) and is required by grpc anyway, so the bridge adds
zero new modules. `coder/websocket` was rejected: a new module whose latest
release was under the 42-day age floor.

## Dependencies (no new modules)

- google.golang.org/grpc v1.85.1, 2026-12-09 (existing repo pin, security-fix
  exception in daemon/go.mod)
- google.golang.org/protobuf v1.36.12, 2026-08-10
- golang.org/x/net v0.65.0, 2026-12-09 (existing repo pin, security-fix
  exception)
- koto-protocol via `replace => ../../../protocol`

## End to end

    clients/mygo/bridge/e2e.sh /workspace/goal/mygo-bridge/e2e.log

Builds an ISOLATED daemon (a test binary from a scratch copy of the tree;
`daemon/` is never edited, no live daemon, no VM), the real koto-web binary
and the Go client in `e2e/client`, then checks the auth gate, `list`,
`sub` + `send` (msg, delta, turn idle, usage) and `history`. Prints
`E2E PASS` on success.
