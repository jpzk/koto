# OCI images for groups

A group without `image=` boots koto's default image, the
[Fedora that comes with the koto release](#the-fedora-image-of-a-release). A group can instead boot any linux/amd64 OCI image (Debian,
Ubuntu, your own) while koto keeps its own guest tools (`fcassets/guest.img`), its
`/workspace` disk and its turn loop unchanged.

### The older `rootfs.img` and `koto-default`

Releases up to 1.8.x shipped a whole guest system, `fcassets/rootfs.img`, the
built-in image `koto-default`. Newer releases do not, so no signature covers one in
a source tree and `koto install` does not take it from there. It leaves a copy that
is already in the state directory alone. Two things still use that file:

- **`image=koto-default`.** Without the file such a group does not start:
  `image=koto-default needs <file>, which this install does not have; set image= to
  fedora (koto image apply)`.
- **The first start of a group while there is no default image:** the file of the release
  is missing, or a development build cannot reach the registry. With `rootfs.img`
  the group boots it that one time, and the daemon log says `default image
  unavailable (...); booting the legacy rootfs.img this time`. Without it the group
  does not start, the error is `add default image fedora: ...` and says what
  to do. Once the default image is in the catalog the network is not needed any more.

If you built a `rootfs.img` yourself (`make rootfs`), copy it to
`<state>/fcassets/rootfs.img` by hand while the daemon is stopped.

## The Fedora image of a release

