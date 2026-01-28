#!/bin/bash -eu

d="$(dirname "${BASH_SOURCE[0]}")"
FLATBUFFERS_VERSION="$(grep -oE 'github.com/google/flatbuffers v[^+]+' "${d}/go.sum" | head -1 | cut -f2 -d' ')"

if [ "$(git -C /tmp/flatbuffers tag 2>/dev/null)" != "$FLATBUFFERS_VERSION" ]; then
    echo "Flatbuffers is out of date"
    rm -rf /tmp/flatbuffers
fi
if [ ! -d /tmp/flatbuffers ]; then
    git clone -b "$FLATBUFFERS_VERSION" --single-branch --depth=1 https://github.com/google/flatbuffers.git /tmp/flatbuffers
fi

rm -f /tmp/flatc
(cd /tmp/flatbuffers &&
  USE_BAZEL_VERSION=8.4.0 bazelisk build //:flatc &&
  ln -s /tmp/flatbuffers/bazel-bin/flatc /tmp/flatc
)

exec /tmp/flatc "$@"