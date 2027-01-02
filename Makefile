# Every build target is keyed on the REAL FILE it produces — the koto and
# koto-tui binaries, fcassets/{firecracker,vmlinux,guest.img} — compared
# against its actual source inputs, so a target is a no-op once its output is
# current and rebuilds the moment the output is deleted or its inputs change.
# (The .build/ marker files this used to use are gone; `clean` still removes
# the directory so an upgraded checkout does not keep stale ones around.)
#
# Podman is a BUILD-time dependency only: it compiles the Go binaries (so the
# host needs no Go toolchain) and builds the guest kernel and rootfs. Nothing
# koto runs at runtime is a container — the daemon is a systemd service on the
# host and the TUI is a plain binary.

.PHONY: hooks secrets-scan build fetch wizard release-draft release-publish require-artifacts setup install uninstall dev dev-tui dev-env dev-env-off dev-shell tui-build login host-run tui stop run proxy ctl-build metrics clean clean-groups clean-creds proto-gen proto-verify pki-init pki-client firecracker kernel rootfs guest assets dist release sbom

# Pinned codegen toolchain (exact versions; release dates recorded
# 2026-10-09 via proxy.golang.org):
#   protobuf            v1.36.12 — 2026-08-10
#   protoc-gen-go-grpc  v1.6.2   — 2026-05-07
# (the grpc and protobuf runtimes are pinned in the go.mod files.)
PROTOC_GEN_GO_VER      := v1.36.12
PROTOC_GEN_GO_GRPC_VER := v1.6.2
# protoc itself comes from the alpine apk repo of GO_IMAGE (alpine 3.25):
# pin the exact apk release so proto-gen reproduces "protoc v6.31.1" headers.
# 31.1-r4 (apk build 2026-09-09): the repo no longer carries 31.1-r1, which
# broke proto-gen after the golang image bump. protoc stays libprotoc 31.1.
PROTOBUF_APK_VER       := 31.1-r4

# --- first run ---------------------------------------------------------------
# GETTING koto RUNNING IS THREE STAGES, and each one owns exactly its own job:
#
#   1. ACQUIRE     the five artifacts, by one of two routes
#   2. INTEGRATE   them into the system            (make install)
#   3. CONFIGURE   the installed system            (make wizard)
#
#   make fetch && make install && make wizard      download — minutes
#   make build && make install && make wizard      build it yourself — ~40 min
#
# The two acquire routes produce the SAME five files: ./koto, ./koto-tui, and
# fcassets/{firecracker,vmlinux,guest.img}. Nothing downstream can tell which
# route produced them.
#
# WHY BOTH ROUTES. `make fetch` is for people who want to run koto. `make
# build` is the don't-trust-verify path for people who cloned the repo: it
# builds the daemon, the TUI, the Firecracker VMM, the guest kernel and the
# guest rootfs from source, sequentially, each inside a digest-pinned
# container, so the host needs no toolchain of its own — only git, make and
# podman/docker. The builds are not reproducible, so a from-source build is
# trusted because you built it, not because it matches the release.
#
# WHY THE WIZARD IS LAST. It configures an INSTALLED system — it mints the PKI
# and connects credentials straight into the state dir, so there is one place
# credentials live and no copy from the clone to get wrong. It follows that a
# fresh `make install` enables the unit but does NOT start it: the daemon
# cannot come up before the wizard has minted its server certificate.
#
# Each stage refuses to do the previous one's work, and says which command
# does. Safe to re-run: make skips what is up to date and every wizard step
# detects whether it is already done, so an interrupted run resumes here.
# --- container runtime (BUILD-time only) ------------------------------------
# The binaries are built in a container so THE HOST NEVER NEEDS GO. That is a
# hard requirement, not a convenience: `make build`, `make install` and
# `make setup` all compile inside the image below. The only targets that touch
# a host Go toolchain are `run`/`proxy`, which exist purely for fast iteration
# by people who already have one.
#
# Either docker or podman works, docker preferred when both are present.
#
# One build covers every target distribution. The binaries are CGO_ENABLED=0
# pure Go, so a single static executable runs on Fedora, Ubuntu, Debian,
# Alpine — anything linux/amd64. There is nothing per-distro to produce; what
# would need a separate build is a different ARCHITECTURE, and koto is x86_64
# only (Firecracker assets and the guest kernel are built for it, and
# checkPlatform enforces it).
#
# Every build step honours this, including `make rootfs` — it used to be
# podman-only (it needed `podman unshare` to preserve in-image ownership), and
# now does that stage inside a container instead, which both engines can do.
# $(CURDIR), never $(PWD), throughout this file. $(PWD) is the CALLER'S shell
# variable, inherited from the environment — under `make -C /path/to/koto` from
# somewhere else it still holds the caller's directory, so every path built
# from it points outside the checkout. Measured: `cd /tmp && make -C ~/koto`
# gave PWD=/tmp and CURDIR=~/koto, which would have bind-mounted
# /tmp as the build source and put the dev state dir in /tmp/.dev. $(CURDIR) is
# make's own working directory and is always this file's.
CONTAINER ?= $(shell command -v docker 2>/dev/null || command -v podman 2>/dev/null)
CONTAINER_NAME := $(notdir $(CONTAINER))
# Rootless podman maps your uid to root inside, so build outputs come back
# owned by you. Rootful docker would write them as root, so ask it for our id
# explicitly — and then point Go's caches somewhere that id can write, since
# /root is not it.
ifeq ($(CONTAINER_NAME),docker)
  CONTAINER_USER := --user $(shell id -u):$(shell id -g)
else
  CONTAINER_USER :=
endif
# Pinned by DIGEST, not tag. This is what actually makes the build
# reproducible — the engine does not: docker and podman run the same OCI
# image and produce the same bytes. `golang:1.27-alpine` is a moving tag that
# silently changes toolchain patch versions under you; the digest does not.
# Combined with -trimpath and CGO_ENABLED=0, two builds of the same commit
# give identical binaries, except for the version string stamped below.
# Update deliberately: podman/docker pull golang:1.27-alpine, then
#   podman inspect --format '{{index .RepoDigests 0}}' golang:1.27-alpine
# golang:1.27.5-alpine (index digest 8a75a689, re-pushed upstream again after
# 2026-12-16, linux/amd64 child bb0124fd…; re-pinned 2026-12-19 in
# chore/deps-latest, operator override of the 6-week lag). Before that
# index digest 116c17d8, re-pushed upstream 2026-12-11,
# linux/amd64 child 8880bf9b…; re-pinned 2026-12-13 in chore/bump-1172; first bumped
# 2026-12-10 in chore/bump-latest, operator override: go1.27.5, released
# 2026-12-08, newest stable). Previously
# golang:1.27.4-alpine (index digest, linux/amd64 child ea30e256…; bumped
# 2026-11-26 in chore/bump-all, operator waived the 6-week lag: go1.27.4,
# released 2026-11-10, newest stable, security fixes to cgo, the go
# command, the compiler, the linker and net/http). Previously
# golang:1.26.11-alpine (index digest, linux/amd64 child f496f8c5…; bumped
# 2026-11-20 from the go1.26.10 image, operator-approved security exception:
# go1.26.11 — released 2026-11-10 — fixes GO-2026-6859 (net/http
# MaxBytesReader header race; daemon/proxy.go and otlprecv use
# MaxBytesReader), which govulncheck reported reachable in all four modules.
# The 1.26.10 pin, 2026-10-24, fixed GO-2026-6809 (crypto/x509); the earlier
# 1.26.9 pin,
# 2026-10-08, was the stdlib fix for the HTTP/2 advisories
# GO-2026-6603/6611/6612/6617, whose x/net half is pinned in the go.mod files).
# Go 1.24 fell out of support when 1.26 shipped, so its stdlib no longer
# receives security fixes: govulncheck on the then-shipped toolchain
# (2026-09-05) reported 13 reachable stdlib vulnerabilities. 1.26 rather than 1.25 because x/crypto v0.56.0 — the fix for
# two reachable ssh DoS findings — requires go >= 1.26. Per the security-fix
# exception to the 6-week lag (CLAUDE.md, Conventions): a pin that closes a
# reachable govulncheck finding is taken at once, soak or no soak. Keep in
# step with the `toolchain` lines in every go.mod / go.work and the
# go-version in .github/workflows/supplychain.yml.
GO_IMAGE ?= docker.io/library/golang@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa
# Cache paths are passed as env rather than mounted over /root, so the same
# invocation works whether we are root in the container (podman) or not.
GO_BUILD_RUN = $(CONTAINER) run --rm --security-opt label=disable \
	  $(CONTAINER_USER) \
	  -v $(CURDIR):/src -w /src \
	  -v $(CURDIR)/.gocache:/gocache -v $(CURDIR)/.gomodcache:/gomodcache \
	  -e GOCACHE=/gocache -e GOMODCACHE=/gomodcache -e HOME=/tmp \
	  -e CGO_ENABLED=0 -e GOFLAGS= -e GOTELEMETRY=off \
	  $(GO_IMAGE)

define need-container
@test -n "$(CONTAINER)" || { echo "podman or docker is required to build koto (sudo dnf install podman / sudo apt install podman)"; exit 1; }
@mkdir -p .gocache .gomodcache
endef

KOTO_VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || date +%Y%m%d)

