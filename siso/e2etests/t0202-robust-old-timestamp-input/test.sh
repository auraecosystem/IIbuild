#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Input with very old timestamp builds correctly
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
EOF
echo "old_data" > in.txt

# Set input timestamp to near-epoch
touch -d "1970-01-02" in.txt 2>/dev/null || skip_test "cannot set old timestamp"

# Build must succeed despite very old timestamp
run_ninja
assert_exit_success
assert_file_content_equals out.txt "old_data"

# Second build should be up to date (output is newer than epoch-timestamped input)
run_ninja
assert_exit_success
assert_stdout_contains "no work to do"
