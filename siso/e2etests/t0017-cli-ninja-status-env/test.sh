#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: NINJA_STATUS format codes
. "$(dirname "$0")/../test_helper.sh"
skip_if_siso "NINJA_STATUS not supported"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
EOF
echo "data" > in.txt

NINJA_STATUS="[%f/%t] " run_ninja
assert_exit_success
assert_stdout_contains "[1/1]"
