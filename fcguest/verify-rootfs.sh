#!/bin/sh
# Verify the claude/codex versions and the pi + npm contract against the image that will be exported into the
# Firecracker rootfs. Keep expected values independent of Docker build args so
# an accidental pin change fails verification instead of changing the oracle.
set -eu

CONTAINER=${CONTAINER:-$(command -v docker 2>/dev/null || command -v podman 2>/dev/null || true)}
IMAGE=${1:-koto-fcrootfs}
[ -n "$CONTAINER" ] || { echo "podman or docker is required to verify the rootfs"; exit 1; }

CLAUDE_VERSION=2.1.358
CODEX_VERSION=0.180.0
PI_VERSION=1.12.0
PI_LOCK_SHA256=23d55901ff53726d58581aaa036d94157143d6bd9cd9f54fb89571c01f5ff732
PI_UNDICI=8.12.4
PI_BRACE=5.1.6
PI_MINIMATCH=11.0.33
NPM_VERSION=12.2.3
NPM_TAR=7.5.22

"$CONTAINER" run --rm --entrypoint /bin/sh \
  -e EXPECTED_CLAUDE_VERSION="$CLAUDE_VERSION" \
  -e EXPECTED_CODEX_VERSION="$CODEX_VERSION" \
  -e EXPECTED_PI_VERSION="$PI_VERSION" \
  -e EXPECTED_PI_LOCK_SHA256="$PI_LOCK_SHA256" \
  -e EXPECTED_PI_UNDICI="$PI_UNDICI" \
  -e EXPECTED_PI_BRACE="$PI_BRACE" \
  -e EXPECTED_PI_MINIMATCH="$PI_MINIMATCH" \
  -e EXPECTED_NPM_VERSION="$NPM_VERSION" \
  -e EXPECTED_NPM_TAR="$NPM_TAR" \
  "$IMAGE" -eu -c '
    claude --version | grep -qF "$EXPECTED_CLAUDE_VERSION"
    test "$(codex --version)" = "codex-cli $EXPECTED_CODEX_VERSION"
    test "$(pi --version)" = "$EXPECTED_PI_VERSION"
    test "$(jq -r .version /opt/pi/package.json)" = "$EXPECTED_PI_VERSION"
    a=/opt/pi/node_modules/@earendil-works/pi-coding-agent
    test "$(jq -r .version "$a/package.json")" = "$EXPECTED_PI_VERSION"
    test "$(readlink -f /usr/local/bin/pi)" = "$a/dist/cli.js"
    test "$(cut -d " " -f 1 /opt/pi/.artifact.sha256)" = "$EXPECTED_PI_LOCK_SHA256"
    test "$(cut -d " " -f 3 /opt/pi/.artifact.sha256)" = package-lock.json
    echo "$EXPECTED_PI_LOCK_SHA256  /opt/pi/package-lock.json" | sha256sum -c - >/dev/null
    for f in $(find /opt/pi -path "*/node_modules/undici/package.json"); do
      test "$(jq -r .version "$f")" = "$EXPECTED_PI_UNDICI"
    done
    for f in $(find /opt/pi -path "*/node_modules/brace-expansion/package.json"); do
      test "$(jq -r .version "$f")" = "$EXPECTED_PI_BRACE"
    done
    for f in $(find /opt/pi -path "*/node_modules/minimatch/package.json"); do
      test "$(jq -r .version "$f")" = "$EXPECTED_PI_MINIMATCH"
    done
    test "$(npm --version)" = "$EXPECTED_NPM_VERSION"
    test "$(npm root -g)" = /usr/local/lib/node_modules
    n="$(dirname "$(dirname "$(readlink -f "$(command -v npm)")")")"
    test "$(jq -r .version "$n/node_modules/tar/package.json")" = "$EXPECTED_NPM_TAR"
    test "$PI_OFFLINE" = 1
    test "$PI_TELEMETRY" = 0
    test "$PI_SKIP_VERSION_CHECK" = 1
    ms=/etc/claude-code/managed-settings.json
    for kv in DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1 DISABLE_BUG_COMMAND=1 \
      DISABLE_FEEDBACK_COMMAND=1 CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY=1 \
      CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_AUTOUPDATER=1 DISABLE_UPDATES=1 \
      DISABLE_GROWTHBOOK=1 CLAUDE_CODE_DISABLE_FEATURE_FLAGS=1 CLAUDE_CODE_ENABLE_TELEMETRY=0 \
      DO_NOT_TRACK=1 NO_UPDATE_NOTIFIER=1; do
      k=${kv%%=*}; v=${kv#*=}
      test "$(jq -r --arg k "$k" ".env[\$k]" "$ms")" = "$v"
      grep -qx "export $kv" /etc/profile.d/koto-no-telemetry.sh
      test "$(printenv "$k")" = "$v"
    done
    m=/usr/local/share/koto/pi/models.minimax.json
    test "$(jq -r .providers.minimax.baseUrl "$m")" = http://127.0.0.1:18888/anthropic
    test "$(jq -r .providers.minimax.apiKey "$m")" = proxied
    test "$(jq -r ".providers|keys[]" "$m")" = minimax
  '

echo "verified claude $CLAUDE_VERSION, codex $CODEX_VERSION, pi $PI_VERSION (lock $PI_LOCK_SHA256, undici $PI_UNDICI, brace-expansion $PI_BRACE), npm $NPM_VERSION (tar $NPM_TAR), minimax pi template and offline runtime environment"
