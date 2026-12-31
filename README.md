# koto

**koto is a microVM-based and hardware-isolated agent sandbox harness.** It runs under Linux with KVM capability and CPU with hardware virtualization (Intel VT or AMD-V). koto uses the well-established and reputable Firecracker VM solution developed and used by AWS. Currently it's LLM backend is Anthropic's Claude CLI, OpenAI's Codex or Venice. 

<img width="2414" height="2004" alt="image" src="https://github.com/user-attachments/assets/5641b2d1-843e-422a-b26d-be248105fb4d" />


## Quick start 

### From signed builds

```sh
curl -fsSL https://kotovm.com/install.sh | sh
```

Downloads the latest signed release, verifies the signature and checksums,
installs koto as a systemd service, then runs the setup wizard and opens the
TUI: `/new <name>` spawns your first agent, `/exit` detaches. Every sudo
command is printed before it runs.


### From sources

It is encouraged to **run your own AI security review to verify** on the repository and to **build all the components from scratch**. If you feel like becoming a steward, we're looking for more release signers. Building and running verified on Fedora 44, Ubuntu 24.04 LTS, Ubuntu 26.04 LTS and Arch.

```sh
# Fedora 44+
sudo dnf install -y git make podman
# Ubuntu 24.04+
sudo apt install -y git make podman passt uidmap
# Arch (rolling)
sudo pacman -S --needed git make podman passt

git clone https://github.com/jpzk/koto && cd koto
make build      # 1. build koto, koto-tui, firecracker, the guest kernel + rootfs (20-40 min cold)
make install    # 2. install to /var/lib/koto and a systemd user-run unit (asks for sudo, prints each command)
make wizard     # 3. mint the TLS identities, pick the default provider + connect its credentials, start the daemon
koto tui        # attach the TUI: /new <name> spawns your first agent, /exit detaches
```


Every stage is safe to re-run, and `koto setup --check` reports the health of
an install without changing anything.

To upgrade an installed koto: `koto update --check` says whether a newer release
exists, and `koto update` installs it. It verifies the release the same way the
installer does, stops the daemon (and every running agent VM) with your OK,
replaces the binaries, the guest images and, where installed, the web client
([docs/web.md](docs/web.md)) and the files of voice messages
([docs/voice.md](docs/voice.md)), and starts it again.

To install or roll back to a specific release, pass `--version`, for example
`curl -fsSL https://kotovm.com/install.sh | sh -s -- --version 1.17.0` or
`koto update --version 1.16.0`. From 1.8.x or older, run the installer from
the release tag once:
`curl -fsSL https://raw.githubusercontent.com/jpzk/koto/1.17.0/install.sh | sh`.

### What 1.17.0 ships

- koto and koto-tui built with Go go1.27.5 (pinned `golang:1.27.5-alpine` image digest)
- Firecracker v1.19.0, built `--locked` from a committed `Cargo.lock`
- guest kernel: vanilla kernel.org 7.3.11
- `guest.img` on a digest-pinned Fedora 45 base: claude-code 2.1.355,
  codex 0.179.0, pi 1.11.0, node 24.24.0, tmux 3.8a

## Architecture

