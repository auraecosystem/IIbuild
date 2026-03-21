#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: multiple explicit outputs
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule gen
  command = echo a > a.txt && echo b > b.txt
build a.txt b.txt: gen
EOF

run_ninja
assert_exit_success
assert_file_exists a.txt
assert_file_exists b.txt
