#!/usr/bin/env bash
# e2e-ctx-bar.sh: the TUI's ctx chip follows the SESSION on screen, at once,
# end to end, against an ISOLATED daemon (no live daemon, no :8443, no
# /var/lib/koto, nothing installed under /usr/local/bin or /opt/koto, no VM).
#
#   daemon: daemon TestCtxBarE2E, a static test binary on the host: fresh
#           HERE/creds, production mTLS gRPC on 127.0.0.1:<ephemeral>. Group
#           peer has two chat sessions whose last provider call differs:
#           default 20k context tokens (10%), lab 120k (60%), each reported on
#           that session's own turn stream through the daemon's real turn
#           sink, plus the proxy's per-group records (lab's last).
#   client: the real koto-tui binary (static, built here) in a detached tmux
#           on its own -L socket, CTX_WINDOW=200000. The script switches with
#           the real input (/sw, /session typed + Enter), captures the pane
#           within 1s of each switch and asserts the ctx chip shows the value
#           of the session now on screen: both directions, 3 round trips.
#
# Usage: scripts/e2e-ctx-bar.sh [log file]
# Env:   CONTAINER (default podman), GO_IMAGE (default: the Makefile's pin),
#        E2E_TARGET  source tree whose daemon + TUI are under test (default:
#                    this repo). A foreign target gets daemon/ctxbar_e2e_test.go
#                    copied in (use a scratch worktree): that is how
#                    origin/develop is checked.
#        E2E_OUT     where captures/ and the per-part logs go (default: a
#                    fresh dir under /workspace/.tmp, printed).
#        E2E_GOCACHE optional module/build cache dir reused across runs.
# Exit 0 = pass (the log ends with "E2E PASS"), anything else = fail.
set -euo pipefail
REPO=$(cd "$(dirname "$0")/.." && pwd)
TARGET=$(cd "${E2E_TARGET:-$REPO}" && pwd)
C=${CONTAINER:-podman}
IMG=${GO_IMAGE:-$(sed -n 's/^GO_IMAGE ?= //p' "$REPO/Makefile")}
[ -n "$IMG" ] || { echo "GO_IMAGE not found in Makefile" >&2; exit 2; }
LOG=${1:-/dev/null}
TMUX_BIN=${TMUX_BIN:-$(command -v tmux || echo /opt/koto/bin/tmux)}
mkdir -p /workspace/.tmp
umask 077
WORK=$(mktemp -d /workspace/.tmp/e2ecb.XXXXXX)
OUT=${E2E_OUT:-$WORK/out}
mkdir -p "$OUT/captures" "$WORK/bin" "$WORK/x" "$WORK/home"
SOCK=e2ecb-$$
DPID=
cleanup() {
  "$TMUX_BIN" -L "$SOCK" kill-server 2>/dev/null || true
  [ -z "$DPID" ] || kill "$DPID" 2>/dev/null || true
  rm -f "$WORK/x/daemon.env"
  rm -rf "$WORK/bin" "$WORK/home"
}
trap cleanup EXIT
: >"$LOG"
say() { echo "[$(date +%H:%M:%S.%3N)] $*" | tee -a "$LOG"; }
die() { say "FAIL: $*"; exit 1; }
say "repo=$REPO ($(git -C "$REPO" rev-parse --short HEAD))"
say "target=$TARGET ($(git -C "$TARGET" rev-parse --short HEAD 2>/dev/null || echo '?'))"
say "work=$WORK out=$OUT image=$IMG"

gorun() { # gorun <src tree> <cmd...>: in the pinned image, binaries to $WORK/bin
  local src=$1; shift
  local cache=()
  if [ -n "${E2E_GOCACHE:-}" ]; then
    mkdir -p "$E2E_GOCACHE/gomod" "$E2E_GOCACHE/gobuild"
    cache=(-v "$E2E_GOCACHE/gomod":/go/pkg/mod -v "$E2E_GOCACHE/gobuild":/root/.cache/go-build)
  fi
  "$C" run --rm --security-opt label=disable -v "$src":/src -v "$WORK/bin":/out -w /src "${cache[@]}" \
    -e GOWORK=/src/go.work -e GOFLAGS=-mod=readonly -e CGO_ENABLED=0 -e GOTOOLCHAIN=local \
    -e GOTELEMETRY=off ${GOPROXY:+-e GOPROXY="$GOPROXY"} ${E2E_PODMAN_OPTS:-} "$IMG" "$@"
}

if [ "$TARGET" != "$REPO" ]; then
  cp "$REPO/daemon/ctxbar_e2e_test.go" "$TARGET/daemon/"
  say "copied daemon/ctxbar_e2e_test.go into the target tree"
fi
say "build 1/2: koto-tui (target)"
gorun "$TARGET" sh -c 'cd tui && go build -trimpath -o /out/koto-tui .' 2>&1 | tee -a "$LOG"
say "build 2/2: daemon e2e test binary (target)"
gorun "$TARGET" sh -c 'cd daemon && go test -c -o /out/daemon-e2e.test .' 2>&1 | tee -a "$LOG"

X=$WORK/x
say "start daemon half (host, isolated)"
( cd "$WORK" && TMPDIR=$WORK KOTO_CTXBAR_E2E=1 KOTO_CTXBAR_DIR=$X \
    exec "$WORK/bin/daemon-e2e.test" -test.run '^TestCtxBarE2E$' -test.v -test.count=1 -test.timeout 10m \
) >"$OUT/daemon.log" 2>&1 &
DPID=$!
i=0
while [ ! -e "$X/daemon.ready" ]; do
  i=$((i + 1))
  [ "$i" -le 1200 ] || die "daemon half never ready (see $OUT/daemon.log)"
  kill -0 "$DPID" 2>/dev/null || { cat "$OUT/daemon.log" >>"$LOG"; die "daemon half exited early"; }
  sleep 0.1
