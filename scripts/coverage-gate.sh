#!/usr/bin/env bash
# Fail if total statement coverage is below the threshold.
# Usage: coverage-gate.sh <coverage.out> <min-percent>
set -euo pipefail

COVER_FILE="${1:-coverage.out}"
MIN="${2:-40}"

if [ ! -f "$COVER_FILE" ]; then
  echo "coverage-gate: $COVER_FILE not found; run 'go test -coverprofile=$COVER_FILE ./...' first" >&2
  exit 1
fi

total=$(go tool cover -func="$COVER_FILE" | awk '/^total:/ {gsub(/%/,"",$3); print $3}')
if [ -z "$total" ]; then
  echo "coverage-gate: could not parse total coverage (profile broken?)" >&2
  exit 1
fi

echo "total coverage: ${total}% (minimum ${MIN}%)"
# Use awk for float compare; bash arithmetic is integer-only.
if awk -v t="$total" -v m="$MIN" 'BEGIN { exit !(t + 0 < m + 0) }'; then
  echo "FAIL: coverage ${total}% is below ${MIN}%" >&2
  exit 1
fi
echo "PASS: coverage gate"
