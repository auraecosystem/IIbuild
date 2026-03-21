#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: -k limits failures, -k0 continues through all
. "$(dirname "$0")/../test_helper.sh"

# 20 steps that each create their output file, then fail.
# We use a large number of steps so that even with siso's known
# scheduling race (where a few extra steps may run beyond the -k
# budget), the build still clearly stops well short of the total.
cat > build.ninja <<'EOF'
rule fail_with_output
  command = touch $out && exit 1
build f01.txt: fail_with_output
build f02.txt: fail_with_output
build f03.txt: fail_with_output
build f04.txt: fail_with_output
build f05.txt: fail_with_output
build f06.txt: fail_with_output
build f07.txt: fail_with_output
build f08.txt: fail_with_output
build f09.txt: fail_with_output
build f10.txt: fail_with_output
build f11.txt: fail_with_output
build f12.txt: fail_with_output
build f13.txt: fail_with_output
build f14.txt: fail_with_output
build f15.txt: fail_with_output
build f16.txt: fail_with_output
build f17.txt: fail_with_output
build f18.txt: fail_with_output
build f19.txt: fail_with_output
build f20.txt: fail_with_output
EOF

# --- Test 1: -k5 should stop the build well before all 20 steps run ---

run_ninja -j1 -k5
assert_exit_failure
assert_file_count_at_least "f*.txt" 5
assert_file_count_at_most "f*.txt" 19

# --- Test 2: -k0 should run all steps despite failures ---

rm -f f*.txt
run_ninja -j1 -k0
assert_exit_failure
assert_file_count "f*.txt" 20
