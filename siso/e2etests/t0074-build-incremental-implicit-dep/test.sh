#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Implicit dep change triggers rebuild
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule cp
  command = cp $in $out
build out.txt: cp in.txt | implicit_dep.txt
EOF
echo "data" > in.txt
echo "dep" > implicit_dep.txt

run_ninja
assert_exit_success
assert_file_exists out.txt

sleep 1
echo "changed_dep" > implicit_dep.txt

run_ninja
assert_exit_success
assert_stdout_not_contains "no work to do"
