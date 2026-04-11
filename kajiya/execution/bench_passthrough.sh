#!/bin/bash
# Builds the benchmark binary, grants it CAP_SYS_ADMIN via setcap so FUSE
# passthrough works, then runs the benchmark. Requires sudo for setcap.
#
# Usage: ./execution/bench_passthrough.sh [extra test flags...]
# Example: ./execution/bench_passthrough.sh -test.benchtime=200x

set -euo pipefail

BINARY="$(mktemp --suffix=.test)"
trap 'rm -f "$BINARY"' EXIT

echo "==> Building benchmark binary..."
go test -c -o "$BINARY" ./execution/

echo "==> Granting CAP_SYS_ADMIN to $BINARY..."
sudo setcap cap_sys_admin=ep "$BINARY"

echo "==> Running benchmark..."
"$BINARY" \
    -test.bench=BenchmarkExecuteE2E \
    -test.benchmem \
    -test.benchtime=100x \
    "$@"