# The five files that ARE koto at runtime. Both acquisition routes produce
# exactly these, and nothing downstream can tell which route did it.
FCASSETS  := fcassets
ARTIFACTS := koto koto-tui $(FCASSETS)/firecracker $(FCASSETS)/vmlinux $(FCASSETS)/guest.img
# go.mod/go.sum, go.work and this Makefile are prerequisites too: a dependency
# bump or a GO_IMAGE change produces different bytes with not one *.go touched,
# and until 2026-09-05 `make koto` silently kept the stale binary after exactly
# that (a Go 1.25 → 1.26 move; caught by `go version -m koto`).
# install.sh and prompts/ are EMBEDDED in koto (daemon/update.go, prompts_install.go),
# so the copies under daemon/installer/ are refreshed before every build:
# TestEmbeddedInstallerMatchesTheRepoCopy and TestEmbeddedPromptsMatchTheRepoCopy
# fail if they ever drift.
koto: $(wildcard daemon/*.go daemon/ociimage/*.go) daemon/ociimage/fedora.sha256 daemon/voice.sha256 daemon/voice-licenses.txt $(wildcard protocol/pb/*.go protocol/clientcheck/*.go) daemon/go.mod daemon/go.sum protocol/go.mod protocol/go.sum go.work Makefile install.sh $(wildcard prompts/*.md)
	$(need-container)
	cp install.sh daemon/installer/install.sh
	rm -rf daemon/installer/prompts && mkdir -p daemon/installer/prompts
	cp prompts/*.md daemon/installer/prompts/
	$(GO_BUILD_RUN) \
	  go build -trimpath -ldflags "-s -w -X main.kotoVersion=$(KOTO_VERSION)" -o koto ./daemon

# --- stage 1, route 1: build every byte yourself ----------------------------
# Sub-makes rather than prerequisites, so the order holds under `make -j`:
# this is the route people run to watch it happen, and a kernel compile
# interleaved with a rootfs build reads as noise. Each step is a no-op once
# its artifact is current, so an interrupted run resumes here.
build:
	@echo "==> building all koto artifacts from source ($(KOTO_VERSION), via $(CONTAINER_NAME))"
	$(MAKE) koto
	$(MAKE) koto-tui
	$(MAKE) firecracker
	$(MAKE) kernel
	$(MAKE) guest
	@echo
	@echo "built: $(ARTIFACTS)"
	@echo "next:  make install"

# --- stage 3: configure the installed system --------------------------------
# No prerequisites on purpose: this stage does not acquire and does not
# install. If either earlier stage is incomplete, the wizard's own first step
# says so and names the command that fixes it.
wizard:
	@test -x ./koto || { \
	  echo "./koto is missing — acquire the artifacts first:"; \
	  echo "    make fetch     download them (minutes)"; \
	  echo "    make build     build them yourself (~40 min cold)"; \
	  exit 1; }
	@./koto setup

# Shorthand for the source route end to end. Kept because it is the command
# every doc has pointed at for a year; it is exactly the three stages in order.
setup:
	$(MAKE) build
	$(MAKE) install
	$(MAKE) wizard

# --- stage 1, route 2: download what was published --------------------------
# THE MANIFEST IS THE TRUST ANCHOR, NOT THE HOST. dist/artifacts.sha256 is
# committed to this repo, so the checksums reach you over git — with whatever
# review and signing the repo has — rather than over the same connection as
# the bytes they vouch for. KOTO_DIST_URL can point anywhere, a mirror or a
# file:// path included; the check does not change. The work itself is
# install.sh's — `make fetch` is that script run against the clone.
#
# The manifest lists the artifacts as INSTALLED, not as transferred: guest.img
# ships compressed and is checked after decompression. It vouches for the
# download route only — a local `make build` does not reproduce these bytes
# and is not held to them.
KOTO_DIST_URL ?= https://github.com/jpzk/koto/releases/download
MANIFEST      := artifacts.sha256

# Release assets are named <basename>_<version>_<arch>.zst, and the VERSION is
# the one that belongs to the thing inside, not koto's:
#
#   koto_1.0.0_x86_64.zst            koto's own release version
#   koto-tui_1.0.0_x86_64.zst        ditto
#   firecracker_1.17.0_x86_64.zst    from `firecracker --version`
#   vmlinux_7.3.11_x86_64.zst        from the "Linux version" string in the image
#   guest.img_1.9.0_x86_64.zst       koto's version, from share/koto/MANIFEST
#                                    inside the image (stamped by build-guest.sh)
#
# Underscores separate the fields because names (koto-tui) and versions never
# contain one, so install.sh can split a name without knowing the version.
#
# Each is READ BACK OUT of the built artifact rather than copied from the build
# script's pin, so a name can never claim a version the bytes do not have —
# which is the only failure mode that matters for a file people download and
# trust. (/etc/os-release is a symlink on Fedora and debugfs does not follow
# links, hence /usr/lib/os-release.)
#
# The arch is in the name so an arm64 build can sit in the same release later;
# koto is x86_64-only today and checkPlatform enforces that, so it is
# forward-looking rather than currently variable. Everything is zstd-compressed,
# including the binaries: the rootfs goes 2.0G -> 216M, and doing the same to
# the rest costs seconds and keeps one code path instead of two.
DIST_ARCH     ?= x86_64

# assetver <path> — the version that belongs in that artifact's asset name.
define assetver
$$(case "$(1)" in \
  koto)          ./koto version 2>/dev/null ;; \
  */firecracker) ./$(1) --version 2>/dev/null | head -1 | sed 's/^Firecracker v//' ;; \
  */vmlinux)     grep -a -m1 -oE 'Linux version [0-9][^ ]*' $(1) | cut -d' ' -f3 ;; \
  */guest.img)   debugfs -R "cat /share/koto/MANIFEST" $(1) 2>/dev/null | \
                   sed -n 's/^version=//p' | head -1 ;; \
  */rootfs.img)  debugfs -R "cat /usr/lib/os-release" $(1) 2>/dev/null | \
                   awk -F= '/^ID=/{gsub(/"/,"",$$2);i=$$2} /^VERSION_ID=/{gsub(/"/,"",$$2);v=$$2} END{print i v}' ;; \
  *)             echo "$(DIST_VERSION)" | sed 's/^v//' ;; \
esac)
endef

# Release signing. SHA256SUMS travels with the assets, so on its own it catches
# corruption and nothing else: whoever can replace an asset can replace it too.
# What makes it mean something is a detached signature from a known key.
#
# The KEY is fetched from the keyserver; the FINGERPRINT is pinned here, and that
# split is the whole point. Fetching a key by email and trusting whatever comes
# back makes the keyserver the trust anchor. Fetching by fingerprint makes it a
# delivery mechanism: the anchor is this line, which arrives over git, and a
# substituted key fails the comparison. `gpg --verify` also succeeds for a good
# signature from ANY key in the keyring, so fetch additionally requires the
# VALIDSIG line to name this fingerprint.
#
# KOTO_RELEASE_PUBKEY=<file> skips the keyserver for an air-gapped host; the
# fingerprint check still applies, so it is a delivery choice, not a bypass.
RELEASE_KEY_FPR   ?= A6E69ED6BC4779F3281721484CC1AFDE15B64EA3
RELEASE_KEYSERVER ?= https://keys.openpgp.org/vks/v1/by-fingerprint
KOTO_SIGN_KEY     ?= $(RELEASE_KEY_FPR)
# Compression level for release assets. Measured on the 2 GiB rootfs, which
# dominates a release: -3 gives 242 MiB in 3s, -12 gives 216 MiB in 16s. The
# 11% is worth 13 seconds once per release; the levels above that trade a lot
# more time for very little, on an image that is mostly zeroes either way.
# Override for a size-critical release.
DIST_ZSTD_LVL ?= 12
DIST_DIR       = dist/$(DIST_VERSION)
# The release this checkout points at. Was dist/VERSION; it lives here now
# because nothing under dist/ is checked in — dist/ is build output.
# "unreleased" makes `make fetch` say so plainly instead of 404ing.
DIST_VERSION  ?= 1.19.2

# Published name -> local path. rootfs is the only one transferred compressed;
# at ~2G apparent (mostly holes) it is the one where it matters.
fetch:
	@if [ "$(DIST_VERSION)" = "unreleased" ]; then \
	  echo "no koto release has been published yet, so there is nothing to fetch."; \
	  echo "build the artifacts from source instead:"; \
	  echo "    make build && make install && make wizard"; \
	  exit 1; \
	fi
	@# install.sh is the one implementation of fetch-and-verify (key by
	@# fingerprint, signed SHA256SUMS, staged download, fail-closed move). This
	@# only points it at the clone and adds the committed manifest, the check
	@# whose checksums arrive over git rather than with the assets.
	@KOTO_BASE_URL="$(KOTO_DIST_URL)/$(DIST_VERSION)" \
	  KOTO_KEY_FPR="$(RELEASE_KEY_FPR)" KOTO_KEYSERVER="$(RELEASE_KEYSERVER)" \
	  KOTO_ARCH="$(DIST_ARCH)" KOTO_RELEASE_PUBKEY="$(KOTO_RELEASE_PUBKEY)" \
	  sh ./install.sh --version "$(DIST_VERSION)" --dest . --manifest $(MANIFEST) \
	    --download-only --next "make install"

