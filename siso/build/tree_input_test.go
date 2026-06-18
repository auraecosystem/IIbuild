// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/reapitest"
)

// Regression test for the "poisoned subtree" bug: when subtree.init finds the
// root digest already present in CAS it returns nil and spawns a *background*
// best-effort re-upload of the subtree's leaf blobs. If that background upload
// fails (e.g. a transient DeadlineExceeded under load), it must NOT cause
// later treeInput callers to receive an error -- the digest is valid, so
// dropping the TreeEntry would ship a remote action with an incomplete input
// root (observed as `fatal error: '<algorithm>' file not found` on the remote
// worker).
func TestTreeInput_BackgroundUploadFailureNotPoisoning(t *testing.T) {
	ctx := context.Background()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hdrDir := filepath.Join(dir, "third_party/libc++/src/include")
	if err := os.MkdirAll(hdrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hdrDir, "algorithm"), []byte("// algorithm\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "out/siso"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Interceptor:
	//   - The first FindMissingBlobs after `armed` is the subtree.init root
	//     check. Return "nothing missing" so init takes the
	//     subtree-data-is-ready / background-upload branch.
	//   - Any BatchUpdateBlobs after `armed` (i.e. the background goroutine's
	//     leaf upload) fails with DeadlineExceeded.
	var armed atomic.Bool
	var rootCheckLied atomic.Bool
	batchUpdateFailed := make(chan struct{}, 16)
	fake := &reapitest.Fake{
		UnaryInterceptor: func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			if !armed.Load() {
				return handler(ctx, req)
			}
			switch {
			case strings.HasSuffix(info.FullMethod, "/FindMissingBlobs") && rootCheckLied.CompareAndSwap(false, true):
				return &rpb.FindMissingBlobsResponse{}, nil
			case strings.HasSuffix(info.FullMethod, "/BatchUpdateBlobs"):
				select {
				case batchUpdateFailed <- struct{}{}:
				default:
				}
				return nil, status.Error(codes.DeadlineExceeded, "injected: simulated CAS overload")
			}
			return handler(ctx, req)
		},
	}
	rc := reapitest.New(ctx, t, fake)

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hashFS.Close(ctx) })

	const treeDir = "third_party/libc++/src/include"
	b := &Builder{
		path:        NewPath(dir, "out/siso"),
		hashFS:      hashFS,
		reapiclient: rc,
		graph: fakeGraph{inputDeps: map[string][]string{
			treeDir + ":headers": {treeDir + "/algorithm"},
		}},
	}

	armed.Store(true)

	// 1) First call: interceptor lies "root in CAS" -> init returns nil and
	//    spawns the background fullUpload goroutine.
	te1, err := b.treeInput(ctx, treeDir, ":headers", nil)
	if err != nil {
		t.Fatalf("first treeInput (background-upload path): %v", err)
	}
	if te1.Digest.SizeBytes == 0 {
		t.Fatalf("first treeInput: zero digest %v", te1.Digest)
	}

	// Wait for the background goroutine to hit BatchUpdateBlobs and fail.
	select {
	case <-batchUpdateFailed:
	case <-time.After(10 * time.Second):
		t.Fatal("background upload never reached BatchUpdateBlobs")
	}
	waitForSubtreeSettled(t, b, treeDir)

	// 2) Next caller -- another step sharing the same -isystem dir. It MUST
	//    still get the (valid) tree entry. With the bug, st.init returns the
	//    poisoned background error and treeInputs() silently drops the entry,
	//    so the action ships with an empty libc++ input root.
	te2, err := b.treeInput(ctx, treeDir, ":headers", nil)
	if err != nil {
		t.Fatalf("treeInput after background upload failure: got error %v; "+
			"background best-effort upload must not poison the cached subtree "+
			"(root digest %v was reported present in CAS)", err, te1.Digest)
	}
	if te2.Digest != te1.Digest {
		t.Fatalf("treeInput after background upload failure: digest=%v want %v", te2.Digest, te1.Digest)
	}
}

// waitForSubtreeSettled waits until either the cached subtree's err is set
// (bug present) or a short grace period elapses (fix applied -- err is never
// set). Either way the subsequent treeInput call observes the steady state.
func waitForSubtreeSettled(t *testing.T, b *Builder, dir string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if v, ok := b.trees.Load(dir); ok {
			st := v.(*subtree)
			st.mu.Lock()
			e := st.err
			st.mu.Unlock()
			if e != nil {
				return
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
}
