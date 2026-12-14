#!/usr/bin/env bash
# e2e-goal-tree.sh: goals nest under the session that set them, end to end,
# against an ISOLATED daemon (no live daemon, no :8443, no /var/lib/koto,
# nothing installed under /usr/local/bin or /opt/koto, no VM needed).
#
#   guest:  fcguest's real ctl forwarders (fcguest TestGoalTreeE2EGuest, in
#           the pinned GO_IMAGE container): per-session endpoints
#           ctl.d/default + ctl.d/lab and the legacy shared ctl, dialing the
#           daemon's ctl socket. Lines: goal_set with NO session field via
#           both endpoints, via legacy ctl with and without "session":"lab",
#           and one whose JSON session disagrees with its endpoint (must be
#           refused).
#   daemon: daemon TestGoalTreeE2E, a static test binary on the host: fresh
#           HERE/creds, production mTLS gRPC on 127.0.0.1:<ephemeral>, the
#           real guest ctl handler (fcCtlConn) and the real goal driver; only
#           the agent turns are a stub that holds each run until captured.
#   client: the real koto-tui binary (static, built here) in a detached tmux
#           on its own -L socket. The script unfolds the tree, captures the
#           pane and asserts every goal row (worker, then judge) sits one
#           level under its origin session row: default for epdef/lgdef,
#           lab for eplab/lglab. The daemon half then asserts each finished
#           handoff turn landed in that same origin session.
#
# Usage: scripts/e2e-goal-tree.sh [log file]
# Env:   CONTAINER (default podman), GO_IMAGE (default: the Makefile's pin),
#        E2E_TARGET  source tree whose daemon + TUI are under test (default:
#                    this repo). The guest half is always built from this
#                    repo: it plays the guest image. A foreign target gets
#                    daemon/goaltree_e2e_test.go copied in (use a scratch
#                    worktree), which is how an older head is checked.
#        E2E_OUT     where captures/ and the per-part logs go (default: a
#                    fresh dir under /workspace/.tmp, printed).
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
WORK=$(mktemp -d /workspace/.tmp/e2egt.XXXXXX)
OUT=${E2E_OUT:-$WORK/out}
mkdir -p "$OUT/captures" "$WORK/bin" "$WORK/x" "$WORK/home"
chmod 755 "$WORK" "$WORK/x"
SOCK=e2egt-$$
DPID= GPID=
cleanup() {
  "$TMUX_BIN" -L "$SOCK" kill-server 2>/dev/null || true
  [ -z "$DPID" ] || kill "$DPID" 2>/dev/null || true
  [ -z "$GPID" ] || kill "$GPID" 2>/dev/null || true
  rm -f "$WORK/x/daemon.env"
  rm -rf "$WORK/bin" "$WORK/home"
}
trap cleanup EXIT
: >"$LOG"
say() { echo "[$(date +%H:%M:%S)] $*" | tee -a "$LOG"; }
die() { say "FAIL: $*"; exit 1; }
say "repo=$REPO ($(git -C "$REPO" rev-parse --short HEAD))"
say "target=$TARGET ($(git -C "$TARGET" rev-parse --short HEAD 2>/dev/null || echo '?'))"
say "work=$WORK out=$OUT image=$IMG"

gorun() { # gorun <src tree> <cmd...>: in the pinned image, binaries to $WORK/bin
  local src=$1; shift
  local cache=()
  if [ -n "${E2E_GOCACHE:-}" ]; then # optional: reuse a module/build cache across runs
    mkdir -p "$E2E_GOCACHE/gomod" "$E2E_GOCACHE/gobuild"
    cache=(-v "$E2E_GOCACHE/gomod":/go/pkg/mod -v "$E2E_GOCACHE/gobuild":/root/.cache/go-build)
  fi
  "$C" run --rm --security-opt label=disable -v "$src":/src -v "$WORK/bin":/out -w /src "${cache[@]}" \
    -e GOWORK=/src/go.work -e GOFLAGS=-mod=readonly -e CGO_ENABLED=0 -e GOTOOLCHAIN=local \
    -e GOTELEMETRY=off ${GOPROXY:+-e GOPROXY="$GOPROXY"} ${E2E_PODMAN_OPTS:-} "$IMG" "$@"
}

