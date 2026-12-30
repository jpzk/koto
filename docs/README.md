# koto documentation

Reference docs for koto users (people talking to groups) and operators
(people installing and running the daemon). Every factual claim in these
docs carries a source reference (file plus function/const name) so it can
be grepped in this repository; where the code was ambiguous the docs say
"unverified" instead of guessing. If a doc and the code disagree, the code
wins — please fix the doc.

## Languages

- [简体中文](zh/README.md)
- [한국어](ko/README.md)
- [Русский](ru/README.md)
- [Español](es/README.md)

## Start here

- [getting-started.md](getting-started.md) — build and runtime
  requirements, `make` stages (fetch / build / install / wizard), the
  `install.sh` route, `koto install` preflight checks and the `koto setup`
  wizard steps.
- [architecture.md](architecture.md) — the tiers (host CLI, daemon, proxy,
  gVisor network gateway, fcjail, Firecracker guest), daemon startup order,
  VM size presets and the vsock port map.

## Reference

- [configuration.md](configuration.md) — every `/etc/koto/koto.env` key and
  `KOTO_*` environment variable read by the code, with defaults, plus the
  per-group config keys (model, provider, network, size, root, effort,
  ports, autostart, …) and their accepted values.
- [ctl-reference.md](ctl-reference.md) — every `koto ctl` verb and flag on
  the host, and the in-guest ctl plane (`/workspace/.cs/ctl`) verbs.
- [acl-and-auth.md](acl-and-auth.md) — PKI, client tokens, roles, the
  verb × target ACL and admin-only verbs.
- [mcp-registry.md](mcp-registry.md) — shared MCP connections: the
  registry, the per-connection group whitelist, per-group grants and the
  intersection model (effective = ceiling ∩ grant), `koto ctl mcp`.
- [images.md](images.md) — OCI images for groups: `koto image` commands,
  the `image=` group key, VM drive layout, layer limit, update/apply/rollback.
- [protocol.md](protocol.md) — the gRPC service in `koto.proto` (all RPCs
  and request fields) and the guest vsock framing per channel.

## Using groups

- [groups-goals-schedules.md](groups-goals-schedules.md) — chat sessions
  and queue limits, `cs-job` background jobs, goal autopilot, cron
  schedules, and the report/reply delegation window.

## Running it

- [operations.md](operations.md) — daemon logs and notifications, the
  resources sampler and alerts, upgrading with `koto update`, removing with
  `koto uninstall`, and troubleshooting by exact error message.
- [audit-events.md](audit-events.md) — security audit events: schema,
  OTLP mapping, redaction, hash-chained spool, rotation bound,
  `koto audit verify`, threat notes.
- [client-telemetry.md](client-telemetry.md): performance numbers, errors and
  crashes of the koto web client in your OpenTelemetry export: every metric,
  log, label and limit, privacy, switching it off.
- [voice.md](voice.md) — voice messages: turning them on (`koto voice install`),
  speed, privacy, the speech helper, how
  to build it, its jail and the socket koto web talks to.

## Design notes (pre-existing)

- [firecracker-vsock.md](firecracker-vsock.md) — design notes for the
  Firecracker microVM groups and vsock IPC.
- [kernel-amzn-vs-vanilla.md](kernel-amzn-vs-vanilla.md) — guest kernel
  source: Amazon Linux 6.1 through 1.15, kernel.org vanilla 6.18 in 1.16,
  kernel.org 7.3 stable since 2026-12-06 (and why).

## History (archived reports, not maintained)

Point-in-time analyses; they describe the code as it was on their date and
may be stale.

- [history/SECURITY_19_MAY.md](history/SECURITY_19_MAY.md) — backend
  security analysis, 2026-05-19.
- [history/ANALYSIS_31_MAY.md](history/ANALYSIS_31_MAY.md) — problem
  analysis, 2026-05-31.
- [history/SECURITY_11_SEP.md](history/SECURITY_11_SEP.md) — security
  assessment triage, 2026-09-11.
- [history/FUZZ_09_OCT.md](history/FUZZ_09_OCT.md) — fuzzing campaign,
  2026-10-09.