Every koto release has its own Fedora: the official image, pinned by digest
(`FedoraRef` in `daemon/ociimage/known.go`), with all updates of the day the release
was built. New groups start from it, also those without a network, and nothing comes
from Docker Hub. What Fedora publishes later comes in with the
[package updates](#package-updates) in the VM.

- **The file.** The release asset `koto-fedora_<ver>_x86_64.zst`, about 65 MB, is an OCI
  archive with one layer. `koto-fedora-packages_<ver>.txt` lists its packages with their
  versions. Both are in the signed `SHA256SUMS`, as a `# fedora:` and a
  `# fedora-packages:` line.
- **The checks.** `install.sh` and `koto update` check the signature and the hash like for
  every other asset. koto also has the hash of the unpacked file and the digest of the
  image compiled in (`daemon/ociimage/fedora.sha256`). `koto install` and the daemon
  refuse any other file, also one with a single changed byte.
- **Where it is.** `<state>/fcassets/fedora.oci`. After an update the daemon takes it into
  the catalog as `fedora`, with the source `release.koto.invalid/fedora@sha256:...`. There
  is no such registry on purpose, the name can never be pulled.
- **Is the file missing,** new groups get the Fedora that is in the catalog already. Without
  one they do not start and the error names the repair, `koto update --reinstall`. koto
  does not go to Docker Hub instead.
- **Updating from 1.21.0 or older.** The old `koto update` skips the new asset. The
  `koto install` of the new version, which it runs at the end, sees that and fetches the
  image itself, with the same checks. If only this download fails, the update goes on and
  says so.

**Groups that exist stay where they are.** A group keeps its base image and its `sys.img`,
with every package installed there, over any number of koto updates. To move it:

```sh
koto image apply fedora mygroup     # one group
koto image apply fedora --all       # also every group without image= on an older default
koto image rollback mygroup         # back, with the old disk
```

Like every `image apply` this gives the group a fresh `sys.img`. `/workspace` stays.

If you set `fedora` to an image of your own (`koto image update fedora <ref>`), it stays
too. `koto image update fedora release` goes back to the one of the release.

**Building it.** `make fedora PIN=1` runs `fcguest/build-fedora.sh`, which needs podman and a
network, and writes `dist-fedora/` and `daemon/ociimage/fedora.sha256`. Commit that file,
then build koto and run `make dist`, which refuses an image other than the pinned one or
older than 48 hours. Fedora's servers change, so a second build has other bytes: the
package list says what is inside. RPM signatures are checked, and the build stops when a
package has none. In the repository the file has no hashes between releases. A
development build without them takes the official image from Docker Hub.

## Quick start

```sh
koto image add debian docker.io/library/debian@sha256:<digest>
koto spawn mygroup --image debian          # or: koto ctl spawn mygroup -image debian
koto ctl config mygroup -image debian      # existing group, applies at next restart
```

`image add` resolves a tag to a digest ONCE and stores the catalog entry by
digest; groups are pinned to that digest, never to a moving tag.

## Commands (`koto image`, admin-only rpc `Image`)

`koto image` and `koto spawn --image` run as the admin client `tui` by default (KOTO_CLIENT overrides); they need read access to the daemon creds dir. `koto ctl` keeps the `agent` default, so `koto ctl spawn -image` / `koto ctl config -image` need `KOTO_CLIENT=tui`.

Source: `daemon/image_cli.go` (CLI), `daemon/imagecmd.go` (daemon side).

- `add <name> <ref>`: pull `<ref>` (tag or `@sha256:` digest), verify every
  blob's sha256, convert layers, and print digest, created time and age,
  arch, layer count (new / shared with already-cached images), libc
  (`glibc` / `musl`, with a warning for musl because the bundled claude
  binary needs glibc) and compressed size. Refuses an existing name (use
  `update`).
- `ls`: catalog names, digests and the groups using them, plus digests kept
  only because a group or an archived `sys.img` still references them.
- `inspect <name>`: layers (cached or missing), created, libc, groups.
- `rm <name>`: refused while any group references the digest (current
  image, previous image for rollback, or an archived `sys-<digest12>.img`).
- `gc`: deletes blobs and layer drives no catalog name or group needs.
- `update <name> [<ref>]`: re-resolve (ref defaults to the one used at
  `add`), move the catalog name to the new digest, print `old -> new` and
  the groups still on the old digest. Groups are NOT moved.
- `apply <name> <group..>` or `apply <name> --all`: move groups to the
  name's current digest. Running groups restart; stopped ones apply at next
  start.
- `rollback <group>`: back to the previous digest and its archived
  `sys.img` (or back to `koto-default` if that was the previous image).
- `known`: the well-known base images, then every other catalog name, one
  TSV row each: `name label source digest created` (`-` = empty; source is
  `builtin`, the ref recorded at add/update, `-` for a catalog entry with none, else the well-known ref). The list is
  defined once in `daemon/ociimage/known.go`:
  - `fedora` -> the image of the koto release (source `koto-release`), the default. In a
    development build `docker.io/library/fedora@sha256:...`, pinned by digest
  - `debian` -> `docker.io/library/debian:latest`
  - `ubuntu` -> `docker.io/library/ubuntu:latest`
  - `kali` -> `docker.io/kalilinux/kali-rolling:latest`

  `add <name>` without a ref works for these names: the daemon fills in the
  ref from that list. For the others "latest" is resolved to a
  digest at add time and pinned like any other entry.

Image age is logged, never enforced: koto has no age gate (`ociimage.Pull`).

## TUI: picking the image for a new group

The new-group dialog (`ctrl+n`) has an **image** field right after the
name. Its choices come from the daemon (`Image` op `known`): `default`,
`debian`, `ubuntu`, `kali`, then every other catalog name. `default` is
preselected and spawns exactly as before (no `image=` key).

- `←` / `→` cycle the choices. Each one shows a hint: `built-in rootfs`,
  `pinned sha256:<12> · <age>` when already in the catalog, or
  `will pull latest (<ref>)` when not.
- Not yet in the catalog: Create runs `image add <name>` first (progress
  under the Create button), then spawns with `image=<name>`. If the pull
  fails, the error is shown inline with `(group X not created)`: no group
  is spawned, and the catalog is re-read so a retry shows the real state.
- Pull progress: a daemon newer than 1.9.0 sends structured `progress`
  events on the `Image` stream (`ImageProgress`: phase, layer i/n, bytes
  done/total; byte updates throttled to about 4 per second per blob) next
  to the unchanged text lines, and the dialog draws a bar:
  `pulling fedora  layer 1/1  [#######-----] 42.1/66.2 MB  12 MB/s`,
  then the conversion the same way (`converting fedora  layer 1/1
  [###---] 20.0/66.2 MB`: compressed blob bytes the tar walk has
  consumed, throttled the same way, ending at done == total before the
  mke2fs/debugfs pass), a layer whose ext4 is already on disk as one short
  `cached fedora  layer 1/1  ext4 ready` line, `verifying` a cached blob,
  and `pulled`. Against an older daemon, which sends text only,
  the dialog shows the last text line as before; an older TUI or CLI
  ignores the new event and reads the same lines as before.
- Setting up the default image at the first boot of a group (`ensureDefaultImage`: from
  the file of the release, or a pull in a development build) has no bar. From the TUI it is
  only reachable when `known` failed (older daemon, or a client without
  admin rights): the picker's own default row is `fedora`, which goes
  through the streamed `image add fedora` above. In the fallback case the
  work runs inside the unary `Spawn` rpc's boot, which has no stream back
  to the dialog, and the client may not call `Image` at all. Its progress
  lines go to the daemon log. The per-group `sys.img` is made at boot the
  same way, so it is not an `image add` phase either.
- Boot preparation: the boot itself (inside `Spawn`) converts any layer
  whose ext4 is missing and builds the group's `sys.img`. Both are
  reported as the group's activity (`convert` with `layer i/n  a/b MB`,
  throttled to one frame a second; `sysimg`), which the TUI renders in the
  status bar and, while the dialog's spawn runs, under Create as
  `building sys.img  <group>` / `converting image  <group>  layer 1/2 ...`.
  The daemon log gets `[<group>] image: progress phase=convert`,
  `layer_cached` and `sysimg` lines at each step's start and end.
