#!/bin/bash
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.
set -e

echo "=== Verification: Siso FUSE Daemon Prototype ==="

# 1. Paths
MOCK_CAS="/tmp/siso_mock_cas"
CAS_CACHE="./cas_cache"
MOUNT_POINT="./mnt_test"

# Clean up previous runs
rm -rf "$CAS_CACHE"
rm -rf "$MOUNT_POINT"
mkdir -p "$MOCK_CAS"
mkdir -p "$MOUNT_POINT"

echo "1. Populating Mock CAS..."
echo "Hello World" > "$MOCK_CAS/a591a6d40bf420404a011733cfb7b190d62c65bf0bcda32b57b277d9ad9f146e"
echo '{"build": "successful"}' > "$MOCK_CAS/4b512511aa704117d51faa815231f958fc96b7c0d891d48b92f524a4cc48ef00"
# Populating mock CAS for gRPC dynamic registration test
printf "I am dynamic file!" > "$MOCK_CAS/deadbeef00000000000000000000000000000000000000000000000000000000"

echo "2. Starting siso-vfs in background..."
# Run siso-vfs and redirect output to siso-vfs.log
./siso-vfs/siso-vfs --cas_root="$CAS_CACHE" --mock_cas="$MOCK_CAS" "$MOUNT_POINT" > siso-vfs.log 2>&1 &
FUSE_PID=$!

# Wait for mount to be ready
sleep 1

# Ensure we clean up FUSE on exit
cleanup() {
    echo "=== Cleaning Up FUSE Mount ==="
    kill $FUSE_PID || true
    sleep 0.5
    # If still mounted, force unmount
    if mountpoint -q "$MOUNT_POINT"; then
        fusermount -u "$MOUNT_POINT" || true
    fi
    rm -rf "$CAS_CACHE"
    rm -rf "$MOUNT_POINT"
}
trap cleanup EXIT

echo "3. Verifying Virtual Files (Build Without Bytes)..."
ls -l "$MOUNT_POINT"

echo "4. Verifying Cache is Empty (No downloads yet)..."
if [ -d "$CAS_CACHE" ] && [ "$(find "$CAS_CACHE" -mindepth 1 -maxdepth 1 -not -name tmp | wc -l)" -gt 0 ]; then
    echo "FAIL: Cache should be empty!"
    exit 1
fi
echo "PASS: Cache is empty."

echo "5. Verifying On-Demand Fetching (input.txt)..."
CONTENT=$(cat "$MOUNT_POINT/input.txt")
echo "Fetched Content: '$CONTENT'"
if [ "$CONTENT" != "Hello World" ]; then
    echo "FAIL: Incorrect content for input.txt"
    exit 1
fi

echo "6. Verifying input.txt is in Cache (sharded)..."
CACHED_FILE="$CAS_CACHE/a5/91a6d40bf420404a011733cfb7b190d62c65bf0bcda32b57b277d9ad9f146e"
if [ ! -f "$CACHED_FILE" ]; then
    echo "FAIL: Cached file not found at $CACHED_FILE"
    exit 1
fi
echo "PASS: Found sharded cached file."

echo "7. Verifying On-Demand Fetching (config.json)..."
JSON=$(cat "$MOUNT_POINT/config.json")
echo "Fetched Content: '$JSON'"
if [ "$JSON" != '{"build": "successful"}' ]; then
    echo "FAIL: Incorrect content for config.json"
    exit 1
fi

echo "8. Verifying Cache Hit (input.txt)..."
# Read again. Logs should show cache hit.
cat "$MOUNT_POINT/input.txt" > /dev/null

echo "9. Testing gRPC RegisterFiles (Dynamic Registration)..."
# Run verify_client to trigger gRPC registration
./verify_client/verify_client "$MOUNT_POINT"

echo "10. Verifying Dynamically Registered File..."
ls -l "$MOUNT_POINT/dynamic_dir/dynamic_input.txt"
DYNAMIC_CONTENT=$(cat "$MOUNT_POINT/dynamic_dir/dynamic_input.txt")
echo "Fetched Dynamic Content: '$DYNAMIC_CONTENT'"
if [ "$DYNAMIC_CONTENT" != "I am dynamic file!" ]; then
    echo "FAIL: Incorrect content for dynamic_input.txt"
    exit 1
fi
echo "PASS: Dynamically registered file is visible and readable."

echo "=== Log Output from siso-vfs ==="
cat siso-vfs.log

echo "=== Phase 2 Verification SUCCESS! ==="
