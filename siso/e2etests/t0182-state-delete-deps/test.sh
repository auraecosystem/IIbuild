#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Correct rebuild after deleting .siso_deps
. "$(dirname "$0")/../test_helper.sh"

skip_if_not_siso "tests .siso_deps deletion"

# Use a depfile rule so the deps log is actually populated
cat > build.ninja <<'EOF'
rule cc
  command = cp $in $out && echo "$out: $in header.h" > $depfile
  depfile = $out.d
  deps = gcc
build out.txt: cc in.txt
EOF
echo "source" > in.txt
echo "header_v1" > header.h

# First build - depfile is consumed, deps log records header dependency
run_ninja
assert_exit_success
assert_file_content_equals out.txt "source"

# Verify deps log works: header change triggers rebuild
sleep 1
echo "header_v2" > header.h
run_ninja
assert_exit_success
assert_stdout_not_contains "no work to do"

# Delete the deps log
rm -f .siso_deps

# Force a full rebuild by modifying the explicit input, which
# re-generates the depfile and re-populates the deps log
sleep 1
echo "source_v2" > in.txt
run_ninja
assert_exit_success
assert_file_content_equals out.txt "source_v2"

# Verify the header dependency was re-learned from the depfile
sleep 1
echo "header_v3" > header.h
run_ninja
assert_exit_success
assert_stdout_not_contains "no work to do"
