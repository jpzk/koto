#!/usr/bin/env bash
# decide_test.sh — table tests for decide.sh (run: bash decide_test.sh).
# Fixtures are inline; no network. Exits non-zero on the first mismatch.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
pass=0

bk() { printf '#!/bin/bash\nKERNEL_VERSION="${KERNEL_VERSION:-%s}"\nKERNEL_TARBALL_SHA256="x"\n' "$1" > "$T/bk.sh"; }
rel() { # rows "moniker version date iseol" -> releases.json
  local first=1
  { printf '{"releases":['
    for r in "$@"; do
      set -- $r
      [ "$first" = 1 ] || printf ','; first=0
      printf '{"moniker":"%s","version":"%s","released":{"isodate":"%s"},"iseol":%s}' "$1" "$2" "$3" "$4"
    done
    printf ']}\n'; } > "$T/rel.json"
}
ok() { # name expected-output
  local got rc=0
  got=$(bash "$HERE/decide.sh" "$T/bk.sh" "$T/rel.json" 2>"$T/err") || rc=$?
  if [ "$rc" -ne 0 ] || [ "$got" != "$2" ]; then
    printf 'FAIL %s (rc=%s)\n--- want\n%s\n--- got\n%s\n--- stderr\n' "$1" "$rc" "$2" "$got"; cat "$T/err"; exit 1
  fi
  echo "ok   $1"; pass=$((pass + 1))
}
bad() { # name stderr-substring: must exit non-zero with no stdout
  local got rc=0
  got=$(bash "$HERE/decide.sh" "$T/bk.sh" "$T/rel.json" 2>"$T/err") || rc=$?
  if [ "$rc" -eq 0 ] || [ -n "$got" ] || ! grep -qF -- "$2" "$T/err"; then
    printf 'FAIL %s (rc=%s, want failure mentioning "%s")\n--- stdout\n%s\n--- stderr\n' "$1" "$rc" "$2" "$got"; cat "$T/err"; exit 1
  fi
  echo "ok   $1"; pass=$((pass + 1))
}

MAIN="mainline 7.4-rc5 2026-11-29 false"
NEXT="linux-next next-20261204 2026-12-04 false"
LTS="longterm 6.12.60 2026-12-06 false"

bk 7.3.8
rel "$MAIN" "stable 7.3.8 2026-12-06 false" "$LTS" "$NEXT"
ok "up to date" "pin 7.3.8"

rel "$MAIN" "stable 7.3.9 2026-12-12 false" "$LTS"
ok "newer point release" $'pin 7.3.8\nstable 7.3.9 2026-12-12'

rel "stable 7.4.1 2027-01-20 false" "stable 7.3.12 2027-01-20 false" "$LTS"
ok "next series out, pinned series still maintained" $'pin 7.3.8\nstable 7.4.1 2027-01-20\nseries 7.3.12 2027-01-20'

rel "stable 7.4 2027-01-11 false" "stable 7.3.8 2026-12-06 false"
ok "first release of a series has no .0" $'pin 7.3.8\nstable 7.4 2027-01-11'

rel "stable 7.4.3 2027-02-01 false" "stable 7.3.14 2027-02-01 true" "$LTS"
ok "pinned series marked EOL" $'pin 7.3.8\nstable 7.4.3 2027-02-01\nseries 7.3.14 2027-02-01\neol 7.3 marked'

rel "stable 7.4.6 2027-02-20 false" "$LTS"
ok "pinned series dropped from releases.json" $'pin 7.3.8\nstable 7.4.6 2027-02-20\neol 7.3 dropped'

bk 7.3.14
rel "stable 7.4.3 2027-02-01 false" "stable 7.3.14 2027-02-01 true"
ok "pin at last release, series EOL" $'pin 7.3.14\nstable 7.4.3 2027-02-01\neol 7.3 marked'

bk 7.10.1
rel "stable 7.9.5 2027-09-01 false" "stable 7.10.2 2027-09-02 false"
ok "sort -V, not lexical" $'pin 7.10.1\nstable 7.10.2 2027-09-02'

bk 6.12.60
rel "$MAIN" "stable 7.3.8 2026-12-06 false" "$LTS"
ok "series that became longterm is not EOL" $'pin 6.12.60\nstable 7.3.8 2026-12-06'

bk 7.3.8
rel "mainline 7.4 2027-01-11 false" "stable 7.3.9 2026-12-12 false" "$NEXT"
ok "mainline final release row is parsed, not skipped" $'pin 7.3.8\nstable 7.3.9 2026-12-12'

# --- fail closed ---------------------------------------------------------
bk 7.3.8
rel "$MAIN" "stable 7.3.8 2026-12-06 true"
bad "no non-EOL stable" "no non-EOL stable"
rel "stable 7.4.1 2027-01-20 false" "stable 7.3.bad 2027-01-20 false" "$LTS"
bad "malformed stable row is not mistaken for a dropped series" "bad version"
rel "mainline 7.4-rc1 2026-12-20 false" "mainline next-20261204 2026-12-04 false" "stable 7.3.8 2026-12-06 false"
bad "mainline row that is neither X.Y nor X.Y-rcN" "bad version"
rel "stable 7.3.8 2026/12/06 false"
bad "bad date" "bad date"
rel "stable 7.3.9 2026-12-12 \"maybe\""
bad "bad iseol" "bad iseol"
printf '{"releases":[' > "$T/rel.json"
bad "invalid json" "malformed"
printf '{"releases":{}}' > "$T/rel.json"
bad "releases not an array" "malformed"
rel "stable 7.3.9 2026-12-12 false"
bk '7.3.8;rm -rf /'
bad "hostile pin" "not a kernel.org release version"
printf 'KERNEL_VERSION=7.3.8\n' > "$T/bk.sh"
bad "pin shape changed" "need exactly one"
printf 'KERNEL_VERSION="${KERNEL_VERSION:-7.3.8}"\nKERNEL_VERSION="${KERNEL_VERSION:-7.3.9}"\n' > "$T/bk.sh"
bad "two pins" "need exactly one"

echo "PASS: $pass decide.sh cases"
