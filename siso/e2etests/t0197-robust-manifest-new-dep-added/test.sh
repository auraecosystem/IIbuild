#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Adding a new implicit dependency triggers rebuild
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule cat
  command = cat $in > $out
build out.txt: cat in.txt
EOF
echo "data" > in.txt

run_ninja
assert_exit_success
assert_file_content_equals out.txt "data"

# Verify up-to-date
run_ninja
assert_exit_success
assert_stdout_contains "no work to do"

# Add a new implicit dependency to the build edge
echo "extra" > extra.txt
cat > build.ninja <<'EOF'
rule cat
  command = cat $in > $out
build out.txt: cat in.txt | extra.txt
EOF

# Must rebuild because the dependency set changed
run_ninja
assert_exit_success
assert_stdout_not_contains "no work to do"
