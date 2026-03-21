#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Input with future timestamp is rejected safely
. "$(dirname "$0")/../test_helper.sh"

skip_if_not_siso "siso rejects future timestamps"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
EOF
echo "future_data" > in.txt

# Set input timestamp far in the future
touch -d "2099-01-01" in.txt 2>/dev/null || skip_test "cannot set future timestamp"

# Siso should reject inputs with future timestamps as a safety measure
run_ninja
assert_exit_failure
assert_output_contains "future mtime"
