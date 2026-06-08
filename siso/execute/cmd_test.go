// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execute

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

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
				WorkDir: "",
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
				WorkDir: "",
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
				WorkDir: "out/Default",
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
		WorkDir: "out/Default",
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
	// cmp.Diff ignores digest.Data's unexported fields, so the content digest
	// is not compared above. Assert it explicitly: main.o must carry d1.
	if len(entries) == 1 {
		if got := entries[0].Entry.Data.Digest(); got != d1 {
			t.Errorf("main.o entry digest = %v, want %v", got, d1)
		}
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
		WorkDir: "out/Default",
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
	// cmp.Diff ignores digest.Data's unexported fields, so assert the
	// flattened file's content digest explicitly: gendir/hello.txt must
	// carry d1, the digest from the result's OutputFiles.
	gotHello := false
	for _, e := range entries {
		if e.Name != "out/Default/gendir/hello.txt" {
			continue
		}
		gotHello = true
		if got := e.Entry.Data.Digest(); got != d1 {
			t.Errorf("gendir/hello.txt digest = %v, want %v", got, d1)
		}
	}
	if !gotHello {
		t.Errorf("entries missing out/Default/gendir/hello.txt; got %v", entries)
	}
	if len(additionalEntries) != 0 {
		t.Errorf("additionalEntries: got %d, want 0", len(additionalEntries))
	}
}

// TestEntriesFromResult_DirOutput_SubdirsHaveCmdHash verifies that
// when an action result contains the root output dir AND nested
// subdirs (as remoteexec produces after merkletree.Traverse), every
// dir entry carries CmdHash, not just the root.
//
// Rationale: cmdhash on a hashfs entry marks it as generated output
// of this step. That flag drives reconciliation on state reload
// (initDir/initFile, handleBeforeLocal, handleAfterLocal). Subdirs
// of a dir output are as much a product of the step as the root dir
// itself, so they must participate in the same reconciliation logic.
func TestEntriesFromResult_DirOutput_SubdirsHaveCmdHash(t *testing.T) {
	ctx := t.Context()
	now := time.Now()

	d1 := digest.Digest{Hash: "hash1", SizeBytes: 5}
	rootTreeDg := digest.Digest{Hash: "tree1", SizeBytes: 10}
	subTreeDg := digest.Digest{Hash: "tree2", SizeBytes: 8}
	deepTreeDg := digest.Digest{Hash: "tree3", SizeBytes: 6}

	cmd := &Cmd{
		WorkDir: "out/Default",
		OutputDirs: []string{
			"out/Default/gendir",
		},
		outfiles: map[string]bool{
			"out/Default/gendir": true,
		},
		CmdHash: []byte("test-cmd-hash"),
		actionResult: &rpb.ActionResult{
			OutputFiles: []*rpb.OutputFile{
				{Path: "gendir/hello.txt", Digest: d1.Proto()},
				{Path: "gendir/sub/nested.txt", Digest: d1.Proto()},
			},
			// remoteexec.processResult appends the root dir AND
			// every subdir from merkletree.Traverse to this slice.
			OutputDirectories: []*rpb.OutputDirectory{
				{Path: "gendir", TreeDigest: rootTreeDg.Proto()},
				{Path: "gendir/sub", TreeDigest: subTreeDg.Proto()},
				{Path: "gendir/sub/deep", TreeDigest: deepTreeDg.Proto()},
			},
		},
	}

	ds := mockDataSource{}
	entries, _ := cmd.entriesFromResult(ctx, ds, now)

	// Every dir entry (root and subdirs) must be present with CmdHash.
	want := map[string]bool{
		"out/Default/gendir":          false,
		"out/Default/gendir/sub":      false,
		"out/Default/gendir/sub/deep": false,
	}
	for i := range entries {
		if _, ok := want[entries[i].Name]; !ok {
			continue
		}
		want[entries[i].Name] = true
		if len(entries[i].CmdHash) == 0 {
			t.Errorf("%s CmdHash is empty; want non-empty", entries[i].Name)
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("missing dir entry %s", name)
		}
	}
}

