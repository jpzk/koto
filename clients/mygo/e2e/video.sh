#!/usr/bin/env bash
# video.sh: a video made inside a real Firecracker guest reaches curl and a
# real headless Chromium through the daemon's ReadFileChunk RPC and koto-web's
# /video, byte for byte, without anyone holding the whole file.
#
# Isolated: own state dir, own ports, own VMs (needs /dev/kvm). Nothing of an
# installed koto is touched; the guest image is copied, never written.
#
# Checks: old guest image -> clear 409; whole file and a middle range equal by
# sha256; HEAD, bytes=0-1, 416; peak memory of guest agent, daemon and bridge
# while a 500 MiB (sparse) video streams; image reads and guest commands while
# two of those stream; a file replaced mid-read cuts the answer; Chromium plays
# and seeks. Last, the agent of the group, a sandbox with default settings
# (network none, no root), makes a clip with its Bash tool and shows it: claude in
# the VM talks through the daemon to a scripted model (videodriver model), and a
# tap in the mygo client plays its video, 1440x900 and 390x844 (e2e/driver).
#
# Usage: E2E_FCASSETS=DIR clients/mygo/e2e/video.sh
#   E2E_FCASSETS  dir with firecracker, vmlinux and a guest.img (copied) whose
#                 fc-agent predates read_chunk
#   E2E_ONLY=player  only the last part, the agent and the client
#   E2E_OUT       screenshots of the last part (default: not kept)
#   CONTAINER, GO_IMAGE, CHROME_IMAGE, GOMODCACHE_HOST, GOCACHE_HOST as in run.sh
# Needs podman, curl, jq, debugfs. Exit 0 = pass (last line "E2E PASS").
set -euo pipefail
MYGO=$(cd "$(dirname "$0")/.." && pwd); REPO=$(cd "$MYGO/../.." && pwd)
C=${CONTAINER:-podman}
IMG=${GO_IMAGE:-$(sed -n 's/^GO_IMAGE ?= //p' "$REPO/Makefile")}
CHROME=${CHROME_IMAGE:-docker.io/chromedp/headless-shell@sha256:3eedf3fa3c92f05682fcc12d34dfa32d4e299142dc3ed4bc0cdd9be14e63ef51}
MOD=${GOMODCACHE_HOST:-/workspace/.cache/go-mygo/mod}
BUILD=${GOCACHE_HOST:-/workspace/.cache/go-mygo/build}
ASSETS=${E2E_FCASSETS:?dir with firecracker, vmlinux, guest.img}
mkdir -p /workspace/.tmp "$MOD" "$BUILD"
umask 022 # the jailed VM uid must read its staged files; $W itself is 0700 (mktemp)
W=$(mktemp -d /workspace/.tmp/e2evideo.XXXXXX)
S=$W/state; B=$W/bin; G=clip; CNAME=video-e2e-chrome-$$
P=$((20000 + RANDOM % 4000 * 5)); WEB=$((P + 1)); CDP=$((P + 2)); PROXY=$((P + 100))
DPID='' BPID='' MPID=''; MODEL=$((P + 3)); OUT=${E2E_OUT:-$W/out}
say() { echo "[$(date +%H:%M:%S)] $*"; }
die() { say "FAIL: $*"; exit 1; }
stop_daemon() { [ -z "$DPID" ] || { kill "$DPID" 2>/dev/null || true; wait "$DPID" 2>/dev/null || true; DPID=''; }; }
cleanup() {
  rc=$?
  if [ $rc -ne 0 ]; then tail -n 40 "$W/daemon.log" "$W/web.log" "$W/model.log" "$S"/run/fc/*.console.log 2>/dev/null | sed 's/\(code.*: \)[0-9a-f]*/\1<code>/' || true; fi
  "$C" rm -f "$CNAME" >/dev/null 2>&1 || true
  [ -z "$BPID" ] || kill "$BPID" 2>/dev/null || true
  [ -z "$MPID" ] || kill "$MPID" 2>/dev/null || true
  [ -z "$DPID" ] || { kctl stop "$G"; kctl stop main; } >/dev/null 2>&1 || true
  stop_daemon
  for f in "$S"/run/fc/*.pid; do [ ! -e "$f" ] || kill -9 "$(cat "$f")" 2>/dev/null || true; done
  # images of the jailed VMs belong to subordinate uids
  "$C" unshare rm -rf "$W" 2>/dev/null || rm -rf "$W" 2>/dev/null || say "left behind: $W"
}
trap cleanup EXIT
kctl() { (cd "$S" && KOTO_ADDR=127.0.0.1:$P KOTO_CREDS_DIR=$S/creds KOTO_CLIENT=e2e KOTO_HOME=$S HOME=$S \
  KOTO_TOKEN=$(cat "$S/creds/token-e2e") "$B/koto" ctl "$@"); }
guest() { kctl runscript "$G" "$1"; } # as uid 1000 in /workspace; boots the VM
gorun() { local wd=$1 gw=$2; shift 2
  "$C" run --rm --security-opt label=disable --userns=keep-id --user "$(id -u):$(id -g)" -v "$REPO":/src:ro -v "$B":/out -w "/src/$wd" \
    -v "$MOD":/gomodcache -v "$BUILD":/gocache -e GOMODCACHE=/gomodcache -e GOCACHE=/gocache -e HOME=/tmp -e GOWORK="$gw" \
    -e GOFLAGS=-mod=readonly -e CGO_ENABLED=0 -e GOTOOLCHAIN=local -e GOTELEMETRY=off "$IMG" "$@"; }
start_daemon() { # the first start also pulls and converts the group image
  (cd "$S" && exec env -i PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin USER="$(id -un)" LANG=C.UTF-8 HOME="$S" \
    KOTO_HOME="$S" KOTO_BIND=127.0.0.1 KOTO_PORT=$P PROXY_PORT=$PROXY BIND=127.0.0.1 KOTO_HOST_MEM_MIB=3200 KOTO_AGENT_BOOT_TIMEOUT=10m \
    KOTO_UPSTREAM=http://127.0.0.1:$MODEL ANTHROPIC_API_KEY=e2e-no-key \
    "$B/koto" daemon) >>"$W/daemon.log" 2>&1 &
  DPID=$!
  for _ in $(seq 1 900); do kctl list >/dev/null 2>&1 && return; kill -0 $DPID || die "daemon exited"; sleep 1; done
  die "daemon never answered"
}
newcode() { # a fresh one-time login code
  local n; n=$(grep -c 'login code' "$W/web.log" || true); [ -z "${1:-}" ] || { kill -HUP "$BPID"; n=$((n + 1)); }
  for _ in $(seq 1 100); do [ "$(grep -c 'login code' "$W/web.log" || true)" -ge "$((n > 0 ? n : 1))" ] && break; sleep 0.1; done
  sed -n 's/^koto-web login code.*: \([0-9a-f]*\)$/\1/p' "$W/web.log" | tail -n 1
}
U=http://127.0.0.1:$WEB
api() { curl -sS -H "Cookie: $COOKIE" -H "X-Koto-Secret: $SECRET" "$@"; } # as the page: both halves of the login
video() { # as a video element: the cookie and a ticket
  local p=$1 t; shift
  t=$(api -f -H "Origin: $U" -d "{\"group\":\"$G\",\"path\":\"$p\"}" "$U/video/ticket" | jq -er .ticket) || return 1
  curl -sS -H "Cookie: $COOKIE" "$@" "$U/video?group=$G&path=$p&ticket=$t"
}
hwm() { awk '/^VmHWM/ {print $2}' "/proc/$1/status"; }
agent_hwm() { guest 'for p in /proc/[0-9]*; do [ "$(cat $p/comm 2>/dev/null)" = fc-agent ] && sed -n "s/^VmHWM:[^0-9]*\([0-9]*\).*/\1/p" $p/status; done' | sort -n | tail -n 1; }

say "repo $(git -C "$REPO" rev-parse --short HEAD), work $W, ports $P $WEB $CDP $PROXY"
mkdir -p "$S/fcassets" "$S/prompts" "$B" "$W/static" "$OUT"
cp "$REPO/prompts/global.md" "$S/prompts/"
say "build"
gorun . /src/go.work go build -trimpath -o /out/koto ./daemon
gorun clients/mygo/bridge off go build -trimpath -o /out/koto-web .
gorun fcguest off go build -trimpath -buildvcs=false -ldflags='-s -w -buildid=' -o /out/fc-agent .
gorun clients/mygo off go build -trimpath -ldflags='-s -w' -o /out/videodriver ./e2e/videodriver
gorun clients/mygo off go build -trimpath -o /out/driver ./e2e/driver
gorun clients/mygo off env KOTO_TAGS=e2e KOTO_OUT=/out/web sh ./build-web.sh

say "Chromium draws the clip's pictures"
"$C" run -d --rm --name "$CNAME" --network host --shm-size 1g --userns=keep-id --user "$(id -u):$(id -g)" -e HOME=/tmp \
  --entrypoint /headless-shell/headless-shell "$CHROME" --no-sandbox --headless --remote-debugging-address=127.0.0.1 \
  --remote-debugging-port="$CDP" --remote-allow-origins=http://127.0.0.1 --autoplay-policy=no-user-gesture-required \
  --use-gl=angle --use-angle=swiftshader --enable-unsafe-swiftshader --ignore-gpu-blocklist \
  --disable-dev-shm-usage --no-first-run about:blank >/dev/null
for _ in $(seq 1 60); do curl -fsS "http://127.0.0.1:$CDP/json/version" >"$W/chrome.json" 2>/dev/null && break; sleep 0.5; done
say "$(jq -r .Browser "$W/chrome.json")"
"$B/videodriver" frames -cdp "http://127.0.0.1:$CDP" -out "$W/frames.bin"

say "guest image: copy, add tool and pictures (visible as /opt/koto/bin/ in the guest)"
cp "$ASSETS/firecracker" "$ASSETS/vmlinux" "$S/fcassets/"
cp --sparse=always "$ASSETS/guest.img" "$S/fcassets/guest.img"
chmod 0755 "$S/fcassets/firecracker"; chmod 0644 "$S/fcassets/vmlinux" "$S/fcassets/guest.img"
inject() { # inject <file> <name in /bin> <mode>
  printf 'cd /bin\nrm %s\nwrite %s %s\nsif /bin/%s mode %s\nsif /bin/%s uid 0\nsif /bin/%s gid 0\n' "$2" "$1" "$2" "$2" "$3" "$2" "$2" |
    debugfs -w "$S/fcassets/guest.img" >>"$W/debugfs.log" 2>&1
  debugfs -R "dump /bin/$2 $W/chk" "$S/fcassets/guest.img" >/dev/null 2>&1
  cmp -s "$1" "$W/chk" || { cat "$W/debugfs.log"; die "$2 not written to guest.img"; }
  rm -f "$W/chk"
}
inject "$B/videodriver" videodriver 0100755
inject "$W/frames.bin" frames.bin 0100644

"$B/koto" pki init -creds "$S/creds" >/dev/null
"$B/koto" pki client -creds "$S/creds" e2e >/dev/null
"$B/koto" pki client -creds "$S/creds" web >/dev/null
cp -r "$B/web/." "$W/static/"
"$B/videodriver" model -addr "127.0.0.1:$MODEL" >"$W/model.log" 2>&1 &
MPID=$!
[ "${E2E_ONLY:-}" != player ] || inject "$B/fc-agent" fc-agent 0100755
say "daemon, bridge"
start_daemon
(cd "$W" && KOTO_ENDPOINT=127.0.0.1:$P KOTO_CA=$S/creds/ca.crt KOTO_CERT=$S/creds/client-web.crt KOTO_KEY=$S/creds/client-web.key \
  KOTO_TOKEN=$(cat "$S/creds/token-web") exec "$B/koto-web" -addr "127.0.0.1:$WEB" -static "$W/static") >"$W/web.log" 2>&1 &
BPID=$!
CODE=$(newcode); [ -n "$CODE" ] || die "no login code"
(umask 077; curl -sS -D "$W/auth.head" -o "$W/auth.json" -H "Origin: $U" -d "{\"code\":\"$CODE\"}" "$U/auth")
COOKIE=$(sed -n 's/^[Ss]et-[Cc]ookie: \([^;]*\);.*/\1/p' "$W/auth.head"); SECRET=$(jq -r '.secret // empty' "$W/auth.json") || true
rm -f "$W/auth.head" "$W/auth.json"
[ -n "$COOKIE" ] && [ -n "$SECRET" ] || die "login refused"

if [ "${E2E_ONLY:-}" != player ]; then
say "1. old guest image"
kctl spawn "$G" >/dev/null || true # may outlive the CLI's deadline while the VM boots
guest 'uname -r; cp /opt/koto/bin/frames.bin x.bin; /opt/koto/bin/videodriver mkclip -frames x.bin -out clip.webm; rm x.bin'
got=$(video clip.webm -w ' [%{http_code}]')
say "   $got"
case $got in *"newer guest image"*"[409]") ;; *) die "old guest image: $got" ;; esac
kctl stop "$G" >/dev/null; kctl stop main >/dev/null 2>&1 || true
stop_daemon
inject "$B/fc-agent" fc-agent 0100755
start_daemon