```
╔═ TIER 1 · host user (full authority) ═══════════════════════════════════════╗
║  gRPC clients: koto tui · koto ctl (host binaries)                          ║
║  /var/lib/koto/creds: OAuth token · API keys · PKI · tokens · acl.json      ║
╚═══════════════╤═══════════════════════════════════════════╤═════════════════╝
                │ gRPC :8443  (mTLS + bearer token)         │ read per request
                ▼                                           ▼ (proxy memory only)
╔═ TIER 2 · koto daemon — systemd service, rootless as the host user ═════════╗
║  own userns · ProtectSystem=strict · ProtectHome · DevicePolicy · CPUQuota  ║
║  ┌─ role ACL ─────────┐   ┌─ daemon (Go) ─────────────┐   ┌─ LLM proxy ───┐ ║
║  │ admin (built in)   │──▶│ lifecycle · session queues│   │ unix socket   │═╬═▶ LLM API
║  │ agent (seeded)     │   │ log tailer · replay ring  │   │ per group,    │ ║   (real credential)
║  │ verb × target      │   │ cron · goals · ctl verbs  │   │ injects key   │ ║
║  └────────────────────┘   └──────▲────────────┬───────┘   └───────▲───────┘ ║
║                                  │            │           ┌───────┼───────┐ ║
║                                  │            │           │ gVisor gateway│┄╬┄▶ internet / LAN
║                                  │            │           │ wan/lan/full  │ ║   (filtered NAT)
║                                  │            │           └───────▲───────┘ ║
╚══════════════════════════════════╪════════════╪═══════════════════╪═════════╝
                    vsock 9002 ctl │            │ vsock 10000       │ vsock 9000 (sentinel key)
           vsock 9004 turn streams │            ▼ agent RPC         ┆ vsock 9003 (L2 frames)
╔═ TIER 3 · one jailed Firecracker VMM per group ═════════════════════════════╗
║  fcjail: userns+mnt+pid+net+ipc+uts · per-VM chroot · unprivileged uid ·    ║
║          no_new_privs · seccomp · per-VM cgroup                             ║
║  ┌┄ KVM boundary · guest kernel ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┐  ║
║  ┆  microVM <g>: fc-agent (PID 1) runs each turn: claude -p, uid 1000    ┆  ║
║  ┆  /workspace = workspace.img · rootless podman · no NIC by default     ┆  ║
║  └┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┘  ║
╚═════════════════════════════════════════════════════════════════════════════╝
```

**Defense in depth.** No single boundary is trusted to hold on its own. An
agent runs behind the **KVM boundary** with its own guest kernel, no network
interface by default, and no credentials — the proxy injects them host-side,
per request. Should the guest escape into the Firecracker VMM, it lands in
**fcjail**: fresh user, mount, PID, network, IPC and UTS namespaces, an empty
per-VM chroot, a distinct unprivileged uid, `no_new_privs`, Firecracker's own
**seccomp** filter, and a per-VM cgroup that weights its CPU and bounds its
memory. The daemon around it holds no root either: it bootstraps its own
**user namespace** through `newuidmap`/`newgidmap` from `/etc/subuid`, and
runs inside a **systemd sandbox** — `ProtectSystem=strict`, `ProtectHome`,
`DevicePolicy=closed` with only `/dev/kvm` added, and seccomp-enforced
restrictions on address families, namespaces, realtime scheduling and
personality, plus a capability bounding set that leaves only what
`newuidmap` needs. Each layer assumes the one inside it has already failed.

## Guest kernel & Root FS

Every group boots the same `fcassets/vmlinux`, built by `fcguest/build-kernel.sh`
(containerized, no host toolchain). **No patches**: the source is the vanilla
kernel.org stable release, currently **7.3.11**, pinned by the sha256 of
`linux-7.3.11.tar.xz` and verified against the detached signature of a stable
maintainer key checked in under `fcguest/kernel-keys/`; everything koto adds
is `.config`.

The base `.config` is Firecracker's own 6.18 CI guest config
(`microvm-kernel-ci-x86_64-6.18.config` at Firecracker v1.18.0, sha256-pinned),
brought forward with `make olddefconfig`, plus, all built-in (the guest has no
module loader):

| enabled | why |
|---|---|
| `TUN` | the `network=wan\|lan\|full` gateway: the guest's TAP (`eth0`) talks L3 to the gVisor gateway over vsock; also what pasta needs for rootless podman |
| `FUSE_FS` | fuse-overlayfs, the storage driver for rootless podman in the guest |
| `NF_TABLES` + `NFT_*` / `NF_CONNTRACK` / `NF_NAT` | the NAT stack netavark needs for bridged podman networking |
| `IKCONFIG_PROC` | `zcat /proc/config.gz` in a guest shows what was actually built |

That is the whole delta: network egress and in-guest containers. Symbols
outside that list arrive via Kconfig `select` closure or as defaults
`olddefconfig` fills in for options Firecracker's older config never named
(e.g. the newer CPU mitigations) — harmless, but not chosen.

### Root FS

