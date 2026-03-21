#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Correct rebuild after deleting .siso_fs_state
. "$(dirname "$0")/../test_helper.sh"

skip_if_not_siso "tests .siso_fs_state deletion"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
EOF
echo "original" > in.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "original"

# Delete only the filesystem state
rm -f .siso_fs_state .siso_fs_state.journal

# Modify input - siso must detect the change even without fs state
sleep 1
echo "modified" > in.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "modified"
