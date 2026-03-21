#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Correct outputs after deleting all siso state files
. "$(dirname "$0")/../test_helper.sh"

skip_if_not_siso "tests .siso_* state file deletion"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
EOF
echo "original" > in.txt

# First build
run_ninja
assert_exit_success
assert_file_content_equals out.txt "original"

# Delete all siso state files
rm -f .siso_*

# Rebuild must still produce correct output
run_ninja
assert_exit_success
assert_file_content_equals out.txt "original"

# Incremental builds must still work after recovery
sleep 1
echo "modified" > in.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "modified"

# And the next no-op build should be up to date
run_ninja
assert_exit_success
assert_stdout_contains "no work to do"
