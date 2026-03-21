#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Rebuild when rule command string changes but semantics are equivalent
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

# Change command subtly (cp -> cat $in > $out) - same semantics, different string.
# The build tool must detect the command string change and rebuild.
cat > build.ninja <<'EOF'
rule cp
  command = cat $in > $out
build out.txt: cp in.txt
EOF

run_ninja
assert_exit_success
assert_file_content_equals out.txt "data"
assert_stdout_not_contains "no work to do"
