#!/bin/bash
# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.
set -e

echo "=== Phase 3: Integration & CUJ Verification ==="

# 1. Paths
MOCK_CAS="/tmp/siso_mock_cas"
CAS_CACHE="$HOME/.cache/siso/cas"
WS_ROOT="$HOME/.siso/workspace"

# Clean up previous runs
# Recursively chmod to 700 first to ensure we can delete OverlayFS work subdirs and files
if [ -d "$WS_ROOT" ]; then
    chmod -R 700 "$WS_ROOT" 2>/dev/null || true
fi
rm -rf "$CAS_CACHE"
rm -rf "$WS_ROOT"
mkdir -p "$MOCK_CAS"

echo "1. Populating Mock CAS..."
echo "Hello World" > "$MOCK_CAS/a591a6d40bf420404a011733cfb7b190d62c65bf0bcda32b57b277d9ad9f146e"
echo '{"build": "successful"}' > "$MOCK_CAS/4b512511aa704117d51faa815231f958fc96b7c0d891d48b92f524a4cc48ef00"
echo "I am dynamic file!" > "$MOCK_CAS/deadbeef00000000000000000000000000000000000000000000000000000000"

# Resolve workspace binaries dir (current dir)
BIN_DIR=$(pwd)

# 2. Create a script to run INSIDE the namespace shell.
# This script simulates a developer/build tool performing operations.
cat > run_inside_ns.sh << 'EOF'
#!/bin/bash
set -e
echo "UID: $(id -u), GID: $(id -g)"
echo "CWD: $(pwd)"

echo "1. Verifying Virtual Files (Build Without Bytes)..."
ls -la
# Cache should be empty at start
CAS_CACHE="$HOME/.cache/siso/cas"
echo "Cache files count (should be 0): $(find "$CAS_CACHE" -type f | wc -l)"

echo "2. Verifying On-Demand Fetching (Read)..."
CONTENT=$(cat input.txt)
echo "input.txt: '$CONTENT'"
if [ "$CONTENT" != "Hello World" ]; then
    echo "FAIL: Incorrect content for input.txt"
    exit 1
fi
# Cache should now contain the file
echo "Cache files count (should be 1): $(find "$CAS_CACHE" -type f | wc -l)"

echo "3. Verifying Local Write (OverlayFS upperdir)..."
echo "my output content" > output.txt
ls -la

echo "4. Verifying Copy-Up (Modify virtual file)..."
echo "modified json" >> config.json
cat config.json

echo "5. Testing gRPC RegisterFiles (Dynamic Registration)..."
$BIN_DIR/bin/verify_client

echo "6. Verifying Dynamically Registered File..."
ls -la dynamic_dir/
DYNAMIC_CONTENT=$(cat dynamic_dir/dynamic_input.txt)
echo "dynamic_input.txt: '$DYNAMIC_CONTENT'"
if [ "$DYNAMIC_CONTENT" != "I am dynamic file!" ]; then
    echo "FAIL: Incorrect content for dynamic_input.txt"
    exit 1
fi
echo "=== Inside Namespace: ALL TESTS PASSED ==="
EOF
chmod +x run_inside_ns.sh

echo "3. Starting Siso Workspace Namespace Wrapper..."
# Run siso-workspace and pass the script as the command to execute in the namespace.
# Use a hardcoded workspace ID for verification
export BIN_DIR
./bin/siso-workspace -id test-integration-ws "$BIN_DIR/run_inside_ns.sh"

echo "4. Verifying Cleanup on Host Disk..."
# Ensure lower, work, merged are gone
WS_DIR="$WS_ROOT/test-integration-ws"
if [ -d "$WS_DIR/merged" ] || [ -d "$WS_DIR/work" ] || [ -d "$WS_DIR/lower" ]; then
    echo "FAIL: Dirs not cleaned up!"
    exit 1
fi
echo "PASS: Temporary directories are cleaned up."

echo "5. Verifying Preserved Local Writes on Host..."
UPPER_DIR="$WS_DIR/upper"
ls -la "$UPPER_DIR"
# Owner should be host user
OWNER=$(stat -c '%U' "$UPPER_DIR/output.txt")
echo "output.txt owner: $OWNER"
if [ "$OWNER" != "$(whoami)" ]; then
    echo "FAIL: File not owned by host user!"
    exit 1
fi

echo "output.txt content:"
cat "$UPPER_DIR/output.txt"

echo "config.json content:"
cat "$UPPER_DIR/config.json"

# Clean up script
rm -f run_inside_ns.sh

echo "=== END-TO-END INTEGRATION SUCCESS! ==="
