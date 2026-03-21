#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Deleting intermediate output in chain causes correct rebuild
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build mid.txt: cp in.txt
build out.txt: cp mid.txt
EOF
echo "chain_data" > in.txt

run_ninja
assert_exit_success
assert_file_content_equals mid.txt "chain_data"
assert_file_content_equals out.txt "chain_data"

# Delete intermediate output
rm mid.txt

# Rebuild must regenerate both mid.txt and out.txt
run_ninja
assert_exit_success
assert_file_exists mid.txt
assert_file_content_equals mid.txt "chain_data"
assert_file_content_equals out.txt "chain_data"
