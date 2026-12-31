# Firecracker microVM groups — vsock IPC design

Status: **implemented and verified end-to-end** (2026-07-08): real Venice
turns with in-guest tool execution through the vsock proxy path, correct
per-group metrics attribution, no-NIC isolation confirmed from inside the
guest (lo only, curl fails, no DNS), graceful stop via guest reset, and
conversation history persisting across VM + daemon restarts. **Every group is
a microVM — this is the only runtime.** The podman group runtime has been
retired; there is no `runtime` config key and no way back to it.
Code: `fc.go` (daemon side), `fcguest/` (guest agent + rootfs build),
`fc_test.go` (wire-logic smoke tests against a fake FC endpoint).

## Why vsock at all

Under the retired podman runtime, all host↔group IPC WAS host files under a bind mount:
`.cs/in` (FIFO), `.cs/ctl`/`.cs/ctl.out`, `.cs/log`, plus
`ANTHROPIC_BASE_URL` pointing at the proxy over the bridge network.
A Firecracker microVM has **no shared filesystem** (no virtio-fs) and — by
design here — **no network device**. The only host↔guest channel is one
virtio-vsock device, backed on the host by a unix socket
(`run/fc/<g>.vsock`, Firecracker "hybrid vsock").

## Trust-model payoff

A vsock-only VM has *no NIC*: `curl` from the bash tool has nowhere to send,
peers and the LAN are unreachable, DNS doesn't exist in the guest. The
credential-injecting proxy stops being a *default* and becomes the **only**
egress, enforced by the absence of a route rather than by convention (this
closes the "sidecar egress is NOT restricted" hole in CLAUDE.md). And the
kernel boundary becomes hardware virtualization: a container escape becomes
a VM escape. This is the Nitro-Enclave shape: the host mediates every byte.

## Decision: no shared mutable filesystem (→ raw Firecracker, not Kata)

We audited every daemon/proxy read+write under `groups/<g>/` and confirmed
nothing requires a shared mutable filesystem, given main's raw `/peers` RW
mount is dropped (decided: yes). `main` keeps spawn/send/stop/sched via the
ctl plane and peer config via the Config RPC; it loses direct reads/writes
of peer workspace *files*. Consequence: no Kata/virtio-fs needed.
Config/prompt/log are host-authoritative. (The skills feature — a host-side
catalog pulled on demand over the ctl plane — has since been removed
entirely; per-group prompt.md + /runscript cover its use cases.)

## Port map (single vsock device, demuxed by port — as built)

