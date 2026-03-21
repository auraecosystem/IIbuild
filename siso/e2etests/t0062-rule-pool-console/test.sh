#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: console pool behavior (depth=1)
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule interactive
  command = echo interactive_output > $out
  pool = console
build out.txt: interactive
EOF

run_ninja
assert_exit_success
assert_file_exists out.txt
assert_file_contains out.txt "interactive_output"