// TestEntriesFromResult_DirOutput_SymlinkInside verifies that a
// symlink reached by merkletree.Traverse from inside a dir output
// is recorded as an entry with CmdHash. remoteexec.processResult
// flattens child symlinks of a dir output into result.OutputSymlinks,
// so the symlink branch of entriesFromResult receives them.
// They are generated outputs of the step and must be tagged with
// CmdHash so the reconciliation path treats them accordingly.
func TestEntriesFromResult_DirOutput_SymlinkInside(t *testing.T) {
	ctx := t.Context()
	now := time.Now()

	treeDg := digest.Digest{Hash: "tree1", SizeBytes: 10}

	cmd := &Cmd{
		WorkDir: "out/Default",
		OutputDirs: []string{
			"out/Default/gendir",
		},
		outfiles: map[string]bool{
			"out/Default/gendir": true,
		},
		CmdHash: []byte("test-cmd-hash"),
		actionResult: &rpb.ActionResult{
			OutputSymlinks: []*rpb.OutputSymlink{
				{Path: "gendir/link", Target: "hello.txt"},
			},
			OutputDirectories: []*rpb.OutputDirectory{
				{Path: "gendir", TreeDigest: treeDg.Proto()},
			},
		},
	}

	ds := mockDataSource{}
	entries, additionalEntries := cmd.entriesFromResult(ctx, ds, now)

	var linkEnt *hashfs.UpdateEntry
	for i := range entries {
		if entries[i].Name == "out/Default/gendir/link" {
			linkEnt = &entries[i]
			break
		}
	}
	if linkEnt == nil {
		t.Fatalf("missing symlink entry out/Default/gendir/link; got entries: %v", entries)
	}
	if len(linkEnt.CmdHash) == 0 {
		t.Errorf("symlink CmdHash is empty; want non-empty")
	}
	if linkEnt.Mode&fs.ModeSymlink == 0 {
		t.Errorf("symlink mode = %v; want ModeSymlink bit set", linkEnt.Mode)
	}
	if linkEnt.Entry.Target != "hello.txt" {
		t.Errorf("symlink target = %q; want %q", linkEnt.Entry.Target, "hello.txt")
	}
	if len(additionalEntries) != 0 {
		t.Errorf("additionalEntries: got %d, want 0", len(additionalEntries))
	}
}

