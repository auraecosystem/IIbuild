#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: phony target with only order-only deps is NOT always dirty.
# In Ninja, only a phony with absolutely no inputs (no explicit, no implicit,
# no order-only) is always dirty. A phony with order-only deps should not
# force dependents to rebuild on every invocation.
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule touch
  command = touch $out
build dep.txt: touch
build group: phony || dep.txt
build out.txt: touch group
EOF

# First build
run_ninja
assert_exit_success
assert_file_exists out.txt

# Second build with no changes - should be up to date
run_ninja
assert_exit_success
assert_output_contains "no work to do"
