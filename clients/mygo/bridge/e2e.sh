#!/usr/bin/env bash
# e2e.sh: koto-web end to end against an ISOLATED daemon (no live daemon, no
# :8443, no /var/lib/koto, nothing installed under /usr/local/bin or
# /opt/koto, no VM). Pattern of scripts/e2e-ctx-bar.sh.
#
#   daemon: TestBridgeE2E (e2e/daemon_half_test.go.txt), copied into a SCRATCH
#           copy of this tree (git archive of HEAD, under the work dir) and
#           built there as a static daemon test binary; daemon/ itself is
#           never edited. Fresh creds, production mTLS gRPC on
#           127.0.0.1:<ephemeral>; every Send plays one turn through the
#           daemon's real turn sink (stream, done, usage, turn_end).
#   bridge: the real koto-web binary built from this module (GOWORK=off),
#           -addr 127.0.0.1:<random port>, creds from the daemon's env.
#   client: e2e/client, a Go WebSocket client: auth gate, list, sub + send,
#           history. It prints CLIENT PASS when every check holds.
#
# Usage: clients/mygo/bridge/e2e.sh [log file]
# Env:   CONTAINER (default podman), GO_IMAGE (default: the Makefile's pin),
#        GOMODCACHE_HOST / GOCACHE_HOST (default /workspace/.cache/go-mygo/...)
# Exit 0 = pass (the log ends with "E2E PASS"), anything else = fail.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/../../.." && pwd)
C=${CONTAINER:-podman}
IMG=${GO_IMAGE:-$(sed -n 's/^GO_IMAGE ?= //p' "$REPO/Makefile")}
[ -n "$IMG" ] || { echo "GO_IMAGE not found in Makefile" >&2; exit 2; }
MOD=${GOMODCACHE_HOST:-/workspace/.cache/go-mygo/mod}
BUILD=${GOCACHE_HOST:-/workspace/.cache/go-mygo/build}
LOG=${1:-/dev/null}
mkdir -p /workspace/.tmp "$MOD" "$BUILD"
umask 077
WORK=$(mktemp -d /workspace/.tmp/e2eweb.XXXXXX)
mkdir -p "$WORK/bin" "$WORK/x" "$WORK/tree" "$WORK/static"
DPID= BPID=
cleanup() {
  [ -z "$BPID" ] || kill "$BPID" 2>/dev/null || true
  [ -z "$DPID" ] || kill "$DPID" 2>/dev/null || true
  rm -f "$WORK/x/daemon.env" "$WORK/bridge.out"
  rm -rf "$WORK/bin" "$WORK/tree"
}
trap cleanup EXIT
: >"$LOG"
say() { echo "[$(date +%H:%M:%S.%3N)] $*" | tee -a "$LOG"; }
die() { say "FAIL: $*"; exit 1; }
say "repo=$REPO ($(git -C "$REPO" rev-parse --short HEAD))"
say "work=$WORK image=$IMG"

gorun() { # gorun <src dir> <workdir in /src> <gowork> <cmd...>
  local src=$1 wd=$2 gw=$3; shift 3
  "$C" run --rm --security-opt label=disable -v "$src":/src -v "$WORK/bin":/out -w "/src/$wd" \
    -v "$MOD":/go/pkg/mod -v "$BUILD":/root/.cache/go-build \
    -e GOWORK="$gw" -e GOFLAGS=-mod=readonly -e CGO_ENABLED=0 -e GOTOOLCHAIN=local \
    -e GOTELEMETRY=off ${GOPROXY:+-e GOPROXY="$GOPROXY"} "$IMG" "$@"
}

say "scratch tree: git archive HEAD + daemon half test"
git -C "$REPO" archive HEAD go.work Makefile daemon protocol fcguest tui tools | tar -x -C "$WORK/tree"
cp "$HERE/e2e/daemon_half_test.go.txt" "$WORK/tree/daemon/bridge_e2e_test.go"
say "build 1/3: daemon e2e test binary (scratch tree)"
gorun "$WORK/tree" daemon /src/go.work go test -c -o /out/daemon-e2e.test . 2>&1 | tee -a "$LOG"
say "build 2/3: koto-web (this module, GOWORK=off)"
gorun "$REPO" clients/mygo/bridge off go build -trimpath -o /out/koto-web . 2>&1 | tee -a "$LOG"
say "build 3/3: e2e ws client (GOWORK=off)"
gorun "$REPO" clients/mygo/bridge off go build -trimpath -o /out/e2e-client ./e2e/client 2>&1 | tee -a "$LOG"
rm -rf "$WORK/tree"

