# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

"""Simulates a C compiler: reads source + included header, writes output + depfile."""

import argparse
import os
import sys


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("-o", required=True)
    parser.add_argument("-MF", required=True)
    parser.add_argument("-c", required=True)
    options = parser.parse_args()

    with open(options.c) as f:
        source = f.read()

    # Read the header referenced in the source
    header_path = os.path.join(os.path.dirname(options.c), "foo.h")
    with open(header_path) as f:
        header = f.read()

    with open(options.o, "w") as f:
        f.write(source + header)

    # Write depfile declaring the header as a dependency
    with open(options.MF, "w") as f:
        f.write(f"{options.o}: {options.c} {header_path}\n")


if __name__ == "__main__":
    sys.exit(main())