# --- dist ------------------------------------------------------------------
# Package the artifacts in the tree as release assets, and regenerate the
# manifest from them.
#
# The manifest checksums the artifacts AS INSTALLED, not the compressed assets:
# `make fetch` verifies what it decompressed, i.e. the exact bytes it is about
# to move into the tree.
#
# Run this on the machine whose build you are publishing. The builds do not
# reproduce bit-for-bit (koto stamps `git describe`, vmlinux
# embeds a build timestamp; guest.img alone is reproducible, see build-repro), so the published
# checksums have to come from THIS build, not from a later rebuild of the same
# commit — and a from-source build is never held to them.
dist: $(ARTIFACTS)
	@command -v zstd >/dev/null || { echo "zstd is required to package a release"; exit 1; }
	@test -n "$(DIST_VERSION)" || { echo "dist/VERSION is missing or empty"; exit 1; }
	@if [ "$(DIST_VERSION)" = "unreleased" ]; then \
	  echo "dist/VERSION still reads 'unreleased'."; \
	  echo "set it to the tag you are publishing, then re-run: echo v0.1.0 > dist/VERSION"; \
	  exit 1; \
	fi
	@mkdir -p $(DIST_DIR)
	@# Clear THIS arch's assets from earlier runs first: SHA256SUMS hashes every
	@# *_<arch>.zst in the directory, so a leftover would be listed and signed.
	@# Assets are <name>_<version>_<arch>.zst — the separator is '_', not '-'.
	@rm -f $(DIST_DIR)/*_$(DIST_ARCH).zst $(DIST_DIR)/*_$(DIST_ARCH).cdx.json $(DIST_DIR)/koto-web-static_*.tar $(DIST_DIR)/koto-web-static_*.tar.zst $(DIST_DIR)/koto-voice* $(DIST_DIR)/SHA256SUMS $(DIST_DIR)/SHA256SUMS.asc
	@echo "==> packaging koto $(DIST_VERSION) for $(DIST_ARCH)"
	@for a in $(ARTIFACTS); do \
	  v=$(call assetver,$$a); \
	  test -n "$$v" || { echo "could not read a version out of $$a"; exit 1; }; \
	  case "$$v" in *_*) echo "version '$$v' of $$a contains '_', which separates asset-name fields"; exit 1 ;; esac; \
	  if [ "$$a" = koto ] && [ "$$v" != "$(DIST_VERSION)" ]; then \
	    echo "koto reports version '$$v', but this is release $(DIST_VERSION)."; \
	    echo "build it from a clean checkout of tag $(DIST_VERSION), so git describe stamps exactly that."; \
	    exit 1; \
	  fi; \
	  if [ "$$a" = $(FCASSETS)/guest.img ] && [ "$$v" != "$(DIST_VERSION)" ]; then \
	    echo "guest.img is stamped '$$v', but this is release $(DIST_VERSION)."; \
	    echo "rebuild it from the tag (make guest), so build-guest.sh stamps exactly that."; \
	    exit 1; \
	  fi; \
	  out="$(DIST_DIR)/$$(basename $$a)_$${v}_$(DIST_ARCH).zst"; \
	  zstd -$(DIST_ZSTD_LVL) -T0 -q -f -o "$$out" "$$a" || exit 1; \
	  printf '    %-26s %6s MiB -> %s\n' "$$a" \
	    "$$(( $$(stat -c %s "$$out") / 1048576 ))" "$$out"; \
	done
	@# The two optional web assets (koto-web below), built fresh from this
	@# tree: koto-web_<ver>_<arch>.zst, the bridge binary, and the static
	@# bundle as a REPRODUCIBLE tar (name-sorted, gnu format, mtime = the
	@# commit time, owner 0:0, fixed modes), so one commit gives one tarball.
	@$(MAKE) --no-print-directory koto-web web-static
	@out="$(DIST_DIR)/$(DIST_WEB_BIN)"; \
	  zstd -$(DIST_ZSTD_LVL) -T0 -q -f -o "$$out" koto-web || exit 1; \
	  printf '    %-26s %6s MiB -> %s\n' koto-web \
	    "$$(( $$(stat -c %s "$$out") / 1048576 ))" "$$out"; \
	  t="$(DIST_DIR)/$(DIST_WEB_TAR)"; \
	  LC_ALL=C tar --sort=name --format=gnu --mtime=@$$(git log -1 --format=%ct HEAD) \
	    --owner=0 --group=0 --numeric-owner --mode=u=rwX,go=rX \
	    -cf "$$t" -C $(dir $(WEB_DIR)) $(notdir $(WEB_DIR)) || exit 1; \
	  zstd -$(DIST_ZSTD_LVL) -T0 -q -f -o "$$t.zst" "$$t" || exit 1; \
	  printf '    %-26s %6s KiB -> %s\n' $(WEB_DIR) \
	    "$$(( $$(stat -c %s "$$t.zst") / 1024 ))" "$$t.zst"
	@# The two optional voice assets and their licence texts (docs/voice.md).
	@# A helper or model that is not in daemon/voice.sha256 stops the release.
	@$(MAKE) --no-print-directory voice
	@sh voice/release.sh pack $(VOICE_DIR) $(DIST_DIR) $(DIST_VERSION) $(DIST_ARCH)
	@for f in $(VOICE_ASSETS); do \
	  printf '    %-26s %6s KiB -> %s\n' $(VOICE_DIR) "$$(( $$(stat -c %s "$$f") / 1024 ))" "$$f"; done
	@# The Fedora image for new groups and its package list (docs/images.md). It
	@# has to be the one in daemon/ociimage/fedora.sha256, which this koto has
	@# compiled in, and not older than two days: see the fedora target.
	@sh fcguest/fedora-release.sh pack $(FEDORA_DIR) $(DIST_DIR) $(DIST_VERSION) $(DIST_ARCH)
	@for f in $(FEDORA_ASSETS); do \
	  printf '    %-26s %6s KiB -> %s\n' $(FEDORA_DIR) "$$(( $$(stat -c %s "$$f") / 1024 ))" "$$f"; done
	@# SHA256SUMS over the ASSETS AS UPLOADED, so a download can be checked
	@# before it is decompressed: `sha256sum -c SHA256SUMS` in the download
	@# directory. Be clear about what this is and is not. It travels with the
	@# assets, so anyone who can replace an asset can replace this file too —
	@# it catches corruption and truncated downloads, not a compromised
	@# release. The security anchor is dist/artifacts.sha256, which is
	@# COMMITTED and therefore arrives over git rather than over the same
	@# connection as the bytes it vouches for.
	@# The first line binds the signature to THIS release: install.sh and
	@# koto update refuse a SHA256SUMS whose koto-version is not the version
	@# they were asked for, so an older signed set cannot be replayed under a
	@# newer tag (or by a mirror).
	@# ONE CycloneDX SBOM for the whole release (see the sbom target).
	@$(MAKE) --no-print-directory sbom
	@# The SBOM goes into the SIGNED SHA256SUMS as a "# sbom: <sha256>  <file>"
	@# line, not as a plain entry: the installer EMBEDDED in every koto already
	@# out there (koto update) takes asset names from the non-comment lines and
	@# refuses anything that is not *_<arch>.zst, so a plain entry would break
	@# updating from every existing release. Comment lines are skipped by that
	@# installer and by `sha256sum -c`, and are still covered by SHA256SUMS.asc.
	@# Check the SBOM:  sed -n 's/^# sbom: //p' SHA256SUMS | sha256sum -c -
	@# The two web assets are signed "# web: <sha256>  <file>" lines for the
	@# same reason: that installer would refuse koto-web_* as an unexpected
	@# asset. The current one fetches them when a web client is installed.
	@# Check them:  sed -n 's/^# web: //p' SHA256SUMS | sha256sum -c -
	@# The voice assets are "# voice:" and "# voice-licenses:" lines, again for
	@# the same reason. `koto voice install` fetches them, and `koto update`
	@# where they are installed. The Fedora image is a "# fedora:" line and its
	@# package list a "# fedora-packages:" line: an older installer skips them,
	@# and the `koto install` of this release then fetches the image itself.
	@( cd $(DIST_DIR) && { echo "# koto-version: $$(echo '$(DIST_VERSION)' | sed 's/^v//')"; \
	    for z in *_$(DIST_ARCH).zst; do case "$$z" in $(DIST_WEB_BIN)|koto-voice_*|koto-fedora_*) continue ;; esac; sha256sum "$$z" || exit 1; done; \
	    sha256sum *_$(DIST_ARCH).cdx.json | sed 's/^/# sbom: /'; \
	    sha256sum $(DIST_WEB_BIN) $(DIST_WEB_TAR).zst | sed 's/^/# web: /'; \
	    sh "$(CURDIR)/voice/release.sh" lines . $(DIST_VERSION) $(DIST_ARCH) || exit 1; \
	    sh "$(CURDIR)/fcguest/fedora-release.sh" lines . $(DIST_VERSION) $(DIST_ARCH) || exit 1; } > SHA256SUMS )
	@test "$$(sed -n 's/^# sbom: [0-9a-f]\{64\}  //p' $(DIST_DIR)/SHA256SUMS)" = "$(DIST_SBOM)" || { \
	  echo "SHA256SUMS should list exactly one SBOM, $(DIST_SBOM)"; exit 1; }
	@test "$$(sed -n 's/^# web: [0-9a-f]\{64\}  //p' $(DIST_DIR)/SHA256SUMS | tr '\n' ' ')" = "$(DIST_WEB_BIN) $(DIST_WEB_TAR).zst " || { \
	  echo "SHA256SUMS should list exactly the two web assets as '# web:' lines"; exit 1; }
	@! grep -v '^#' $(DIST_DIR)/SHA256SUMS | grep -q 'koto-web' || { \
	  echo "a koto-web asset is a plain SHA256SUMS entry: install.sh would refuse the release"; exit 1; }
	@sh voice/release.sh check $(DIST_DIR) $(DIST_VERSION) $(DIST_ARCH)
	@sh fcguest/fedora-release.sh check $(DIST_DIR) $(DIST_VERSION) $(DIST_ARCH)
	@echo "    SHA256SUMS over the uploaded assets (+ $(DIST_SBOM) as a signed '# sbom:' line,"
	@echo "    + $(DIST_WEB_BIN) and $(DIST_WEB_TAR).zst as signed '# web:' lines,"
	@echo "    + $(notdir $(VOICE_ASSETS)) as signed '# voice' lines,"
	@echo "    + $(notdir $(FEDORA_ASSETS)) as signed '# fedora' lines)"
	@# Signing is SEPARATE and may happen elsewhere. The release key should not
	@# have to live on a build host, so dist signs only if the secret key
	@# happens to be here and otherwise tells you what to sign and where to put
	@# the result. `make release` refuses to publish without the signature, so
	@# this cannot be forgotten — only deferred.
	@if gpg --list-secret-keys "$(KOTO_SIGN_KEY)" >/dev/null 2>&1; then \
	  rm -f $(DIST_DIR)/SHA256SUMS.asc; \
	  gpg --batch --yes --local-user "$(KOTO_SIGN_KEY)" --armor --detach-sign \
	    --output $(DIST_DIR)/SHA256SUMS.asc $(DIST_DIR)/SHA256SUMS \
	    && echo "    SHA256SUMS.asc signed by $(KOTO_SIGN_KEY)"; \
	else \
	  echo "    SHA256SUMS is NOT signed - the release key is not on this host."; \
	  echo "      sign it wherever the key lives:"; \
	  echo "        gpg --armor --detach-sign -o SHA256SUMS.asc SHA256SUMS"; \
	  echo "      then save the signature as $(DIST_DIR)/SHA256SUMS.asc"; \
	  echo "      'make release' verifies it against $(RELEASE_KEY_FPR) before publishing."; \
	fi
	@# Preserve the manifest's comment header — it is the documentation for
	@# what this file is and why it is committed — and replace only the entries.
	@# The web assets go in as "# web:" comment lines (koto-web as built, the
	@# static bundle as its uncompressed tar): install.sh runs `sha256sum -c`
	@# on this file after unpacking ONLY the five artifacts, and a plain entry
	@# for a file it does not always unpack would fail installs. Earlier "# web:"
	@# lines are dropped with the old entries; the rest of the header stays.
	@{ grep '^#' $(MANIFEST) 2>/dev/null | grep -v '^# web: ' || true; sha256sum $(ARTIFACTS) || exit 1; \
	  sha256sum koto-web | sed 's/^/# web: /'; \
	  echo "# web: $$(sha256sum < $(DIST_DIR)/$(DIST_WEB_TAR) | cut -d' ' -f1)  $(DIST_WEB_TAR)"; } > $(MANIFEST).new \
	  && mv $(MANIFEST).new $(MANIFEST)
	@rm -f $(DIST_DIR)/$(DIST_WEB_TAR)
	@echo "==> $(MANIFEST) regenerated from this build:"
	@grep -v '^#' $(MANIFEST) | sed 's/^/    /'
	@grep '^# web: ' $(MANIFEST) | sed 's/^/    /'
	@{ printf '%s\n' "koto $(DIST_VERSION) for linux/$(DIST_ARCH)." "" "| component | version |" "|---|---|"; \
	  for a in $(ARTIFACTS); do printf '| %s | %s |\n' "$$(basename $$a)" "$(call assetver,$$a)"; done; \
	  printf '%s\n' "" \
	  "Install: \`curl -fsSL https://kotovm.com/install.sh | sh -s -- --version $(DIST_VERSION)\`," \
	  "or from a clone of this tag: \`make fetch && make install && make wizard\`." "" \
	  "SHA256SUMS is signed by $(RELEASE_KEY_FPR) (SHA256SUMS.asc); both routes" \
	  "verify that signature, and the unpacked bytes against the artifacts.sha256" \
	  "committed at this tag, before anything is installed." "" \
	  "Optional, installed only where a web client already is: $(DIST_WEB_BIN) (the koto-web" \
	  "bridge) and $(DIST_WEB_TAR).zst (the web client it serves), listed in the" \
	  "signed SHA256SUMS as '# web:' lines: \`sed -n 's/^# web: //p' SHA256SUMS | sha256sum -c -\`." "" \
	  "Optional too, voice messages in koto web: \`koto voice install\` fetches the speech helper" \
	  "(whisper.cpp) and its model (Whisper base.en), '# voice:' lines of the signed SHA256SUMS." \
	  "$(notdir $(word 3,$(VOICE_ASSETS))) has their licences and says where the sources are." "" \
	  "New groups start from $(notdir $(word 1,$(FEDORA_ASSETS))), the official Fedora with all updates" \
	  "of the build day, a '# fedora:' line of the signed SHA256SUMS. Groups that exist stay on their" \
	  "image until \`koto image apply fedora --all\`. $(notdir $(word 2,$(FEDORA_ASSETS))) lists the packages."; } > $(DIST_DIR)/NOTES.md
	@echo "next:  make release-draft   (uploads the assets + SHA256SUMS to a draft release)"

# ONE CycloneDX 1.6 SBOM for the release, koto_<version>_<arch>.cdx.json,
# written next to the release assets so `make dist` hashes it into SHA256SUMS
# and `make release-draft` uploads it while the release is a DRAFT — releases
# are immutable once published, so there is no later upload. It covers koto,
# koto-tui, firecracker (crates from its Cargo.lock at FC_COMMIT), vmlinux and
# guest.img (fc-agent, node/npm/claude-code/codex/pi, tmux, the fedora base by
# digest, the rpms.lock toolchain) — scripts/supplychain/sbom.sh. Same
# GO_IMAGE + CGO_ENABLED=0 as the build; the commit and its time are passed in
# (the container has no git) and make the document deterministic. Per-binary
# intermediates land in $(DIST_DIR)/parts/ and are not release assets.
DIST_SBOM = koto_$(patsubst v%,%,$(DIST_VERSION))_$(DIST_ARCH).cdx.json
# The optional web assets (see koto-web): the bridge binary and the web client
# bundle. Not *_<arch>.zst for the bundle: it is wasm, the same on every arch.
DIST_WEB_BIN = koto-web_$(patsubst v%,%,$(DIST_VERSION))_$(DIST_ARCH).zst
DIST_WEB_TAR = koto-web-static_$(patsubst v%,%,$(DIST_VERSION)).tar
sbom:
	$(need-container)
	@mkdir -p $(DIST_DIR)
	@git diff --quiet HEAD -- || echo "!! uncommitted changes: the SBOM describes commit $$(git rev-parse --short HEAD), not them"
	$(GO_BUILD_RUN) sh scripts/supplychain/sbom.sh $(DIST_DIR) $(DIST_VERSION) $(DIST_ARCH) \
	  $$(git rev-parse HEAD) $$(git log -1 --format=%ct HEAD)
	@test -s $(DIST_DIR)/$(DIST_SBOM)

# --- release ---------------------------------------------------------------
# Publish what `make dist` produced as a GitHub release, in three commands that
# follow the order the bytes become trustworthy in. Deliberately separate from
# dist: dist is local and repeatable, these are outward-facing and are not.
# The `release` skill (.claude/skills/release) walks through all of it.
#
#   make release-draft    DRAFT release: the assets and SHA256SUMS, no tag yet
#   make release          verify SHA256SUMS.asc against the pinned key, upload it
#   make release-publish  the tag is on GitHub and matches: take it out of draft
#
# A draft is invisible to install.sh and `make fetch` (its download URLs do not
# resolve), so nothing can install a release before its signature is attached
# and its tag points at the commit carrying the matching artifacts.sha256.
#
# It refuses rather than guesses. A PUBLISHED release is never re-uploaded —
# republishing a version with different bytes is how a checksum file stops
# meaning anything. A draft can be refreshed with FORCE=1 (`--clobber`).
#
# The assets are listed explicitly rather than globbed across the directory, so
# nothing that happens to be sitting in it is published by accident.
GH_REPO        ?= jpzk/koto
RELEASE_TARGET ?= release/$(DIST_VERSION)
# SBOMs ride along: uploaded while the release is a DRAFT, because a published
# release is immutable and there is no later upload. The web assets too: the
# koto-web binary matches *_<arch>.zst, the static bundle is added by name.
DIST_SBOMS      = $(wildcard $(DIST_DIR)/*_$(DIST_ARCH).cdx.json)
DIST_ASSETS     = $(wildcard $(DIST_DIR)/*_$(DIST_ARCH).zst) $(wildcard $(DIST_DIR)/$(DIST_WEB_TAR).zst) $(filter-out %_$(DIST_ARCH).zst,$(wildcard $(VOICE_ASSETS) $(FEDORA_ASSETS))) $(DIST_SBOMS)
GH_RELEASE      = gh release --repo $(GH_REPO)

release-draft:
	@command -v gh >/dev/null || { echo "gh (the GitHub CLI) is required to publish a release"; exit 1; }
	@test -s $(DIST_DIR)/SHA256SUMS || { echo "$(DIST_DIR)/SHA256SUMS is missing - run 'make dist' first"; exit 1; }
	@test -n "$(wildcard $(DIST_DIR)/*_$(DIST_ARCH).zst)" || { echo "no *_$(DIST_ARCH).zst assets in $(DIST_DIR) - run 'make dist' first"; exit 1; }
	@test "$(notdir $(DIST_SBOMS))" = "$(DIST_SBOM)" || { echo "expected exactly one SBOM, $(DIST_DIR)/$(DIST_SBOM) - run 'make dist' first"; exit 1; }
	@( cd $(DIST_DIR) && sed -n 's/^# sbom: //p' SHA256SUMS | grep -q . && sed -n 's/^# sbom: //p' SHA256SUMS | sha256sum -c - >/dev/null ) || { \
	  echo "the SBOM in $(DIST_DIR) does not match SHA256SUMS - re-run 'make dist'"; exit 1; }
	@sh voice/release.sh check $(DIST_DIR) $(DIST_VERSION) $(DIST_ARCH) || { echo "re-run 'make dist'"; exit 1; }
	@sh fcguest/fedora-release.sh check $(DIST_DIR) $(DIST_VERSION) $(DIST_ARCH) || { echo "re-run 'make dist'"; exit 1; }
	@grep -qv '^\#' $(MANIFEST) 2>/dev/null || { \
	  echo "$(MANIFEST) has no entries - run 'make dist' so the committed manifest"; \
	  echo "describes the bytes you are about to publish"; exit 1; }
	@echo "==> draft release $(DIST_VERSION) on $(GH_REPO) (target $(RELEASE_TARGET)):"
	@for f in $(DIST_ASSETS) $(DIST_DIR)/SHA256SUMS; do echo "      $$f"; done
	@state=$$($(GH_RELEASE) view $(DIST_VERSION) --json isDraft --jq .isDraft 2>/dev/null || echo none); \
	case "$$state" in \
	none) $(GH_RELEASE) create $(DIST_VERSION) --draft --target $(RELEASE_TARGET) \
	        --title "koto $(DIST_VERSION)" --notes-file $(DIST_DIR)/NOTES.md \
	        $(DIST_ASSETS) $(DIST_DIR)/SHA256SUMS ;; \
	true) if [ "$(FORCE)" = "1" ]; then \
	        $(GH_RELEASE) upload $(DIST_VERSION) $(DIST_ASSETS) $(DIST_DIR)/SHA256SUMS --clobber; \
	      else echo "!! a draft for $(DIST_VERSION) already exists - FORCE=1 replaces its assets"; exit 1; fi ;; \
	*)    echo "!! release $(DIST_VERSION) is already PUBLISHED. Publishing different bytes under a"; \
	      echo "   version people have already checksummed is how SHA256SUMS stops meaning anything."; \
	      exit 1 ;; \
	esac
	@echo "next:  sign $(DIST_DIR)/SHA256SUMS as $(DIST_DIR)/SHA256SUMS.asc, then 'make release'"

release:
	@command -v gh >/dev/null || { echo "gh (the GitHub CLI) is required to publish a release"; exit 1; }
	@test -s $(DIST_DIR)/SHA256SUMS.asc || { \
	  echo "$(DIST_DIR)/SHA256SUMS.asc is missing. Sign it wherever the release key lives:"; \
	  echo "    gpg --local-user $(RELEASE_KEY_FPR) --armor --detach-sign -o SHA256SUMS.asc SHA256SUMS"; \
	  exit 1; }
	@# Verify the signature HERE, before it is attached. It may have been made
	@# on another machine and copied in, so this is the first point at which
	@# anyone checks it is (a) valid and (b) from the pinned key. A release
	@# nobody can install is worse than not publishing one.
	@command -v gpg >/dev/null || { echo "gpg is required to verify the signature before publishing"; exit 1; }
	@G=$$(mktemp -d) && trap 'rm -rf "$$G"' EXIT && \
	( if [ -n "$(KOTO_RELEASE_PUBKEY)" ]; then cat "$(KOTO_RELEASE_PUBKEY)"; \
	  else curl -fsSL --proto '=https' "$(RELEASE_KEYSERVER)/$(RELEASE_KEY_FPR)"; fi ) > "$$G/key.asc" && \
	GNUPGHOME="$$G" gpg --batch --quiet --import "$$G/key.asc" && \
	GNUPGHOME="$$G" gpg --batch --status-fd=1 --verify \
	  $(DIST_DIR)/SHA256SUMS.asc $(DIST_DIR)/SHA256SUMS 2>/dev/null \
	  | grep -q "^\[GNUPG:\] VALIDSIG $(RELEASE_KEY_FPR)" || { \
	  echo "!! $(DIST_DIR)/SHA256SUMS.asc is not a good signature from $(RELEASE_KEY_FPR)"; \
	  echo "   Nothing was uploaded."; exit 1; }
	@echo "==> signature verified: $(RELEASE_KEY_FPR)"
	@test "$$(sed -n 's/^# koto-version: //p' $(DIST_DIR)/SHA256SUMS)" = "$$(echo '$(DIST_VERSION)' | sed 's/^v//')" || { \
	  echo "!! $(DIST_DIR)/SHA256SUMS does not say '# koto-version: $(DIST_VERSION)' - install.sh would refuse it."; \
	  echo "   Re-run 'make dist' and sign the new file. Nothing was uploaded."; exit 1; }
	@sh voice/release.sh check $(DIST_DIR) $(DIST_VERSION) $(DIST_ARCH) && \
	sh fcguest/fedora-release.sh check $(DIST_DIR) $(DIST_VERSION) $(DIST_ARCH) || { \
	  echo "!! Re-run 'make dist' and sign the new file. Nothing was uploaded."; exit 1; }
	@test "$$($(GH_RELEASE) view $(DIST_VERSION) --json isDraft --jq .isDraft 2>/dev/null)" = true || { \
	  echo "!! no draft release $(DIST_VERSION) on $(GH_REPO) - run 'make release-draft' first"; exit 1; }
	@# The uploaded SHA256SUMS must be the file that was signed.
	@d=$$(mktemp -d) && trap 'rm -rf "$$d"' EXIT && \
	$(GH_RELEASE) download $(DIST_VERSION) --pattern SHA256SUMS --dir "$$d" && \
	cmp -s "$$d/SHA256SUMS" $(DIST_DIR)/SHA256SUMS || { \
	  echo "!! the SHA256SUMS on the draft is not the one that was signed - re-run 'make release-draft FORCE=1'"; exit 1; }
	$(GH_RELEASE) upload $(DIST_VERSION) $(DIST_DIR)/SHA256SUMS.asc --clobber
	@echo "next:  commit $(MANIFEST), tag it $(DIST_VERSION), push the tag, then 'make release-publish'"

release-publish:
	@command -v gh >/dev/null || { echo "gh (the GitHub CLI) is required to publish a release"; exit 1; }
	@# Publish only once the pushed tag carries the manifest this build wrote:
	@# install.sh clones the tag and holds the download to that file.
	@sha=$$(gh api repos/$(GH_REPO)/commits/$(DIST_VERSION) --jq .sha 2>/dev/null) || { \
	  echo "!! tag $(DIST_VERSION) is not on $(GH_REPO) - push it first"; exit 1; }; \
	remote=$$(gh api "repos/$(GH_REPO)/contents/$(MANIFEST)?ref=$$sha" --jq .content | base64 -d); \
	echo "$$remote" | cmp -s - $(MANIFEST) || { \
	  echo "!! $(MANIFEST) at tag $(DIST_VERSION) ($$sha) differs from this build's - nothing published"; exit 1; }; \
	echo "==> tag $(DIST_VERSION) -> $$sha carries this build's $(MANIFEST)"
	@$(GH_RELEASE) view $(DIST_VERSION) --json assets --jq '.assets[].name' | grep -qx SHA256SUMS.asc || { \
	  echo "!! the draft has no SHA256SUMS.asc - run 'make release' first"; exit 1; }
	$(GH_RELEASE) edit $(DIST_VERSION) --draft=false --latest --tag $(DIST_VERSION)
	@echo "published: https://github.com/$(GH_REPO)/releases/tag/$(DIST_VERSION)"

# Guard for targets that consume the artifacts without producing them.
# Presence only. Verification happens where bytes ARRIVE — `make fetch` checks
# the signature and the manifest before anything reaches the tree — and a
# local `make build` has nothing to be held to, since the builds do not
# reproduce the published bytes.
require-artifacts:
	@missing=""; for a in $(ARTIFACTS); do [ -e "$$a" ] || missing="$$missing $$a"; done; \
	if [ -n "$$missing" ]; then \
	  echo "missing artifact(s):$$missing"; \
	  echo "acquire them first:"; \
	  echo "    make fetch     download them (minutes)"; \
	  echo "    make build     build them yourself (~40 min cold)"; \
	  exit 1; \
	fi

# --- stage 2: integrate into the system -------------------------------------
# State dir, binaries on PATH, /etc/koto/koto.env, the systemd unit. Takes the
# artifacts as given — acquire them with `make fetch` or `make build` first —
# and configures nothing: a fresh install enables the unit but leaves it
# stopped, because the daemon needs the server certificate `make wizard` mints.
install:
	@$(MAKE) --no-print-directory require-artifacts
	@./koto install
	@echo "next:  make wizard"

# The inverse of `install`, and only of it: stops the service (so every guest
# unmounts its workspace image cleanly), then removes the unit and the
# binaries. Your state dir survives — deleting that is `./koto uninstall
# --purge`, which is prompted, and is deliberately NOT wired to a make target:
# `make clean-groups` is already the destructive verb people know, and a
# second one a tab-completion away from `make install` is a footgun.
uninstall:
	@if [ -x ./koto ]; then ./koto uninstall; \
	elif command -v koto >/dev/null; then koto uninstall; \
	else echo "no koto binary here or on PATH — nothing to uninstall"; fi

# INSTANCE (opt-in): run a second daemon+TUI side by side, e.g. from a git
# worktree — `make host-run INSTANCE=cli`, `make tui INSTANCE=cli`,
# `make stop INSTANCE=cli`. Every other piece of state (groups/, groups.json,
# creds/, run/, .gocache, .gomodcache) is already resolved relative to the
# working directory, so a second worktree gets its own automatically; only
# the daemon container's *name* is hardcoded enough to collide across
# instances, so that's the only thing this threads through. koto-net
# stays shared on purpose — containers on the same bridge don't collide on
# port/address, since each has its own network namespace.
INSTANCE ?=
CS_HOST_NAME := cs_host_go$(if $(INSTANCE),_$(INSTANCE))

BUILD := .build

# --- sidecar scripts --------------------------------------------------------
# + stream_filter.js + start-chrome.sh run INSIDE the
# firecracker guest (baked into the rootfs — see rootfs). They no longer
# build a standalone podman image (the podman group runtime is retired); this
# just tracks them as inputs so an edit triggers an rootfs rebuild.
SIDECAR_SRC := sidecar/stream_filter.js sidecar/venice_stream.js sidecar/cs-job sidecar/cs-subagent sidecar/cs-notify sidecar/cs-ask sidecar/cs-goal

# Every image rebuild moves its tag, orphaning the previous build as a
# dangling <none> image (~650MB per rootfs build — they once accumulated to
# 7GB and filled the disk). Sweep dangling images after each build target.
# Never touches tagged images or the layers the live containers use.
define prune-dangling
	@podman image prune -f >/dev/null 2>&1 || true
endef

# --- the daemon --------------------------------------------------------
# There is no daemon image any more: koto runs directly on the host, and
# podman is a BUILD-time dependency only (the `koto` target below compiles in
# a container so the host needs no Go; the guest kernel and rootfs likewise).
# `make koto` produces the binary; `make install` puts it under systemd.

# --- koto-tui (host binary) ---------------------------------------------
# Built in a container so the host needs no Go, but the ARTIFACT is a plain
# static binary that runs on the host. The TUI used to run inside a container
# too; that bought nothing (it shells out to nothing, so the supply-chain
# argument is a property of the binary) and cost the real terminal — TERM was
# clobbered, notifications had no D-Bus, and it mounted all of creds/.
TUI_GO_SRC := $(wildcard tui/*.go) tui/go.mod $(wildcard tui/go.sum)
PROTO_SRC  := $(wildcard protocol/pb/*.go) protocol/go.mod protocol/koto.proto protocol/guest.proto
koto-tui: $(TUI_GO_SRC) $(PROTO_SRC)
	$(need-container)
	$(GO_BUILD_RUN) \
	  sh -c 'cd tui && go build -trimpath -ldflags "-s -w" -o /src/koto-tui .'

tui-build: koto-tui

# --- koto-web: the browser client (preview) --------------------------------
# Two OPTIONAL release assets, NOT part of ARTIFACTS: install.sh and `koto
# update` fetch them only for a host that has a web client (docs/web.md), and
# a release without them still installs. koto-web is the bridge
# (clients/mygo/bridge, its own module, GOWORK=off) run next to the daemon; the static
# bundle is the web client it serves (clients/mygo/build-web.sh: index.html,
# sw.js, manifest, icons, content-hashed wasm_exec.js and app.wasm).
# Both are .PHONY and rebuilt by every `make dist`, so the published bytes
# always come from the tree being released. The web client is GOOS=js
# GOARCH=wasm and not arch specific, so its tarball name has no arch.
.PHONY: koto-web web-static
koto-web:
	$(need-container)
	$(GO_BUILD_RUN) \
	  sh -c 'cd clients/mygo/bridge && GOWORK=off go build -trimpath -ldflags "-s -w" -o /src/koto-web .'

WEB_DIR := clients/mygo/dist/web
web-static:
	$(need-container)
	$(GO_BUILD_RUN) sh -c 'cd clients/mygo && KOTO_VERSION=$(KOTO_VERSION) sh build-web.sh'
	@test -s $(WEB_DIR)/index.html && test -s $(WEB_DIR)/sw.js && test -s $(WEB_DIR)/manifest.webmanifest

# --- voice messages: the speech helper and its model -----------------------
# Two OPTIONAL release assets (docs/voice.md), signed as "# voice:" lines of
# SHA256SUMS, and the licence texts that go with them. `koto voice install`
# fetches them, nothing else does. The bytes have to be those of
# daemon/voice.sha256: PIN, which accepts others, is taken out on purpose, and
# files that are already right are not built again.
VOICE_DIR ?= dist-voice
VOICE_ASSETS = $(DIST_DIR)/koto-voice_$(patsubst v%,%,$(DIST_VERSION))_$(DIST_ARCH).zst \
	$(DIST_DIR)/koto-voice-model_$(patsubst v%,%,$(DIST_VERSION)).zst \
	$(DIST_DIR)/koto-voice-licenses_$(patsubst v%,%,$(DIST_VERSION)).txt
.PHONY: voice
voice:
	@if sh voice/release.sh have $(VOICE_DIR); then \
	  echo "$(VOICE_DIR) has the helper and the model of daemon/voice.sha256"; \
	else env -u PIN MODEL=1 voice/build.sh $(VOICE_DIR); fi
	@sh voice/release.sh have $(VOICE_DIR) || { echo "$(VOICE_DIR) is not what daemon/voice.sha256 pins"; exit 1; }

# --- the Fedora image new groups start from ---------------------------------
# One release asset (docs/images.md), signed as a "# fedora:" line of SHA256SUMS,
# and the list of its packages. Every release builds a new one, on its own day:
#
#   make fedora PIN=1      writes daemon/ociimage/fedora.sha256: commit it
#   make koto ... dist     koto has the hash compiled in, dist packs the file
#
# Without PIN=1 the file is only for looking at, koto does not accept it.
FEDORA_DIR ?= dist-fedora
FEDORA_ASSETS = $(DIST_DIR)/koto-fedora_$(patsubst v%,%,$(DIST_VERSION))_$(DIST_ARCH).zst \
	$(DIST_DIR)/koto-fedora-packages_$(patsubst v%,%,$(DIST_VERSION)).txt
.PHONY: fedora
fedora:
	PIN=$(PIN) fcguest/build-fedora.sh $(FEDORA_DIR)
	@if [ "$(PIN)" = 1 ]; then mkdir -p $(FCASSETS) && cp $(FEDORA_DIR)/fedora.oci $(FCASSETS)/fedora.oci; fi

# --- run / interactive targets ---------------------------------------------
# OAuth into ./creds. A thin alias for `koto claude-login` now: that command
# owns the flow (for a dev clone AND an installed system), and going through
# it means the clone gets the same shadowing check and upstream verification
# the installed path gets, rather than a second copy of `claude auth login`
# that drifts. Still needs the host's claude CLI — a runtime dependency, like
# the e2fsprogs tools (see `koto setup --check`).
login: koto
	@mkdir -p creds
	./koto claude-login --method oauth

# Dev: run the daemon in the foreground, straight from source. It puts itself
# in a user namespace first (daemon/userns.go) so the jailer can hand each VMM
# its own uid — what the podman container used to provide.
host-run: koto
	@# $HOME/.claude must resolve to ./creds, or the proxy and the `claude` it
	@# shells out to for token refresh read your PERSONAL ~/.claude. The
	@# container got this by mounting creds/ at /root/.claude.
	@test -e .claude || ln -s creds .claude
	HOME=$(CURDIR) ./koto daemon

tui: koto koto-tui
	@test -f $(CURDIR)/creds/client-tui.crt || { echo "no TUI client cert — run \`./koto pki init && ./koto pki client tui\`"; exit 1; }
	@KOTO_HOME=$(CURDIR) ./koto tui

# Stop the dev daemon. SIGTERM reaches it directly now (no podman in the
# middle): it stops every microVM so each guest sync+umounts its workspace
# image, which is what keeps the images clean across restarts.
stop:
	-pkill -TERM -u $$(id -u) -f '^\./koto daemon$$' 2>/dev/null || true
	@echo "sent SIGTERM to the dev daemon (if running); installed service: sudo systemctl stop koto"

# --- dev loop beside an INSTALLED koto --------------------------------------
# The situation this exists for: koto is installed and serving a real fleet,
# and you are changing the daemon. Restarting the service to try an edit stops
# every running microVM, so instead run a SECOND daemon out of the clone with
# its own state dir, its own ports and its own guests. Nothing you break
# reaches the installed service, and the loop is `make dev` again.
#
# .dev/ MIRRORS THE INSTALLED LAYOUT, and that is the point rather than
# tidiness: it lets HOME=$(DEV) resolve $HOME/.claude to koto's own creds, the
# way the unit does. The clone itself cannot be the state dir — Claude Code
# keeps a project-local .claude/ DIRECTORY here, so $HOME/.claude/.credentials.json
# would name a file that does not exist, the proxy would find no credential,
# and every turn would 401 while `creds/.credentials.json` sat there unread.
#
# KOTO_PORT is the gRPC listener (8443) and has to move or the second daemon
# collides with the first. PROXY_PORT is the base for the per-group proxy
# IDENTIFIERS (8787, one per group): since 2026-09-05 the listeners are unix
# sockets under <state>/run/proxy/, so they cannot collide across state dirs;
# a distinct base just keeps a dev group's port number unmistakable.
DEV       := $(CURDIR)/.dev
DEV_PORT  ?= 8444
DEV_PROXY ?= 9500
# WHERE THE DEV DAEMON GETS ITS ANTHROPIC CREDENTIAL, and this one is not a
# preference: OAuth refresh tokens ROTATE. Copying .credentials.json into a
# second state dir forks the chain — the first daemon to refresh rotates the
# token and the other copy is dead for good (measured: the copy came back with
# expiresAt 0 and every turn 401'd). So the dev daemon does not get a copy; it
# is pointed at the INSTALLED credentials file, which is one file with one
# refresh chain that both daemons read and both refreshes land in.
#
# HOME is the knob because that is what resolves the credential: the proxy's
# default CRED_PATH is $HOME/.claude/.credentials.json, and `refresh()` shells
# out to `claude` which writes to that same path. Point them anywhere apart
# and a refresh "succeeds" into a file nobody reads.
#
# With no installed koto, this falls back to the dev state dir and you mint a
# credential of its own there: KOTO_HOME=$(DEV) ./koto claude-login
DEV_HOME  ?= $(shell test -f /var/lib/koto/creds/.credentials.json && echo /var/lib/koto || echo $(CURDIR)/.dev)

dev: koto $(DEV)/.stamp $(DEV)/env $(DEV)/env-off
	@echo "dev daemon → grpc 127.0.0.1:$(DEV_PORT), proxy base $(DEV_PROXY), state $(DEV)"
	@echo "drive it   → . $(DEV)/env      (in another shell; . $(DEV)/env-off to undo)"
	@echo "stop it    → ctrl-c, or \`make stop\` from another shell"
	@echo "credential → $(DEV_HOME)/creds/.credentials.json (shared, not copied)"
	@KOTO_HOME=$(DEV) HOME=$(DEV_HOME) KOTO_PORT=$(DEV_PORT) PROXY_PORT=$(DEV_PROXY) ./koto daemon

# Pointing a SHELL at the dev daemon. make cannot export into your shell —
# recipes run in child processes — so these are the only two honest shapes,
# and both keep the values defined here rather than in a second file that
# drifts:
#
#   . .dev/env                   this shell now talks to the dev daemon
#   . .dev/env-off               ...and back
#   make dev-shell               a subshell that already has them; exit leaves
#   eval "$$(make dev-env)"      the same thing without the generated file
#
# The .dev/env files are GENERATED from the targets below, not hand-written,
# so sourcing one cannot drift from what `make dev` actually runs; they are
# rebuilt whenever this file changes. They exist because `. file` is the
# ordinary way to put variables into a shell and `eval "$$(...)"` is not —
# same effect, one fewer construct to trust.
#
# KOTO_HOME is in the set deliberately, not just the ctl trio: it is what
# `koto tui -state` and `koto claude-login` resolve, so without it the shell
# would be half-switched — ctl talking to dev while a login reconfigured the
# INSTALLED daemon. CURDIR goes on PATH so plain `koto` is the dev build.
# KOTO_CLIENT is tui, not agent: on a dev instance you want every verb,
# including the admin-only ones (runscript, acl, attach-shell).
dev-env:
	@echo 'export KOTO_HOME=$(DEV)'
	@echo 'export KOTO_ADDR=127.0.0.1:$(DEV_PORT)'
	@echo 'export KOTO_CREDS_DIR=$(DEV)/creds'
	@echo 'export KOTO_CLIENT=tui'
	@echo 'export PATH=$(CURDIR):$$PATH'
	@echo '# The prompt says which koto you are talking to, because the whole'
	@echo '# hazard of this setup is forgetting. Tagged with the PORT, so two'
	@echo '# dev daemons from two worktrees are told apart rather than both'
	@echo '# reading "dev". Prefixed ONCE and guarded on the saved copy, so'
	@echo '# sourcing twice does not stack; the saved copy is a plain shell'
	@echo '# variable, never exported, or every child would inherit a prompt.'
	@echo 'if [ -z "$${KOTO_DEV_OLD_PS1+set}" ]; then'
	@echo '  if [ -n "$${ZSH_VERSION:-}" ]; then'
	@echo '    KOTO_DEV_OLD_PS1="$$PROMPT"'
	@echo '    PROMPT="%F{magenta}(koto-dev:$(DEV_PORT))%f $$PROMPT"'
	@echo '  elif [ -n "$${BASH_VERSION:-}" ]; then'
	@echo '    KOTO_DEV_OLD_PS1="$$PS1"'
	@echo '    PS1="\[\033[35m\](koto-dev:$(DEV_PORT))\[\033[0m\] $$PS1"'
	@echo '  fi'
	@echo 'fi'
	@echo '# dev daemon :$(DEV_PORT), state $(DEV), credential $(DEV_HOME)/creds/.credentials.json'
	@echo '# undo: . $(DEV)/env-off   (or: eval "$$(make dev-env-off)")'

dev-env-off:
	@echo 'unset KOTO_HOME KOTO_ADDR KOTO_CREDS_DIR KOTO_CLIENT'
	@echo 'export PATH=$${PATH#$(CURDIR):}'
	@echo 'if [ -n "$${KOTO_DEV_OLD_PS1+set}" ]; then'
	@echo '  if [ -n "$${ZSH_VERSION:-}" ]; then PROMPT="$$KOTO_DEV_OLD_PS1"; else PS1="$$KOTO_DEV_OLD_PS1"; fi'
	@echo '  unset KOTO_DEV_OLD_PS1'
	@echo 'fi'
	@echo '# back to the installed daemon on :8443'

# Generated, with this Makefile as the prerequisite: change a port above and
# the next `make dev` rewrites them. Order-only on the stamp, since the state
# dir has to exist to hold them but its mtime means nothing here.
$(DEV)/env: Makefile | $(DEV)/.stamp
	@$(MAKE) --no-print-directory dev-env > $@

$(DEV)/env-off: Makefile | $(DEV)/.stamp
	@$(MAKE) --no-print-directory dev-env-off > $@

# A subshell with the environment already set. $$SHELL, so you keep your own
# shell and its history; `exit` is the off switch, which is why this needs no
# undo target of its own.
#
# It cannot simply pass the variables in the environment: an interactive shell
# reads its rc AFTER inheriting them, and the rc is what sets PROMPT — so the
# prompt tag would be overwritten a moment after being handed over, and this
# would be the one path missing the marker. So the rc files below chain: your
# real rc first, then .dev/env, which is the order that makes the tag stick.
# zsh takes ZDOTDIR (hence a directory, and a .zshenv so ZDOTDIR does not also
# hide your own); bash takes --rcfile. Any other shell gets the plain
# environment and no tag, which is honest rather than broken.
dev-shell: $(DEV)/env $(DEV)/rc/.zshrc $(DEV)/rc/bashrc
	@echo "koto dev shell → :$(DEV_PORT), state $(DEV). exit to leave."
	@case "$$(basename "$${SHELL:-/bin/sh}")" in \
	  zsh)  KOTO_DEV_RC_HOME="$${ZDOTDIR:-$$HOME}" ZDOTDIR="$(DEV)/rc" "$$SHELL" -i ;; \
	  bash) KOTO_DEV_RC_HOME="$$HOME" "$$SHELL" --rcfile "$(DEV)/rc/bashrc" -i ;; \
	  *)    KOTO_HOME=$(DEV) KOTO_ADDR=127.0.0.1:$(DEV_PORT) \
	        KOTO_CREDS_DIR=$(DEV)/creds KOTO_CLIENT=tui PATH=$(CURDIR):$$PATH "$$SHELL" ;; \
	esac

$(DEV)/rc/.zshrc: Makefile | $(DEV)/.stamp
	@mkdir -p $(DEV)/rc
	@printf '%s\n' \
	  '# generated by `make dev-shell` — your rc, then the dev environment.' \
	  '[ -f "$${KOTO_DEV_RC_HOME:-$$HOME}/.zshrc" ] && . "$${KOTO_DEV_RC_HOME:-$$HOME}/.zshrc"' \
	  '. $(DEV)/env' > $@
	@# ZDOTDIR moves .zshenv too, so hand your own back rather than skipping it.
	@printf '%s\n' \
	  '[ -f "$${KOTO_DEV_RC_HOME:-$$HOME}/.zshenv" ] && . "$${KOTO_DEV_RC_HOME:-$$HOME}/.zshenv"' \
	  > $(DEV)/rc/.zshenv

$(DEV)/rc/bashrc: Makefile | $(DEV)/.stamp
	@mkdir -p $(DEV)/rc
	@printf '%s\n' \
	  '# generated by `make dev-shell` — your rc, then the dev environment.' \
	  '[ -f "$${KOTO_DEV_RC_HOME:-$$HOME}/.bashrc" ] && . "$${KOTO_DEV_RC_HOME:-$$HOME}/.bashrc"' \
	  '. $(DEV)/env' > $@

# The TUI against the dev daemon. Same binary, different endpoint and creds.
dev-tui: koto koto-tui
	@KOTO_ADDR=127.0.0.1:$(DEV_PORT) ./koto tui -state $(DEV)

# One-time bootstrap. Identities are COPIED from the clone's creds/ so the
# `koto ctl` identities you already have keep working (same CA); the guest
# assets are HARDLINKED, because guest.img (and a legacy rootfs.img) are ~1-2GB and a dev instance has no
# reason to own a second copy of it. Delete .dev/ to start over.
$(DEV)/.stamp:
	@mkdir -p $(DEV)/groups $(DEV)/creds $(DEV)/fcassets $(DEV)/prompts $(DEV)/run
	@ln -sfn creds $(DEV)/.claude
	@test -f creds/ca.crt || { echo "no PKI in creds/ — run \`./koto pki init && ./koto pki client tui\`"; exit 1; }
	@# NO .credentials.json here — see DEV_HOME above. Copying it forks the
	@# OAuth refresh chain and kills one of the two copies.
	@for f in ca.crt ca.key ca.srl server.crt server.key clients.allow tokens.json acl.json \
	          venice.key; do \
	  [ -e creds/$$f ] && cp -a creds/$$f $(DEV)/creds/ || true; done
	@cp -a creds/client-*.crt creds/client-*.key creds/token-* $(DEV)/creds/ 2>/dev/null || true
	@cp -a prompts/*.md $(DEV)/prompts/ 2>/dev/null || true
	@for a in firecracker vmlinux guest.img rootfs.img; do [ -e fcassets/$$a ] || continue; \
	  ln -f fcassets/$$a $(DEV)/fcassets/$$a 2>/dev/null || cp fcassets/$$a $(DEV)/fcassets/$$a; done
	@touch $@
	@echo "created $(DEV) (state dir for the dev daemon)"
	@test -f $(DEV_HOME)/creds/.credentials.json || \
	  echo "no shared credential found — mint one for this instance: KOTO_HOME=$(DEV) ./koto claude-login"

# The only targets that need a host Go toolchain. Optional: they exist for
# fast iteration when you already have Go. Everything a user needs to install
# and run koto goes through the containerized build instead.
run:
	GOTELEMETRY=off go run ./daemon daemon
proxy:
	GOTELEMETRY=off go run ./daemon proxy

# koto ctl: host-side CLI client for agents (same binary, `ctl` subcommand).
# Kept as an alias for `koto` so the muscle memory still works; it builds in
# a container like everything else, so no host Go is needed.
ctl-build: koto

metrics:
	@jq -s 'group_by(.group)|map({group:.[0].group,n:length,usage:(map(.usage)|add)})' metrics.jsonl 2>/dev/null || tail -n 20 metrics.jsonl

# --- secrets: a per-commit gate and a whole-history sweep -------------------
# Both scanners run from digest-pinned images (bumped 2026-11-26 in chore/bump-all,
# 6-week age rule waived by the operator): betterleaks v1.10.1 (2026-11-12 — gitleaks' author's
# successor project, drop-in flags; config passed explicitly via --config since
# v1.10.0 stopped auto-loading it; see tools/hooks/pre-commit for why)
# and trufflehog v3.101.0 (2026-12-22). Neither tool recognises koto's own byte-random tokens or the
# sk-ant-oat01- OAuth token (canary-tested 2026-09-05), so secrets-scan also
# greps history for the LIVE values in the installed creds dir, verbatim (one
# per line — the token files carry no trailing newline, so a bare cat glues
# them into one string that matches nothing), and
# lists every credential-shaped filename ever committed. creds/ staying out of
# the tree is .gitignore's job; these are the checks that it did.
BETTERLEAKS_IMAGE ?= ghcr.io/betterleaks/betterleaks@sha256:07ef039be491a6c076b239dd8b8e42fdde984af6609c8541bdb7c9507708403e
TRUFFLEHOG_IMAGE  ?= docker.io/trufflesecurity/trufflehog@sha256:690ced359cf0dbb746e191ec3e418e0624aeb7af919944128137ce5220e0bdbf
SCAN_RUN = $(CONTAINER) run --rm --security-opt label=disable -v "$(CURDIR):/src:ro" -w /src \
  -e GIT_CONFIG_COUNT=1 -e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0=/src

# Point git at tools/hooks: pre-commit refuses a commit whose staged diff
# contains a recognisable secret. Per-clone, so run it once after cloning.
hooks:
	git config core.hooksPath tools/hooks
	@echo "hooks installed: $$(git config core.hooksPath)/pre-commit (bypass once: git commit --no-verify)"

secrets-scan:
	$(need-container)
	@echo "==> betterleaks: every commit on every ref"
	$(SCAN_RUN) $(BETTERLEAKS_IMAGE) git /src --log-opts="--all" --no-banner --redact=100 --config /src/.betterleaks.toml
	@echo "==> trufflehog: every commit, verified + unverified"
	$(SCAN_RUN) $(TRUFFLEHOG_IMAGE) git file:///src --results=verified,unverified,unknown --no-update --fail
	@echo "==> credential-shaped filenames ever committed (must print nothing)"
	@git log --all --diff-filter=A --name-only --format= \
	  | grep -iE '(^|/)(creds/|\.credentials\.json|token-|tokens\.json|venice\.key|anthropic-api-key|koto\.env|clients\.allow|.*\.key$$|.*\.pem$$)' \
	  | sort -u | tee /dev/stderr | { ! grep -q .; }
	@echo "==> live credential values from $${KOTO_HOME:-/var/lib/koto}/creds, searched verbatim across history"
	@d="$${KOTO_HOME:-/var/lib/koto}/creds"; if [ -d "$$d" ]; then \
	  { for f in "$$d"/token-* "$$d"/venice.key "$$d"/anthropic-api-key; do [ -f "$$f" ] && { cat "$$f"; echo; }; done; \
	    jq -r '.claudeAiOauth.accessToken, .claudeAiOauth.refreshToken' "$$d"/.credentials.json 2>/dev/null; } \
	  | awk 'length>=32' | sort -u > .build/live-secrets.tmp; \
	  n=$$(git log --all -p --format= | grep -F -c -f .build/live-secrets.tmp || true); \
	  v=$$(wc -l < .build/live-secrets.tmp); rm -f .build/live-secrets.tmp; \
	  echo "    $$v values checked, history lines matching: $$n"; test "$$n" = 0; \
	else echo "    (no creds dir at $$d — skipped)"; fi
	@echo "secrets-scan: clean"

# --- protobuf / gRPC codegen (host-only; generated code is committed) -------
# Runs entirely in an ephemeral golang:alpine container with pinned plugins.
# Output: protocol/pb/koto.pb.go + koto_grpc.pb.go (module-mapped so the
# go_package `koto-protocol/pb` lands in protocol/pb/). The runtime images
# never invoke protoc — they compile the committed generated code.
proto-gen:
	$(CONTAINER) run --rm --security-opt label=disable \
	  -v $(CURDIR):/src -w /src/protocol \
	  -v $(CURDIR)/.gocache:/root/.cache/go-build -e GOTELEMETRY=off \
	  $(GO_IMAGE) sh -euc '\
	    apk add --no-cache protobuf=$(PROTOBUF_APK_VER) protobuf-dev=$(PROTOBUF_APK_VER) >/dev/null; \
	    protoc --version | grep -qx "libprotoc 31.1"; \
	    go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VER); \
	    go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VER); \
	    export PATH=$$PATH:$$(go env GOPATH)/bin; \
	    protoc -I . -I /usr/include \
	      --go_out=. --go_opt=module=koto-protocol \
	      --go-grpc_out=. --go-grpc_opt=module=koto-protocol \
	      koto.proto guest.proto'

# CI drift guard: regenerate and fail if the committed output differs.
proto-verify: proto-gen
	git diff --exit-code -- protocol/pb

# --- PKI (host-only; writes into creds/, gitignored) ------------------------
# pki-init: one-time private CA + daemon server cert. pki-client NAME=phone:
# a client cert signed by the CA, appended to creds/clients.allow by SHA-256
# fingerprint. SAN on the server cert must match the overlay address clients
# dial (override with SERVER_SAN=IP:<wg-ip> or DNS:<name>).
#
# Every client has one or more roles (ROLE=reader,ops — default admin),
# written into its tokens.json entry as a roles array; a client's effective
# permissions are the union of its roles. The admin role is hardcoded in the
# daemon (every verb on every target — acl.json can't narrow it or lock it
# out). All other roles come from creds/acl.json, mapping role ->
# {verb -> targets}: verbs are snake_case RPC names, targets are group names
# ("*" = any; targets only apply to group-scoped verbs like send/stop/history
# — see daemon/acl.go). The daemon enforces it per call and re-reads both
# files every time, so editing a role or the ACL needs no restart. pki-init
# seeds acl.json with an agent role (read/converse on any group, no lifecycle
# or config verbs) — narrow it to specific groups by replacing its "*" values
# with group lists, e.g. "send": ["main"].
SERVER_SAN ?= DNS:koto-daemon,DNS:localhost,IP:127.0.0.1
ROLE ?= admin
# Key-generating lines run under `umask 077`, creds/ is 0700, and every key is
# chmod'd 0600 afterwards. openssl writes a key with whatever the caller's
# umask allows, and the common 022 leaves ca.key, server.key and every
# client-*.key readable by every local account (audit M108) — the CA key being
# the whole trust root, since with it a local user mints a client cert the
# daemon accepts. The Go PKI (pki.go) already writes 0600; this is the Makefile
# route catching up, not a new policy.
#
# The umask is prefixed PER LINE, not set once: make runs each recipe line in
# its own shell (no .ONESHELL here), so a standalone `umask 077` line would
# change nothing for the lines after it. The explicit chmod is the belt to that
# brace — it also repairs a key generated before this.
pki-init:
	@test ! -f creds/ca.key || { echo "creds/ca.key exists — refusing to regenerate the CA (it would silently invalidate every client cert). rm creds/ca.{key,crt} to force."; exit 1; }
	@mkdir -p creds && chmod 700 creds
	@command -v openssl >/dev/null || { echo "openssl required"; exit 1; }
	umask 077 && openssl ecparam -name prime256v1 -genkey -noout -out creds/ca.key
	openssl req -x509 -new -key creds/ca.key -sha256 -days 3650 \
	  -subj "/CN=koto-ca" -out creds/ca.crt
	umask 077 && openssl ecparam -name prime256v1 -genkey -noout -out creds/server.key
	openssl req -new -key creds/server.key -subj "/CN=koto-daemon" -out creds/server.csr
	printf 'subjectAltName=%s\n' "$(SERVER_SAN)" > creds/server.ext
	openssl x509 -req -in creds/server.csr -CA creds/ca.crt -CAkey creds/ca.key \
	  -CAcreateserial -sha256 -days 825 -extfile creds/server.ext -out creds/server.crt
	@rm -f creds/server.csr creds/server.ext
	@chmod 600 creds/ca.key creds/server.key
	@[ -f creds/acl.json ] || printf '%s\n' \
	  '{' \
	  '  "agent": {' \
	  '    "list": "*", "send": "*", "history": "*", "metrics": "*",' \
	  '    "sched_list": "*",' \
	  '    "subscribe_group": "*", "watch_state": "*"' \
	  '  }' \
	  '}' > creds/acl.json
	@echo "CA + server cert written to creds/. Distribute creds/ca.crt to clients."

pki-client:
	@test -n "$(NAME)" || { echo "usage: make pki-client NAME=<client>"; exit 1; }
	@test -f creds/ca.key || { echo "run \`make pki-init\` first"; exit 1; }
	@chmod 700 creds
	umask 077 && openssl ecparam -name prime256v1 -genkey -noout -out creds/client-$(NAME).key
	openssl req -new -key creds/client-$(NAME).key -subj "/CN=$(NAME)" -out creds/client-$(NAME).csr
	openssl x509 -req -in creds/client-$(NAME).csr -CA creds/ca.crt -CAkey creds/ca.key \
	  -CAcreateserial -sha256 -days 825 -out creds/client-$(NAME).crt
	@rm -f creds/client-$(NAME).csr
	@chmod 600 creds/client-$(NAME).key
	@fp=$$(openssl x509 -in creds/client-$(NAME).crt -noout -fingerprint -sha256 \
	  | sed 's/.*=//; s/://g' | tr 'A-F' 'a-f'); \
	  grep -q "$$fp" creds/clients.allow 2>/dev/null || echo "$$fp $(NAME)" >> creds/clients.allow; \
	  echo "client cert creds/client-$(NAME).{crt,key} (fp $$fp) added to creds/clients.allow"; \
	  n=$$(awk -v n="$(NAME)" -v fp="$$fp" '$$1 !~ /^#/ && $$2 == n && $$1 != fp' creds/clients.allow | wc -l); \
	  [ "$$n" -eq 0 ] || echo "NOTE: $$n older certificate(s) of $(NAME) are STILL VALID: delete their lines in creds/clients.allow if this one replaces them"
	@tok=$$(openssl rand -hex 32); \
	  hash=$$(printf '%s' "$$tok" | sha256sum | cut -d' ' -f1); \
	  printf '%s' "$$tok" > creds/token-$(NAME); chmod 600 creds/token-$(NAME); \
	  [ -f creds/tokens.json ] || echo '{}' > creds/tokens.json; \
	  tmp=$$(mktemp); jq --arg n "$(NAME)" --arg h "$$hash" --arg r "$(ROLE)" \
	    '.[$$n]={hash:$$h, roles:($$r | split(",") | map(gsub("^\\s+|\\s+$$";"")) | map(select(. != "")))}' \
	    creds/tokens.json > $$tmp && mv $$tmp creds/tokens.json; \
	  echo "token written to creds/token-$(NAME); roles [$(ROLE)] registered in creds/tokens.json"

# --- Firecracker microVM runtime assets -------------------------------------
# Opt-in per group via config.json `"runtime": "firecracker"`. Assets land in
# fcassets/ (gitignored): the FC binary (firecracker, pinned in fetch-assets.sh),
# the guest kernel (kernel — built with CONFIG_TUN for L3 networking, pinned
# in build-kernel.sh), and the golden rootfs (rootfs — rebuild after editing
# sidecar/*.{sh,js} or fcguest/, since microVMs have no live bind mounts).
# The daemon opens /dev/kvm directly; it must be world-accessible because the
# jailed VMM runs as an unprivileged per-VM id (see checkKVM).
# Keyed on the REAL OUTPUTS, not on .build/ markers. Two reasons, both from
# the wizard no longer building anything:
#
#   - `make setup` now depends on `assets`, so these must be no-ops on a
#     provisioned machine. `firecracker` was phony and rebuilt every time,
#     which only went unnoticed while the wizard's presence-check gated it.
#   - a missing artifact makes the wizard say "run `make kernel`". With a
#     marker file that survives the asset it names, make would answer
#     "nothing to be done" and the operator would be stuck in a loop.
#
# The tradeoff is that a build script newer than the asset it produced now
# rebuilds, where a stale marker would have stayed quiet. That is make being
# right: the asset really is out of date.
$(FCASSETS)/firecracker: fcguest/build-firecracker.sh fcguest/firecracker/Cargo.lock
	./fcguest/build-firecracker.sh

firecracker: $(FCASSETS)/firecracker

$(FCASSETS)/vmlinux: fcguest/build-kernel.sh
	./fcguest/build-kernel.sh

kernel: $(FCASSETS)/vmlinux

# The guest binary's inputs include protocol/ — fcguest/go.mod `replace`s
# koto-protocol with ../protocol, so the generated pb code and the module
# metadata are compiled INTO fc-agent (audit 2026-09-11 L108). They were not
# listed here, so a protocol change rebuilt the host daemon (built fresh every
# `make host-run`) and left the cached rootfs.img alone: new microVMs booted
# a guest agent speaking the OLD contract while the daemon spoke the new one.
# For a wire-format fix that is a silently unfixed guest; for anything else it
# is a mismatch that surfaces as an unexplained runtime failure.
PROTOCOL_SRC := $(wildcard protocol/*.proto) $(wildcard protocol/pb/*.go) protocol/go.mod protocol/go.sum
FCGUEST_SRC := $(filter-out %_test.go,$(wildcard fcguest/*.go fcguest/picture/*.go)) fcguest/go.mod fcguest/go.sum fcguest/Dockerfile.rootfs $(SIDECAR_SRC) $(PROTOCOL_SRC)
$(FCASSETS)/rootfs.img: $(FCGUEST_SRC)
	./fcguest/build-rootfs.sh
	$(prune-dangling)

rootfs: $(FCASSETS)/rootfs.img

# guest.img: what koto needs INSIDE a group VM and nothing else (fc-agent,
# node + npm, the agent CLIs, static tmux, the sidecar scripts), mounted
# read-only at /opt/koto over the group's OCI image. Built only from pinned
# inputs and reproducible: same commit, same bytes. This is the released
# guest asset from 1.9.0; the monolithic rootfs above is kept buildable for
# one release as the image=koto-default / offline fallback (design.md).
GUEST_SRC := $(filter-out %_test.go,$(wildcard fcguest/*.go fcguest/picture/*.go)) fcguest/go.mod fcguest/go.sum \
  fcguest/Dockerfile.guest fcguest/build-guest.sh $(wildcard fcguest/guest/*) \
  $(wildcard fcguest/pi/install/*) fcguest/pi/models.minimax.json $(SIDECAR_SRC) $(PROTOCOL_SRC)
$(FCASSETS)/guest.img: $(GUEST_SRC)
	./fcguest/build-guest.sh
	$(prune-dangling)

guest: $(FCASSETS)/guest.img

assets: firecracker kernel guest

# clean is SAFE: stops the daemon and removes runtime droppings (logs,
# metrics, run/, build sentinels). Group workspaces — every agent's session
# history, prompt.md, and files — are untouched. The destructive wipe is
# clean-groups, split out after a `make clean` deleted five groups' state.
# run/fc holds per-VM droppings created by the JAILED firecracker processes,
# whose per-VM uids map to host subuids — the host user can't rm those
# directly (Permission denied). podman unshare re-enters the same subuid
# userns as root, which can. The daemon removes them on a graceful stop;
# the unshare here catches `podman rm -f` / crash leftovers.
clean: stop
	rm -rf metrics.jsonl proxy.log $(BUILD)
	podman unshare rm -rf run

# clean-groups PERMANENTLY DELETES all group state: groups/ (each group's
# workspace.img = sessions, prompts, files), groups.json (port allocations),
# schedules.json, and goals.json (both reference groups; wiping one without
# the others leaves orphans — a surviving `running` goal is re-driven by
# resumeGoalDrivers at the next daemon start, which respawns its deleted
# group as a fresh empty VM and burns iterations against a blank workspace,
# same failure shape that got schedules.json included here).
# Prompts for confirmation; FORCE=1 skips it for scripts.
clean-groups: stop
	@if [ "$(FORCE)" != "1" ]; then \
	  printf 'This PERMANENTLY deletes ALL group workspaces, sessions, schedules, and goals\n(groups/ + groups.json + schedules.json + goals.json). There is no undo.\nType "yes" to continue: '; \
	  read ans && [ "$$ans" = "yes" ] || { echo "aborted — nothing deleted"; exit 1; }; \
	fi
	rm -rf groups groups.json schedules.json goals.json

clean-creds:
	rm -rf creds