if [ "$TARGET" != "$REPO" ]; then
  cp "$REPO/daemon/goaltree_e2e_test.go" "$TARGET/daemon/"
  say "copied daemon/goaltree_e2e_test.go into the target tree"
fi
say "build 1/3: koto-tui (target)"
gorun "$TARGET" sh -c 'cd tui && go build -trimpath -o /out/koto-tui .' 2>&1 | tee -a "$LOG"
say "build 2/3: daemon e2e test binary (target)"
gorun "$TARGET" sh -c 'cd daemon && go test -c -o /out/daemon-e2e.test .' 2>&1 | tee -a "$LOG"
say "build 3/3: guest e2e test binary (this repo)"
gorun "$REPO" sh -c 'cd fcguest && go test -c -o /out/guest-e2e.test .' 2>&1 | tee -a "$LOG"

X=$WORK/x
say "start daemon half (host, isolated)"
( cd "$WORK" && TMPDIR=$WORK KOTO_GOALTREE_E2E=1 KOTO_GOALTREE_DIR=$X \
    exec "$WORK/bin/daemon-e2e.test" -test.run '^TestGoalTreeE2E$' -test.v -test.count=1 -test.timeout 10m \
) >"$OUT/daemon.log" 2>&1 &
DPID=$!
say "start guest half (container, fcguest ctl forwarders)"
"$C" run --rm --security-opt label=disable -v "$X":"$X" -v "$WORK/bin":/e2e:ro \
  -e KOTO_GOALTREE_E2E=1 -e KOTO_GOALTREE_DIR="$X" ${E2E_PODMAN_OPTS:-} "$IMG" \
  /e2e/guest-e2e.test -test.run '^TestGoalTreeE2EGuest$' -test.v -test.count=1 >"$OUT/guest.log" 2>&1 &
GPID=$!

await() { # await <file> <seconds>
  local i=0
  while [ ! -e "$X/$1" ]; do
    i=$((i + 1))
    [ "$i" -le $(($2 * 10)) ] || return 1
    if ! kill -0 "$DPID" 2>/dev/null; then return 1; fi
    sleep 0.1
  done
}
await daemon.ready 120 || die "daemon half never ready (see $OUT/daemon.log)"
say "daemon ready; start real koto-tui in tmux -L $SOCK"
"$TMUX_BIN" -L "$SOCK" -f /dev/null new-session -d -x 150 -y 50 -s tui \
  "cd '$WORK' && . '$X/daemon.env' && HOME='$WORK/home' TERM=xterm-256color exec '$WORK/bin/koto-tui'"

