#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Phony self-reference with explicit -w phonycycle=warn succeeds
. "$(dirname "$0")/../test_helper.sh"
skip_if_siso "phony cycle not implemented"
# Need a real target as default so build has work to do
cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
build a: phony a
default out.txt
EOF
echo "data" > in.txt

run_ninja -w phonycycle=warn
assert_exit_success
# Warning should be printed
assert_stderr_contains "phony target"
