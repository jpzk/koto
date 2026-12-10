#!/usr/bin/env bash
# osv.sh — osv-scanner over koto's full dependency inventory (supplychain.yml).
#
#   osv.sh <outdir>          scan the four go.mod files + Firecracker's
#                            committed fcguest/firecracker/Cargo.lock
#   osv.sh --sbom <dir>      scan every *.cdx.json in <dir>
#
# Fails (exit 1) on any finding not ignored in osv-scanner.toml. Ignores are
# [[IgnoredVulns]] entries with a reason AND ignoreUntil (<= 90 days out);
# this script rejects an ignore without either, so an exception cannot
# quietly become permanent.
#
# go.work is not scanned on its own: it carries no versions (only a go
# directive and `use` paths) — the four go.mod files are the inventory.
set -euo pipefail
cd "$(dirname "$0")/../.."
CONFIG=osv-scanner.toml
command -v osv-scanner >/dev/null || { echo "osv: osv-scanner not on PATH" >&2; exit 2; }

# --- config hygiene: every ignore needs reason + ignoreUntil <= 90d out ------
max=$(( $(date -u +%s) + 90*86400 ))
bad=0
ign=$(awk '
  function flush() { if (n) print id "|" u "|" r; n=0; id=""; u=""; r="" }
  /^\[\[/ { flush() }
  /^\[\[IgnoredVulns\]\]/ { n=1; next }
  n && /^[ \t]*id[ \t]*=/          { v=$0; sub(/^[^=]*=[ \t]*/, "", v); gsub(/"/, "", v); id=v }
  n && /^[ \t]*ignoreUntil[ \t]*=/ { v=$0; sub(/^[^=]*=[ \t]*/, "", v); gsub(/"/, "", v); u=v }
  n && /^[ \t]*reason[ \t]*=/      { v=$0; sub(/^[^=]*=[ \t]*/, "", v); gsub(/"/, "", v); r=v }
  END { flush() }
' "$CONFIG")
while IFS='|' read -r id until reason; do
  [ -n "$id" ] || continue
  if [ -z "$reason" ] || [ -z "$until" ]; then
    echo "osv: ignore $id lacks reason/ignoreUntil" >&2; bad=1; continue
  fi
  t=$(date -u -d "${until%%T*}" +%s 2>/dev/null) || { echo "osv: ignore $id: bad ignoreUntil '$until'" >&2; bad=1; continue; }
  [ "$t" -le "$max" ] || { echo "osv: ignore $id: ignoreUntil $until is > 90 days out" >&2; bad=1; }
done <<<"$ign"
[ $bad -eq 0 ] || exit 1

if [ "${1:-}" = --sbom ]; then
  dir=${2:?usage: osv.sh --sbom <dir> [--sarif <file>]}
  command -v jq >/dev/null || { echo "osv: jq not on PATH" >&2; exit 2; }
  # Scan a COPY with the Go stdlib renamed: cyclonedx-gomod writes
  # pkg:golang/std@go1.26.10, but OSV files stdlib advisories under the Go
  # package "stdlib" with a bare version, so the original purl matches nothing
  # and every stdlib CVE would pass silently. The published SBOM is unchanged.
  scan=$(mktemp -d); trap 'rm -rf "$scan"' EXIT
  args=()
  for f in "$dir"/*.cdx.json; do
    [ -e "$f" ] || continue
    jq 'walk(if type == "object" and ((.purl? // "") | type) == "string"
                and ((.purl // "") | test("^pkg:golang/std@go"))
             then .purl |= sub("^pkg:golang/std@go(?<v>[^?#]+).*$"; "pkg:golang/stdlib@\(.v)")
             else . end)' "$f" > "$scan/$(basename "$f")"
    args+=(-L "$scan/$(basename "$f")")
  done
  [ ${#args[@]} -gt 0 ] || { echo "osv: no *.cdx.json in $dir" >&2; exit 2; }
  if [ "${3:-}" != --sarif ]; then
    osv-scanner scan source --config="$CONFIG" "${args[@]}"
    exit $?
  fi
  # --sarif: two scans of the same copy.
  #   1. SARIF WITHOUT the osv-scanner.toml ignores -> code scanning, so an
  #      ignored finding stays visible there (dismiss it in the UI, with the
  #      same reason) instead of vanishing from the tab.
  #   2. the gate WITH the ignores -> the exit status the caller fails on,
  #      after it has uploaded the SARIF.
  # 0 = clean, 1 = findings not covered by a dated ignore, other = scanner
  # error (128 = no packages read, i.e. the SBOM was not understood).
  sarif=${4:?usage: osv.sh --sbom <dir> --sarif <file>}
  printf '# all findings, no ignores (osv.sh --sarif)\n' > "$scan/no-ignores.toml"
  src=0
  osv-scanner scan source --config="$scan/no-ignores.toml" --format sarif --output "$sarif" "${args[@]}" || src=$?
  case $src in 0|1) ;; *) echo "osv: SARIF scan failed (exit $src)" >&2; exit "$src" ;; esac
  if [ -s "$sarif" ]; then
    n=$(jq '[.runs[].results[]] | length' "$sarif")
    echo "osv: $n SARIF result(s) for code scanning (ignores NOT applied)"
    jq -r '.runs[].results[] | "  \(.ruleId)  \(.message.text | split("\n")[0])"' "$sarif" | sort -u | head -100
  fi
  rc=0
  echo "osv: gate (osv-scanner.toml ignores applied)"
  osv-scanner scan source --config="$CONFIG" "${args[@]}" || rc=$?
  exit $rc
fi

out=${1:?usage: osv.sh <outdir> | --sbom <dir>}
mkdir -p "$out"
# The committed lock build-firecracker.sh builds with (--locked), checked
# against its FC_LOCK_SHA256. osv-scanner picks the parser from the file
# name, so it is scanned under its own name in place.
fc_lock=fcguest/firecracker/Cargo.lock
fc_lock_sha=$(sed -n 's/^FC_LOCK_SHA256="\${FC_LOCK_SHA256:-\([0-9a-f]\{64\}\)}".*/\1/p' fcguest/build-firecracker.sh)
[ ${#fc_lock_sha} -eq 64 ] || { echo "osv: could not read FC_LOCK_SHA256 from build-firecracker.sh" >&2; exit 2; }
echo "$fc_lock_sha  $fc_lock" | sha256sum -c --quiet - || { echo "osv: $fc_lock does not match FC_LOCK_SHA256" >&2; exit 2; }
echo "osv: firecracker $fc_lock ($(grep -c '^\[\[package\]\]' "$fc_lock") packages)"

osv-scanner scan source --config="$CONFIG" \
  -L daemon/go.mod -L fcguest/go.mod -L tui/go.mod -L protocol/go.mod \
  -L "$fc_lock"
