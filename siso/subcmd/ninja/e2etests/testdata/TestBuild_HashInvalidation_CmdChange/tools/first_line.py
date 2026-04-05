# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

"""Extracts the first line of input and writes it to output.

Always writes the output file, even if content is identical.
"""

import sys

with open(sys.argv[1]) as f:
    line = f.readline()
with open(sys.argv[2], 'w') as f:
    f.write(line)
