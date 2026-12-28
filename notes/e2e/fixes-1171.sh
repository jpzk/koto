#!/bin/bash
# fixes-1171.sh: end-to-end regression run for the fixes merged via #206 and #207.
#
# Builds the daemon, guest agent and TUI binaries from the current checkout,
# then runs the regression tests for each fix inside a pinned Go container
# with no network. Prints one "PASS <id>" line per fix and exits non-zero on
# the first failure.
#
# Env:
#   KOTO_E2E_GOMODCACHE  pre-populated Go module cache (default: <repo>/.e2e/gomod)
#   KOTO_E2E_GOCACHE     Go build cache (default: <repo>/.e2e/gocache)
#   KOTO_E2E_NETWORK     podman network mode (default: none; set to an egress
#                        mode only to populate an empty module cache)
#   KOTO_E2E_RUNTIME     container runtime (default: podman)
#   KOTO_E2E_OUT         binaries and per-fix test logs (default: <repo>/.e2e/out)
#
# Everything is written under the repo checkout and the cache dirs. Nothing
# binds host ports or touches an installed koto.
set -euo pipefail

IMG=docker.io/library/golang@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d
ROOT=$(git -C "$(dirname "$0")" rev-parse --show-toplevel)
RT=${KOTO_E2E_RUNTIME:-podman}
NET=${KOTO_E2E_NETWORK:-none}
GOMOD=${KOTO_E2E_GOMODCACHE:-$ROOT/.e2e/gomod}
GOC=${KOTO_E2E_GOCACHE:-$ROOT/.e2e/gocache}
OUT=${KOTO_E2E_OUT:-$ROOT/.e2e/out}
mkdir -p "$GOMOD" "$GOC" "$OUT"

log() { echo "[$(date +%H:%M:%S)] $*"; }

# gorun <module dir> <shell snippet>: run inside the pinned toolchain.
gorun() {
  local mod=$1 cmd=$2
  "$RT" run --rm --network="$NET" \
    -v "$ROOT":/src:Z -v "$GOMOD":/gomod:Z -v "$GOC":/gocache:Z -v "$OUT":/out:Z \
    -e GOMODCACHE=/gomod -e GOCACHE=/gocache -e GOFLAGS=-mod=readonly \
    -e GOTOOLCHAIN=local -e CGO_ENABLED=0 \
    -w "/src/$mod" "$IMG" sh -c "set -e; $cmd"
}

# check <id> <module dir> <test name>...: run exactly these tests and require
# a "--- PASS" line for every one of them (a regex matching nothing fails).
check() {
  local id=$1 mod=$2; shift 2
  local re tlog rc t
  re="^($(IFS='|'; echo "$*"))\$"
  tlog="$OUT/$id.log"
  log "$id: go test -run '$re' ($mod)"
  rc=0
  gorun "$mod" "go test -count=1 -v -run '$re' ." >"$tlog" 2>&1 || rc=$?
  if [ "$rc" -ne 0 ]; then
    cat "$tlog"
    echo "FAIL $id (go test rc=$rc)"
    exit 1
  fi
  for t in "$@"; do
    if ! grep -q -- "^--- PASS: $t " "$tlog"; then
      cat "$tlog"
      echo "FAIL $id ($t did not run or did not pass)"
      exit 1
    fi
  done
  grep -E -- '^(=== RUN|--- (PASS|FAIL|SKIP)|ok |FAIL)' "$tlog" | grep -E -- '^(--- |ok )' || true
  if grep -q -- '^--- SKIP' "$tlog"; then
    echo "FAIL $id (a required test was skipped)"
    exit 1
  fi
  echo "PASS $id"
}

log "checkout $(git -C "$ROOT" rev-parse HEAD) dirty=$(git -C "$ROOT" status --porcelain --untracked-files=no | wc -l)"
log "runtime $RT image $IMG network $NET"

# Real binaries: every fixed component has to build from this checkout.
log "build: daemon, fcguest, tui"
gorun daemon  'go version; go build -o /out/kotod .'
gorun fcguest 'go build -o /out/fc-agent .'
gorun tui     'go build -o /out/koto-tui .'
for b in kotod fc-agent koto-tui; do
  test -s "$OUT/$b" || { echo "FAIL build ($b missing)"; exit 1; }
done
log "build ok"

# F6: OpenAI token refresh is not cancelled when the guest disconnects.
check F6 daemon TestOpenAIRefreshSurvivesCallerCancel TestOpenAIRefreshJoinerSurvivesFirstCallerCancel

# F1: unpriced or ambiguous model names still count against a USD cap.
check F1 daemon TestBudgetUSDCapChargesUnpricedModels TestBudgetUSDCapFillsUnpricedTokenTypes \
  TestBudgetUSDCapWithoutPricesFailsClosed TestBudgetModelFromBodyStrict \
  TestBudgetCapUSDLowerBoundSameModelTransition

# F2: a guest disconnect before the usage trailer still bills the request.
check F2 daemon TestProxyGuestHangupStillChargesUsage TestProxyGuestHangupDrainIsBounded \
  TestProxyChargeUnfinished TestProxyChargeUnfinishedUsesDeclaredLimit

# F3: venice leg relays only allowlisted headers; SDK passthrough still works.
check F3 daemon TestProxyVeniceRelaysOnlyAllowlistedHeaders TestVeniceProxyCredentialIsolationAndPassthrough

# C7: markdown rendering keeps only the strict SGR allowlist.
check C7 tui TestRenderMarkdownStrictSGRAllowlist TestPeekResponseStrictSGRAllowlist \
  TestRenderMarkdownStrictIsNoopOnBenign TestRenderMarkdownKeepsGlamourStyling

# C2: Spawn cannot change the size of an existing VM without posture rights.
check C2 daemon TestSpawnSizeOnExistingGroupNeedsPosture

# VG-1: guest agent filesystem operations do not follow workspace symlinks.
check VG-1 fcguest TestSetupCSDoesNotFollowWorkspaceSymlinks TestWriteWorkerFileRefusesSymlinkedParent \
  TestEnsureWorkerDirRefusesIntermediateSymlink TestUntarIntoUploadsRefusesSymlink \
  TestPruneUploadsRefusesSymlinkedDir TestOpenCtlOutRefusesSymlinkedParent

# VG-3: turn stream first frame is bounded before the slot check.
check VG-3 daemon TestTurnSinkRefusesGuestMaxOpenFrame TestFrameReadAllocatesOnlyWhatArrives \
  TestFrameRoundTripAcrossChunkSizes TestTurnOpenFitsFirstFrameMax

# VG-4: gateway carve-out covers DNS only.
check VG-4 daemon TestGatewayCarveOutOnlyDNS TestGatewayNonDNSFollowsProfile

# VG-2: tmux session cap is counted on the worker's tmux server.
check VG-2 fcguest TestTmuxSessionAdmitQueriesWorkerServer

log "all fixes passed"
