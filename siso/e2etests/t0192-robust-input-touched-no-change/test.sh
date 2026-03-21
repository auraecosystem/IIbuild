#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Touching input without content change still produces correct output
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

# Touch input (changes mtime but not content)
sleep 1
touch in.txt

# Rebuild - output must still be correct regardless of whether
# the build tool decides to re-run the step or skip it
run_ninja
assert_exit_success
assert_file_content_equals out.txt "data"
