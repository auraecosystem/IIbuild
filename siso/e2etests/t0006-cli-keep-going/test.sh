#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: -k2 continues past first failure
. "$(dirname "$0")/../test_helper.sh"

# With -k2 (allow up to 2 failures) and only 1 failing step, the
# failure budget is never exhausted, so all steps always complete
# regardless of execution order.
cat > build.ninja <<'EOF'
rule pass
  command = echo ok > $out
rule fail_cmd
  command = false
build a.txt: fail_cmd
build b.txt: pass
build c.txt: pass
EOF

run_ninja -j1 -k2
assert_exit_failure
# Both passing targets should have been built despite a.txt failing
assert_file_exists b.txt
assert_file_exists c.txt
