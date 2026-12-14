#!/usr/bin/env bash
# e2e-readfile.sh: ReadFile returns a PNG the agent wrote in a group's guest
# /workspace, byte for byte, end to end, against an ISOLATED daemon (no live
# daemon, no :8443, no /var/lib/koto, nothing under /usr/local/bin or
# /opt/koto, no Firecracker).
#
#   guest:  fcguest TestReadFileE2EGuest, a static test binary in a throwaway
#           container whose /workspace is a fresh dir (the test group's
#           workspace). It writes /workspace/e2e/chart.png like an agent would
#           and serves fc-agent's real dispatch on <x>/agent.sock.
#   daemon: daemon TestReadFileE2E, a static test binary on the host: fresh
#           HERE/creds, production mTLS gRPC with the auth + ACL interceptors
#           on 127.0.0.1:<ephemeral>, a stand-in for Firecracker's hybrid vsock
#           socket that splices to agent.sock. Calls ReadFile as a non-admin
#           client and saves the bytes as <x>/got.png.
#   script: sha256 of the file on the host side of /workspace == sha256 of
#           got.png, and the daemon half's mime / refusal checks passed.
#
# Usage: scripts/e2e-readfile.sh [log file]
# Env:   CONTAINER (default podman), GO_IMAGE (default: the Makefile's pin),
#        E2E_GOCACHE optional module/build cache dir reused across runs.
# Exit 0 = pass (the log ends with "E2E PASS"), anything else = fail.
set -euo pipefail
REPO=$(cd "$(dirname "$0")/.." && pwd)
C=${CONTAINER:-podman}
IMG=${GO_IMAGE:-$(sed -n 's/^GO_IMAGE ?= //p' "$REPO/Makefile")}
[ -n "$IMG" ] || { echo "GO_IMAGE not found in Makefile" >&2; exit 2; }
LOG=${1:-/dev/null}
mkdir -p /workspace/.tmp
umask 077
WORK=$(mktemp -d /workspace/.tmp/e2erf.XXXXXX)
mkdir -p "$WORK/bin" "$WORK/x" "$WORK/ws"
chmod 0777 "$WORK/x" "$WORK/ws"
GNAME=e2erf-$$
cleanup() {
  "$C" rm -f "$GNAME" >/dev/null 2>&1 || true
  rm -rf "$WORK/bin"
}
trap cleanup EXIT
: >"$LOG"
say() { echo "[$(date +%H:%M:%S.%3N)] $*" | tee -a "$LOG"; }
die() { say "FAIL: $*"; exit 1; }
say "repo=$REPO ($(git -C "$REPO" rev-parse --short HEAD))"
say "work=$WORK image=$IMG"

gorun() { # gorun <cmd...>: in the pinned image, binaries to $WORK/bin
  local cache=()
  if [ -n "${E2E_GOCACHE:-}" ]; then
    mkdir -p "$E2E_GOCACHE/gomod" "$E2E_GOCACHE/gobuild"
    cache=(-v "$E2E_GOCACHE/gomod":/go/pkg/mod -v "$E2E_GOCACHE/gobuild":/root/.cache/go-build)
  fi
  "$C" run --rm --security-opt label=disable -v "$REPO":/src -v "$WORK/bin":/out -w /src "${cache[@]}" \
    -e GOWORK=/src/go.work -e GOFLAGS=-mod=readonly -e CGO_ENABLED=0 -e GOTOOLCHAIN=local \
    -e GOTELEMETRY=off ${GOPROXY:+-e GOPROXY="$GOPROXY"} "$IMG" "$@"
}

say "build 1/2: fcguest e2e test binary"
gorun sh -c 'cd fcguest && go test -c -o /out/guest-e2e.test .' 2>&1 | tee -a "$LOG"
say "build 2/2: daemon e2e test binary"
gorun sh -c 'cd daemon && go test -c -o /out/daemon-e2e.test .' 2>&1 | tee -a "$LOG"

say "start guest half (container, /workspace = $WORK/ws)"
"$C" run -d --name "$GNAME" --security-opt label=disable --network none \
  -v "$WORK/ws":/workspace -v "$WORK/x":/e2e -v "$WORK/bin/guest-e2e.test":/guest-e2e.test:ro \
  -e KOTO_READFILE_E2E_GUEST=1 "$IMG" \
  /guest-e2e.test -test.run '^TestReadFileE2EGuest$' -test.v -test.count=1 >/dev/null
for _ in $(seq 1 150); do
  [ -e "$WORK/x/guest.ready" ] && break
  sleep 0.2
done
[ -e "$WORK/x/guest.ready" ] || { "$C" logs "$GNAME" 2>&1 | tee -a "$LOG"; die "guest half never got ready"; }
HOSTSUM=$(sha256sum "$WORK/ws/e2e/chart.png" | cut -d' ' -f1)
say "host view of the workspace: e2e/chart.png sha256 $HOSTSUM ($(stat -c %s "$WORK/ws/e2e/chart.png") bytes)"

say "run daemon half (host, isolated)"
drc=0
( cd "$WORK" && TMPDIR=$WORK KOTO_READFILE_E2E=1 KOTO_READFILE_E2E_DIR=$WORK/x \
    "$WORK/bin/daemon-e2e.test" -test.run '^TestReadFileE2E$' -test.v -test.count=1 ) >"$WORK/daemon.log" 2>&1 || drc=$?
grep -E 'E2E|^(---|===|PASS|FAIL|ok)' "$WORK/daemon.log" | tee -a "$LOG" || true
touch "$WORK/x/daemon.done"
grc=$("$C" wait "$GNAME")
"$C" logs "$GNAME" 2>&1 | grep -E 'E2E|^(---|PASS|FAIL)' | tee -a "$LOG" || true
[ "$drc" = 0 ] || die "daemon half rc=$drc (full log $WORK/daemon.log)"
[ "$grc" = 0 ] || die "guest half rc=$grc"
[ -s "$WORK/x/got.png" ] || die "no got.png"
GOTSUM=$(sha256sum "$WORK/x/got.png" | cut -d' ' -f1)
say "ReadFile bytes: sha256 $GOTSUM"
[ "$GOTSUM" = "$HOSTSUM" ] || die "sha256 mismatch: host $HOSTSUM, ReadFile $GOTSUM"
grep -q 'mime=image/png' "$WORK/daemon.log" || die "daemon log lacks mime=image/png"
say "E2E PASS: ReadFile returned image/png, sha256 identical to the file in the workspace"