X=$WORK/x
say "start daemon half (host, isolated)"
( cd "$WORK" && TMPDIR=$WORK KOTO_BRIDGE_E2E=1 KOTO_BRIDGE_DIR=$X \
    exec "$WORK/bin/daemon-e2e.test" -test.run '^TestBridgeE2E$' -test.v -test.count=1 -test.timeout 10m \
) >"$WORK/daemon.log" 2>&1 &
DPID=$!
i=0
while [ ! -e "$X/daemon.ready" ]; do
  i=$((i + 1))
  [ "$i" -le 1200 ] || die "daemon half never ready (see $WORK/daemon.log)"
  kill -0 "$DPID" 2>/dev/null || { cat "$WORK/daemon.log" >>"$LOG"; die "daemon half exited early"; }
  sleep 0.1
done

PORT=$((20000 + RANDOM % 20000))
say "daemon ready; refusing check, then koto-web on 127.0.0.1:$PORT"
rc=0; "$WORK/bin/koto-web" -addr "0.0.0.0:$PORT" >"$WORK/refuse.log" 2>&1 || rc=$?
[ "$rc" -ne 0 ] && grep -q 'loopback' "$WORK/refuse.log" || die "-addr 0.0.0.0 was not refused (rc=$rc)"
say "  ok   -addr 0.0.0.0:$PORT refused (rc=$rc)"
echo '<!doctype html><title>koto-web e2e</title>' >"$WORK/static/index.html"
( . "$X/daemon.env" && exec "$WORK/bin/koto-web" -addr "127.0.0.1:$PORT" -static "$WORK/static" -creds "$WORK/none" \
) >"$WORK/bridge.out" 2>"$WORK/bridge.log" & # stdout has the code, stderr is the log
BPID=$!
CODE=
for _ in $(seq 1 100); do
  CODE=$(sed -n 's/^koto-web login code.*: \([0-9a-f]*\)$/\1/p' "$WORK/bridge.out" | head -n 1)
  [ -z "$CODE" ] || break
  kill -0 "$BPID" 2>/dev/null || { cat "$WORK/bridge.log" >>"$LOG"; die "koto-web exited early"; }
  sleep 0.1
done
[ -n "$CODE" ] || die "no login code on koto-web stdout"
[ "${#CODE}" -eq 6 ] || die "the login code has ${#CODE} characters, want 6"
say "  ok   6 character login code printed on stdout"
for _ in $(seq 1 50); do curl -fsS -o /dev/null "http://127.0.0.1:$PORT/" 2>/dev/null && break; sleep 0.1; done

say "client: auth gate, list, sub + send, history"
crc=0; "$WORK/bin/e2e-client" -base "http://127.0.0.1:$PORT" -code "$CODE" -group tg -session web \
  >"$WORK/client.log" 2>&1 || crc=$?
sed "s/$CODE/<code>/g" "$WORK/client.log" | tee -a "$LOG"

: >"$X/client.done"
drc=0; wait "$DPID" || drc=$?; DPID=
kill "$BPID" 2>/dev/null || true; wait "$BPID" 2>/dev/null || true; BPID=
say "---- daemon half log"
grep -v 'KOTO_TOKEN' "$WORK/daemon.log" >>"$LOG" || true
say "---- koto-web log"
! grep -qF "$CODE" "$WORK/bridge.log" || die "the login code is in the koto-web log"
cat "$WORK/bridge.log" >>"$LOG"
[ "$drc" -eq 0 ] || die "daemon half rc=$drc"
[ "$crc" -eq 0 ] || die "client rc=$crc"
grep -q '^CLIENT PASS$' "$WORK/client.log" || die "client did not print CLIENT PASS"
say "E2E PASS"
