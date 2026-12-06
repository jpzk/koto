#!/usr/bin/env bash
# decide.sh — the pure decision half of .github/workflows/kernel-watch.yml.
#
#   decide.sh <build-kernel.sh> <releases.json>
#
# Reads the guest-kernel pin (KERNEL_VERSION="${KERNEL_VERSION:-X.Y.Z}" in
# fcguest/build-kernel.sh) and kernel.org's releases.json, and prints one
# validated finding per line on stdout (nothing else):
#
#   pin    <version>                pinned KERNEL_VERSION (always first)
#   stable <version> <yyyy-mm-dd>   newest non-EOL "stable" release, if it is
#                                   newer than the pin
#   series <version> <yyyy-mm-dd>   newest release of the PINNED series, if it
#                                   is newer than the pin and differs from the
#                                   "stable" line (e.g. 7.3.9 while 7.4.1 is
#                                   already the newest stable)
#   eol    <series> <why>           the pinned series is marked EOL
#                                   (why=marked) or no longer listed at all
#                                   (why=dropped — kernel.org removes EOL
#                                   series from releases.json after a while)
#
# Any malformed input (no parsable pin, invalid JSON, a version/date/iseol
# that fails validation, no non-EOL stable release) exits non-zero with a
# message on stderr and prints NO finding lines, so the workflow fails
# closed instead of opening issues from garbage. Every external string is
# regex-validated before it is printed. No network, no GitHub API: the
# workflow fetches both inputs and does the notifying; this file is what
# scripts/kernel-watch/decide_test.sh exercises.
set -euo pipefail

die() { echo "decide.sh: $*" >&2; exit 1; }
[ "$#" -eq 2 ] || die "usage: decide.sh <build-kernel.sh> <releases.json>"
bk=$1 rel=$2
[ -r "$bk" ] || die "cannot read $bk"
[ -r "$rel" ] || die "cannot read $rel"

# kernel.org release versions: X.Y (first release of a series) or X.Y.Z.
VRE='^[0-9]+\.[0-9]+(\.[0-9]+)?$'
DRE='^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
series_of() { local IFS=.; set -- $1; echo "$1.$2"; }
# newer A B: true iff A sorts strictly after B (sort -V).
newer() { [ "$1" != "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -1)" = "$1" ]; }

pin=$(sed -n 's/^KERNEL_VERSION="\${KERNEL_VERSION:-\([^}]*\)}"$/\1/p' "$bk")
[ "$(printf '%s\n' "$pin" | grep -c .)" -eq 1 ] || die "need exactly one KERNEL_VERSION=\"\${KERNEL_VERSION:-X.Y.Z}\" line in $bk"
[[ "$pin" =~ $VRE ]] || die "pin '$pin' is not a kernel.org release version"
pser=$(series_of "$pin")

# Flatten every release to "moniker version date iseol". Only the two
# recognized non-release shapes are skipped: linux-next snapshots and
# mainline -rc prereleases. Everything else must pass the regex checks in
# the loop below, so a malformed stable row fails closed instead of being
# dropped (which would fake "eol <series> dropped"). jq fails on invalid JSON.
rows=$(jq -r '
  if (.releases | type) != "array" then error("releases is not an array") else . end
  | .releases[]
  | select(.moniker != "linux-next")
  | select((.moniker == "mainline" and ((.version | type) == "string") and (.version | test("^[0-9]+\\.[0-9]+-rc[0-9]+$"))) | not)
  | "\(.moniker) \(.version) \(.released.isodate) \(.iseol)"' "$rel") \
  || die "releases.json is malformed"

best="" best_date="" ser="" ser_date="" ser_seen=0 ser_eol=0
while read -r mon ver date eol; do
  [ -n "${mon:-}" ] || continue
  [[ "$mon" =~ ^[a-z-]+$ ]] || die "bad moniker '$mon'"
  [[ "$ver" =~ $VRE ]] || die "bad version '$ver'"
  [[ "$date" =~ $DRE ]] || die "bad date '$date' for $ver"
  [[ "$eol" =~ ^(true|false)$ ]] || die "bad iseol '$eol' for $ver"
  if [ "$mon" = stable ] && [ "$eol" = false ]; then
    if [ -z "$best" ] || newer "$ver" "$best"; then best=$ver best_date=$date; fi
  fi
  if [ "$(series_of "$ver")" = "$pser" ]; then
    ser_seen=1
    [ "$eol" = true ] && ser_eol=1
    if [ -z "$ser" ] || newer "$ver" "$ser"; then ser=$ver ser_date=$date; fi
  fi
done <<<"$rows"
[ -n "$best" ] || die "releases.json lists no non-EOL stable release"

echo "pin $pin"
if newer "$best" "$pin"; then echo "stable $best $best_date"; fi
if [ "$ser_seen" = 1 ] && [ "$ser" != "$best" ] && newer "$ser" "$pin"; then
  echo "series $ser $ser_date"
fi
if [ "$ser_seen" = 0 ]; then echo "eol $pser dropped"
elif [ "$ser_eol" = 1 ]; then echo "eol $pser marked"; fi
