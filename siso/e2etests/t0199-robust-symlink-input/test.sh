#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Symlink input is followed correctly and changes are detected
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp link.txt
EOF
echo "target_v1" > real.txt
ln -s real.txt link.txt

# Build using symlink input
run_ninja
assert_exit_success
assert_file_content_equals out.txt "target_v1"

# Change symlink target content - must trigger rebuild
sleep 1
echo "target_v2" > real.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "target_v2"

# Change symlink to point to a different file
echo "other_data" > other.txt
rm link.txt
ln -s other.txt link.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "other_data"
