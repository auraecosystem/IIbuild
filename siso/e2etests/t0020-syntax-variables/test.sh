#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: $var and ${var} expansion
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
myvar = hello
rule write
  command = echo ${myvar} > $out
build out.txt: write
EOF

run_ninja
assert_exit_success
assert_file_contains out.txt "hello"
