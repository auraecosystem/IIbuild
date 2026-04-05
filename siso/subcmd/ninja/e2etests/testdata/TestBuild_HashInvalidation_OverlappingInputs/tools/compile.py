# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

"""Simulates a C compiler that discovers headers via #include directives.

Parses #include "..." from the source, reads each header, concatenates
everything into the output, and writes a depfile listing discovered headers.
"""

import argparse
import os
import re
import sys


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("-o", required=True)
    parser.add_argument("-MF", required=True)
    parser.add_argument("-c", required=True)
    options = parser.parse_args()

    src_dir = os.path.dirname(options.c)
    with open(options.c) as f:
        source = f.read()

    # Discover headers from #include "..." directives.
    headers = re.findall(r'#include\s+"([^"]+)"', source)
    deps = [options.c]
    content = source
    for h in headers:
        header_path = os.path.join(src_dir, h)
        with open(header_path) as f:
            content += f.read()
        deps.append(header_path)

    with open(options.o, "w") as f:
        f.write(content)

    with open(options.MF, "w") as f:
        f.write(f"{options.o}: {' '.join(deps)}\n")


if __name__ == "__main__":
    sys.exit(main())