- `Esc` while the add/update runs cancels it: the `Image` rpc is cancelled,
  the daemon writes no catalog entry (a blob's `.part` file is removed;
  layers already converted for this add are removed, and the build stops
  before the next layer; blobs already fetched and verified stay as cache
  for `koto image gc`),
  no group is spawned and the log says `cancelled`. Once the spawn itself
  has started, `Esc` closes the dialog but the spawn finishes (the daemon
  may already have created the group); its result is logged.
- Already in the catalog: the group boots the pinned digest. Press `r` on
  that entry to update it to the latest first (`image update <name>`);
  changing the selection turns that off. A failed update also means no
  group. Other groups on the old digest are not moved. An entry with no
  recorded source (`known` reports source `-`, e.g. added before sources
  were recorded) has nothing to re-resolve and is not offered `r`; use
  `koto image update <name> <ref>`.
- After a failed step, a retry does not repeat an add/update that already
  succeeded. If the catalog re-read fails, the choices shown stay as they
  were; if it no longer lists the chosen image, Create asks for a new pick
  instead of falling back to `default`.
- If the daemon cannot answer `known` (older daemon), the hint reads
  `image list unavailable: default only` and only `default` is
  offered.

The edit dialog (`ctrl+e`) shows the group's image read-only. Changing the
image of an existing group is `koto image apply <name> <group>` (see
above).

## Group config

Per-group key `image=<catalog name>` (`daemon/config_image.go`):

- accepted: a catalog name or `koto-default` (empty clears it). Raw
  references (anything with `/`, `:` or `@`) are rejected with a readable
  error; only operator-curated catalog names are accepted, also via
  in-guest `config_set` from main. On gRPC, setting or clearing `image` is the
  admin-only `config_posture` verb (`daemon/auth.go` `postureVerb`).
- at set time the group config records `image_digest` (the pin),
  `image_prev` (for rollback) and whether `sys.img` must be fresh or
  restored.
- takes effect on the group's next (re)start.

## VM layout in image mode

Drives (`daemon/fcimage.go`, `ociimage.FixedDevices`):

- `vda` `guest.img` read-only: koto guest agent (`fc-agent`), node, npm, claude,
  codex, pi, tmux and the sidecar scripts, mounted at `/opt/koto`.
- `vdb` `workspace.img` read-write: the existing `/workspace` disk. Image
  operations never touch it.
