#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: -w phonycycle=err vs =warn
. "$(dirname "$0")/../test_helper.sh"

# Phony self-reference as default target so the cycle is actually visited
cat > build.ninja <<'EOF'
build a: phony a
default a
EOF

# Default behavior depends on the variant:
# - ninja defaults to phonycycle=warn (success)
# - siso defaults to phonycycle=err (failure)
run_ninja
if [ "${NINJA_VARIANT}" = "siso" ]; then
  assert_exit_failure
else
  assert_exit_success
  assert_stderr_contains "phony target"
fi

# Explicit warn mode: the self-reference is removed, build succeeds
run_ninja -w phonycycle=warn
assert_exit_success
assert_stderr_contains "phony target"

# Explicit error mode: self-reference is detected, build fails
run_ninja -w phonycycle=err
assert_exit_failure
