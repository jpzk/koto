#!/usr/bin/env bash
# run.sh: the MyGo client end to end in a real browser, against an ISOLATED
# daemon (no live daemon, no :8443, no /var/lib/koto, nothing installed
# under /usr/local/bin or /opt/koto, no VM). Pattern of
# scripts/e2e-ctx-bar.sh and clients/mygo/bridge/e2e.sh.
#
#   daemon:  TestMyGoE2E (e2e/daemon_half_test.go.txt) copied into a SCRATCH
#            copy of this tree (git archive of HEAD) and built there as a
#            static daemon test binary; daemon/ itself is never edited. Fresh
#            creds, production mTLS gRPC on 127.0.0.1:<ephemeral>. Every Send
#            plays one turn through the daemon's real turn sink; ReadFile
#            serves <x>/ws as group tg's /workspace (e2e/chart.png).
#   bridge:  the real koto-web (GOWORK=off) on 127.0.0.1:<random>, serving
#            the client built with -tags e2e (window.__kotoState).
#   browser: chromedp/headless-shell (pinned digest), --shm-size 1g,
#            SwiftShader WebGL, DevTools on 127.0.0.1:<random> with
#            --remote-allow-origins=http://127.0.0.1.
#   driver:  e2e/driver, a Go DevTools client: login by the QR code's link,
#            then with a new code typed into the field + Enter; tree has
#            tg, select, click the message box, Shift+Enter keeps a newline,
#            type hello + a real CDP Enter -> assistant reply, png -> thumbnail,
#            a photo, png, webp and gif full of metadata -> the files the
#            daemon stored have none of it,
#            URL -> OpenExternal recorded, workspace png -> viewer image,
#            ctrl+= twice -> app zoom 1.25 (screenshot differs), ctrl+0 -> 1,
#            390x844 -> mobile layout, tap the message box, Shift+Enter
#            newline, type + CDP Enter sends; real decisions in
#            the inbox view, by click and by tap (390x844): a tool call
#            allowed and denied, the draft kept, an ask answered by option, by
#            typed text and declined, a goal plan sent back and approved, an
#            ask from a goal session, the group filter; each time what the
#            asking side got is compared (received.jsonl); screenshots after
#            fixed delays.
#            An agent message with ![..](e2e/picture.png) shows the image,
#            read through the daemon, live and after a reload; a click or a
#            tap opens it; the deleted file is a line, Retry loads it again.
#            The tree, on the desktop and the phone: folded at first, a goal set
#            by a session nests under it and its job shows nowhere, folds and
#            opened rows survive a reload, a
#            session is created, written to, reloaded, deleted and reloaded;
#            the daemon half then checks that nothing of it is left.
#            Last, the layout mock (?mock=1&list=long) at 320, 390, 900 and 1440
#            wide: no box off its edges, no title reaching its status.
#            Links (?mock=1&links=1) by raw mouse at 1440x900 and touch at
#            390x844: each opens a real tab inside the click event, a drag
#            or swipe over one does not; long ones fit at 320, 390 and 1440.
#            Videos (VIDEO, e2e/driver/video.go) at 1440x900 and 390x844: nothing
#            asked for before the tap, play, pause, seek by Range, scroll, zoom,
#            one at a time, gone with the session, missing file, codec, 320.
#            A clip with a place in its tags dropped (phone: picked), cancelled in the
#            middle, sent: the file in the workspace has the pictures and no
#            place, and plays after a reload (e2e/driver/videosend.go).
#            And the mock with turns held (?mock=1&turn=held) at 390x844: taps
#            on the message box's buttons never close the keyboard.
#            A place shared from the attach menu, exact and approximate: the
#            guest's prompt has the line; and over the mock with an emulated
#            position at 1440x900 and 390x844: no read before the tap, denied,
#            no position, timeout, a late answer.
#            The browser's back and forward (e2e/driver/history.go) over the mock
#            at 1440x900 and 390x844: file, session, first screen, out of koto;
#            Escape and Back the same step, back on a question is No, a reload,
#            strange addresses, no pairing code in the history.
#
# Usage: clients/mygo/e2e/run.sh [log file]
# Env:   CONTAINER (default podman), GO_IMAGE (default: the Makefile's pin),
#        CHROME_IMAGE (default: the pinned headless-shell digest),
#        E2E_ONLY=video  after the login only the video flows,
#        E2E_ONLY=voice  after the login only the voice flows (driver/voice.go): a clip
#                 of speech at Chromium's microphone becomes a prompt in the daemon,
#                 through koto-web, the daemon's voice server and the real koto-voice in
#                 its jail. Needs KOTO_VOICE_DIR (make voice: koto-voice and the model),
#                 KOTO_VOICE_CLIP (samples/jfk.wav of whisper.cpp: 16 kHz mono, 16 bit),
#                 KOTO_VOICE_WORDS for another clip, newuidmap and a range in /etc/subuid,
#        E2E_ONLY=video-send  of those only the sent clip,
#        E2E_OUT  screenshots + state dumps (default: a fresh dir, printed),
#        GOMODCACHE_HOST / GOCACHE_HOST (default /workspace/.cache/go-mygo/...)
# Exit 0 = pass (the log ends with "E2E PASS"), anything else = fail.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
MYGO=$(cd "$HERE/.." && pwd)
REPO=$(cd "$HERE/../../.." && pwd)
C=${CONTAINER:-podman}
IMG=${GO_IMAGE:-$(sed -n 's/^GO_IMAGE ?= //p' "$REPO/Makefile")}
[ -n "$IMG" ] || { echo "GO_IMAGE not found in Makefile" >&2; exit 2; }
CHROME=${CHROME_IMAGE:-docker.io/chromedp/headless-shell@sha256:4e0b5aa7371da0f37d5aec4287254ee074753ad220a25206332a11459ae2e0b0}
MOD=${GOMODCACHE_HOST:-/workspace/.cache/go-mygo/mod}
BUILD=${GOCACHE_HOST:-/workspace/.cache/go-mygo/build}
LOG=${1:-/dev/null}
VOICE=$([ "${E2E_ONLY:-}" != voice ] || echo 1)
if [ "$VOICE" ]; then
  VFROM=$(cd "${KOTO_VOICE_DIR:?the directory make voice wrote}" && pwd)
  CLIP=$(realpath "${KOTO_VOICE_CLIP:?a WAV file, 16 kHz mono, 16 bit}")
  WORDS=${KOTO_VOICE_WORDS:-and so my fellow americans ask not what your country can do for you ask what you can do for your country}
