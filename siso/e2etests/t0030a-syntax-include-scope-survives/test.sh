#!/bin/sh
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# Test: include does not destroy parent scope for parent-level rules
. "$(dirname "$0")/../test_helper.sh"

# When the parent defines a variable and includes another file, the
# parent's variables must survive for use by rules in the parent file.
# This is distinct from t0030, where the build edge is in the included
# file — here the build edge stays in the parent, so only scope
# preservation matters (not edge collection from included arenas).

cat > build.ninja <<'EOF'
myvar = from_parent
include defs.ninja
rule write
  command = echo $myvar > $out
build out.txt: write
EOF

cat > defs.ninja <<'EOF'
othervar = something
EOF

run_ninja
assert_exit_success
assert_file_contains out.txt "from_parent"
