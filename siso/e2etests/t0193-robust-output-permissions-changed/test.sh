#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Recovery after output file made read-only
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt
EOF
echo "original" > in.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "original"

# Make output read-only and modify input to force rebuild
chmod 444 out.txt
sleep 1
echo "modified" > in.txt

# Attempt rebuild - may fail because cp cannot overwrite read-only file,
# or may succeed if the build tool removes stale outputs before commands.
run_ninja

if [ "${NINJA_EXIT}" -ne 0 ]; then
  # Build failed as expected - restore permissions and retry
  chmod 644 out.txt
  run_ninja
  assert_exit_success
fi

assert_file_content_equals out.txt "modified"