say "2. whole file and middle range"
want=$(guest 'sha256sum <clip.webm' | cut -d' ' -f1); size=$(guest 'stat -c %s clip.webm' | tr -d '\r\n')
[ "$size" -gt $((20 << 20)) ] || die "clip has only $size bytes"
got=$(video clip.webm | sha256sum | cut -d' ' -f1)
say "   $size bytes, guest $want, browser side $got"
[ "$want" = "$got" ] || die "sha256 differs"
from=$((size / 2 - 1234567)); len=3456789
want=$(guest "tail -c +$((from + 1)) clip.webm | head -c $len | sha256sum" | cut -d' ' -f1)
got=$(video clip.webm -r "$from-$((from + len - 1))" | sha256sum | cut -d' ' -f1)
say "   $len bytes at $from: guest $want, browser side $got"
[ "$want" = "$got" ] || die "middle range differs"
video clip.webm -I | tr -d '\r' >"$W/head"
grep -qx "Content-Length: $size" "$W/head" && grep -qx 'Accept-Ranges: bytes' "$W/head" && grep -qx 'Content-Type: video/webm' "$W/head" || { cat "$W/head"; die HEAD; }
[ "$(video clip.webm -r 0-1 -D "$W/h" | od -An -tx1 | tr -d ' ')" = 1a45 ] && tr -d '\r' <"$W/h" | grep -qx "Content-Range: bytes 0-1/$size" || die "bytes=0-1"
[ "$(video clip.webm -r "$size-" -o /dev/null -w '%{http_code}')" = 416 ] || die 416
say "   HEAD, bytes=0-1 and 416 ok"

