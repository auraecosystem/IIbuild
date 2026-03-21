#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Rebuild after output directory is deleted
. "$(dirname "$0")/../test_helper.sh"

cat > build.ninja <<'EOF'
rule mkcp
  command = mkdir -p subdir && cp $in $out
build subdir/out.txt: mkcp in.txt
EOF
echo "data" > in.txt

run_ninja
assert_exit_success
assert_dir_exists subdir
assert_file_content_equals subdir/out.txt "data"

# Delete the output directory entirely
rm -rf subdir

# Rebuild must recreate directory and output
run_ninja
assert_exit_success
assert_dir_exists subdir
assert_file_content_equals subdir/out.txt "data"
