#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Correct rebuild after .siso_fs_state is truncated to zero bytes
. "$(dirname "$0")/../test_helper.sh"

skip_if_not_siso "tests .siso_fs_state truncation handling"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
EOF
echo "data" > in.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "data"

# Truncate fs state to zero bytes
: > .siso_fs_state

# Rebuild should handle empty state and produce correct output
run_ninja
assert_exit_success
assert_file_content_equals out.txt "data"

# Incremental builds should work after recovery
run_ninja
assert_exit_success
assert_stdout_contains "no work to do"