say "3. peak memory while a 500 MiB video streams"
guest 'head -c 4096 clip.webm >big.webm; truncate -s 500M big.webm; printf "\211PNG\r\n\032\n\0\0\0\rIHDR\0\0\0\1\0\0\0\1\10\6\0\0\0\37\25\304\211" >dot.png'
echo 5 >"/proc/$DPID/clear_refs"; echo 5 >"/proc/$BPID/clear_refs" # reset VmHWM to the current RSS
d0=$(hwm "$DPID") b0=$(hwm "$BPID") a0=$(agent_hwm)
n=$(video big.webm -w '%{size_download} %{time_total}' -o /dev/null)
d1=$(hwm "$DPID") b1=$(hwm "$BPID") a1=$(agent_hwm)
say "   $n s; peak RSS KiB before -> after: daemon $d0 -> $d1, bridge $b0 -> $b1, guest agent $a0 -> $a1"
for v in "$d0" "$d1" "$b0" "$b1" "$a0" "$a1"; do [[ $v =~ ^[1-9][0-9]*$ ]] || die "no memory reading: '$v'"; done
[ "${n%% *}" = $((500 << 20)) ] || die "big.webm: $n"
for d in $((d1 - d0)) $((b1 - b0)) $((a1 - a0)); do [ "$d" -lt $((100 << 10)) ] || die "memory grew by $d KiB"; done

