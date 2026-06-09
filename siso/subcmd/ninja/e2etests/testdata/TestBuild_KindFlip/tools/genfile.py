# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# genfile writes its input content into a single output file, used to
# exercise a target that is a file output (the same path the dir-output
# variant produces, to drive a file<->directory kind flip).

import argparse
import os
import sys


def main():
  parser = argparse.ArgumentParser()
  parser.add_argument('--out', required=True)
  parser.add_argument('inputs', nargs='*')
  options = parser.parse_args()

  data = ''
  for input in options.inputs:
    with open(input) as f:
      data += f.read()

  parent = os.path.dirname(options.out)
  if parent:
    os.makedirs(parent, exist_ok=True)
  with open(options.out, 'w') as f:
    f.write(data)
  return 0


if __name__ == '__main__':
  sys.exit(main())
