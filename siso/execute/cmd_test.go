// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execute

import (
	"context"
	"io/fs"
	"testing"
	"time"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

func TestCanonicalizeDir(t *testing.T) {
	for _, tc := range []struct {
		name           string
		cmd            *Cmd
		ents           []merkletree.Entry
		treeInputs     []merkletree.TreeEntry
		wantEnts       []merkletree.Entry
		wantTreeInputs []merkletree.TreeEntry
	}{
		{
			name: "empty-dir",
			cmd: &Cmd{
				Dir: "",
			},
			ents: []merkletree.Entry{
				{
					Name: "out/Default",
				},
			},
			treeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
			},
			wantEnts: []merkletree.Entry{
				{
					Name: "out/Default",
				},
			},
			wantTreeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
			},
		},
		{
			name: "dot-dir",
			cmd: &Cmd{
				Dir: "",
			},
			ents: []merkletree.Entry{
				{
					Name: "out/Default",
				},
			},
			treeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
			},
			wantEnts: []merkletree.Entry{
				{
					Name: "out/Default",
				},
			},
			wantTreeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
			},
		},
		{
			name: "canonicalize-dir",
			cmd: &Cmd{
				Dir: "out/Default",
			},
			ents: []merkletree.Entry{
				{
					Name: "out/Default/file",
				},
				{
					Name: "out/Default/dir/file",
				},
				{
					Name: "file",
				},
				{
					Name: "dir/file",
				},
			},
			treeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
				{
					Name: "out/Default/sdk",
				},
			},
			wantEnts: []merkletree.Entry{
				{
					Name: "out/x/file",
				},
				{
					Name: "out/x/dir/file",
				},
				{
					Name: "file",
				},
				{
					Name: "dir/file",
				},
			},
			wantTreeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
				{
					Name: "out/x/sdk",
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			ents, treeInputs := tc.cmd.canonicalizeDir(ctx, tc.ents, tc.treeInputs)
			if diff := cmp.Diff(ents, tc.wantEnts, cmp.Comparer(cmpDigestData)); diff != "" {
				t.Errorf("ents: -got +want:\n%s", diff)
			}
			if diff := cmp.Diff(treeInputs, tc.wantTreeInputs); diff != "" {
				t.Errorf("treeInputs: -got +want:\n%s", diff)
			}
		})
	}
}

func cmpDigestData(a, b digest.Data) bool {
	if a.IsZero() == b.IsZero() {
		return true
	}
	return a.Digest() == b.Digest()
}

func TestEntriesFromResult_Auxiliary(t *testing.T) {
	ctx := t.Context()
	now := time.Now()

	d1 := digest.Digest{Hash: "hash1", SizeBytes: 1}
	d2 := digest.Digest{Hash: "hash2", SizeBytes: 2}
	tree := &rpb.Tree{
		Root: &rpb.Directory{
			Files: []*rpb.FileNode{
				{
					Name:   "file",
					Digest: d1.Proto(),
				},
			},
		},
	}
	treeData, err := digest.FromProtoMessage(tree)
	if err != nil {
		t.Fatal(err)
	}
	d3 := treeData.Digest()

	cmd := &Cmd{
		Dir: "out/Default",
		Outputs: []string{
			"out/Default/main.o",
		},
		AuxiliaryLogOutputFiles: []string{
			"out/Default/aux.d",
		},
		AuxiliaryLogOutputDirs: []string{
			"out/Default/aux_dir",
		},
		outfiles: map[string]bool{
			"out/Default/main.o": true,
		},
		actionResult: &rpb.ActionResult{
			OutputFiles: []*rpb.OutputFile{
				{Path: "main.o", Digest: d1.Proto()},
				{Path: "aux.d", Digest: d2.Proto()},
			},
			OutputDirectories: []*rpb.OutputDirectory{
				{Path: "aux_dir", TreeDigest: d3.Proto()},
			},
		},
	}

	ds := mockDataSource{}
	entries, additionalEntries := cmd.entriesFromResult(ctx, ds, now)

	// Verify main outputs (entries)
	wantEntries := []hashfs.UpdateEntry{
		{
			Name: "out/Default/main.o",
			Entry: &merkletree.Entry{
				Name: "out/Default/main.o",
				Data: digest.NewData(ds.Source(ctx, d1, "out/Default/main.o"), d1),
			},
			UpdatedTime: now,
			ModTime:     now,
			IsChanged:   true,
			Mode:        0644,
		},
	}
	if diff := cmp.Diff(entries, wantEntries, cmpopts.IgnoreUnexported(hashfs.UpdateEntry{}, merkletree.Entry{}, digest.Data{}), cmpopts.IgnoreFields(hashfs.UpdateEntry{}, "Action")); diff != "" {
		t.Errorf("entries mismatch (-got +want):\n%s", diff)
	}

	// Verify additional outputs (should be empty for auxiliary outputs)
	if len(additionalEntries) != 0 {
		t.Errorf("additionalEntries: got %q, want empty", additionalEntries)
	}

}

