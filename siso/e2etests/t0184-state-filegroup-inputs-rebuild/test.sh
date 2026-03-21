#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Changing a filegroup input triggers rebuild of dependent steps
. "$(dirname "$0")/../test_helper.sh"

skip_if_not_siso "tests filegroup-driven rebuilds"

# TODO: Filegroup inputs are currently only used for remote execution
# planning (deciding which files to upload). They do not yet participate
# in incremental rebuild decisions. Remove this skip once fixed.
skip_test "filegroup inputs do not yet trigger rebuilds"

# Create header files for the filegroup glob to find
mkdir -p includes
echo "header_v1" > includes/foo.h
echo "header_v1" > includes/bar.h

# Config defines a filegroup that globs headers and a step rule
# that adds the filegroup as additional inputs to "cc" steps.
mkdir -p build/config/siso
cat > build/config/siso/main.star <<'SISO_STAR'
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def init(ctx):
    filegroups = {
        "includes:headers": {
            "type": "glob",
            "includes": ["*.h"],
        },
    }
    step_config = {
        "rules": [
            {
                "name": "cc",
                "action": "cc",
                "inputs": ["includes:headers"],
            },
        ],
    }
    return module(
        "config",
        step_config = json.encode(step_config),
        filegroups = filegroups,
        handlers = {},
    )
SISO_STAR

cat > build.ninja <<'EOF'
rule cc
  command = cp $in $out
build out.txt: cc in.txt
EOF
echo "source" > in.txt

# First build
run_ninja
assert_exit_success
assert_file_content_equals out.txt "source"

# Verify the build is up to date
run_ninja
assert_exit_success
assert_stdout_contains "no work to do"

# Modify a header that is only known through the filegroup
# (not listed in build.ninja). This should trigger a rebuild.
sleep 1
echo "header_v2" > includes/foo.h

run_ninja
assert_exit_success
assert_stdout_not_contains "no work to do"

# Verify stable after rebuild
run_ninja
assert_exit_success
assert_stdout_contains "no work to do"
