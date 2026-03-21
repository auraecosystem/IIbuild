#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Correct rebuild after .siso_deps is corrupted with garbage
. "$(dirname "$0")/../test_helper.sh"

skip_if_not_siso "tests .siso_deps corruption handling"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
EOF
echo "data" > in.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "data"

# Overwrite deps log with garbage data
printf 'THIS_IS_NOT_A_VALID_DEPS_LOG_FILE' > .siso_deps

# Rebuild should handle corruption and produce correct output
run_ninja
assert_exit_success
assert_file_content_equals out.txt "data"