fi
mkdir -p /workspace/.tmp "$MOD" "$BUILD"
umask 077
WORK=$(mktemp -d /workspace/.tmp/e2emygo.XXXXXX)
OUT=${E2E_OUT:-$WORK/out}
mkdir -p "$WORK/bin" "$WORK/x/ws/e2e" "$WORK/tree" "$OUT"
DPID= BPID= CNAME=mygo-e2e-chrome-$$
cleanup() {
  "$C" rm -f "$CNAME" >/dev/null 2>&1 || true
  [ -z "$BPID" ] || kill "$BPID" 2>/dev/null || true
  [ -z "$DPID" ] || kill "$DPID" 2>/dev/null || true
  rm -f "$WORK/x/daemon.env" "$WORK/bridge.out" "$WORK/bridge.codes"
  rm -rf "$WORK/bin" "$WORK/tree" "$MYGO/dist/e2e"
}
trap cleanup EXIT
: >"$LOG"
say() { echo "[$(date +%H:%M:%S.%3N)] $*" | tee -a "$LOG"; }
die() { say "FAIL: $*"; exit 1; }
say "repo=$REPO ($(git -C "$REPO" rev-parse --short HEAD))"
say "work=$WORK out=$OUT image=$IMG chrome=${CHROME##*@}"

# gorun <src dir> <workdir in /src> <gowork> <cmd...>: pinned image, host uid.
gorun() {
  local src=$1 wd=$2 gw=$3; shift 3
  "$C" run --rm --security-opt label=disable --userns=keep-id --user "$(id -u):$(id -g)" \
    -v "$src":/src -v "$WORK/bin":/out -w "/src/$wd" \
    -v "$MOD":/gomodcache -v "$BUILD":/gocache -e GOMODCACHE=/gomodcache -e GOCACHE=/gocache -e HOME=/tmp \
    -e GOWORK="$gw" -e GOFLAGS=-mod=readonly -e CGO_ENABLED=0 -e GOTOOLCHAIN=local \
    -e GOTELEMETRY=off ${GOPROXY:+-e GOPROXY="$GOPROXY"} "$IMG" "$@"
}
# step <what> <cmd...>: run, log the output, keep the rc.
step() {
  local what=$1 rc=0; shift
  say "$what"
  "$@" >"$WORK/step.log" 2>&1 || rc=$?
  cat "$WORK/step.log" >>"$LOG"
  [ "$rc" -eq 0 ] || { tail -n 30 "$WORK/step.log"; die "$what (rc=$rc)"; }
}

git -C "$REPO" archive HEAD go.work Makefile daemon protocol fcguest tui tools | tar -x -C "$WORK/tree"
cp "$HERE/daemon_half_test.go.txt" "$WORK/tree/daemon/mygo_e2e_test.go"
cp "$HERE/daemon_inbox_test.go.txt" "$WORK/tree/daemon/mygo_e2e_inbox_test.go"
step "build 1/4: daemon e2e test binary (scratch tree)" \
  gorun "$WORK/tree" daemon /src/go.work go test -c -o /out/daemon-e2e.test .
