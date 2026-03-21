#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Correct build after .ninja_log is deleted
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
EOF
echo "original" > in.txt

run_ninja
assert_exit_success
assert_file_exists .ninja_log

# Delete the build log
rm .ninja_log

# Rebuild should succeed and recreate the log
run_ninja
assert_exit_success
assert_file_exists .ninja_log
assert_file_content_equals out.txt "original"

# Incremental builds must still work
sleep 1
echo "modified" > in.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "modified"
