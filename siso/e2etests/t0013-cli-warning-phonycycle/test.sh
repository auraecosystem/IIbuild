#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: -w phonycycle=err vs =warn
. "$(dirname "$0")/../test_helper.sh"
skip_if_siso "phony cycle not implemented"

# Phony self-reference as default target so the cycle is actually visited
cat > build.ninja <<'EOF'
build a: phony a
default a
EOF

# Default: ninja defaults to phonycycle=warn (success)
run_ninja
assert_exit_success
assert_stderr_contains "phony target"

# Explicit warn mode: the self-reference is removed, build succeeds
run_ninja -w phonycycle=warn
assert_exit_success
assert_stderr_contains "phony target"

# Explicit error mode: self-reference is detected, build fails
run_ninja -w phonycycle=err
assert_exit_failure