step "build 2/4: koto-web (GOWORK=off)" \
  gorun "$REPO" clients/mygo/bridge off go build -trimpath -o /out/koto-web .
step "build 3/4: e2e driver (GOWORK=off)" \
  gorun "$REPO" clients/mygo off go build -trimpath -o /out/driver ./e2e/driver
step "build: e2e/videodriver, the clip maker" \
  gorun "$REPO" clients/mygo off go build -trimpath -o /out/videodriver ./e2e/videodriver
step "build 4/4: web client, -tags e2e -> dist/e2e" \
  gorun "$REPO" clients/mygo off env KOTO_TAGS=e2e KOTO_OUT=dist/e2e sh ./build-web.sh
rm -rf "$WORK/tree"
DIST=$MYGO/dist/e2e
[ -s "$DIST/index.html" ] || die "no dist/e2e/index.html"

X=$WORK/x
# The agent's file in tg's /workspace: a real png (the app icon).
cp "$DIST/icon-192.png" "$X/ws/e2e/chart.png"
say "tg workspace: e2e/chart.png $(wc -c <"$X/ws/e2e/chart.png") bytes"
VENV=()
if [ "$VOICE" ]; then # empty: the driver puts the files there
  mkdir -m 0755 "$X/voice"
  VENV=(KOTO_MYGO_VOICE="$X/voice" KOTO_TEST_VOICE_NS=1)
