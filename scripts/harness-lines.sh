#!/usr/bin/env bash
# Regenerates daemon/harness_lines.txt: one short hash per distinct line that
# any published version of prompts/global.md ever had. `koto install` uses it
# to tell an operator's text from old harness text (daemon/prompts_install.go).
# Only versions from before the global.md/operator.md split matter, so this
# does not need re-running for later prompt changes.
#
# Needs full history: git fetch --tags origin && scripts/harness-lines.sh
set -euo pipefail
export LC_ALL=C
cd "$(git rev-parse --show-toplevel)"
out=daemon/harness_lines.txt
{ git log --remotes=origin --tags --format=%H -- prompts/global.md
  git rev-parse HEAD; } | while read -r c; do
  git show "$c:prompts/global.md" 2>/dev/null || true
done | sed 's/^[[:space:]]*//; s/[[:space:]]*$//' | awk 'length($0) >= 8' | sort -u |
  while IFS= read -r l; do
    h=$(printf '%s' "$l" | sha256sum)
    echo "${h:0:16}"
  done | sort -u > "$out.tmp"
mv "$out.tmp" "$out"
wc -l "$out"
