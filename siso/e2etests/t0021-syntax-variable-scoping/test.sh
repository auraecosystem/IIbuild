#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: File-level, rule-level, and build-level variable scoping
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
myvar = file_level
rule write
  command = echo $myvar > $out
build out.txt: write
  myvar = build_level
EOF

run_ninja
assert_exit_success
# Build-level binding should override file-level
assert_file_contains out.txt "build_level"