fi
say "start daemon half (host, isolated)"
( cd "$WORK" && export TMPDIR=$WORK KOTO_MYGO_E2E=1 KOTO_MYGO_DIR=$X ${VENV[@]+"${VENV[@]}"} && \
    exec "$WORK/bin/daemon-e2e.test" -test.run '^TestMyGoE2E$' -test.v -test.count=1 -test.timeout 90m \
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
CDP=$((40000 + RANDOM % 20000))
say "daemon ready; koto-web on 127.0.0.1:$PORT serving dist/e2e"
( . "$X/daemon.env" && exec "$WORK/bin/koto-web" -addr "127.0.0.1:$PORT" -static "$DIST" -creds "$WORK/none" -pair-url "http://127.0.0.1:$PORT/" \
) >"$WORK/bridge.out" 2>"$WORK/bridge.log" & # stdout has the codes, stderr is the log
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

say "start headless Chromium (DevTools 127.0.0.1:$CDP)"
MIC=() MNT=()
[ -z "$VOICE" ] || { MNT=(-v "$CLIP:/clip.wav:ro")
  MIC=(--use-fake-device-for-media-stream --use-fake-ui-for-media-stream "--use-file-for-fake-audio-capture=/clip.wav%noloop"); }
"$C" run -d --rm --name "$CNAME" --network host --shm-size 1g ${MNT[@]+"${MNT[@]}"} --userns=keep-id --user "$(id -u):$(id -g)" \
  -e HOME=/tmp --entrypoint /headless-shell/headless-shell "$CHROME" \
  --no-sandbox --headless --remote-debugging-address=127.0.0.1 --remote-debugging-port="$CDP" \
  --remote-allow-origins=http://127.0.0.1 --use-gl=angle --use-angle=swiftshader --enable-unsafe-swiftshader \
  --ignore-gpu-blocklist --disable-dev-shm-usage --no-first-run ${MIC[@]+"${MIC[@]}"} --window-size=1280,800 about:blank >/dev/null

for _ in $(seq 1 120); do curl -fsS "http://127.0.0.1:$CDP/json/version" >/dev/null 2>&1 && break; sleep 0.5; done
if [ -z "$VOICE" ]; then
say "Chromium draws the video clip"
"$WORK/bin/videodriver" frames -cdp "http://127.0.0.1:$CDP" -out "$WORK/frames.bin" || die "clip pictures"
"$WORK/bin/videodriver" mkclip -frames "$WORK/frames.bin" -out "$X/ws/e2e/clip.webm" || die "clip"
rm -f "$WORK/frames.bin"
cp "$X/ws/e2e/clip.webm" "$X/ws/e2e/second.webm"
LC_ALL=C sed "s/V_VP8/V_XYZ/" "$X/ws/e2e/clip.webm" >"$X/ws/e2e/nocodec.webm" # same size, a codec no browser has
say "tg workspace: e2e/clip.webm $(wc -c <"$X/ws/e2e/clip.webm") bytes"

fi

VARGS=()
[ -z "$VOICE" ] || VARGS=(-voice-from "$VFROM" -voice-to "$X/voice" -voice-want "$WORDS"
  -voice-seconds "$(awk -v n="$(stat -c %s "$CLIP")" 'BEGIN { print n / 32000 + 0.3 }')")
say "driver: flows"
drc=0
"$WORK/bin/driver" -cdp "http://127.0.0.1:$CDP" -url "http://127.0.0.1:$PORT/" -codes "$WORK/bridge.out" -pid "$BPID" -group tg -ws "$X/ws" \
  -out "$OUT" -received "$X/received.jsonl" -only "${E2E_ONLY:-}" ${VARGS[@]+"${VARGS[@]}"} >"$WORK/driver.log" 2>&1 || drc=$?
# Every code of the run, plain and as shown; none may be in a log.
sed -n 's/^koto-web login code.*: \([0-9a-f]\{3\}\)\([0-9a-f]\{3\}\)$/\1\2\n\1 \2/p' "$WORK/bridge.out" >"$WORK/bridge.codes"
NCODES=$([ "$VOICE" ] && echo 1 || echo 2) # one for the QR link, one to type
[ "$drc" -ne 0 ] || [ "$(wc -l <"$WORK/bridge.codes")" -eq $((2 * NCODES)) ] || die "want $NCODES codes from koto-web"
for f in "$WORK/driver.log" "$WORK/bridge.log" "$OUT/console.log"; do
  lrc=0; grep -qFf "$WORK/bridge.codes" "$f" || lrc=$?
  [ "$lrc" -eq 1 ] || die "a login code is in ${f##*/}, or it cannot be read (grep rc=$lrc)"
done
say "  ok   no login code in the koto-web log, the driver log or the browser console"
tee -a "$LOG" <"$WORK/driver.log"
"$C" logs --tail 40 "$CNAME" >"$WORK/chrome.log" 2>&1 || true

: >"$X/client.done"
xrc=0; wait "$DPID" || xrc=$?; DPID=
kill "$BPID" 2>/dev/null || true; wait "$BPID" 2>/dev/null || true; BPID=
say "---- daemon half log"
grep -v 'KOTO_TOKEN' "$WORK/daemon.log" >>"$LOG" || true
say "---- koto-web log"
cat "$WORK/bridge.log" >>"$LOG"
say "---- chromium log (tail)"
cat "$WORK/chrome.log" >>"$LOG"
[ "$xrc" -eq 0 ] || die "daemon half rc=$xrc"
[ "$drc" -eq 0 ] || die "driver rc=$drc"
grep -q '^DRIVER PASS$' "$WORK/driver.log" || die "driver did not print DRIVER PASS"
# decide <size>: the flows of e2e/driver/inbox.go, and the tool calls.
decide() {
  local f
  for f in inbox-$1-allow inbox-$1-deny {ask-option,ask-text,ask-decline,filter,plan-replan,plan-approve,goal-ask,elsewhere}-$1; do echo "$f"; done
}
# treeflows <size>: the flows of e2e/driver/tree.go that run at both sizes.
treeflows() {
  local f
  for f in {fold,session,config}-$1; do echo "$f"; done
}
FLOWS="idle play pause seek scroll zoom one leave gone codec fit send"; [ "${E2E_ONLY:-}" != video-send ] || FLOWS=send
VIDEOS=$(for s in desktop mobile; do for f in $FLOWS; do echo "video-$f-$s"; done; done)
if [[ "${E2E_ONLY:-}" == video* ]]; then
  for f in login-qr login tree select $VIDEOS; do
    grep -q "^FLOW $f: PASS" "$WORK/driver.log" || die "flow $f did not pass"
  done
  say "E2E PASS (videos only)"
  exit 0
fi
if [ "$VOICE" ]; then
  for f in login-qr tree select voice-none voice; do
    grep -q "^FLOW $f: PASS" "$WORK/driver.log" || die "flow $f did not pass"
  done
  grep 'voice message of' "$WORK/daemon.log" | tee -a "$LOG"
  say "E2E PASS (voice messages only)"
  exit 0
fi
for f in login-qr login tree select shift-enter hello list decision $(decide desktop) history png metadata url viewer zoom-in zoom-reset image-live image-open image-reload image-gone image-retry mobile mobile-enter $(decide mobile) image-mobile screenshots goal-job $(treeflows desktop) $(treeflows mobile) goal-over layout keyboard links-desktop links-mobile links-fit location location-desktop location-mobile history-desktop history-mobile $VIDEOS; do
  grep -q "^FLOW $f: PASS" "$WORK/driver.log" || die "flow $f did not pass"
done
for s in desktop.png desktop-inbox.png mobile-inbox.png zoom-100.png zoom-125.png mobile.png desktop-image.png desktop-image-reload.png desktop-image-gone.png mobile-image.png; do
  [ "$(wc -c <"$OUT/$s")" -gt 10000 ] || die "$s missing or trivial"
done
say "screenshots: $(cd "$OUT" && ls *.png | tr '\n' ' ')"
say "E2E PASS"
