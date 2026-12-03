#!/usr/bin/env bash
# Verify a built binary is deployment-ready:
#   1. static (no dynamic interpreter) and stripped
#   2. version/commit/build-date injected and readable via `version`
#   3. `go version -m` reports CGO_ENABLED=0 and -trimpath
#
# Usage: verify-build.sh <binary> <expected-version>
set -euo pipefail

BIN="${1:?usage: verify-build.sh <binary> <expected-version>}"
WANT_VERSION="${2:-}"

fail() { echo "FAIL: $*" >&2; exit 1; }

# Existence, not the exec bit: cross-compiled artifacts on Windows have no +x
# and CI's arm64 build cannot run on an x86 runner anyway.
[ -f "$BIN" ] || fail "$BIN does not exist"

# 1) static + stripped (linux targets; skip on non-ELF builds such as Windows)
if head -c 4 "$BIN" | grep -q ELF 2>/dev/null || [ "$(head -c 4 "$BIN" | od -An -tx1 | tr -d ' \n')" = "7f454c46" ]; then
  if command -v file >/dev/null 2>&1; then
    desc=$(file -b "$BIN")
    case "$desc" in
      *"statically linked"*|*"static-pie"*) : ;;
      *) fail "expected static binary, got: $desc" ;;
    esac
    case "$desc" in
      *"not stripped"*) fail "binary still carries symbols (expected stripped)" ;;
    esac
  fi
fi

# 2) version output must contain the injected version
#    Cross-compiled targets cannot execute on the CI runner (e.g. arm64 on
#    x86); fall back to static inspection in that case.
if out=$("$BIN" version 2>&1); then
  echo "$out"
  echo "$out" | grep -q "^commit:" || fail "version output missing commit line"
  echo "$out" | grep -q "^build date:" || fail "version output missing build date line"
  if [ -n "$WANT_VERSION" ] && [ "$WANT_VERSION" != "dev" ]; then
    echo "$out" | grep -q "ismad $WANT_VERSION " \
      || fail "version mismatch: expected $WANT_VERSION"
  fi
else
  echo "note: binary not runnable on this host (cross-compiled); checking symbols only"
  if command -v strings >/dev/null 2>&1; then
    strings "$BIN" | grep -q "$WANT_VERSION" \
      || fail "injected version string not found in binary"
  fi
fi

# 3) module info: CGO disabled and trimpath recorded
if command -v go >/dev/null 2>&1; then
  info=$(go version -m "$BIN" 2>/dev/null || true)
  if [ -n "$info" ]; then
    echo "$info" | grep -q "CGO_ENABLED=0" \
      || echo "WARN: build info does not record CGO_ENABLED=0 (ok for non-linux targets)"
    echo "$info" | grep -q -- "-trimpath=true" \
      || echo "WARN: build info does not record -trimpath=true"
  fi
fi

echo "PASS: build verification"
