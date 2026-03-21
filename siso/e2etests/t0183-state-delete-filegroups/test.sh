#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: Filegroups are correctly computed, cached, and rebuilt after deletion
. "$(dirname "$0")/../test_helper.sh"

skip_if_not_siso "tests .siso_filegroups"

# Create header files for the filegroup glob to find
mkdir -p includes
echo "header_content" > includes/foo.h
echo "header_content" > includes/bar.h

# Create a Starlark config that defines a filegroup and a step rule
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

# The filegroups cache should contain our header files
assert_file_exists .siso_filegroups
assert_file_contains .siso_filegroups "includes/foo.h"
assert_file_contains .siso_filegroups "includes/bar.h"

# Delete the filegroups cache
rm .siso_filegroups

# Rebuild should succeed with filegroups re-computed from config
run_ninja
assert_exit_success
assert_file_content_equals out.txt "source"

# Filegroups cache should be recreated with the same content
assert_file_exists .siso_filegroups
assert_file_contains .siso_filegroups "includes/foo.h"
assert_file_contains .siso_filegroups "includes/bar.h"

# Adding a new header file should be picked up after cache deletion
echo "new_header" > includes/baz.h
rm .siso_filegroups

run_ninja
assert_exit_success
assert_file_contains .siso_filegroups "includes/baz.h"
