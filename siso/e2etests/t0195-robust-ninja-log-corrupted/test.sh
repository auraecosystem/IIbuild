#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Correct build after .ninja_log is corrupted
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
EOF
echo "data" > in.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "data"

# Corrupt the build log with garbage
printf 'THIS_IS_GARBAGE_NOT_A_VALID_NINJA_LOG' > .ninja_log

# Rebuild should handle corruption and produce correct output
run_ninja
assert_exit_success
assert_file_content_equals out.txt "data"
