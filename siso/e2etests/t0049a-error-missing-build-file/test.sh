#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: missing build.ninja file produces error
. "$(dirname "$0")/../test_helper.sh"

# Don't create any build.ninja - the directory is empty
run_ninja
assert_exit_failure
assert_output_regex "build.ninja.*([Nn]o such file|not found)"

# Also test with -f pointing to a nonexistent file
run_ninja -f nonexistent.ninja
assert_exit_failure
assert_output_regex "nonexistent.ninja.*([Nn]o such file|not found)"
