# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

"""Reads input and writes to output. Fails if input contains 'FAIL'."""

import sys

with open(sys.argv[1]) as f:
    content = f.read()

if 'FAIL' in content:
    print('ERROR: input contains FAIL', file=sys.stderr)
    sys.exit(1)

with open(sys.argv[2], 'w') as f:
    f.write(content.upper())