say "4. Chromium plays and seeks"
"$B/videodriver" play -cdp "http://127.0.0.1:$CDP" -url "$U/" -code "$(newcode again)" -group "$G" -path clip.webm 2>&1 | tee "$W/play.log"
grep -qx 'PLAY PASS' "$W/play.log" || die "play"

say "5. other traffic while two videos stream"
ms() { local t; t=$(date +%s%N); "$@" >/dev/null || die "$*"; echo $((($(date +%s%N) - t) / 1000000)); }
png() { [ "$(api -o /dev/null -w '%{http_code}' "$U/file?group=$G&path=dot.png")" = 200 ]; }
probe() { local r=''; for _ in 1 2 3 4 5; do r="$r $(ms png)/$(ms guest true)/$(ms kctl history "$G")"; done; echo "$r"; }
say "   idle:      image/guest command/history ms:$(probe)"
: >"$W/load"; load() { while [ -e "$W/load" ]; do video big.webm -o /dev/null || return 1; done; }; load & s1=$!; load & s2=$!
sleep 1; busy=$(probe)
rm "$W/load"; wait $s1 && wait $s2 || die "a stream failed under load"
say "   streaming: image/guest command/history ms:$busy"
# shellcheck disable=SC2086
set -- ${busy//\// }; [ $# = 15 ] || die "a request failed under load"
for v; do [ "$v" -lt 3000 ] || die "a request took $v ms"; done

say "6. the file is replaced while it is read"
video big.webm --limit-rate 20M -o "$W/cut" 2>"$W/curl.err" & cp1=$!
sleep 3; guest 'cp clip.webm new.webm; mv new.webm big.webm'
rc=0; wait $cp1 || rc=$?
say "   curl rc=$rc after $(stat -c %s "$W/cut") bytes: $(cat "$W/curl.err")"
[ "$rc" = 18 ] || die "want a cut transfer (18)"
rm -f "$W/cut"

fi

say "7. the agent of a sandbox group shows a video in the client"
[ "${E2E_ONLY:-}" != player ] || kctl spawn "$G" >/dev/null || true
guest 'rm -rf e2e'
# What a group gets when nobody sets anything. A netless guest has lo only.
box=$(guest 'echo "uid=$(id -u) net=$(ls /sys/class/net | tr "\n" " ")"; sudo -n true 2>/dev/null && echo root=yes || echo root=no' | tr -d '\r')
say "   group config: $(jq -c 'del(.token)' "$S/groups/$G/config.json"); guest: $(echo "$box" | tr '\n' ' ')"
grep -q '^uid=1000 net=lo *$' <<<"$box" && grep -qx 'root=no' <<<"$box" || die "not the default sandbox"
jq -e '(.network // "none") == "none" and ((.root // "no") | tostring | test("^(no|false)$"))' "$S/groups/$G/config.json" >/dev/null || die "the group's network or root was set"
drc=0
"$B/driver" -only real-video -cdp "http://127.0.0.1:$CDP" -url "$U/" -codes "$W/web.log" -pid "$BPID" -group "$G" -out "$OUT" >"$W/driver.log" 2>&1 || drc=$?
sed 's/^/   /' "$W/driver.log"; cat "$W/model.log"
[ "$drc" = 0 ] && grep -qx 'DRIVER PASS' "$W/driver.log" || die "the client (rc=$drc)"
grep -q 'tool call true' "$W/model.log" || die "the agent never called its tool"
say "   guest: $(guest 'ls -l e2e/clip.webm' | tr -d '\r')"
say "E2E PASS"
