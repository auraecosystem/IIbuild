#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Circular includes produce an error
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
include a.ninja
EOF

cat > a.ninja <<'EOF'
include build.ninja
EOF

run_ninja
assert_exit_failure
assert_output_contains "include cycle"