// TestEntriesFromResult_DirOutput verifies that when OutputDirectories
// contains the root directory entry (as preserved by remoteexec after
// tree expansion), entriesFromResult produces both:
// - a directory entry with CmdHash for the root directory itself
// - file entries with CmdHash for files under the directory output
func TestEntriesFromResult_DirOutput(t *testing.T) {
	ctx := t.Context()
	now := time.Now()

	d1 := digest.Digest{Hash: "hash1", SizeBytes: 5}
	treeDg := digest.Digest{Hash: "tree1", SizeBytes: 10}

	cmd := &Cmd{
		Dir: "out/Default",
		OutputDirs: []string{
			"out/Default/gendir",
		},
		outfiles: map[string]bool{
			"out/Default/gendir": true,
		},
		CmdHash: []byte("test-cmd-hash"),
		actionResult: &rpb.ActionResult{
			// After remoteexec expansion, OutputFiles contains
			// the flattened files from the tree.
			OutputFiles: []*rpb.OutputFile{
				{Path: "gendir/hello.txt", Digest: d1.Proto()},
			},
			// The root directory entry is kept by remoteexec
			// so entriesFromResult creates a hashfs dir entry.
			OutputDirectories: []*rpb.OutputDirectory{
				{Path: "gendir", TreeDigest: treeDg.Proto()},
			},
		},
	}

	ds := mockDataSource{}
	entries, additionalEntries := cmd.entriesFromResult(ctx, ds, now)

	// gendir/hello.txt should be in entries (with CmdHash) because
	// isOutputFile walks up to "out/Default/gendir" which is in outfiles.
	wantEntries := []hashfs.UpdateEntry{
		{
			Name: "out/Default/gendir/hello.txt",
			Entry: &merkletree.Entry{
				Name: "out/Default/gendir/hello.txt",
				Data: digest.NewData(ds.Source(ctx, d1, "out/Default/gendir/hello.txt"), d1),
			},
			UpdatedTime: now,
			ModTime:     now,
			IsChanged:   true,
			Mode:        0644,
			CmdHash:     []byte("test-cmd-hash"),
		},
		{
			Name: "out/Default/gendir",
			Entry: &merkletree.Entry{
				Name: "out/Default/gendir",
			},
			UpdatedTime: now,
			ModTime:     now,
			IsChanged:   true,
			Mode:        fs.FileMode(0755) | fs.ModeDir,
			CmdHash:     []byte("test-cmd-hash"),
		},
	}
	if diff := cmp.Diff(entries, wantEntries, cmpopts.IgnoreUnexported(hashfs.UpdateEntry{}, merkletree.Entry{}, digest.Data{}), cmpopts.IgnoreFields(hashfs.UpdateEntry{}, "Action")); diff != "" {
		t.Errorf("entries mismatch (-got +want):\n%s", diff)
	}
	if len(additionalEntries) != 0 {
		t.Errorf("additionalEntries: got %d, want 0", len(additionalEntries))
	}
}

func TestIsOutputFile(t *testing.T) {
	cmd := &Cmd{
		outfiles: map[string]bool{
			"out/Default/main.o":  true,
			"out/Default/gendir": true,
		},
	}
	for _, tc := range []struct {
		name string
		path string
		want bool
	}{
		{name: "exact match", path: "out/Default/main.o", want: true},
		{name: "dir match", path: "out/Default/gendir", want: true},
		{name: "file under dir", path: "out/Default/gendir/foo.txt", want: true},
		{name: "nested under dir", path: "out/Default/gendir/sub/bar.txt", want: true},
		{name: "unrelated file", path: "out/Default/other.o", want: false},
		{name: "partial prefix", path: "out/Default/gendir_extra/foo.txt", want: false},
		{name: "absolute path no match", path: "/usr/local/bin/tool", want: false},
		{name: "root path", path: "/", want: false},
		{name: "empty path", path: "", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := cmd.isOutputFile(tc.path)
			if got != tc.want {
				t.Errorf("isOutputFile(%q) = %v; want %v", tc.path, got, tc.want)
			}
		})
	}
}

type mockDataSource struct{}

func (mockDataSource) Source(ctx context.Context, d digest.Digest, name string) digest.Source {
	return nil
}

func (mockDataSource) Close(ctx context.Context) error { return nil }