done
say "daemon ready; start real koto-tui in tmux -L $SOCK"
"$TMUX_BIN" -L "$SOCK" -f /dev/null new-session -d -x 160 -y 45 -s tui \
  "cd '$WORK' && . '$X/daemon.env' && HOME='$WORK/home' TERM=xterm-256color CTX_WINDOW=200000 exec '$WORK/bin/koto-tui'"

cap() { "$TMUX_BIN" -L "$SOCK" capture-pane -p -t tui; }
# chip <file>: the ctx chip's percentage in a capture ("" when blank).
chip() { LC_ALL=C grep -o 'ctx [^%]\{0,60\}%' "$1" | head -n 1 | LC_ALL=C grep -o '[0-9][0-9]*%$' || true; }
now_ms() { date +%s%3N; }
treeshown() { cap >"$WORK/pane"; grep -q "agents (esc back)" "$WORK/pane"; }

sleep 3 # first frames + state snapshot
cap >"$OUT/captures/00-start.txt"
if treeshown; then "$TMUX_BIN" -L "$SOCK" send-keys -t tui Escape; sleep 0.3; fi

n=0 bad=0
# switch <label> <typed command> <want>: type the command, press Enter,
# capture within 1s and assert the chip.
switch() {
  local label=$1 cmd=$2 want=$3 f t0 t1 got
  n=$((n + 1))
  f=$(printf '%s/captures/%02d-%s.txt' "$OUT" "$n" "$label")
  "$TMUX_BIN" -L "$SOCK" send-keys -t tui -l "$cmd"
  sleep 0.2
  t0=$(now_ms)
  "$TMUX_BIN" -L "$SOCK" send-keys -t tui Enter
  sleep 0.6
  cap >"$f"
  t1=$(now_ms)
  got=$(chip "$f")
  if [ $((t1 - t0)) -ge 1000 ]; then
    say "  FAIL #$n $label: capture took $((t1 - t0))ms after Enter (>=1s)"; bad=1
  elif [ "$got" != "$want" ]; then
    say "  FAIL #$n $label ($cmd): ctx chip [$got] $((t1 - t0))ms after the switch, want [$want]"; bad=1
  else
    say "  ok   #$n $label ($cmd): ctx chip [$got] $((t1 - t0))ms after the switch"
  fi
  LC_ALL=C grep -m1 'ctx ' "$f" | tee -a "$LOG" >/dev/null || true
  # Settle well past the poll, so the next switch starts from a held value
  # (a late poll answer for the old session must not paint the new one).
  sleep 1.5
}

# kswitch <label> <filter> <want>: the real ctrl+o jump keybinding (fuzzy
# group/session picker): ctrl+o, type the filter, Enter on the top match,
# capture within 1s and assert the chip.
kswitch() {
  local label=$1 filt=$2 want=$3 f t0 t1 got
  n=$((n + 1))
  f=$(printf '%s/captures/%02d-%s.txt' "$OUT" "$n" "$label")
  "$TMUX_BIN" -L "$SOCK" send-keys -t tui C-o
  sleep 0.3
  "$TMUX_BIN" -L "$SOCK" send-keys -t tui -l "$filt"
  sleep 0.3
  cap >"${f%.txt}-picker.txt"
  t0=$(now_ms)
  "$TMUX_BIN" -L "$SOCK" send-keys -t tui Enter
  sleep 0.6
  cap >"$f"
  t1=$(now_ms)
  got=$(chip "$f")
  if [ $((t1 - t0)) -ge 1000 ]; then
    say "  FAIL #$n $label: capture took $((t1 - t0))ms after Enter (>=1s)"; bad=1
  elif [ "$got" != "$want" ]; then
    say "  FAIL #$n $label (ctrl+o $filt): ctx chip [$got] $((t1 - t0))ms after the switch, want [$want]"; bad=1
  else
    say "  ok   #$n $label (ctrl+o $filt): ctx chip [$got] $((t1 - t0))ms after the switch"
  fi
  LC_ALL=C grep -m1 'ctx ' "$f" | tee -a "$LOG" >/dev/null || true
  sleep 1.5
}

switch to-peer   "/sw peer"         10%
switch to-lab    "/session lab"     60%
switch to-def    "/session default" 10%
switch to-lab    "/session lab"     60%
switch to-def    "/session default" 10%
switch to-lab    "/session lab"     60%
switch to-def    "/session default" 10%
# Same switches through the real ctrl+o jump keybinding, 2 round trips.
kswitch key-lab "peer:lab" 60%
kswitch key-def "peer"     10%
kswitch key-lab "peer:lab" 60%
kswitch key-def "peer"     10%
# After a full poll period the chip must still be the session's own value.
sleep 6
cap >"$OUT/captures/99-after-poll.txt"
got=$(chip "$OUT/captures/99-after-poll.txt")
if [ "$got" != "10%" ]; then say "  FAIL after a poll on default: chip [$got], want [10%]"; bad=1
else say "  ok   after a poll on default: chip [$got]"; fi

: >"$X/tui.done"
rc=0; wait "$DPID" || rc=$?; DPID=
cat "$OUT/daemon.log" >>"$LOG"
[ "$rc" -eq 0 ] || die "daemon half rc=$rc (see above)"
[ "$bad" -eq 0 ] || die "the ctx chip did not follow the session on screen (captures: $OUT/captures)"
say "E2E PASS"
