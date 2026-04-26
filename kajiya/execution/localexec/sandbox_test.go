// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
)

// TestUploadOutputDirectoryFormat exercises Command.output_directory_format:
// each format must populate exactly the digest fields the client asked for,
// and the underlying CAS must contain the blob shapes those digests refer
// to (Tree blob and/or per-Directory blobs).
func TestUploadOutputDirectoryFormat(t *testing.T) {
	tests := []struct {
		name        string
		format      repb.Command_OutputDirectoryFormat
		wantTree    bool
		wantRootDir bool
	}{
		{"tree only (default)", repb.Command_TREE_ONLY, true, false},
		{"directory only", repb.Command_DIRECTORY_ONLY, false, true},
		{"tree and directory", repb.Command_TREE_AND_DIRECTORY, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cas, err := blobstore.New(context.Background(), filepath.Join(t.TempDir(), "cas"), true)
			if err != nil {
				t.Fatalf("blobstore.New: %v", err)
			}

			// Stage an "out" directory tree with a single file. The file
			// blob also goes into the CAS (Adopt-style move replaced with
			// Put+leave-on-disk; the helper only uploads Directory/Tree).
			dirRoot := filepath.Join(t.TempDir(), "out")
			if err := os.MkdirAll(dirRoot, 0755); err != nil {
				t.Fatalf("MkdirAll: %v", err)
			}
			fileContent := []byte("hello")
			if err := os.WriteFile(filepath.Join(dirRoot, "x.txt"), fileContent, 0644); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			// uploadOutputDirectory references the file digest from inside
			// the Directory proto but doesn't itself put the file in CAS;
			// we put it ahead of time so the digest references can be
			// validated against the CAS.
			fileDigest, err := cas.Put(fileContent)
			if err != nil {
				t.Fatalf("cas.Put(file): %v", err)
			}

			sb := &Sandbox{cas: cas}
			od, err := sb.uploadOutputDirectory(dirRoot, "out", tc.format)
			if err != nil {
				t.Fatalf("uploadOutputDirectory: %v", err)
			}

			if (od.TreeDigest != nil) != tc.wantTree {
				t.Errorf("TreeDigest set = %v, want %v", od.TreeDigest != nil, tc.wantTree)
			}
			if (od.RootDirectoryDigest != nil) != tc.wantRootDir {
				t.Errorf("RootDirectoryDigest set = %v, want %v", od.RootDirectoryDigest != nil, tc.wantRootDir)
			}
			if !od.IsTopologicallySorted {
				t.Error("IsTopologicallySorted = false, want true")
			}

			if od.TreeDigest != nil {
				d, err := digest.NewFromProto(od.TreeDigest)
				if err != nil {
					t.Fatalf("parse tree digest: %v", err)
				}
				blob, err := cas.Get(d)
				if err != nil {
					t.Fatalf("get tree blob: %v", err)
				}
				tree := &repb.Tree{}
				if err := proto.Unmarshal(blob, tree); err != nil {
					t.Fatalf("unmarshal tree: %v", err)
				}
				if got, want := len(tree.Root.Files), 1; got != want {
					t.Errorf("tree.Root.Files: got %d, want %d", got, want)
				}
				if !proto.Equal(tree.Root.Files[0].Digest, fileDigest.ToProto()) {
					t.Errorf("tree file digest = %v, want %v", tree.Root.Files[0].Digest, fileDigest.ToProto())
				}
			}

			if od.RootDirectoryDigest != nil {
				d, err := digest.NewFromProto(od.RootDirectoryDigest)
				if err != nil {
					t.Fatalf("parse root dir digest: %v", err)
				}
				blob, err := cas.Get(d)
				if err != nil {
					t.Fatalf("get root directory blob: %v", err)
				}
				dir := &repb.Directory{}
				if err := proto.Unmarshal(blob, dir); err != nil {
					t.Fatalf("unmarshal directory: %v", err)
				}
				if got, want := len(dir.Files), 1; got != want {
					t.Errorf("root.Files: got %d, want %d", got, want)
				}
			}
		})
	}
}

// TestUploadOutputDirectoryTopologicallySorted verifies that the Tree blob's
// children list is in post-order: every Directory referenced by another
// Directory in the list appears before its referrer. This is the property
// OutputDirectory.is_topologically_sorted advertises.
func TestUploadOutputDirectoryTopologicallySorted(t *testing.T) {
	cas, err := blobstore.New(context.Background(), filepath.Join(t.TempDir(), "cas"), true)
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}

	// Build a small nested tree:
	//   out/
	//     a/
	//       deep/leaf.txt
	//     b/leaf.txt
	dirRoot := filepath.Join(t.TempDir(), "out")
	for _, p := range []string{
		filepath.Join(dirRoot, "a", "deep"),
		filepath.Join(dirRoot, "b"),
	} {
		if err := os.MkdirAll(p, 0755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
	}
	for _, f := range []string{
		filepath.Join(dirRoot, "a", "deep", "leaf.txt"),
		filepath.Join(dirRoot, "b", "leaf.txt"),
	} {
		if err := os.WriteFile(f, []byte("x"), 0644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if _, err := cas.Put([]byte("x")); err != nil {
			t.Fatalf("cas.Put(file): %v", err)
		}
	}

	sb := &Sandbox{cas: cas}
	od, err := sb.uploadOutputDirectory(dirRoot, "out", repb.Command_TREE_ONLY)
	if err != nil {
		t.Fatalf("uploadOutputDirectory: %v", err)
	}
	if !od.IsTopologicallySorted {
		t.Fatal("IsTopologicallySorted = false, want true")
	}

	d, err := digest.NewFromProto(od.TreeDigest)
	if err != nil {
		t.Fatalf("parse tree digest: %v", err)
	}
	blob, err := cas.Get(d)
	if err != nil {
		t.Fatalf("get tree blob: %v", err)
	}
	tree := &repb.Tree{}
	if err := proto.Unmarshal(blob, tree); err != nil {
		t.Fatalf("unmarshal tree: %v", err)
	}

	// Walk children in order, recording each directory's digest as it is
	// "seen". Any DirectoryNode reference must point at an already-seen
	// directory; otherwise the list is not topologically sorted.
	seen := map[string]bool{}
	for i, child := range tree.Children {
		for _, sub := range child.Directories {
			key := sub.Digest.Hash
			if !seen[key] {
				t.Errorf("children[%d] references digest %s before it appears in the list", i, key)
			}
		}
		cd, err := digest.FromMessage(child)
		if err != nil {
			t.Fatalf("digest.FromMessage(children[%d]): %v", i, err)
		}
		seen[cd.Hash] = true
	}
	// And the root must reference only seen children.
	for _, sub := range tree.Root.Directories {
		if !seen[sub.Digest.Hash] {
			t.Errorf("root references digest %s that is not in tree.Children", sub.Digest.Hash)
		}
	}
}
