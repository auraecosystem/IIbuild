# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

# gendir writes its input content into <out_dir>/data and pins the member's
# mtime to a fixed timestamp on every run. This reproduces a reproducible
# archive whose entries carry constant timestamps (e.g. SOURCE_DATE_EPOCH or
# zip's 1980 default): when the input changes to different content of the same
# length, the member's size and mtime are both unchanged across builds, so a
# size+mtime "did it change" shortcut would miss the content change. The
# restat_content comparison must read content to catch it.

import argparse
import os
import sys

# 2001-01-01 00:00:00 UTC, restored on every run so the member's mtime never
# advances regardless of content.
PINNED_MTIME = 978307200


def main():
  parser = argparse.ArgumentParser()
  parser.add_argument('--out_dir', required=True)
  parser.add_argument('inputs', nargs='*')
  options = parser.parse_args()

  data = ''
  for input in options.inputs:
    with open(input) as f:
      data += f.read()

  os.makedirs(options.out_dir, exist_ok=True)
  member = os.path.join(options.out_dir, 'data')
  with open(member, 'w') as f:
    f.write(data)
  os.utime(member, (PINNED_MTIME, PINNED_MTIME))
  return 0


if __name__ == '__main__':
  sys.exit(main())
