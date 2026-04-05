// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package fusesandbox

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func skipIfNoFUSE(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skip("FUSE not available: /dev/fuse not found")
	}
}

func TestPassthroughReadFile(t *testing.T) {
	skipIfNoFUSE(t)
	workspaceRoot := t.TempDir()
	content := "hello world"
	if err := os.MkdirAll(filepath.Join(workspaceRoot, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspaceRoot, "src/a.cc"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	mountpoint := t.TempDir()
	root, server, err := MountPassthroughFS(mountpoint, workspaceRoot)
	if err != nil {
		t.Fatalf("MountPassthroughFS: %v", err)
	}
	defer server.Unmount()

	recorder := NewAccessRecorder()
	fusePath, err := root.RegisterSandbox("sb1", recorder, mountpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer root.UnregisterSandbox("sb1")

	// Read file through FUSE.
	data, err := os.ReadFile(filepath.Join(fusePath, "src/a.cc"))
	if err != nil {
		t.Fatalf("ReadFile through FUSE: %v", err)
	}
	if got, want := string(data), content; got != want {
		t.Errorf("ReadFile = %q, want %q", got, want)
	}

	// Verify recorder captured the access.
	if got, want := recorder.ObservedPaths(), []string{"src/a.cc"}; !cmp.Equal(got, want) {
		t.Errorf("ObservedPaths() = %v, want %v", got, want)
	}
}

func TestPassthroughMultipleSandboxes(t *testing.T) {
	skipIfNoFUSE(t)
	workspaceRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspaceRoot, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspaceRoot, "src/a.cc"), []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspaceRoot, "src/b.cc"), []byte("b"), 0644); err != nil {
		t.Fatal(err)
	}

	mountpoint := t.TempDir()
	root, server, err := MountPassthroughFS(mountpoint, workspaceRoot)
	if err != nil {
		t.Fatalf("MountPassthroughFS: %v", err)
	}
	defer server.Unmount()

	rec1 := NewAccessRecorder()
	rec2 := NewAccessRecorder()

	path1, err := root.RegisterSandbox("sb1", rec1, mountpoint)
	if err != nil {
		t.Fatal(err)
	}
	path2, err := root.RegisterSandbox("sb2", rec2, mountpoint)
	if err != nil {
		t.Fatal(err)
	}

	// Sandbox 1 reads a.cc, sandbox 2 reads b.cc.
	if _, err := os.ReadFile(filepath.Join(path1, "src/a.cc")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(filepath.Join(path2, "src/b.cc")); err != nil {
		t.Fatal(err)
	}

	// Each recorder should only have its own accesses.
	if got, want := rec1.ObservedPaths(), []string{"src/a.cc"}; !cmp.Equal(got, want) {
		t.Errorf("rec1.ObservedPaths() = %v, want %v", got, want)
	}
	if got, want := rec2.ObservedPaths(), []string{"src/b.cc"}; !cmp.Equal(got, want) {
		t.Errorf("rec2.ObservedPaths() = %v, want %v", got, want)
	}

	root.UnregisterSandbox("sb1")
	root.UnregisterSandbox("sb2")
}

func TestPassthroughConcurrentRegistration(t *testing.T) {
	skipIfNoFUSE(t)
	workspaceRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspaceRoot, "hello.txt"), []byte("hi"), 0644); err != nil {
		t.Fatal(err)
	}

	mountpoint := t.TempDir()
	root, server, err := MountPassthroughFS(mountpoint, workspaceRoot)
	if err != nil {
		t.Fatalf("MountPassthroughFS: %v", err)
	}
	defer server.Unmount()

	const n = 20
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			rec := NewAccessRecorder()
			sbID := t.Name() + "-" + string(rune('A'+i))
			path, err := root.RegisterSandbox(sbID, rec, mountpoint)
			if err != nil {
				errs[i] = err
				return
			}
			defer root.UnregisterSandbox(sbID)

			_, err = os.ReadFile(filepath.Join(path, "hello.txt"))
			if err != nil {
				errs[i] = err
				return
			}

			if got, want := rec.ObservedPaths(), []string{"hello.txt"}; !cmp.Equal(got, want) {
				errs[i] = &testError{msg: "ObservedPaths() mismatch"}
			}
		})
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("goroutine %d: %v", i, err)
		}
	}
}

type testError struct {
	msg string
}

func (e *testError) Error() string { return e.msg }

func TestPassthroughDirectoryListing(t *testing.T) {
	skipIfNoFUSE(t)
	workspaceRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspaceRoot, "src/base"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspaceRoot, "src/base/a.cc"), []byte("a"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspaceRoot, "src/base/b.cc"), []byte("b"), 0644); err != nil {
		t.Fatal(err)
	}

	mountpoint := t.TempDir()
	root, server, err := MountPassthroughFS(mountpoint, workspaceRoot)
	if err != nil {
		t.Fatalf("MountPassthroughFS: %v", err)
	}
	defer server.Unmount()

	rec := NewAccessRecorder()
	path, err := root.RegisterSandbox("sb1", rec, mountpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer root.UnregisterSandbox("sb1")

	entries, err := os.ReadDir(filepath.Join(path, "src/base"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got, want := names, []string{"a.cc", "b.cc"}; !cmp.Equal(got, want) {
		t.Errorf("ReadDir = %v, want %v", got, want)
	}
}

func TestPassthroughSymlink(t *testing.T) {
	skipIfNoFUSE(t)
	workspaceRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspaceRoot, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspaceRoot, "src/real.cc"), []byte("real"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.cc", filepath.Join(workspaceRoot, "src/link.cc")); err != nil {
		t.Fatal(err)
	}

	mountpoint := t.TempDir()
	root, server, err := MountPassthroughFS(mountpoint, workspaceRoot)
	if err != nil {
		t.Fatalf("MountPassthroughFS: %v", err)
	}
	defer server.Unmount()

	rec := NewAccessRecorder()
	path, err := root.RegisterSandbox("sb1", rec, mountpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer root.UnregisterSandbox("sb1")

	// Read through symlink.
	data, err := os.ReadFile(filepath.Join(path, "src/link.cc"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), "real"; got != want {
		t.Errorf("ReadFile(link) = %q, want %q", got, want)
	}
}
