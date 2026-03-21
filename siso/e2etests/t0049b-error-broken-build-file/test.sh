#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: broken build.ninja file produces error
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
THIS IS NOT VALID NINJA SYNTAX
EOF

run_ninja
assert_exit_failure
