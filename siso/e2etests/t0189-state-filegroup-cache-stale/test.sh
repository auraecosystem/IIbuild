#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: New files in filegroup directories are picked up without cache deletion
. "$(dirname "$0")/../test_helper.sh"

skip_if_not_siso "tests filegroup cache staleness"

# TODO: The filegroup cache is currently invalidated only when the glob
# spec changes (dir/includes/excludes patterns), not when new files
# appear in the globbed directory. This means newly added files are
# silently missing until the cache is manually deleted or build.ninja
# is touched. Remove this skip once fixed.
skip_test "filegroup cache does not detect new files in globbed directories"

# Create initial header files
mkdir -p includes
echo "header_content" > includes/foo.h
echo "header_content" > includes/bar.h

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

# First build - filegroup cached with foo.h and bar.h
run_ninja
assert_exit_success
assert_file_contains .siso_filegroups "includes/foo.h"
assert_file_contains .siso_filegroups "includes/bar.h"

# Add a new header file WITHOUT deleting cache or touching build.ninja
echo "new_header" > includes/baz.h

# Rebuild - the new file should be picked up automatically
run_ninja
assert_exit_success
assert_file_contains .siso_filegroups "includes/baz.h"