cap() { "$TMUX_BIN" -L "$SOCK" capture-pane -p -t tui; }
key() { "$TMUX_BIN" -L "$SOCK" send-keys -t tui "$@"; sleep 0.4; }
treeshown() { cap >"$WORK/pane"; grep -q "agents (esc back)" "$WORK/pane"; }
stage() { # stage <n>: wait for the daemon's mark, navigate, capture
  await "stage$1.ready" 120 || die "daemon never reached stage $1 (see $OUT/daemon.log)"
  sleep 2.5 # one state tick (1s) plus render
  cap >"$OUT/captures/stage$1-before-nav.txt"
  if treeshown; then key Escape; fi # tree has focus: leave it for the input
  key -l "/sw peer"; key Enter
  key -l "/session goal-epdef"; key Enter
  key -l "/session goal-eplab"; key Enter
  sleep 1.5
  if ! treeshown; then key Escape; fi # back to the tree
  sleep 1
  cap >"$OUT/captures/stage$1.txt"
  say "stage $1 pane:"; tee -a "$LOG" <"$OUT/captures/stage$1.txt" >/dev/null
}
# tree <capture>: the tree rows as "<column> <name>", one per line. The tree
# is the left pane; the glyphs are folded to ASCII so a byte column is a
# display column. The name is the first plain word after the branch glyph
# (status/nerdfont icons are skipped).
tree() {
  sed 's/│/|/g;s/├/+/g;s/└/+/g;s/─/-/g' "$1" | awk '{
    p = index($0, "+-"); if (p == 0 || p > 30) next
    n = split(substr($0, p + 2), a, " ")
    for (i = 1; i <= n; i++) if (a[i] ~ /^[A-Za-z0-9][A-Za-z0-9_-]*$/) { print p, a[i]; break }
  }'
}
# assert_tree <stage>: every goal row (worker, and from stage 2 the judge
# "<name>-j..." row) is exactly one level under its origin session row, and
# that session row sits directly under the peer group row.
assert_tree() {
  local st=$1 cap="$OUT/captures/stage$1.txt" rows="$OUT/captures/stage$1-tree.txt" bad=0
  tree "$cap" >"$rows"
  say "stage $st tree rows (column name):"; tee -a "$LOG" <"$rows" >/dev/null
  local spec name origin kind pat
  for spec in epdef:default eplab:lab lgdef:default lglab:lab; do
    name=${spec%%:*} origin=${spec#*:}
    for kind in worker judge; do
      [ "$kind" = worker ] && pat="^$name\$" || pat="^$name-j"
      [ "$kind" = judge ] && [ "$st" -lt 2 ] && continue
      local res
      res=$(awk -v pat="$pat" '
        { col[NR] = $1; nm[NR] = $2 }
        END {
          for (i = 1; i <= NR; i++) if (nm[i] ~ pat) { hit = i; break }
          if (!hit) { print "MISSING"; exit }
          for (j = hit - 1; j >= 1; j--) if (col[j] < col[hit]) { par = j; break }
          if (!par) { print "TOPLEVEL " col[hit]; exit }
          for (k = par - 1; k >= 1; k--) if (col[k] < col[par]) { gp = k; break }
          print nm[hit], col[hit], (par ? nm[par] : "-"), col[par], (gp ? nm[gp] : "-")
        }' "$rows")
      set -- $res
      if [ "${1:-}" = MISSING ] || [ "${1:-}" = TOPLEVEL ] || [ "$3" != "$origin" ] || [ "${5:-}" != peer ]; then
        say "  FAIL stage $st: $kind row of goal $name: got [$res], want parent=$origin grandparent=peer"
        bad=1
      else
        say "  ok   stage $st: $kind row $1 (col $2) under $3 (col $4) under $5"
      fi
    done
  done
  if awk '$2 ~ /^mism/ { f = 1 } END { exit !f }' "$rows"; then
    say "  FAIL stage $st: the refused goal (mism) has a tree row"; bad=1
  fi
  [ "$bad" -eq 0 ] || die "stage $st: goal rows not nested under their origin session (pane: $cap)"
}
stage 1
assert_tree 1
: >"$X/stage1.captured"
stage 2
assert_tree 2
: >"$X/stage2.captured"

say "wait for the daemon half (handoffs)"
rc=0; wait "$DPID" || rc=$?; DPID=
cat "$OUT/daemon.log" >>"$LOG"
grc=0; wait "$GPID" || grc=$?; GPID=
cat "$OUT/guest.log" >>"$LOG"
[ "$grc" -eq 0 ] || die "guest half rc=$grc"
[ "$rc" -eq 0 ] && [ -e "$X/daemon.pass" ] || die "daemon half rc=$rc (handoff/origin assertions, see above)"
cp "$X/handoffs.txt" "$OUT/captures/handoffs.txt"
say "handoffs:"; tee -a "$LOG" <"$X/handoffs.txt" >/dev/null
say "E2E PASS"