| Dir          | port  | purpose                                | replaces                  |
|--------------|------:|----------------------------------------|---------------------------|
| guest → host | 9000  | API egress (vsock → the group's proxy unix socket, `run/proxy/p<port>.sock`) | `ANTHROPIC_BASE_URL` bridge |
| guest → host | 9001  | *(retired — no raw guest→host text channel remains)* | `.cs/log` bind mount |
| guest → host | 9004  | turn stream: one connection per turn, framed `TurnFrame` (open{slot}, text/think/tool/tool_out/err, turn_end) → rendered as `[[marker]]` text into host `.cs/log.<slot>` | `.cs/log` bind mount |
| guest → host | 9002  | ctl plane (framed protobuf `CtlRequest`/`CtlResponse`, replies inline)  | `.cs/ctl` + `.cs/ctl.out` |
| guest → host | 9003  | L3 ethernet frames → gVisor gateway (**`network` ≠ `none`**) | a real NIC |
| guest → host | 9004  | per-slot turn streams (one per concurrent turn) | — (new: 10 slots) |
| host → guest | 10000 | agent RPC (framed protobuf `AgentRequest`/`AgentResponse`; ops init/msg/exec/exec_stream/run_script/shell_attach/read_file/read_chunk/shutdown) | `.cs/in` FIFO + `podman exec` |

**9002 and 10000 speak protobuf (`protocol/guest.proto`), not JSON lines.**
Every message is one `uint32` big-endian length + one serialized message,
with a per-channel maximum enforced on the length *before* the payload is
allocated (`daemon/fcframe.go`, `fcguest/frame.go`): 1 MiB for a ctl request,
16 MiB for anything the guest sends on 10000, 64 MiB host→guest (attachments
ride in `MsgReq`). The verb/op set is a `oneof`, so an unknown verb is
unrepresentable and every field is typed at decode; binary payloads (job
output, notify/report bodies, exec output) are `bytes`, never base64-in-JSON.
The guest-facing interface is unchanged: the shell tools still write one JSON
line to `.cs/ctl` and read a flat JSON reply from `.cs/ctl.out` — `fc-agent`
(`fcguest/ctl.go`) converts the line with *strict* protojson (unknown field,
wrong type or unknown verb is refused in the guest with an `{"ok":false}`
reply and never framed) and flattens the typed `CtlResponse` back into the
documented `{"ok":true,"port":…}` shape. Host-side, `ctlDispatchPB`
(`daemon/ctlpb.go`) adapts the decoded request onto `ctlDispatch`'s verb
handlers. The turn stream (9004) is typed too: fc-agent runs the worker
itself (`fcguest/turn.go`) and sends `TurnFrame`s; `fcTurnSink`
(`daemon/fcturn.go`) renders the marker text host-side, escaping any text
line that would parse as a marker, so the guest cannot author a marker at all. Guest and daemon must move together
(`make rootfs` + `/restart` every group).

Attribution comes from *which* `<g>.vsock_<port>` socket a connection lands
on, exactly like the per-group proxy socket does (`run/proxy/p<port>.sock`,
unix — the loopback TCP listener it replaced was reachable by every local
uid, audit 2026-09-04 M1).

Key insight that kept the diff small: **the host log file stays the single
source of truth.** The turn-stream handler (`fcTurnSink`) renders the guest's
typed frames into `groups/<g>/.cs/log.<slot>` in the marker grammar — so
the log tailer (`tailFrom`), History, `/clear` truncation, proxy `logAppend`, and sendNow's
`>>>` markers are all runtime-oblivious. No parser refactor. Similarly the 9000 handler splices into the group's *existing*
proxy listener, so credential injection and metrics attribution are unchanged.

## Guest side (`fcguest/main.go`, PID 1)

The agent runs each turn itself (`fcguest/turn.go` — what
`sidecar/entrypoint.sh` used to do in shell, retired with the typed turn
stream):

- early boot: /proc /sys /dev tmpfs devpts mounts, hostname, **loopback up**
  (needed for the in-guest TCP bridge), mount `/dev/vdb` at `/workspace`
  (mkfs.ext4 fallback), chown to uid 1000.
- `.cs/ctl` is the one **FIFO in the guest** (the shell tools' request line;
  replies append to `.cs/ctl.out`). There is no `in` or `log` FIFO any more.
- bridges: TCP `127.0.0.1:18888` → vsock 9000 (`ANTHROPIC_BASE_URL` points
  here); ctl FIFO line → vsock 9002 (strict protojson → framed `CtlRequest`)
  → framed `CtlResponse` → flattened JSON line → `ctl.out`.
- turns (vsock 9004, `fcguest/turn.go`): `msg` spawns a goroutine that dials
  9004, sends `TurnOpen{slot}`, runs the worker as uid 1000 — `claude -p
  --bare … --output-format stream-json` decoded in Go (what
  `stream_filter.js` did; it now serves only cs-subagent), or
  `venice_stream.js` in `KOTO_EVENTS` mode emitting JSON events — and sends
  `TurnFrame`s as they happen, then `TurnEnd` unconditionally (a
  1200s watchdog SIGKILLs the worker's process group and reports `[[err]]`).
  Per-session claude conversation pinning (`/workspace/.cs/sessions/<name>.id`,
  `--resume`; the one-shot `--continue` migration for pre-session workspaces),
  provider/model/effort from config.json, and `KOTO_SESSION` /
  `KOTO_SHELL_SESSION` in the worker env all moved here from the entrypoint.
- agent RPC (vsock 10000): `init` (published ports + env, kept for every
  worker; reconciles orphaned job dirs once), `msg` (writes the per-session
  system prompt + config.json + attachments into the guest workspace, then
  starts the turn above), `exec` (sh -c, 60s cap, rc+output — the `podman exec`
  analogue used by interrupt + /clear), `exec_stream` (raw streamed output,
  peer-close kills the child — used by background-job tailing), `run_script`
  (its OWN op, backing the admin-only RunScript RPC: framed streaming exec as
  the worker user node/uid 1000 with HOME=/workspace, rather than the agent's
  root), `shell_attach` (bidi tmux attach behind `/shell`), `read_file`
  (one capped, no-follow, read-only file read under /workspace for the
  ReadFile RPC, or a small copy of a picture made in the guest,
  `fcguest/readfile.go`, `fcguest/preview.go`), `read_chunk` (at most 2 MiB of one
  video under the same path rules, for the ReadFileChunk RPC,
  `fcguest/readchunk.go`), `put_file` (one video into `.cs/uploads` for the
  SendVideo RPC, raw bytes after the request, `fcguest/putfile.go`), `shutdown`
  (sync + umount + poweroff — dirty-ext4 protection for workspace.img).
- PID-1 zombie reaping via a central wait4(-1) loop with a tracked-pid table
  (the catatonit role), children in their own process groups.

## Daemon side (`fc.go` + call sites in `groups.go`/`send.go`)

  `tailBackgroundTask`, `clearCmd`, `destroy` (fc droppings sweep).
- `fcSpawn`: preflight (/dev/kvm + assets), workspace.img create (sparse 8G +
  host mkfs.ext4), UDS listeners **before** boot, static `--no-api`
  `--config-file` FC launch (console → `run/fc/<g>.console.log`), init-op
  retry loop (30s) as the readiness barrier, then per-port TCP bridges.
- `fcStop`: agent shutdown op (graceful), 5s wait, SIGKILL fallback; pidfile
  + comm check guards pid reuse.
- vcpus/mem/disk per group: config.json `size` preset (default `small` =
  2 vCPU / 1024 MiB / 8 GiB). See "VM size profile" below. Raw `vcpus` /
  `mem_mib` keys still override the preset (legacy escape hatch).
- turn lifecycle: `[[turn_end]]` arrives via vsock → host log → its tailer (`tailFrom`) →
  `notifyTurnDone`, feeding sendNow's wait/stall/selfHeal logic
  (restart() = stopGroup + ensure).

## Where per-VM state lives (host layout)

```
groups/<g>/
  workspace.img       guest /workspace (ext4, virtio-block rw) — the ONLY
                      guest-writable persistent state. Single-writer: never
                      mount it host-side while the VM runs.
  .cs/log.<slot>      daemon-rendered transcript of the vsock 9004 turn stream
  .cs/config.json     host-authoritative (proxy + daemon read/write; guest
                      gets a copy pushed per turn)
  prompt.md           host-authoritative (composeSystemPrompt reads it)
run/fc/
  <g>.sock/v[_9000/1/2/3]  per-group dir: hybrid-vsock UDS + per-port listener
                      sockets. Own dir so the jailer can bind-mount exactly
                      this VM's sockets into its chroot (as /vsock).
  <g>.jail/            per-VM chroot root the jailer stages (bind targets for
                      firecracker/kernel/rootfs/workspace/dev/vsock + fc.json)
  <g>.pid / <g>.console.log
fcassets/             (gitignored) firecracker binary, vmlinux, rootfs.img
```

RAM/vCPU state is ephemeral (no snapshots in v1). Rootfs is read-only and
shared by all VMs.

## Build & run

```sh
make assets    # = firecracker + kernel + rootfs:
                  #   fetch firecracker (pinned v1.19.0), BUILD the guest
                  #   kernel (FC's CI vmlinux lacks CONFIG_TUN, so we compile
                  #   the Amazon Linux tree — see build-kernel.sh), and build
                  #   the golden rootfs (fedora + node + claude-code +
                  #   sidecar/ + fc-agent + rootless podman; no chrome)
make host-build   # once: host image includes e2fsprogs + tar
make host-run     # run-host.sh passes --device /dev/kvm when present
```

Rootfs rebuild (`make rootfs`) is required after editing
`sidecar/*.{sh,js}` or `fcguest/` — microVMs have no live bind mounts (the
one ergonomic regression vs podman's hot-reload mounts).

## Bugs found & fixed during bring-up (the log for posterity)

- `/workspace` must be baked into the (read-only) rootfs as a mount point.
  (Earlier versions also baked in `/skills` + a tmpfs for an init-time
  tarball; superseded first by an on-demand ctl-plane pull, then removed
  with the skills feature itself.)
- PID 1 starts with an empty environment — set PATH before any exec.
- FC has no ACPI: guest poweroff is a no-op; graceful exit is
  `reboot(RESTART)` + `reboot=k` (i8042 reset, FC catches it and exits).

## Known limitations / follow-ups

1. **Published ports** bind inside cs_host (reachable on koto-net as
   `cs_host_go:<port>`), not on the real host loopback — host publishing
   needs a `-p` on cs_host itself (podman can't add one live).
2. ~~No open-internet escape hatch yet.~~ **DONE** — the `network` profile
   (`none` default / `wan` / `lan` / `full`). The networked profiles attach a
   gVisor L3 gateway over vsock 9003 (real NIC: arbitrary TCP/UDP + DNS,
   egress-filtered at the frame layer by destination class); `none` stays
   NIC-less. See "Network egress profile" below.
   *L3-native inbound is still a follow-up (see that section).*
4. ~~**main on firecracker**: skill authoring via the rw /skills mount
   doesn't exist there.~~ Moot — the skills feature was removed entirely.
5. ~~**skills refresh** for a running FC group needs /restart.~~ Moot —
   the skills feature was removed entirely.

## Network egress profile (`network`: `none` | `wan` | `lan` | `full`)

Per-group config key controlling general outbound. Default `none` — a
microVM group has **no NIC and no route**; its only egress is the LLM upstream
via the proxy (vsock 9000). The three networked profiles attach a userspace
**gVisor L3 gateway** (`containers/gvisor-tap-vsock`) over a new vsock port,
giving the guest a real interface — outbound TCP and UDP on any port with NAT,
plus DNS — and differ only in *which destinations the egress filter passes*:

| profile | public internet (WAN) | host LAN | tailnet (CGNAT 100.64/10) |
|---------|:---------------------:|:--------:|:-------------------------:|
| `none`  | — no NIC at all —                                        |||
| `wan`   | ✅ | ❌ | ❌ |
| `lan`   | ❌ | ✅ | ✅ |
| `full`  | ✅ | ✅ | ✅ |

**`wan` is the safe general-purpose profile** (and where legacy `internet=full`
now maps — see below): the agent can `curl`/`git`/`npm` the public internet but
cannot reach the host LAN, so a prompt-injected agent can't scan or pivot into
your other machines. `lan` is for the rare group that must talk to a LAN device
but should not have public egress; `full` is both (the old `internet=full`
behavior, now explicit). The **tailnet (CGNAT 100.64/10) is classed as LAN**,
not WAN — tailnet peers are host-reachable infrastructure, same trust tier as
the LAN, so a `wan` group cannot reach them; tailnet access requires `lan` or
`full`.

(ICMP/ping is best-effort — it needs the gateway process to open a
raw/unprivileged ICMP socket on the host; TCP/UDP, i.e. all koto tooling,
need no special privilege.) Verified live: TCP to arbitrary ports (`:22` SSH
banner, `:53`), UDP (NTP `:123`), and HTTPS all work; ICMP echo did not in the
standalone test. See `fcnet.go` (host) and `fcguest/net.go` (guest).

**Legacy `internet` key.** Pre-rename configs (and old TUI/Android clients)
carry `internet` = `none` | `full`. On read, `internet=full` maps to **`wan`**
— the secure reading of "full internet" (public egress, no LAN); `internet=none`
→ `none`. On write (`/config internet=…`), the daemon stores `network` and
deletes the old key, migrating configs forward. An explicit `network` key
always wins over a legacy `internet` key.

- **Real L3, not an HTTP proxy.** On any networked profile, `fcSpawn` builds a
  per-group `virtualnetwork` (gateway `192.168.127.1`, guest `192.168.127.2/24`)
  and opens a guest→host listener on vsock **9003**. fc-agent, told `net="l3"`
  at init, creates a TAP (`eth0`), self-assigns the address/route, points
  `/etc/resolv.conf` at the gateway, and pumps ethernet frames to 9003. Framing
  is the Qemu protocol (4-byte big-endian length prefix per frame), matching
  the host's `AcceptQemu`. The guest-side setup is identical for `wan`/`lan`/
  `full` — the profile only changes the host-side frame filter.
- **LLM traffic still rides the proxy.** `ANTHROPIC_BASE_URL` stays
  `http://127.0.0.1:18888` → vsock 9000 → the credential-injecting proxy, so
  key injection and per-group metrics are unchanged. `NO_PROXY=127.0.0.1`
  keeps that base URL direct. **`HTTP_PROXY` is NOT set** on a networked
  profile — general `curl`/`git`/`npm` go out over the NIC, NAT'd by the gateway.
  - **Tradeoff:** general HTTPS is no longer L7-audited by the proxy (only the
    LLM leg is). This is the cost of real L3 vs the old proxy-only egress.
- **Summarized flow log.** The frame filter also logs every new guest-initiated
  flow on the `egress` subsystem of the daemon log (`fcFlowLogger`, fcnet.go):
  `[<g>] flow TCP 192.168.127.2 -> 1.2.3.4:443` at info, blocked flows at warn
  (`BLOCKED flow … (network profile 'wan')`). "New flow" = a TCP SYN, or the
  first UDP/ICMP packet of a (proto, dst, port) tuple per minute — one line per
  HTTPS request/connection, not per packet; SYN retransmits and repeat traffic
  within the TTL are deduped. Guest↔gateway traffic (DNS to `.1`) is skipped.
  This restores a *who-talked-to-whom* audit trail for networked profiles
  (IP-level, not L7 — URLs/SNI are not visible at the frame layer). The **LLM
  leg is covered too**, on its own **`llm` subsystem** (`llmFlowLog`, proxy.go):
  each origin-form request the proxy forwards upstream logs
  `[<g>] flow POST api.anthropic.com/v1/messages` (or the Venice equivalent),
  deduped per (group, method, path) on the same TTL. Split from `egress` so the
  steady LLM heartbeat is filterable apart from general traffic — `egress` is
  the anomaly-hunting ground, `llm` the expected baseline. Watch either via the
  TUI log view (^L) or `koto ctl logs`.
- **Egress authority is at the frame layer.** gvisor-tap-vsock has no
  destination-filter hook (it `net.Dial`s the packet's destination directly),
  so `fcEgressConn` (fcnet.go) parses each guest frame, classifies its
  destination (`fcClassifyDst`), and applies the group's profile (`fcDstAllowed`).
  The classes:
  - **ctl** — loopback (`127/8`, `::1`), link-local (`169.254/16`, `fe80::/10`,
    incl. link-local multicast like mDNS `224.0.0.251`), and **cs_host's own
    interface IPs** (`fcSelfIPs`, where the daemon gRPC on
    `KOTO_BIND:KOTO_PORT` lives; the per-group proxies are unix sockets). **Dropped
    under every profile.** `Ec2MetadataAccess=false` also blocks metadata inside
    the netstack.
  - **gw** — the guest↔gateway subnet `192.168.127.0/24` (DNS at `.1`). **Always
    allowed** at the frame layer; carved out explicitly because it sits inside
    the `192.168/16` LAN range, so `wan` DNS would otherwise break. (At the L7
    proxy this carve-out does not apply — it's frame-layer-only.)
  - **lan** — RFC1918 (`10/8`, `172.16/12`, `192.168/16`), IPv6 ULA `fc00::/7`,
    non-link-local multicast, limited broadcast, CGNAT `100.64/10` (tailnet).
    Allowed for `lan`/`full`.
  - **wan** — everything else. Allowed for `wan`/`full`.
  - **802.1Q/802.1ad VLAN-tagged frames are dropped** — a tag would shift the
    IP header past the parser's fixed offsets and hide the destination. ARP
    stays allowed (the gateway link needs it).
  This mirrors, at L3, what `egressTargetAllowed` (proxy.go) does for the L7
  proxy path — both share `fcClassifyDst`.
- **DNS caveat.** The gateway resolves guest DNS queries on the **host** (via
  the host resolver, from the daemon process) — outside the frame filter. So a
  `lan` guest can still *resolve* public names (and a determined agent could
  exfiltrate bits via query names), and a `wan` guest's lookups of LAN names hit
  the host resolver. **Actual traffic can't bypass the filter** — data frames
  carry the resolved destination IP, which is classified at connect time. Per-
  profile DNS zones are a possible follow-up.
- **`lan` can't reach the koto host itself.** cs_host's own LAN IP is in
  `fcSelfIPs` (ctl, unconditional), so `lan` reaches *other* LAN devices but not
  services on the host running the daemon. Correct per the control-plane rule —
  don't debug it as a bug.
- **`none` keeps the invariant.** A `none` group never opens the 9003 listener
  and never gets `net="l3"`, so no TAP and no route exist — "no NIC = no
  egress" is enforced by the absence of a route, unchanged.
- **Applies on `/restart`** (the gateway is attached at spawn and the guest
  env/`net` flag are set then). Lowering to `none` and restarting tears the
  gateway down.
- **Inbound** still rides the published-port vsock path (`portBridge`),
  delivered to the guest's loopback services — independent of L3. L3-native
  inbound (the guest accepting on `192.168.127.2` via gateway forwards) is a
  follow-up.
- **Kernel:** any networked profile (`wan`/`lan`/`full`) needs `CONFIG_TUN`, which FC's CI vmlinux lacks — so the
  guest kernel is built (`build-kernel.sh`, `make kernel`), not fetched.
  - **Source = kernel.org 7.3.y stable on FC's own 6.18 guest config.**
    `build-kernel.sh` builds the kernel.org `linux-$KERNEL_VERSION` tarball
    (7.3.10 at the time of writing; sha256-pinned, GPG-verified against the
    stable maintainers' keys in `fcguest/kernel-keys/`) with FC's
    `microvm-kernel-ci-x86_64-6.18.config` + `make olddefconfig` (FC ships no
    7.x guest config), cutting `IO_URING` and `IP_MROUTE`/`IPV6_MROUTE`, adding `CONFIG_TUN` +
    `FUSE_FS`/`NF_TABLES` (podman) + `KVM` + `IKCONFIG`, and turning `MODULES`
    and `DEVMEM` off / `HARDENED_USERCOPY_DEFAULT_ON` on, plus the lockdown
    LSM forced to confidentiality and Yama (the daemon boots guests with
    `sysctl.kernel.yama.ptrace_scope=3`: no ptrace in guests). 6.18+ parses FC's
    ACPI tables, so the guest boots **with ACPI** (LAPIC timer, idle a few %
    of a host CPU) and `fc.go` boots with no `acpi=off`. Through 1.15 the
    source was the Amazon Linux microvm 6.1 tree, because vanilla 6.1 could
    not load FC's ACPI tables and `acpi=off` made every idle microVM
    busy-poll a full host CPU. See `kernel-amzn-vs-vanilla.md`.
  - **DNS/resolv.conf.** The rootfs is read-only, so `/etc/resolv.conf` is a
    symlink to `/run/resolv.conf` (a tmpfs), set up in `build-rootfs.sh`'s
    staging tree (a Dockerfile `RUN` can't, since podman bind-mounts
    resolv.conf during build). fc-agent's `netUp` writes the target on
    every networked profile (`wan`/`lan`/`full`); `none` never calls `netUp`,
    so it is left dangling — no DNS, as intended.

## Egress allowlist (`allow`)

Optional per-group narrowing on top of a networked profile. Semantics:

    effective = profile ∩ allowlist

An **empty list** (the default) is no narrowing — the profile alone decides,
exactly the pre-allowlist behaviour. A non-empty list admits a destination
only when the profile admits it **and** some entry matches it. The allowlist
never widens a profile: `192.168.1.*` on a `wan` group stays blocked (LAN is
not in `wan`), and `ctl` destinations (loopback, link-local, the host's own
IPs) stay dropped under every list. The gateway itself (`192.168.127.1`,
DNS) is always reachable so hostname entries can resolve. On `network=none`
the list is stored but has nothing to narrow (no NIC).

**Setting it** (operator-only posture key, like `network`):

```sh
koto ctl config mygroup -network wan -allow "github.com,*.githubusercontent.com,140.82.112.0/20"
koto ctl config mygroup -allow ""      # clear → back to the plain profile
koto ctl config mygroup                # effective config shows allow=…
koto ctl list                          # each group's list is shown too
```

`-allow` takes a comma list (whitespace tolerated). The hand-edited JSON
form may also be a string array. In-guest `config_set` refuses it
(`configPostureKey`), and on gRPC a Config carrying `allow` is relabelled
`config_posture` (admin-only), same as `network`.

**v1 entry forms** (`daemon/netallow`, max 256 entries — duplicates count toward the cap — de-duplicated):

- `203.0.113.7`, `2001:db8::1` — single address
- `10.0.0.0/8`, `2001:db8::/32` — CIDR, IPv4 or IPv6; host bits must be
  zero (`10.0.0.1/8` is rejected with a "did you mean 10.0.0.0/8?" hint)
- `192.168.1.*` — last-octet wildcard (= `/24`; kept in this form)
- `10.0.0.5-10.0.0.20` — inclusive range, same family, low ≤ high
- `example.com` — exact hostname (case-insensitive, trailing dot ignored)
- `*.example.com` — exactly **one** label under `example.com`:
  matches `api.example.com`, not `example.com` itself and not
  `a.b.example.com` (list those separately)

**Rejected at parse time** — the whole update fails with an error naming
the entry, and the previously stored list is kept unchanged:

- globs anywhere else: `*.example.*`, `ex*mple.com`, `*` (would match
  `example.evil.com`)
- regex: `~^api\..*` (not in v1)
- bad CIDR (`10.0.0.0/33`, zones), host bits set
- reversed range (`10.0.0.9-10.0.0.1`), mixed-family range
- wildcard in a non-last octet (`10.*.0.1`)
- malformed hostnames: single label, bad characters (use punycode for IDNs),
  labels starting/ending with `-`, > 253 bytes

**Storage.** Canonical `[]string` under `"allow"` in
`groups/<g>/config.json`, next to `"network"` — `groups.json` is only the
name → port registry. A stored list that no longer parses (hand-edited
garbage) **fails closed**: the group is denied everything but the gateway,
and the effective config shows `!invalid (deny-all)`. The same holds for a
`config.json` that is itself malformed, `null`, or unreadable: the
allowlist reader enforces **deny-all** (never "no list"), and every config
writer refuses to rewrite the file (it would start from `{}` and silently
drop the list) — fix or remove it by hand. Commit + live publish are
serialised under one lock (incl. the startup seed), so the enforced policy
always equals the committed file.

**Applies live.** Both enforcement points read the current policy
(`currentAllow(g)`, one atomic load) on every guest frame and every proxy
request, so no restart is needed. The config response carries
`allow_apply`: `live (applied to the running VM, no restart needed)` or
`stored (applies when the VM next starts)` when the group is not running.
A flow to a destination that is no longer allowed loses its next packet.
(Changing the `network` profile itself still needs `/restart`.)

### How it is enforced

- **IP entries — L3 frame filter** (`daemon/fcnet_allow.go`). After the
  profile check, each guest frame's destination must match an entry.
- **Hostname entries — DNS pinning, from koto's own resolver only**
  (`daemon/fcnet_dns.go`). Frames carry IPs, not names. While an allowlist
  is active, every UDP query the guest sends to the gateway resolver
  (`192.168.127.1:53`) is taken off the link in `fcEgressConn.Read`
  (guest → host) *before* gvisor's netstack sees it. koto builds a **fresh**
  query (random id, the one question, EDNS0), sends it to the host's
  resolvers, accepts only an answer matching that id + question (else
  SERVFAIL), and synthesises the reply to the guest. A/AAAA records
  reachable from the question through the CNAME chain are pinned when the
  question name or a CNAME on the path matches an entry, for the
  **minimum TTL along that path** (a short CNAME can't keep the old target
  open for the A record's longer TTL), clamped to 30 s … 1 h
  (`netallow.PinMinTTL`/`PinMaxTTL`), at most 4096 pins per group (full →
  new pins refused, fail closed). **Nothing on the gateway → guest path
  (`fcEgressConn.Write`) is parsed** — an earlier version sniffed DNS
  answers there, but the gvisor switch reflects a guest frame whose dst
  MAC isn't the gateway's back down the guest's own link, so a guest could
  forge an "answer" and mint a pin for any IP (Strix finding, PR #104;
  regression test `TestStrixForgedDNSPinViaReflection`). Before the guest
  has resolved the name, its IPs are not allowed: a hostname is reachable
  **only after a pin**. When the list changes, pins whose names are no longer
  allowed are discarded.
- **Link-layer hygiene** (`fcGuestMACOK`, every network profile). Guest
  frames whose destination MAC is neither the gateway's nor broadcast, or
  whose source MAC is the gateway's, are dropped at ingress — no
  guest-to-guest path and no reflection back to the sender.
- **SNI check on pin-only IPs, TCP :443.** An IP that is allowed *only*
  because of a pin must present a TLS ClientHello whose SNI is an allowed
  name; a complete ClientHello without SNI is dropped. IPs matched by a static IP/CIDR
  entry are not SNI-gated.
- **QUIC (UDP :443) to pin-only IPs is dropped** — the SNI sits inside the
  encrypted Initial. Clients fall back to TCP/TLS.
- **Other ports on a pin-only IP** (e.g. `:22` to `github.com`) are allowed
  by IP.
- **L7 forward proxy** (`daemon/proxy_allow.go`, the `HTTP_PROXY` path in
  `serveEgress`). Applied right after the profile check, so a guest cannot
  route around the gateway filter through the proxy. A **name** target passes
  if the name matches an entry, or if the IP the proxy actually dials (the
  vetted one — no re-resolve) matches an IP entry. An **IP-literal** target
  passes only static IP entries — L3 resolver pins are not consulted at L7.
  The authority checked is the one dialled (`r.URL.Host` / CONNECT target,
  default port filled in); a request whose `Host` header names a different
  authority is refused (403), and the `Host` header is not forwarded
  separately.
- **Server-side tools on the LLM proxy.** The gates can't see where a
  provider-hosted tool connects, so while an allowlist is active (incl.
  deny-all) `/v1/messages` gets the same restrictions as `network=none`:
  `web_fetch`, `web_search`, `mcp_servers`, MCP toolsets and code execution
  are refused (403, never forwarded) and the matching beta headers are
  stripped. Clear the list to use them.

### Caveats — read before relying on it

The allowlist is a strong guard for IP entries and a **best-effort** guard
for hostnames. It narrows what a cooperative or lightly-compromised agent
can reach; it is not a DLP boundary against a determined one.

- **CDN shared IPs.** `a.example.com` often resolves to an edge IP that
  serves thousands of unrelated sites. Pinning it opens that IP. The :443
  SNI check narrows TLS to allowed names, but plain HTTP (:80) or any other
  port on the same IP reaches every vhost there by `Host:` header.
- **Domain fronting / SNI ≠ Host.** The SNI check sees only the ClientHello.
  Inside the encrypted tunnel the guest can send a different `Host:` to the
  same CDN (the same applies to a CONNECT tunnel through the L7 proxy to an
  allowed name). Many CDNs block fronting; not all.
- **ECH (Encrypted Client Hello).** With ECH the outer SNI is the
  provider's public name, not the real one. If that public name isn't
  allowed the connection is dropped (fail closed); if it is, the inner name
  is not checked.
- **The SNI check is stateless, per segment.** A :443 segment that starts
  with a *complete* ClientHello is checked; every other segment passes. So a
  ClientHello whose extensions spill into the next segment (large
  post-quantum hellos), or a non-TLS protocol spoken on :443, is let
  through — best effort, no TCP reassembly at the frame layer.
- **DoH / other resolvers are not pinned.** DNS-over-HTTPS, DoT, or a
  public resolver the profile/list lets the guest reach is invisible to the
  gateway. Answers from them pin nothing, so hostname entries only work
  through the gateway resolver (`/etc/resolv.conf` points there). This fails
  closed for hostnames, but an allowed DoH endpoint is a DNS-tunnel
  exfiltration channel — don't list one.
- **DNS over TCP to the gateway is not intercepted.** It is still answered
  by gvisor's resolver and pins nothing, so a truncated (TC=1) UDP answer
  retried over TCP can only reach IPs already pinned; names with huge record
  sets may be partially unreachable. Fails closed.
- **OpenAI `/v1/responses` server tools are not gated.** The server-tool
  refusal above covers the Anthropic `/v1/messages` leg. The OpenAI
  Responses leg (codex) can declare hosted `web_search`/MCP tools and is
  not restricted — neither for `network=none` (pre-existing) nor for an
  allowlist. Follow-up.
- **Split ClientHello.** A ClientHello that arrives *whole* in one segment
  without SNI (no extensions, extensions without SNI, or malformed) is
  denied on a pin-only IP. A hello whose first segment is only a prefix is
  not judged (see "stateless" above) — best effort.
- **DNS itself is not filtered.** The gateway resolves any name on the host
  (see the DNS caveat above), so query names remain an exfiltration side
  channel regardless of the list.
- **Pins live per VM link.** They are in memory and are lost on VM restart;
  the guest re-resolves and re-pins. A guest-side DNS cache that outlives
  the pin TTL (rare — the clamp floor is 30 s) gets dropped connections
  until it re-resolves.
- **Open proxy tunnels survive a change.** A CONNECT tunnel already open
  through the L7 proxy is not torn down when the list changes; only new
  requests see the new list. (L3 flows are re-checked per frame.)
- **IPv6.** Entries are accepted, but the guest link is configured
  IPv4-only (`192.168.127.2/24`); IPv6 entries matter mostly for proxy
  targets.

### Trust boundary: provider-side fetches

The allowlist and `network=none` govern connections **the guest itself
makes** — the L3 gate on the VM link and the L7 forward proxy. They do not
govern requests the **LLM provider** makes on the guest's behalf.

- **In scope:** every TCP/UDP flow and every proxied HTTP(S) request that
  originates in the guest.
- **Out of scope:** provider-side web search, scraping, page fetching or
  URL inputs — anything the provider's servers retrieve after receiving a
  model request. Examples: Venice `venice_parameters` web features, and
  request options on the OpenAI / Venice / MiniMax legs that ask the
  provider to search or fetch.
- **Non-Anthropic legs are not inspected** for such options; the request
  body is forwarded as sent.
- **The Anthropic `/v1/messages` leg** refuses declared server tools and
  `mcp_servers` only (see "Server-side tools on the LLM proxy" above). It
  is a narrow filter on known declarations, not a guarantee that the
  provider fetches nothing.

If a group must not reach unlisted hosts **by any path**, do not give it a
provider that can fetch. The allowlist alone does not make that guarantee.
This is a deliberate boundary, not a pending fix.

## VM size profile (`size`: `small` | `medium` | `large` | `xlarge`)

Per-group config key selecting the machine shape — vCPU, RAM, and workspace
disk together, as one named preset (defined in `fcSizePresets`, `fc.go`):

| preset | vCPU | RAM      | workspace.img |
|--------|------|----------|---------------|
| small  | 2    | 1024 MiB | 8 GiB (default; absent `size` ⇒ small) |
| medium | 2    | 2048 MiB | 12 GiB        |
| large  | 4    | 4096 MiB | 16 GiB        |
| xlarge | 8    | 8192 MiB | 24 GiB        |

- Set at spawn (`/new <g> [provider] [model] size=large`) or on an existing
  group (`/config size=large`), then **applies on `/restart`** — `fcResolveSize`
  is read by `fcMachineCfg` (machine-config) and `fcWorkspaceDiskBytes` (disk)
  at the next `fcSpawn`.
- **Disk grows, never shrinks.** `fcEnsureWorkspaceImg` grows an existing
  `workspace.img` by `truncate`-ing the sparse backing file on the host (the VM is
  stopped during `ensure()`). The host runs no filesystem tool on the
  guest-authored image; on the next boot the guest agent sees the device is
  larger than the filesystem and runs `resize2fs /dev/vdb` online (best effort,
  logged, never blocks boot). Shrinking is never attempted (protects workspace
  data), so `large`→`small` drops RAM/vCPU on the next boot but leaves the disk
  at its grown size.
- **Legacy override.** Raw `vcpus` / `mem_mib` config keys still layer on top of
  the resolved preset (clamped 1–32 and 128–65536 MiB), so any hand-tuned group
  keeps working. There is no raw disk-size override — disk follows the preset.

## Host resource limits (IO rate limiter · niceness · per-VM cgroups)

Motivation (TODO: "one firecracker vm can bring down the whole host"): the
`size` preset bounds what the *guest* sees (vCPUs, RAM), but before this
stack, nothing bounded what the VMM cost the *host* — a guest hammering
virtio-blk could saturate the host disk for the whole fleet, and a guest
spinning all its vCPUs competed with the daemon at equal priority. Four
layers, all defaults, no new user-facing knobs:

1. **Virtio-blk rate limiter** (`fcVMConfig`, `fc.go`) — Firecracker token
   buckets on **both** drives (the rootfs is read-only but `dd if=/dev/vda`
   still generates host reads), sized by the `size` preset:

   | preset | bandwidth | ops/s | one-time burst |
   |--------|-----------|-------|----------------|
   | small  | 100 MiB/s | 15000 | 256 MiB |
   | medium | 150 MiB/s | 22500 | 256 MiB |
   | large  | 200 MiB/s | 30000 | 256 MiB |
   | xlarge | 250 MiB/s | 37500 | 256 MiB |

   The burst keeps short legitimate spikes (git checkout, npm install unpack)
   snappy; only *sustained* IO is throttled. The ops bucket guards
   fsync/small-random-IO storms that saturate a disk far below its bandwidth
   ceiling — it is sized at 150 ops per MiB/s because the guest kernel splits
   sequential IO into ~8 KiB virtio requests (measured: at 2000 ops/s a
   dd bs=1M ran at 15 MB/s, ops-bound), so a much lower ops budget silently
   becomes the bandwidth cap. Raw `io_mbps` / `io_ops` config keys layer on the preset
   (clamped 10–4000 / 100–100000; same escape-hatch pattern as
   `vcpus`/`mem_mib`) for the rare legitimately IO-heavy group; `/config`
   shows the resolved values as a display-only `io` field. Applies on
   `/restart` (`fcResolveIO`). This is the **only** IO lever available:
   rootless delegation excludes the cgroup `io` controller, and `network`
   egress is a vsock channel, not a virtio device.
2. **`nice=10` on the VMM process** — the jail shim renices itself before the
   uid drop (`fcjailMain`), so the
   daemon/proxy at nice 0 always preempt runaway VMs. CPU *capacity* is
   already bounded by `vcpu_count`; this fixes *priority*.
3. **Per-VM cgroups** (`fccgroup.go`) — probed once at startup; when cs_host
   has a writable cgroup tree (see below), every VM is placed at clone time
   (clone3 `CLONE_INTO_CGROUP`) into `<scope>/vms/<g>` with
   `cpu.weight = 50 × vcpus` — scaled by the size preset's vCPU count so under
   host CPU contention an xlarge (weight 400) gets 4× a small's (weight 100)
   share; per-VM weights compete only among siblings under `vms/`, while the
   daemon+proxy in `main/` are protected by the `main/`-vs-`vms/` split (100
   vs 100 → the control plane keeps half the host under full contention,
   whatever the VM weights sum to) — and `memory.high = mem_mib + 512 MiB` — a
   soft throttle, deliberately **never `memory.max`**: OOM-killing the VMM
   hard-kills the VM with a dirty ext4, and the guest's real ceiling is
   `mem_size_mib` anyway. Unavailable → one info log line and `cgroup=off`
   in the spawn log; nothing else changes. **Placement has a second mode**,
   because clone3 is not always callable: the installed unit sets
   `RestrictNamespaces=`, and systemd — unable to inspect the flags inside
   clone3's args struct — blocks the syscall outright with `ENOSYS`, expecting
   glibc to fall back to `clone()`. Go's `os/exec` does not fall back, so every
   `UseCgroupFD` spawn failed with `firecracker start: fork/exec: function not
   implemented` (measured 2026-09-12: an entire installed fleet unable to boot
   a single VM, while the same binary ran fine from a dev clone, which has no
   unit and so no seccomp filter). `fcClone3Available` now probes for it at
   startup — a `clone3(NULL, 0)` that the kernel rejects with `EINVAL` before
   it can fork, so `ENOSYS` means blocked — and when it is blocked the pid is
   written into `<leaf>/cgroup.procs` right after `Start` instead
   (`fcCgroupPlace`), the pre-clone3 way. The cost is the move-after-start race
   the clone-time path exists to avoid, which is small here: the caps are soft,
   and the window closes before the VMM has read its config, let alone
   allocated guest RAM. `koto userns-check` reports which mode a host gets. Enablement is
   `--cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw` in
   `host/run-host.sh` (the daemon evacuates its scope into a `main/` leaf to
   satisfy cgroup v2's no-internal-process rule, then enables `+cpu +memory`
   on the scope). The jailed VMM never sees the mount — the jail unshares
   `CLONE_NEWCGROUP`.
4. **Sustained-CPU alert** (`resources.go`) — subject `cpu:<g>` beside the
   host-fs and per-group-disk subjects: the 30s sweep's trailing 5-minute
   average, expressed as a percent of the group's *own* vCPU entitlement
   (size-independent thresholds), through the same 80/90 + hysteresis
   notify path. Alert-only; layers 1–3 do the enforcing.

Fleet-wide: `run-host.sh` passes `--cpus` to the cs_host container — a hard
ceiling on daemon + proxy + all VMs together. Default `nproc - 1` (min 1) so
the host stays responsive no matter what; override with `KOTO_HOST_CPUS=<n>`,
or `KOTO_HOST_CPUS=0` for unlimited.

Fleet-wide **memory** is capped too, but *not* via podman `--memory` — that
would put the daemon and proxy in the same OOM pool as the VMs, and an
OOM-killed daemon is a fleet outage. The daemon enforces it one level down
(`fchostmem.go`), where only VMMs can ever be charged:

- **Admission** — `fcSpawn` refuses to boot a VM when the live VMs' `mem_mib`
  (+ the 512 MiB VMM margin each) plus the new one would exceed the cap. The
  error names the numbers and the way out (stop a VM, smaller `size`, raise
  the cap). This is the normal path; the cap should never actually be hit.
- **Backstop** — `fcCgroupInit` writes `memory.max = cap` and
  `memory.high = cap − 512 MiB` on the `vms/` parent cgroup. Overhead that
  admission can't see (VMM page cache from `workspace.img` IO, device-model
  growth) throttles the VMs first and, at worst, OOM-kills one VMM — the host
  and the daemon in `main/` stay up. Needs the same writable cgroup mount as
  the per-VM caps; without it only admission applies.

Default = 90 % of `MemTotal` (read from `/proc/meminfo` at daemon start),
so the kernel, podman, the daemon and the operator's shell keep the remaining
10 %. Override with `KOTO_HOST_MEM_MIB=<n>` (passed through by
`run-host.sh`), or `KOTO_HOST_MEM_MIB=0` for unlimited (no admission, no
parent limit). The daemon logs the resolved cap at start
(`fleet memory cap: … MiB`).

**The cap is observable, not just enforced.** `resourcesSnapshot` reports it
on both planes (`HostResources.mem_cap_mib` / `mem_committed_mib` /
`mem_host_total_mib`, and per group `mem_committed_mib` = `mem_mib` + margin
while running, 0 stopped — `koto ctl resources`, main's ctl-plane `resources`
verb). The TUI's fleet view (ctrl+k) renders it as a second rollup row:
`vm mem 11.5G/12G 94% · free 704M` plus a one-line memory map — a bar scaled
to the cap, one named segment per running VM sized by its committed share,
biggest first, dotted tail = what the next spawn can still get. Committed is
the admission figure on purpose: RSS is a high-water mark of touched pages
and says nothing about whether another VM fits.

The spawn log line records what was applied:
`microVM up pid=… vcpus=… mem=…MiB io=…MiB/s,…ops nice=10 cgroup=on|off`.

## Root / sudo profile (`root`: `yes` | `no`)

Per-group config key granting the guest's `node` user (uid 1000, the account
the entrypoint + `claude` + all bash run as) **passwordless sudo**. Default
`no` — `node` has no path to root, matching the podman-sidecar posture.

- **Why it's safe to grant.** The microVM's KVM boundary is the security
  boundary (see *Trust-model payoff*). Root *inside* the guest is still contained
  by Firecracker's minimal device model — a root-in-guest is a VM escape away
  from the host, exactly like non-root-in-guest. So unlike host-side sudo, this
  does **not** widen the host blast radius. It's a per-group ergonomics knob, not
  a trust decision.
- **Plumbing.** `groupRoot(g)` (`fc.go`) reads config.json `"root"` at spawn and
  sets `init.root=true` on the guest init RPC. `fc-agent`'s `handleInit`
  (`fcguest/main.go`) then calls `enableRoot` once, before the entrypoint starts,
  so the first turn already has it. Applied on **`/restart`**.
- **Writable-persistent root (`sudo dnf install` works and survives restarts).**
  The root drive is the shared golden rootfs, attached read-only — it is never
  written. Instead `enableRoot` → `overlayRootDirs` mounts an **overlayfs** on
  each package-manager-owned directory (`/usr`, `/etc`, `/var`, `/opt`) with the
  upper/work layers on the per-group workspace ext4 under
  `/workspace/.rootovl/<dir>/{upper,work}` (root-owned `0700` at the top, so
  `node` can't tamper with the layer except through sudo). `sudo dnf install`,
  `sudo npm i -g`, config edits under `/etc` — all land in the upper layer and
  **persist across `/restart`** with the rest of the workspace image, while the
  golden rootfs stays pristine and shared by every VM. Needs
  `CONFIG_OVERLAY_FS` (already `=y` in the FC microvm CI kernel config our
  vmlinux builds from). Package installs need repo egress, so pair `root=yes`
  with `network=wan`/`full` in practice.
- **How the sudo grant is installed.** With the `/etc` overlay up, `enableRoot`
  simply writes `node ALL=(ALL) NOPASSWD: ALL` to `/etc/sudoers.d/node`
  (mode 0440, root-owned); sudo's baked `/etc/sudoers` already `@includedir`s
  that dir, and sudo's timestamp dir lives under `/run` (a tmpfs). If the
  overlay mounts fail (e.g. a stale pre-`CONFIG_OVERLAY_FS` vmlinux), it falls
  back to the original scheme — a small **tmpfs** on `/etc/sudoers.d` — so
  `root=yes` still means sudo even when it can't mean persistence. A partial
  overlay failure unwinds every already-mounted layer first, so the fallback
  never runs on a half-applied set. `sudo` itself ships in the golden rootfs
  unconditionally (`Dockerfile.rootfs`); only the grant is runtime-gated.
- **Caveats.** (1) Installs consume **workspace disk** — dnf-heavy groups may
  want a bigger `size` preset. (2) Upper-layer entries **shadow the golden
  rootfs**: after a `make rootfs` that upgrades a file the group also
  modified, the group keeps its upper copy. Reset by deleting the `.rootovl`
  tree while its overlays are NOT mounted (never rm a live upper layer): stop
  the group and wipe it from `workspace.img` host-side, or destroy/recreate the
  group. (3) Dirs outside the four overlays
  (`/root`, `/home`, `/boot`) stay read-only; Fedora packages virtually never
  write there at install time. (4) Flipping back to `root=no` leaves the
  `.rootovl` tree on disk but unmounted — its contents (including the persisted
  sudoers grant) become invisible until `root=yes` returns.

## Autostart profile (`autostart`: `yes` | `no`)

Per-group config key deciding **when** the group's microVM boots. Default `no`:
a group's VM comes up lazily, on the first thing that needs it (a send, a spawn,
a `/restart`, a schedule firing) — the daemon starts with only `main` running,
so a fleet of idle groups costs nothing. `yes` boots the group as soon as the
daemon does.

- **Why.** Some groups have to be up before anyone talks to them: a group
  publishing a port (`ports`) has nothing listening until its VM boots, and a
  group whose work is entirely scheduled would otherwise be down until its first
  cron fire. Autostart makes "the daemon is up" imply "this group is up".
- **Plumbing.** `groupAutostart(g)` (`groups.go`) reads config.json
  `"autostart"`; `autostartGroups()` runs once from `daemonMain` in a goroutine
  (a VM boot is seconds — the gRPC listener must not wait on it), sorted for a
  deterministic order and **sequential**, so N groups don't contend for KVM and
  RAM at once. `main` is skipped: `daemonMain` ensures it unconditionally,
  autostart or not.
- **Applies at daemon start, not `/restart`.** This is the one spawn-adjacent
  knob a `/restart <g>` does nothing for — the value is read only while the
  daemon comes up. Setting it takes effect on the next daemon start; to get the
  VM up right now, just send the group a message (or `/restart` it), which boots
  it the ordinary way.
- **No turn is enqueued by the boot.** Booting (autostart or otherwise) does
  not wake the agent — the VM just comes up and waits for its next message. An
  agent that needs to resurrect services after a restart does so on its next
  turn (`cs-job list` shows orphaned jobs).
- **Failures are logged, not fatal.** A group that fails to boot logs at `error`
  on its own group subsystem and the loop continues to the next one.

## Nested virtualization profile (`kvm`: `yes` | `no`)

Per-group posture key giving the guest a usable `/dev/kvm`, so it can run its
own VMs (a nested Firecracker, `podman --device /dev/kvm`, a CI emulator).
Default `no`. Applies on `/restart`.

- **The default had to become a restriction.** Firecracker's CPUID
  normalization does not touch VMX (Intel, CPUID.1:ECX[5]) or SVM (AMD,
  CPUID.80000001h:ECX[2]), so on a host with `kvm_intel nested=Y` every guest
  already saw VMX. That was inert only because the guest kernel had no KVM. Now
  that it does, `kvm=no` boots with an inline custom CPU template
  (`fcNoNestedCPUTemplate`, `"cpu-config"` in the config file) that clears
  exactly those two bits. KVM refuses VMXON / `EFER.SVME` to a vCPU whose CPUID
  lacks the bit, so the mask is enforced by the host kernel, not the guest.
  `kvm=yes` boots with no template.
- **Guest kernel.** `build-kernel.sh` builds in `CONFIG_KVM`, `KVM_INTEL` and
  `KVM_AMD` (no module loader). In a `kvm=no` guest the vendor module declines
  to load, and `/dev/kvm` never appears. `VHOST_VSOCK` stays off; nested
  guests need none of the vhost drivers.
- **Guest side.** devtmpfs creates `/dev/kvm` root-only and the guest has no
  udev, so `handleInit` chmods it 0666 when `InitReq.kvm` is set, matching
  Fedora's udev rule.
- **Host requirement.** `kvm_intel`/`kvm_amd` `nested=Y`. If it is off,
  `fcHostNested` makes the spawn log an error (so a notification goes out). The
  VM still boots, without `/dev/kvm`.
- **Why it is posture.** The guest gains access to the host kernel's
  nested-VMX/SVM emulation, which is a larger and historically bug-dense
  attack surface than a plain KVM guest's. The jailed VMM and its other
  restrictions are unchanged. Nested guests consume the group's own memory and
  vCPUs; nothing is allocated outside the size preset.

## Jailer (host-side isolation of the Firecracker process)

The KVM boundary protects the host *from the guest*. The **jailer** protects
the host from a compromise of the **Firecracker VMM process itself** (a bug in
its virtio/vsock device model exploited from inside the guest). Upstream ships
a `jailer` binary for exactly this, but it assumes real root — it `mknod`s
`/dev/kvm` inside the chroot and manages cgroups, and `mknod` of a device node
needs `CAP_MKNOD` in the **initial** user namespace, which a rootless
`cs_host` container does not have. So `fcjail.go` implements the same model
with primitives that work rootless (verified: real Firecracker v1.11 boots the
real kernel to `Hypervisor detected: KVM` inside the jail; re-verified on the
v1.16.1 upgrade, 2026-08-21 — full fleet boot, vsock exec, wan gateway).

**Mechanism.** `fcSpawn` re-execs the daemon binary as `koto fcjail <spec>`
with `CLONE_NEWUSER|NEWNS|NEWPID|NEWNET|NEWIPC|NEWUTS` and a uid/gid map of
`{0→0, uid→uid}`. The child (`fcjailMain`) is mapped-root for setup, then in
its **private mount namespace**: bind-mounts only what FC needs into the
per-VM chroot (`<g>.jail/`) — the firecracker binary, kernel and rootfs
(read-only), this VM's `workspace.img` and vsock socket dir (`/vsock`), and
`/dev/kvm` + `/dev/urandom` — `chroot`s in, sets `PR_SET_NO_NEW_PRIVS`, drops
to the unprivileged per-VM uid, and execs Firecracker. FC's own seccomp filter
(never disabled) still applies on top.

**Per-VM uid.** `fcJailUID` = `30000 + (proxyPort − PORT_BASE)`. koto-host's
rootless userns maps container uids `1..65536` to unprivileged host subuids, all
distinct from the daemon (container uid 0 → host uid 1000). The uid is stable
per group (proxy port is persisted), so the workspace image's ownership stays
consistent across reboots. Distinct groups get distinct uids — VMs can't touch
each other's files, and none share the daemon's uid.

**What a VMM escape lands in**, versus the pre-jailer state (VMM ran as the
daemon uid, in the daemon's namespaces, with the creds mount + all group
workspaces + the daemon's own control-plane authority reachable). Note the
podman DooD socket — historically the worst thing reachable here — has since
been removed outright (its last user, whisper STT, is gone), so it no longer
factors in:

| Axis        | Jailed VMM |
|-------------|-----------|
| uid         | distinct unprivileged subuid — can't ptrace/signal the daemon, doesn't own `creds/` or the workspaces |
| filesystem  | empty chroot — no host FS, no `creds/`, no other group's workspace, no project dir |
| network     | own netns — no route anywhere, no TCP path to the daemon's gRPC control plane |
| pid/ipc/uts | own namespaces |
| privilege   | no capabilities (setuid from 0 drops them) + `no_new_privs` + FC seccomp |

This closes **trust-model gap #1** (a VM escape no longer lands on host
authority). It does **not** change what a compromised *guest* can do through
its sanctioned channels (proxy egress, `main`'s peer-orchestration verbs) — the
jailer is strictly about containing the host-side VMM process.

**Permissions plumbing.** FC runs as the dropped uid but reaches its sockets
and workspace through bind mounts, so `fcJailFixupPerms` chowns the socket dir
(FC creates its own `uds` listener there), the daemon-created `uds_<port>`
listener sockets, and `workspace.img` to the VM uid. The daemon keeps full
access as the container's mapped-root (`CAP_DAC_OVERRIDE` over its subuids), so
later resize/migration still works.

> This used to say `chmod 0666` on the listener sockets, and did that. A
> `connect(2)` needs write permission on the socket inode, and 0666 granted it
> to any local uid that could traverse the path — including on `v_9002`, the
> ctl plane, which is authorized purely by which socket the connection arrived
> on, so `main`'s socket was `main`'s full verb set. Audit M7 replaced it with
> the chown; this paragraph described the removed behavior until 2026-09-11.

**Verified after every boot.** `postureVM` (`daemon/posture.go`) reads the
running VMM out of `/proc` once the guest agent answers and checks every layer
below (chroot, per-VM uid, `no_new_privs`, Firecracker's seccomp, its own net
namespace, `nice`, cgroup leaf). Any layer not in effect raises an error line
and a high `RESTRICTION INACTIVE` notification.

**No opt-out.** Every VMM is jailed. There used to be an environment switch
that ran FC unjailed as the daemon uid (absolute-path config at
`<g>.cfg.json`, the pre-jailer behavior), offered for hosts that refuse the
userns bootstrap. It was removed 2026-09-25: it put a VMM compromise on the
operator's account, and it did not even work as the escape hatch it was
offered as. An existing state dir's images are owned by the per-VM ids, and
the workspace build chowns to the guest uid, which needs the namespace. A host
that refuses the bootstrap is fixed at the host (`koto userns-check` says
why).

**Resource caps.** Upstream's jailer also manages cgroups; our equivalent
lives in `fccgroup.go` — per-VM `cpu.weight`/`memory.high` applied at clone
time when cs_host has a writable cgroup tree, degrading to log-only when it
doesn't (see "Host resource limits" above). The jail contributes
`CLONE_NEWCGROUP` (the VMM can't see the host hierarchy) and the shim's
`nice=10`.

**Workspace image.** The host no longer parses the guest-writable
`workspace.img`: a grow is `truncate` only and the guest runs `resize2fs`
online (trust-model gap #2 closed for the grow path).

## Containers (rootless podman in the guest)

The golden rootfs ships **rootless podman** (5.x) so the agent can run
containers *inside* the microVM. This replaces the old podman-in-podman "pip"
path we removed: there, the sidecar needed `SYS_ADMIN` on the **host**
container, collapsing tier-3→tier-1 isolation on any runc/crun escape. Here
podman runs on the guest's **own kernel behind KVM** — a container escape is a
guest-VM escape, not a host escape. Rootless, as `node` (uid 1000).

What makes it work (all verified live — pull over L3 + a container reaching the
internet through pasta):

- **Kernel** (`build-kernel.sh`): FC's config already had `USER_NS`,
  `OVERLAY_FS`, cgroup v2, `BRIDGE`/`VETH`, iptables NAT, `SECCOMP`; we added
  `FUSE_FS` (fuse-overlayfs) and — built-in, since the guest has no module
  loader — the **full nftables NAT stack** netavark needs for *bridged*
  networking (`NF_TABLES` + `NF_TABLES_INET` + `NFT_NAT`/`NFT_MASQ`/`NFT_CT`/
  `NFT_FIB_INET`/`NFT_COMPAT`). `TUN` was already there for L3 (rootless pasta
  reuses it). Verified: `podman network create` + a container on the bridge
  reaches the internet via netavark's nft masquerade.
- **Rootfs** (`Dockerfile.rootfs`): `podman crun conmon containers-common
  fuse-overlayfs passt slirp4netns shadow-utils`; `/etc/subuid`+`subgid` for
  node; `storage.conf` (overlay+fuse-overlayfs); `containers.conf`
  (`cgroup_manager=cgroupfs`, `events_logger=file`, pasta networking — no
  systemd in the guest); and `newuidmap`/`newgidmap` marked **setuid** (the
  `security.capability` xattr doesn't survive the export-tar → `mkfs -d`).
- **Guest agent** (`earlyInit`): `mknod /dev/fuse`; `/dev/net/tun` is `0666`
  (both the L3 TAP and pasta open it); mount `cgroup2`; make `/` rshared;
  `/run/user/1000` (0700 node) under a 0755 `/run/user`; `XDG_RUNTIME_DIR` +
  `TMPDIR=/workspace/.tmp` in the worker env (podman stages image blobs in
  `TMPDIR`; `/var/tmp` is on the read-only rootfs).

Practical notes: **pulling images needs egress**, so containers are effectively
a networked-profile feature (pull rides the L3 gateway; needs `wan` or `full`
to reach a public registry — `none` has no NIC; `lan` only reaches a LAN
registry). Container images live under `$HOME=/workspace` (the writable ext4), so
image-heavy groups may want a larger `workspace.img` and more `mem_mib`.
