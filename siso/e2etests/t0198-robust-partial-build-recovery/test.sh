#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Correct outputs after simulated interrupted build
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build a.txt: cp src_a.txt
build b.txt: cp src_b.txt
build c.txt: cp src_c.txt
default a.txt b.txt c.txt
EOF
echo "a_v1" > src_a.txt
echo "b_v1" > src_b.txt
echo "c_v1" > src_c.txt

# First build: everything built correctly
run_ninja
assert_exit_success
assert_file_content_equals a.txt "a_v1"
assert_file_content_equals b.txt "b_v1"
assert_file_content_equals c.txt "c_v1"

# Simulate interrupted rebuild: change all inputs, then manually
# update only some outputs (as if build was killed partway through).
sleep 1
echo "a_v2" > src_a.txt
echo "b_v2" > src_b.txt
echo "c_v2" > src_c.txt

# Pretend only a.txt was rebuilt before interruption
cp src_a.txt a.txt
# b.txt is stale (still v1)
# c.txt is deleted (as if never created in this run)
rm c.txt

# Full rebuild must produce all correct outputs
run_ninja
assert_exit_success
assert_file_content_equals a.txt "a_v2"
assert_file_content_equals b.txt "b_v2"
assert_file_content_equals c.txt "c_v2"
