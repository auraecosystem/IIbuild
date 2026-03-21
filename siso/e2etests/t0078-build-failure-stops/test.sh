#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: -k limits failures, -k0 continues through all
. "$(dirname "$0")/../test_helper.sh"

# 10 steps that each create their output file, then fail.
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
EOF

# --- Test 1: -k5 should run exactly 5 steps, then stop ---

run_ninja -j1 -k5
assert_exit_failure
assert_file_count "f*.txt" 5

# --- Test 2: -k0 should run all steps despite failures ---

rm -f f*.txt
run_ninja -j1 -k0
assert_exit_failure
assert_file_count "f*.txt" 10
