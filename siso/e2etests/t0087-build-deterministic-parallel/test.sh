#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Build outputs are identical regardless of parallelism level
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule gen
  command = echo $out > $out
rule cat2
  command = cat $in > $out
build a.txt: gen
build b.txt: gen
build c.txt: gen
build d.txt: gen
build combined.txt: cat2 a.txt b.txt c.txt d.txt
EOF

# Build with -j1 (serial)
run_ninja -j1
assert_exit_success
assert_file_exists combined.txt

# Save all outputs for comparison
for f in a.txt b.txt c.txt d.txt combined.txt; do
  cp "${f}" "${f}.j1"
done

# Clean all build state and outputs for a fresh build
rm -f a.txt b.txt c.txt d.txt combined.txt
rm -f .ninja_*
rm -f .siso_*

# Build with -j10 (parallel)
run_ninja -j10
assert_exit_success

# All outputs must be identical between serial and parallel builds
for f in a.txt b.txt c.txt d.txt combined.txt; do
  if ! cmp -s "${f}" "${f}.j1"; then
    fail "output '${f}' differs between -j1 and -j10 builds"
  fi
done
