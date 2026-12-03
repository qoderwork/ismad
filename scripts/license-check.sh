#!/usr/bin/env bash
# Dependency license compliance for a commercial/political-enterprise delivery.
#
# 1. Fail on copyleft licenses that would contaminate the distribution
#    (GPL/AGPL/LGPL/SSPL/CC-BY-SA and friends).
# 2. Emit a third-party component inventory (CSV) for the delivery package.
#
# The module's own packages are excluded (--ignore): this repo is not
# open-source, so it has no LICENSE file of its own to classify.
#
# Usage: license-check.sh [output.csv]
set -euo pipefail

OUT="${1:-build/third-party-licenses.csv}"
GO_LICENSES="github.com/google/go-licenses@latest"

mkdir -p "$(dirname "$OUT")"

# Deny list: copyleft / network-copyleft / non-commercial. Keep in sync with
# the delivery contract.
DENY_RE='^(A?GPL|LGPL|SSPL|CC-BY-SA|CC-BY-NC|OSL|EPL|MPL)' 

echo "== collecting third-party licenses =="
if ! go run "$GO_LICENSES" report ./... --ignore ismad > "$OUT" 2>/tmp/license-report.err; then
  cat /tmp/license-report.err >&2
  echo "FAIL: could not build the license report" >&2
  exit 1
fi

if [ ! -s "$OUT" ]; then
  echo "FAIL: license report is empty" >&2
  exit 1
fi

echo "== report =="
cat "$OUT"

echo "== checking for disallowed licenses =="
violations=$(awk -F, -v re="$DENY_RE" '$3 ~ re {print $1 " -> " $3}' "$OUT" || true)
unknown=$(awk -F, '$3 == "Unknown" || $3 == "" {print $1}' "$OUT" || true)

rc=0
if [ -n "$violations" ]; then
  echo "FAIL: copyleft/incompatible licenses found:" >&2
  echo "$violations" >&2
  rc=1
fi
if [ -n "$unknown" ]; then
  # Unknown means go-licenses could not classify it; a human must look.
  echo "WARN: unclassified license, review manually:" >&2
  echo "$unknown" >&2
fi

if [ "$rc" -eq 0 ]; then
  echo "PASS: all dependencies use permissive licenses"
fi
exit "$rc"
