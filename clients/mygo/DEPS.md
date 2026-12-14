# Dependency closure (koto/clients/mygo)

Generated 2026-12-14 in the pinned golang container with
`GOWORK=off go list -m -f '{{.Path}} {{.Version}} {{.Time}}' all`.
Rule: flag any module version younger than 42 days (released after 2026-11-02).
Vulnerability scan: govulncheck v1.11.0 (output in goal/mygo-web/govulncheck-*.txt).

Flagged (< 42 days): none.

Closure (path, version, release date, age in days, direct/indirect):

- github.com/ebitengine/purego v0.11.1, 2026-09-18, 87d, indirect
- github.com/egoist/mygo v0.7.4, 2026-11-01, 43d, direct
- github.com/go-text/typesetting v0.3.5, 2026-09-04, 101d, indirect
- github.com/go-text/typesetting-utils v0.0.0-20260419141703-4ffe8874dabc, 2026-04-19, 239d, indirect
- github.com/hajimehoshi/go-mp3 v0.3.4, 2022-11-02, 1503d, indirect
- github.com/jfreymuth/oggvorbis v1.0.5, 2023-02-21, 1392d, indirect
- github.com/jfreymuth/vorbis v1.0.2, 2021-01-30, 2144d, indirect
- golang.org/x/crypto v0.57.0, 2026-09-08, 97d, indirect
- golang.org/x/image v0.46.0, 2026-09-08, 97d, direct since mygo-ui (shell/images.go imports x/image/webp for DecodeConfig; same version, no new module)
- golang.org/x/mod v0.41.0, 2026-08-24, 112d, indirect
- golang.org/x/net v0.59.0, 2026-09-08, 97d, direct since mygo-ui (backend/ws uses x/net/websocket in native builds and tests; same version, no new module)
- golang.org/x/sync v0.24.0, 2026-09-23, 82d, indirect
- golang.org/x/sys v0.48.0, 2026-08-31, 105d, indirect
- golang.org/x/term v0.46.0, 2026-09-08, 97d, indirect
- golang.org/x/text v0.43.0, 2026-10-09, 66d, indirect
- golang.org/x/tools v0.51.0, 2026-10-02, 73d, indirect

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
