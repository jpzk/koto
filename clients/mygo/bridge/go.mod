module koto/clients/mygo/bridge

go 1.26.0

toolchain go1.27.5

// koto-web: loopback HTTP + WebSocket bridge between the MyGo web UI and the
// koto daemon gRPC API. Not part of go.work: build with GOWORK=off.
//
// Dependency policy (6-week lag rule, new deps >=42 days old):
// this module adds NO new third-party module. Every pin below is the
// repo-wide selection already used by daemon/go.mod and tui/go.mod, so the
// bridge links the same grpc/protobuf the generated koto-protocol/pb stubs
// were built against. Dates via proxy.golang.org/<mod>/@v/<ver>.info:
//   google.golang.org/grpc     v1.85.1 - 2026-12-09 (repo pin, taken under the
//     security-fix exception documented in daemon/go.mod)
//   google.golang.org/protobuf v1.36.12 - 2026-08-10
//   golang.org/x/net           v0.65.0 - 2026-12-09 (repo pin, security-fix
//     exception; also required transitively by grpc). The WebSocket server
//     and the e2e client use golang.org/x/net/websocket from this module, so
//     the WebSocket choice costs zero new modules.
require (
	golang.org/x/net v0.65.0 // indirect
	google.golang.org/grpc v1.85.1
	google.golang.org/protobuf v1.36.12 // indirect
	koto-protocol v0.0.0
)

require (
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261208174415-ec42e8b014cb // indirect
)

// The protocol module path is koto-protocol (see protocol/go.mod), not
// koto/protocol; same replace as tui/go.mod.
replace koto-protocol => ../../../protocol
