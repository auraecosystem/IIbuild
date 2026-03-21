#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Manually modified output is restored on rebuild
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
EOF
echo "correct_data" > in.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "correct_data"

# Overwrite output with wrong content
sleep 1
echo "WRONG_DATA" > out.txt

# Rebuild must detect the modification and restore correct content
run_ninja
assert_exit_success
assert_file_content_equals out.txt "correct_data"
assert_stdout_not_contains "no work to do"