- `vdc` `sys.img` read-write, per group: the overlay upper layer (your
  `apt install`s, `/etc` edits and the [package updates](#package-updates) live
  here). 4 GB.
- `vdd..` one read-only ext4 drive per OCI layer, bottom to top.

Every drive carries the group's disk rate limiter, as the default boot's
rootfs and workspace drives do: Firecracker buckets are per drive (there is
no shared bucket), so the aggregate bound is the per-drive limit times the
number of drives (3 + layers, at most the layer-slot cap).

The guest init (`fcguest/image.go`) stacks
`overlay lowerdir=Ln:..:L1,upperdir=sys`, verifies every layer drive's
ext4 label and UUID against the `koto.layers=` kernel command line (boot
fails on mismatch, never relies on `/dev` order), binds the tools at
`/opt/koto`, injects the worker user (uid 1000), `HOME=/workspace`,
`resolv.conf`, hostname and a CA bundle if the image has none, and writes
`/etc/koto/image` (`name=`, `digest=`, `created=`).

### Layer limit

Firecracker attaches at most 17 virtio-mmio devices on x86
(`ociimage.FCMaxMMIODevices`, measured). koto uses 5 of them (tools,
workspace, sys, vsock, one reserve), so an image may have at most
**12 layers** (`ociimage.LayerSlots`). Larger images are refused at
`add` / `update` with an error naming the limit; rebuild them with fewer
layers. koto does not squash.

## Host cache

Under the daemon state dir (`images/`, `fcImagesDir`):

- `blobs/sha256/<hex>`: compressed blobs, digest-verified, mode 0444.
- `layers/<diff_id>.ext4`: one ext4 image per layer, mode 0444, shared by
  every image and group that uses that layer. Only missing layers are
  fetched and converted.
- `catalog.json`: name to digest, plus kept manifests and configs so a
  rollback works offline.
- `tools/<key>.img`: `tools.img`, see below.

Layer conversion (`ociimage.BuildLayer`) runs `mke2fs` plus a generated
`debugfs` script: no root, no podman, and tar paths are never materialized
on the host. OCI whiteouts (`.wh.<name>`) become overlayfs whiteouts (char
device 0/0) and opaque markers (`.wh..wh..opq`) become
`trusted.overlay.opaque=y`. Bounds: 200 000 entries, 1024-byte paths,
4 GiB decompressed per layer, 2 GiB per compressed blob, 64 manifest layers,
64 KiB per xattr value, 16 MiB of xattr values (actual value bytes) and
200 000 xattrs per layer. A diff_id
repeated in the layer list is converted and attached once.

A layer that writes `a/b` without a header for `a` gets `a` as a
root:root 0755 directory (what moby's overlay2 unpack does too). Layers are
converted once per diff_id and shared, so the lower stack is not known at
that point. `image add` therefore refuses an image where such an implied
parent sits on a lower-layer symlink or file (e.g. `bin/tool` over
`/bin -> usr/bin`), because it would hide the lower entry. Rebuild the image
so the layer writes through the real path.

### Registry outbound policy

The registry picks the next places the daemon connects to: the token realm
in `Www-Authenticate` and 30x redirects to blob CDNs. Every connection the
daemon makes during a pull goes through the same policy
(`daemon/ociimage/netpolicy.go`):

- https only, for the registry, the token realm and every redirect hop.
  A realm that carries userinfo is refused.
- Addresses are checked after DNS resolution, on the address actually
  dialled. The policy refuses loopback, RFC 1918 / ULA private,
  link-local (this covers the 169.254.169.254 metadata service), CGNAT,
  multicast, unspecified, reserved and documentation ranges, and NAT64
  addresses that embed any of them. So **registries on localhost or a
  private LAN are not supported**. Mirror the image to a public registry,
  or pin it by digest from one.
- Environment proxies (`HTTPS_PROXY`) are ignored, because a proxy would
  move the dial away from the address that was checked.
- At most 5 redirects. The registry's bearer token is dropped on any hop
  that leaves the registry's host:port.
- There is no whole-request deadline, so a large layer on a slow link
  finishes. Dial and TLS handshakes are bounded at 30 s and response
  headers at 60 s. A body that sends no byte for 2 minutes is aborted and
  retried, up to 3 attempts. Cancelling the `koto image` call (Ctrl-C, or
  the client disconnecting) cancels the requests in flight.

## guest.img

`guest.img` is a signed release asset (`fcguest/build-guest.sh`), attached as it is.
Its version changes with a koto update, never inside the guest. A state directory that
has only the old `rootfs.img` gets the same tools derived from that on the host
(`ociimage.RootfsTools`, `tools/<key>.img`).

## Package updates

A base image has the packages of the day it was made, the one of a koto release those of
the release day. So on Fedora the guest agent
updates them inside the VM (`fcguest/pkgupdate.go`):

```sh
dnf upgrade -y --refresh --setopt=install_weak_deps=False
dnf clean all
```

- **When:** at the first start with a network on a fresh `sys.img` (new group, `image
  apply`, a change from `root=yes` to `root=no`), and then
  at a start when the last good run is older than 24 hours. A group that runs for weeks
  is updated at its next start, not in between.
- **Where:** only if `/etc/os-release` says `ID=fedora` and `/usr/bin/dnf` exists. Other
  images, also those derived from Fedora with another `ID`, are left alone: use
  `provision.sh` there.
- **How:** in the background, with the lowest priority for CPU and disk. The start of the
  VM does not wait and turns run meanwhile. `provision.sh` does wait, because both need
  the rpm lock; `/run/koto-provisioning` exists during that time too.
- **As root, also with `root=no`.** It is koto's own fixed command. Environment, working
  directory and arguments are fixed, and nothing in `/workspace` is read. `provision.sh`
  is different, see below.
- **Limits:** at least 1 GB free on `/` and 20 minutes. A group with `network=none`, the
  default of a new group, is skipped. After a skipped or failed run the group works as
  before and the next start tries again.
- **Never a new Fedora release.** Fedora 45 stays 45; that is `image apply`. Signatures
  are checked as Fedora's own configuration says.
- **Log:** `/var/log/koto-update.log`, the last run only. The time of the last good run is
  in `/var/lib/koto/updated`, which is in `sys.img`, so a rollback brings back the one of
  that disk.
- **Off:** `sudo touch /etc/koto/no-update` in a group with `root=yes`. The file is in
  `sys.img`, so a fresh one does not have it. With `root=no` nobody in the guest can write
  there: put the file into an image of your own.

## Updating an image, provisioning, rollback

```sh
koto image update debian docker.io/library/debian@sha256:<new>
koto image apply debian mygroup
koto image rollback mygroup
```

`apply` archives the group's `sys.img` as `sys-<olddigest12>.img` and boots
the new base with a fresh `sys.img`, so system changes made on the old base
are gone while `/workspace` is untouched. If `/workspace/.koto/provision.sh`
exists it runs on the first boot of each new base, after the network is up and
the [package update](#package-updates) is over
(marker `/var/lib/koto/provisioned` inside `sys.img`, log
`/var/log/koto-provision.log`); put your `apt install` lines there.

The script lives in the worker-writable workspace, so it runs with the
group's root posture: as root only when the group has `root=yes`, otherwise
as the worker (uid/gid 1000, `HOME=/workspace`). The log's first line and the
agent console say which. With `root=no` a script cannot install system
packages; set `root=yes` for that. Only a run that exits 0 writes the
marker; a failing or killed run (30 min cap) runs again on the next boot.
It runs in the background: the agent is reachable while it runs, and
`/run/koto-provisioning` exists until it finishes
(`while [ -e /run/koto-provisioning ]; do sleep 2; done`). Switching a group
from `root=yes` to `root=no` discards, on the next image boot, every system
disk written while it had root: `sys.img` and all archived `sys-*.img`. The
group gets a fresh `sys.img` (provision.sh runs again, as uid 1000), and
`rollback` then has no archived disk to restore. Whatever a root worker
changed under `/` (sudoers, setuid files, units) does not carry over.

`rollback` restores the previous digest together with its archived
`sys.img`.

## Limitations in image mode

- musl images (Alpine): `add` warns; claude (glibc) will not run.
- `root=yes` needs `sudo` in the image (the root filesystem is writable via
  the sys overlay anyway).
- the image config's `Env` (e.g. `LD_LIBRARY_PATH`, a custom `PATH`) is not
  applied: workers get koto's own environment. Make the image work without
  it (library paths via `/etc/ld.so.conf.d` + `ldconfig` in `provision.sh`)
  until an image ENV policy lands.
- `/workspace` must be a directory (or absent) in the image; an image that
  ships it as a symlink or file refuses to boot.