func TestIsOutputFile(t *testing.T) {
	cmd := &Cmd{
		outfiles: map[string]bool{
			"out/Default/main.o": true,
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
		{name: "deeply nested under dir", path: "out/Default/gendir/a/b/c/d/e.txt", want: true},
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

// TestIsOutputFile_ForwardSlashSemantics verifies that isOutputFile
// uses path.Dir semantics (always forward slash), not filepath.Dir
// (which produces backslash-separated paths on Windows). c.outfiles
// keys are always forward-slash, so a filepath.Dir walk on Windows
// would fail to match parent directories.
//
// This test guards against the regression of swapping path.Dir back
// to filepath.Dir. It passes on all platforms because the behavior
// is platform-independent when using path.Dir.
func TestIsOutputFile_ForwardSlashSemantics(t *testing.T) {
	cmd := &Cmd{
		outfiles: map[string]bool{
			"out/Default/gendir": true,
		},
	}
	// path.Dir("out/Default/gendir/a/b/c.txt") walks through
	// "out/Default/gendir/a/b" -> "out/Default/gendir/a" ->
	// "out/Default/gendir" (match). This must work on every platform.
	//
	// Note: on Linux path.Dir and filepath.Dir are identical, so
	// this test alone does not prove the Windows-specific behavior.
	// It is a regression guard for the code switching back to
	// filepath.Dir, which would break c.outfiles lookups on Windows
	// where filepath.Dir returns backslash-separated paths.
	if !cmd.isOutputFile("out/Default/gendir/a/b/c.txt") {
		t.Error("isOutputFile should match a nested file under an output dir regardless of platform")
	}
}

type mockDataSource struct{}

func (mockDataSource) Source(ctx context.Context, d digest.Digest, name string) digest.Source {
	return nil
}

func (mockDataSource) Close(ctx context.Context) error { return nil }

// TestEntriesFromResult_DirOutput_AuxiliaryInnerFile verifies that a
// file produced inside a directory output is still recorded even when
// its path is also declared as an auxiliary log output. The auxiliary
// skip (IsAuxiliary && !outfiles[fname]) must not drop legitimate
// directory-output content: inner files are never in c.outfiles (only
// the dir root is), so the skip swallows them.
func TestEntriesFromResult_DirOutput_AuxiliaryInnerFile(t *testing.T) {
	ctx := t.Context()
	now := time.Now()

	d1 := digest.Digest{Hash: "hash1", SizeBytes: 5}
	cmd := &Cmd{
		WorkDir:                 "out/Default",
		OutputDirs:              []string{"out/Default/gendir"},
		AuxiliaryLogOutputFiles: []string{"out/Default/gendir/info.json"},
		outfiles: map[string]bool{
			"out/Default/gendir": true,
		},
		CmdHash: []byte("test-cmd-hash"),
		actionResult: &rpb.ActionResult{
			OutputFiles: []*rpb.OutputFile{
				{Path: "gendir/info.json", Digest: d1.Proto()},
			},
		},
	}

	ds := mockDataSource{}
	entries, _ := cmd.entriesFromResult(ctx, ds, now)
	found := false
	for _, e := range entries {
		if e.Name == "out/Default/gendir/info.json" {
			found = true
		}
	}
	if !found {
		t.Errorf("dir-output inner file out/Default/gendir/info.json not recorded (dropped by auxiliary skip)")
	}
}

// TestRecordOutputsFromLocal_JailDepfile exercises the nsjail output
// capture path with a depfile. AllOutputs() already includes the
// depfile, and RecordOutputsFromLocal appends it again, so the jail
// rename loop tries to os.Rename the depfile twice; the second rename
// fails with ENOENT and the step fails.
//
// Correct behavior: each output (including the depfile) is moved out of
// the jail exactly once and RecordOutputsFromLocal returns nil.
func TestRecordOutputsFromLocal_JailDepfile(t *testing.T) {
	ctx := t.Context()

	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	jail := filepath.Join(root, "jail")
	if err := os.MkdirAll(jail, 0755); err != nil {
		t.Fatal(err)
	}
	// Materialize the jailed outputs the action "produced".
	if err := os.WriteFile(filepath.Join(jail, "foo.o"), []byte("obj"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jail, "foo.o.d"), []byte("foo.o: foo.c\n"), 0644); err != nil {
		t.Fatal(err)
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hashFS.Close(ctx)
	if err := hashFS.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	c := &Cmd{
		WorkspaceRoot:     root,
		ExecRootInJailDir: jail,
		Outputs:           []string{"foo.o"},
		Depfile:           "foo.o.d",
		HashFS:            hashFS,
	}
	c.InitOutputs()

	if err := c.RecordOutputsFromLocal(ctx, time.Now()); err != nil {
		t.Fatalf("RecordOutputsFromLocal: %v (depfile renamed twice out of jail)", err)
	}
	for _, out := range []string{"foo.o", "foo.o.d"} {
		if _, err := os.Stat(filepath.Join(root, out)); err != nil {
			t.Errorf("output %q not captured from jail: %v", out, err)
		}
	}
}

// TestRecordOutputsFromLocal_JailDepfileAlsoOutput covers the case where
// the depfile path is also a declared output. AllOutputs then lists the
// depfile twice, and the jail capture must rename it only once: a second
// rename of the same path fails with ENOENT (the source is gone).
func TestRecordOutputsFromLocal_JailDepfileAlsoOutput(t *testing.T) {
	ctx := t.Context()

	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	jail := filepath.Join(root, "jail")
	if err := os.MkdirAll(jail, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jail, "foo.o"), []byte("obj"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jail, "foo.o.d"), []byte("foo.o: foo.c\n"), 0644); err != nil {
		t.Fatal(err)
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hashFS.Close(ctx)
	if err := hashFS.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	// foo.o.d is both a declared output and the depfile.
	c := &Cmd{
		WorkspaceRoot:     root,
		ExecRootInJailDir: jail,
		Outputs:           []string{"foo.o", "foo.o.d"},
		Depfile:           "foo.o.d",
		HashFS:            hashFS,
	}
	c.InitOutputs()

	if err := c.RecordOutputsFromLocal(ctx, time.Now()); err != nil {
		t.Fatalf("RecordOutputsFromLocal: %v (depfile-as-output renamed twice out of jail)", err)
	}
	for _, out := range []string{"foo.o", "foo.o.d"} {
		if _, err := os.Stat(filepath.Join(root, out)); err != nil {
			t.Errorf("output %q not captured from jail: %v", out, err)
		}
	}
}

// TestComputeOutputEntries_RestatContentLocal verifies that the
// restat_content local branch applies only to directory outputs. A local
// FILE output of a restat_content step must not be mtime-suppressed (no
// restoreDirMtime resets its mtime, so an mtime-stable content change would
// be missed); it must fall through to force-changed. A local DIRECTORY
// output with unchanged mtime is correctly suppressed.
func TestComputeOutputEntries_RestatContentLocal(t *testing.T) {
	mtime := time.Unix(1000, 0)
	c := &Cmd{RestatContent: true}
	c.preOutputEntries = []hashfs.UpdateEntry{
		{Name: "foo.o", ModTime: mtime},
		{Name: "gen", Mode: fs.ModeDir, ModTime: mtime},
	}
	entries := []hashfs.UpdateEntry{
		// Local file output, nil Entry, same mtime as pre.
		{Name: "foo.o", ModTime: mtime, IsLocal: true},
		// Local directory output, same mtime as pre.
		{Name: "gen", Mode: fs.ModeDir, ModTime: mtime, IsLocal: true},
	}
	got := c.computeOutputEntries(entries, time.Unix(2000, 0), nil)
	byName := make(map[string]hashfs.UpdateEntry, len(got))
	for _, e := range got {
		byName[e.Name] = e
	}
	if !byName["foo.o"].IsChanged {
		t.Errorf("restat_content local file output: IsChanged=false; want true (file outputs must not be mtime-suppressed)")
	}
	if byName["gen"].IsChanged {
		t.Errorf("restat_content local dir output, unchanged mtime: IsChanged=true; want false (directory is mtime-suppressed)")
	}
}

// TestInputTree_RejectsDirectoryRemoteInput verifies that a directory
// (trailing-slash) value in RemoteInputs is rejected: HashFS.Entries would
// expand it into files, after which the reverse map keyed on the directory
// path no longer matches and the remap would be silently dropped.
func TestInputTree_RejectsDirectoryRemoteInput(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hashFS.Close(ctx)
	if err := hashFS.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	c := &Cmd{
		WorkspaceRoot: root,
		WorkDir:       "out/siso",
		HashFS:        hashFS,
		RemoteInputs: map[string]string{
			"remote/extracted/": "obj/extracted/",
		},
	}
	_, err = c.inputTree(ctx)
	if err == nil {
		t.Fatal("inputTree with a directory remote_inputs value = nil error; want rejection")
	}
	if !strings.Contains(err.Error(), "directory") {
		t.Errorf("inputTree error = %q; want it to mention directory", err)
	}
}

// TestDeclaredOutputsAndAllOutputs verifies that DeclaredOutputs returns
// the file and directory outputs without the depfile, and AllOutputs
// adds the depfile.
func TestDeclaredOutputsAndAllOutputs(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cmd          Cmd
		wantDeclared []string
		wantAll      []string
	}{
		{
			name:         "files only",
			cmd:          Cmd{Outputs: []string{"a.o", "b.o"}},
			wantDeclared: []string{"a.o", "b.o"},
			wantAll:      []string{"a.o", "b.o"},
		},
		{
			name:         "files and dirs",
			cmd:          Cmd{Outputs: []string{"a.o"}, OutputDirs: []string{"gen"}},
			wantDeclared: []string{"a.o", "gen"},
			wantAll:      []string{"a.o", "gen"},
		},
		{
			name:         "files and depfile",
			cmd:          Cmd{Outputs: []string{"a.o"}, Depfile: "a.o.d"},
			wantDeclared: []string{"a.o"},
			wantAll:      []string{"a.o", "a.o.d"},
		},
		{
			name:         "files dirs and depfile",
			cmd:          Cmd{Outputs: []string{"a.o"}, OutputDirs: []string{"gen"}, Depfile: "a.o.d"},
			wantDeclared: []string{"a.o", "gen"},
			wantAll:      []string{"a.o", "gen", "a.o.d"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if diff := cmp.Diff(tc.wantDeclared, tc.cmd.DeclaredOutputs()); diff != "" {
				t.Errorf("DeclaredOutputs (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tc.wantAll, tc.cmd.AllOutputs()); diff != "" {
				t.Errorf("AllOutputs (-want +got):\n%s", diff)
			}
		})
	}
}

// TestAllOutputsNoAlias verifies AllOutputs does not write the depfile
// into the backing array shared with Outputs (which can have spare
// capacity from stepFileOutputs).
func TestAllOutputsNoAlias(t *testing.T) {
	outputs := make([]string, 1, 4) // len 1, cap 4: spare capacity
	outputs[0] = "a.o"
	c := Cmd{Outputs: outputs, Depfile: "a.o.d"}
	_ = c.AllOutputs()
	// The depfile must not have leaked into Outputs' backing array.
	full := c.Outputs[:cap(c.Outputs)]
	for _, s := range full[len(c.Outputs):] {
		if s == "a.o.d" {
			t.Errorf("AllOutputs wrote depfile into Outputs' backing array: %v", full)
		}
	}
}

// renameFromJail captures an output out of the nsjail exec root. A
// directory output's destination is pre-created by
// ensureActionOutputDirs and, on an incremental rebuild, already holds
// the previous build's files; os.Rename of a directory onto a non-empty
// directory fails (ENOTEMPTY), so the capture must replace it cleanly.
func TestRenameFromJail(t *testing.T) {
	t.Run("file overwrites destination", func(t *testing.T) {
		dir := t.TempDir()
		jail := filepath.Join(dir, "jail")
		dst := filepath.Join(dir, "dst")
		if err := os.MkdirAll(jail, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(jail, "out.txt"), []byte("NEW"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dst, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, "out.txt"), []byte("OLD"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := renameFromJail(filepath.Join(jail, "out.txt"), filepath.Join(dst, "out.txt")); err != nil {
			t.Fatalf("renameFromJail(file): %v", err)
		}
		got, err := os.ReadFile(filepath.Join(dst, "out.txt"))
		if err != nil || string(got) != "NEW" {
			t.Fatalf("dst content = %q, %v; want NEW", got, err)
		}
	})

	t.Run("dir onto populated destination", func(t *testing.T) {
		dir := t.TempDir()
		jail := filepath.Join(dir, "jail", "gen")
		dst := filepath.Join(dir, "out", "gen")
		if err := os.MkdirAll(jail, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(jail, "new.txt"), []byte("NEW"), 0644); err != nil {
			t.Fatal(err)
		}
		// Destination pre-created and populated by a prior build.
		if err := os.MkdirAll(dst, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, "stale.txt"), []byte("OLD"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := renameFromJail(jail, dst); err != nil {
			t.Fatalf("renameFromJail(dir onto populated dir): %v", err)
		}
		if _, err := os.Stat(filepath.Join(dst, "new.txt")); err != nil {
			t.Errorf("captured dir missing new.txt: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dst, "stale.txt")); !os.IsNotExist(err) {
			t.Errorf("stale file from previous build survived capture: err=%v", err)
		}
	})
}

func TestOutermostPaths(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   []string
		want []string
	}{
		{"file nested in dir output", []string{"gen/foo.h", "gen"}, []string{"gen"}},
		{"nested dir outputs", []string{"gen", "gen/sub"}, []string{"gen"}},
		{"siblings, no parent output", []string{"gen/a.o", "gen/b.o"}, []string{"gen/a.o", "gen/b.o"}},
		{"exact duplicate (depfile also output)", []string{"foo.o", "foo.o.d", "foo.o.d"}, []string{"foo.o", "foo.o.d"}},
		{"unrelated", []string{"gen", "other.o"}, []string{"gen", "other.o"}},
		// Sorted order can interleave a sibling between a directory root and
		// its contents ('.' < '/'): "gen/foo.stamp" sorts between "gen/foo"
		// and "gen/foo/a.o". The sibling must stay; the nested file must go.
		{"interleaved sibling", []string{"gen/foo", "gen/foo.stamp", "gen/foo/a.o"}, []string{"gen/foo", "gen/foo.stamp"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := OutermostPaths(tc.in)
			if diff := cmp.Diff(tc.want, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("OutermostPaths(%v) mismatch (-want +got):\n%s", tc.in, diff)
			}
		})
	}
}

// TestRecordOutputsFromLocal_JailNestedDirOutput covers a step that declares a
// directory output together with a file output nested inside it. The jail
// capture must rename only the outermost output (the directory), which carries
// the nested file. Renaming the nested file separately and then the directory
// would let the directory's RemoveAll of its (pre-created) destination clobber
// the just-moved nested file.
func TestRecordOutputsFromLocal_JailNestedDirOutput(t *testing.T) {
	ctx := t.Context()

	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	jail := filepath.Join(root, "jail")
	// The action produced gen/ with a nested file under it.
	if err := os.MkdirAll(filepath.Join(jail, "gen"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jail, "gen", "foo.h"), []byte("H"), 0644); err != nil {
		t.Fatal(err)
	}
	// Mimic ensureActionOutputDirs pre-creating the dir output's destination.
	if err := os.MkdirAll(filepath.Join(root, "gen"), 0755); err != nil {
		t.Fatal(err)
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hashFS.Close(ctx)
	if err := hashFS.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	c := &Cmd{
		WorkspaceRoot:     root,
		ExecRootInJailDir: jail,
		Outputs:           []string{"gen/foo.h"},
		OutputDirs:        []string{"gen"},
		HashFS:            hashFS,
	}
	c.InitOutputs()

	if err := c.RecordOutputsFromLocal(ctx, time.Now()); err != nil {
		t.Fatalf("RecordOutputsFromLocal: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "gen", "foo.h")); err != nil {
		t.Errorf("nested output gen/foo.h lost during jail capture: %v (the directory output's RemoveAll clobbered it)", err)
	}
}
