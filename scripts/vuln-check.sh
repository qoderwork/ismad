#!/usr/bin/env bash
# govulncheck with a toolchain-version guard.
#
# Several CVEs live in the Go standard library itself (net/http, crypto/tls,
# crypto/x509, net/textproto). They cannot be fixed by editing code — only by
# building with a patched toolchain. On an older local Go this script SKIPS the
# scan with a loud warning instead of failing the daily loop; CI uses the newest
# 1.27.x so the scan really runs there.
#
# Minimum toolchain: 1.27.5. Raised from 1.27.4 when the 2026-12-08 stdlib
# advisory landed (GO-2026-7038 json + GO-2026-7049/7051/7052 net/http); on
# 1.27.4 govulncheck reports 4 findings that no code change can fix.
set -euo pipefail

MIN_GO="1.27.5"
GOVULNCHECK_VERSION="v1.10.0"

current=$(go env GOVERSION 2>/dev/null | sed 's/^go//')
# Strip pre-release suffixes (1.28rc1 -> 1.28) before comparing.
current_cmp=$(printf '%s' "$current" | sed 's/[^0-9.].*$//')

if [ -z "$current_cmp" ]; then
  echo "vuln: cannot determine Go version; skipping" >&2
  exit 0
fi

# version_lt A B -> true when A < B (both dotted numeric).
version_lt() {
  [ "$1" != "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | head -1)" = "$1" ]
}

if version_lt "$current_cmp" "$MIN_GO"; then
  cat >&2 <<EOF
============================================================
VULN SCAN SKIPPED
  current Go: $current
  required:   $MIN_GO or newer

  The Go standard library carries known CVEs (net/http,
  crypto/tls, crypto/x509, net/textproto) that are only fixed
  by upgrading the toolchain. Run this scan on $MIN_GO+ (CI
  does) to get a real result.
============================================================
EOF
  exit 0
fi

echo "== govulncheck $GOVULNCHECK_VERSION (go $current) =="
exec go run "golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION}" ./...
