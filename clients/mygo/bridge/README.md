# koto-web (MyGo bridge)

Loopback HTTP + WebSocket bridge between the MyGo web UI and the koto daemon
gRPC API. It implements the contract in the mygo-plan `contract.md`
(frames `list sub history send steer interrupt` in; `groups msg delta tool
usage turn err` out). Tailnet only: it binds 127.0.0.1 and is exposed with
`tailscale serve`, never Funnel, never a public port.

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
Open the UI, enter the code: `POST /auth` trades it for the `koto_web`
cookie (HttpOnly, Secure, SameSite=Strict). The code is single use and
expires after 10 minutes; `kill -HUP <pid>` prints a fresh one.

### Flags

- `-addr` (default `127.0.0.1:7414`): listen address. Must be a loopback IP
  literal; `0.0.0.0`, `::`, hostnames and LAN IPs are refused.
- `-static` (default `dist/web`): directory with the built web UI, served
  publicly for GET/HEAD.
- `-creds` (default `/koto-creds`): mTLS creds dir with `ca.crt`,
  `client.crt`, `client.key` (same as koto-tui).

### Environment

- `KOTO_ENDPOINT` (default `127.0.0.1:8443`): daemon gRPC address.
- `KOTO_CA`, `KOTO_CERT`, `KOTO_KEY`: override the files in `-creds`.
- `KOTO_SERVER_NAME`, `KOTO_TOKEN`: as for koto-tui.

## Expose on the tailnet

    tailscale serve --bg --https=8444 http://127.0.0.1:7414

Then open `https://<machine>.<tailnet>.ts.net:8444/`. tailscale serve keeps
the client Host header, so the Origin == Host check holds behind it.

## Security model

- Loopback bind only; TLS and identity come from tailscale serve.
- One-time code -> session cookie; no cookie or an unknown one -> 401 on
  `/ws` and `/file`.
- `Origin` must equal `Host` on `/auth`, `/ws` and any non-GET request
  (missing or `null` Origin refused): blocks cross-site WebSocket hijacking.
- Per-socket token bucket (20 frames/s, burst 40) and a 12 MiB max frame
  (images in `send` included). Oversized frames get an `err`, never buffered.
- Unknown frame types are ignored.
- `/file` returns 404 for now (TODO(mygo-readfile): needs a daemon ReadFile
  RPC).

## Wire notes

- The default session is `""` on the wire; `default` and `-` are accepted
  inbound and normalized.
- `usage` is sent after `turn idle` only when the daemon has a usage sample
  for that session (no fake zeros).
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