Every group also boots the same `fcassets/rootfs.img`: one **golden ext4
image attached read-only** as the root drive of every microVM. It is built by
`fcguest/build-rootfs.sh` from `fcguest/Dockerfile.rootfs`, and the image is
never run as a container — its filesystem is exported and written straight
into ext4 with `mkfs.ext4 -d` (populated at mkfs time; no loop mount, no root
on the host). The export/mkfs stage runs inside a digest-pinned `alpine`
container so the tar's root-owned entries keep their ownership; the image is
sized to its contents plus 20% and 256 MiB, 2 GiB at minimum.

What is in it:

| | |
|---|---|
| base | `fedora` 45, pinned by digest, 27 dnf packages with weak deps off |
| agent runtime | `nodejs` + `npm` + `@anthropic-ai/claude-code` 2.1.355, `codex` 0.179.0, `pi` 1.11.0 (all pinned), `python3`, `git`, `ripgrep`, `jq`, `curl`, `tmux` |
| PID 1 | `/usr/local/bin/fc-agent`, the static Go guest agent selected by `init=` on the kernel command line; it runs every turn, bridges vsock, and mounts `/workspace` |
| worker scripts | `/sidecar/` — `cs-job`, `cs-notify`, `cs-subagent`, `venice_stream.js` (baked in: a microVM has no bind mounts) |
| user | `node`, uid 1000 — everything runs as it, because `claude --dangerously-skip-permissions` refuses root |
| in-guest containers | rootless `podman` 5 with `crun`, `conmon`, `fuse-overlayfs` storage and `passt`/pasta networking over `/dev/net/tun`; subuid range and `containers.conf` preconfigured, graphroot under `/workspace` |
| mount points | `/workspace` and `/skills` pre-created (the root drive is read-only, so the agent cannot create them at boot); `/etc/resolv.conf` is a symlink into tmpfs |

**Read-only and shared** is the point. Nothing per group lives on it: a
group's state is its own `workspace.img` (ext4, read-write, the guest's
`/workspace`, `$HOME` included). The `root=yes` profile does not write to the
golden image either — `fc-agent` mounts a persistent **overlayfs** on `/usr`,
`/etc`, `/var` and `/opt` with the upper layer on the workspace disk, so
`sudo dnf install` persists across `/restart` while every other VM keeps the
pristine image. Upper-layer entries shadow a later rootfs rebuild until the
overlay is reset.

**No live reload.** Editing anything under `sidecar/` or `fcguest/` means
`make rootfs` (~30 s, containerized) and a `/restart <g>` of each group you
want on the new image — the deliberate cost of having no shared filesystem
between host and guest.

## Credentials and Anthropic's terms

koto runs the **unmodified** `claude` binary and never hands a real credential
to a guest: the proxy injects one of two things on the host side
(`daemon/proxy.go` `authHeaders`):

OAuth is "intended exclusively for purchasers of … subscription plans
     and designed to support ordinary use of Claude Code"; advertised Pro/Max
     limits "assume ordinary, individual usage". A fleet of scheduled,
     autonomous agents is a stretch of "ordinary individual usage", and
     Anthropic "reserves the right to take measures to enforce these
     restrictions … without prior notice".

Sources: [Claude Code legal & compliance](https://code.claude.com/docs/en/legal-and-compliance)
(authentication and credential use, running Claude Code in agent
infrastructure), [Consumer Terms](https://www.anthropic.com/legal/consumer-terms),
[Commercial Terms](https://www.anthropic.com/legal/commercial-terms),
[Usage Policy](https://www.anthropic.com/legal/aup). This is a summary, not
legal advice; the linked documents govern.

## AI disclosure

koto was built predominantly with AI models. Nearly all of the code, the
design docs, and this README were written by Claude (Anthropic's models, via
Claude Code) working from prompts, reviews, and corrections by a single human
maintainer. The human decided *what* to build and what the trust model must
guarantee, read and pushed back on the output, and ran it; the models wrote
most of the lines. Commit messages record the design rationale in the same
way — many were drafted by the model and edited by the maintainer.

## License

`GPL-2.0-or-later WITH koto-verbs-note` — the Linux kernel's license, plus
"or later" because koto's binaries link Apache-2.0 code (grpc, gVisor), and a
note modelled on the kernel's syscall note: programs that only use koto
through its verbs (the gRPC API in `protocol/`, `koto ctl`, the in-guest
control plane) and the workloads running inside a group are not derived
works. See [`COPYING`](COPYING) and [`LICENSE`](LICENSE). 

