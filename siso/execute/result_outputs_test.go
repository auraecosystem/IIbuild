// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execute

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

func newHashFS(t *testing.T) (*hashfs.HashFS, string) {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	hashFS, err := hashfs.New(t.Context(), hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hashFS.Close(t.Context()) })
	if err := hashFS.WaitReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	return hashFS, root
}

// traverseTree fetches a Tree blob from ds and flattens it exactly as the
// cache-hit path (expandDirOutputs) does, returning each file's path mapped to
// its content read back from the store. Reading the content (not just checking
// the blob exists) is what proves a file carries its real bytes, so an
// empty-tree or wrong-digest regression cannot pass.
func traverseTree(t *testing.T, ds *digest.Store, td digest.Digest, base string) map[string]string {
	t.Helper()
	treeData, ok := ds.Get(td)
	if !ok {
		t.Fatalf("tree blob %s not registered in store", td)
	}
	b, err := digest.DataToBytes(t.Context(), treeData)
	if err != nil {
		t.Fatalf("read tree blob: %v", err)
	}
	parseStore := digest.NewStore()
	rootDir, err := reapi.ParseTree(t.Context(), b, parseStore)
	if err != nil {
		t.Fatalf("ParseTree: %v", err)
	}
	gotFiles, _, _ := merkletree.Traverse(t.Context(), base, rootDir, parseStore)
	contents := make(map[string]string, len(gotFiles))
	for _, f := range gotFiles {
		path := filepath.ToSlash(f.GetPath())
		blob, ok := ds.Get(digest.FromProto(f.GetDigest()))
		if !ok {
			t.Errorf("content blob for %s missing from store (would upload an unfetchable tree)", path)
			continue
		}
		data, err := digest.DataToBytes(t.Context(), blob)
		if err != nil {
			t.Errorf("read content blob for %s: %v", path, err)
			continue
		}
		contents[path] = string(data)
	}
	return contents
}

// TestDirOutputTree_RoundTrip verifies the tree built for a directory
// output round-trips through the same parse+traverse the cache-hit path
// uses, recovering every file with its exact content. A bare directory
// node with an empty tree digest (the bug) would recover nothing.
func TestDirOutputTree_RoundTrip(t *testing.T) {
	ctx := t.Context()
	hashFS, root := newHashFS(t)
	for rel, content := range map[string]string{
		"out/gen/a.txt":     "A",
		"out/gen/sub/b.txt": "BB",
		"out/gen/sub/c.txt": "CCC",
	} {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	ds := digest.NewStore()
	td, err := dirOutputTree(ctx, hashFS, root, "out/gen", ds)
	if err != nil {
		t.Fatalf("dirOutputTree: %v", err)
	}
	if td.SizeBytes == 0 {
		t.Fatalf("tree digest is empty: %v (bug: directory cached as empty tree)", td)
	}

	got := traverseTree(t, ds, td, "out/gen")
	want := map[string]string{
		"out/gen/a.txt":     "A",
		"out/gen/sub/b.txt": "BB",
		"out/gen/sub/c.txt": "CCC",
	}
	if !maps.Equal(got, want) {
		t.Errorf("traversed files = %v; want %v", got, want)
	}
}

// traverseTreeDirs is like traverseTree but returns the directory paths the
// tree contains (including empty subdirectories), so a test can assert that
// an empty directory survives the round-trip.
func traverseTreeDirs(t *testing.T, ds *digest.Store, td digest.Digest, base string) []string {
	t.Helper()
	treeData, ok := ds.Get(td)
	if !ok {
		t.Fatalf("tree blob %s not registered in store", td)
	}
	b, err := digest.DataToBytes(t.Context(), treeData)
	if err != nil {
		t.Fatalf("read tree blob: %v", err)
	}
	parseStore := digest.NewStore()
	rootDir, err := reapi.ParseTree(t.Context(), b, parseStore)
	if err != nil {
		t.Fatalf("ParseTree: %v", err)
	}
	_, _, gotDirs := merkletree.Traverse(t.Context(), base, rootDir, parseStore)
	var paths []string
	for _, d := range gotDirs {
		paths = append(paths, filepath.ToSlash(d.GetPath()))
	}
	sort.Strings(paths)
	return paths
}

// TestDirOutputTree_EmptySubdir verifies an empty subdirectory inside a
// directory output survives into the uploaded tree. A directory output (e.g.
// an extracted archive) can contain empty directories that a consumer or
// packaging step expects to exist. dirOutputTree enumerates the directory via
// hashFS.Entries, which flattens to files only, so without an explicit
// directory pass the empty subdir is dropped: a later cache hit materializes
// the directory output missing it, diverging from a from-scratch (or remote)
// build of the same action.
func TestDirOutputTree_EmptySubdir(t *testing.T) {
	ctx := t.Context()
	hashFS, root := newHashFS(t)
	// out/gen/ holds a file plus an empty subdirectory out/gen/emptysub/.
	if err := os.MkdirAll(filepath.Join(root, "out/gen/emptysub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "out/gen/inner.txt"), []byte("X"), 0644); err != nil {
		t.Fatal(err)
	}

	ds := digest.NewStore()
	td, err := dirOutputTree(ctx, hashFS, root, "out/gen", ds)
	if err != nil {
		t.Fatalf("dirOutputTree: %v", err)
	}

	gotDirs := traverseTreeDirs(t, ds, td, "out/gen")
	if !slices.Contains(gotDirs, "out/gen/emptysub") {
		t.Errorf("empty subdir out/gen/emptysub not in tree dirs %v; a cache hit would materialize the directory output without it", gotDirs)
	}
}

// TestDirOutputTree_Deterministic verifies the tree digest for a directory
// output is stable across rebuilds of identical content. dirOutputTree
// assembled rpb.Tree.Children by ranging a Go map, whose iteration order is
// randomized, so the serialized tree -- and its digest, which is the action
// cache key -- differed run to run, defeating action-cache/CAS dedup for an
// unchanged directory output.
func TestDirOutputTree_Deterministic(t *testing.T) {
	ctx := t.Context()
	hashFS, root := newHashFS(t)
	// Several sibling subdirectories with distinct content, so the tree has
	// multiple children whose map-iteration order would otherwise vary.
	for i, name := range []string{"a", "b", "c", "d", "e"} {
		full := filepath.Join(root, "out/gen", name, "f.txt")
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(strings.Repeat(name, i+1)), 0644); err != nil {
			t.Fatal(err)
		}
	}
	var first digest.Digest
	for i := range 20 {
		ds := digest.NewStore()
		td, err := dirOutputTree(ctx, hashFS, root, "out/gen", ds)
		if err != nil {
			t.Fatalf("dirOutputTree: %v", err)
		}
		if i == 0 {
			first = td
			continue
		}
		if td != first {
			t.Fatalf("dirOutputTree digest not deterministic: run %d = %v, run 0 = %v (tree children built from a Go map -> nondeterministic cache key)", i, td, first)
		}
	}
}

// storeDataSource adapts a digest.Store to hashfs.DataSource so a test can
// drive expandDirOutputs, which fetches a directory's tree blob by digest.
type storeDataSource struct{ s *digest.Store }

func (d storeDataSource) Source(_ context.Context, dg digest.Digest, _ string) digest.Source {
	src, _ := d.s.GetSource(dg)
	return src
}

// TestExpandDirOutputs_Idempotent verifies expandDirOutputs does not
// double-record a directory output's files when called more than once on the
// same Cmd. It mutates actionResult in place (appending the directory's
// flattened files), and the directory nodes remain in the result afterwards,
// so without a guard a second call re-fetches the tree and appends the files
// again.
func TestExpandDirOutputs_Idempotent(t *testing.T) {
	ctx := t.Context()
	hashFS, root := newHashFS(t)
	for rel, content := range map[string]string{
		"out/gen/a.txt":     "A",
		"out/gen/sub/b.txt": "BB",
	} {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	ds := digest.NewStore()
	td, err := dirOutputTree(ctx, hashFS, root, "out/gen", ds)
	if err != nil {
		t.Fatalf("dirOutputTree: %v", err)
	}

	cmd := &Cmd{
		WorkspaceRoot: root,
		WorkDir:       "out",
		OutputDirs:    []string{"out/gen"},
	}
	cmd.InitOutputs()
	cmd.actionResult = &rpb.ActionResult{
		OutputDirectories: []*rpb.OutputDirectory{
			{Path: "gen", TreeDigest: td.Proto()},
		},
	}

	outputPaths := func() []string {
		var ps []string
		for _, f := range cmd.actionResult.GetOutputFiles() {
			ps = append(ps, f.GetPath())
		}
		sort.Strings(ps)
		return ps
	}

	dsrc := storeDataSource{s: ds}
	if err := cmd.expandDirOutputs(ctx, dsrc); err != nil {
		t.Fatalf("expandDirOutputs (1st): %v", err)
	}
	first := outputPaths()
	if len(first) == 0 {
		t.Fatalf("expandDirOutputs recorded no files; expected the directory's contents")
	}
	if err := cmd.expandDirOutputs(ctx, dsrc); err != nil {
		t.Fatalf("expandDirOutputs (2nd): %v", err)
	}
	// Compare the exact path set, not just the count: a regression that
	// dropped the originals and appended a different same-size set would
	// pass a count-only check.
	if second := outputPaths(); !slices.Equal(first, second) {
		t.Errorf("expandDirOutputs not idempotent: files after 1st call=%v, after 2nd=%v", first, second)
	}
}

// TestDirOutputTree_Empty verifies an empty directory output produces the
// canonical empty tree, so it round-trips to an empty directory rather
// than poisoning the cache.
func TestDirOutputTree_Empty(t *testing.T) {
	ctx := t.Context()
	hashFS, root := newHashFS(t)
	if err := os.MkdirAll(filepath.Join(root, "out/empty"), 0755); err != nil {
		t.Fatal(err)
	}

	ds := digest.NewStore()
	td, err := dirOutputTree(ctx, hashFS, root, "out/empty", ds)
	if err != nil {
		t.Fatalf("dirOutputTree(empty): %v", err)
	}
	if td != digest.EmptyTree {
		t.Errorf("empty dir tree digest = %v; want canonical EmptyTree %v", td, digest.EmptyTree)
	}
}

// TestSetResultOutputs_FileAndDir verifies SetResultOutputs records a file
// output as an OutputFile and a directory output as an OutputDirectory whose
// tree carries the real contents, driven by the typed Outputs / OutputDirs
// fields, not a flattened slash-stripped list.
func TestSetResultOutputs_FileAndDir(t *testing.T) {
	ctx := t.Context()
	hashFS, root := newHashFS(t)
	for rel, content := range map[string]string{
		"out/a.o":           "obj",
		"out/gen/x.txt":     "X",
		"out/gen/sub/y.txt": "YY",
	} {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	cmd := &Cmd{
		WorkspaceRoot: root,
		WorkDir:       "out",
		HashFS:        hashFS,
		Outputs:       []string{"out/a.o"},
		OutputDirs:    []string{"out/gen"},
	}
	ds := digest.NewStore()
	result := &rpb.ActionResult{}
	if err := cmd.SetResultOutputs(ctx, result, ds); err != nil {
		t.Fatalf("SetResultOutputs: %v", err)
	}

	// File output recorded as an OutputFile carrying obj's digest, never as a
	// tree.
	if len(result.OutputFiles) != 1 || result.OutputFiles[0].GetPath() != "a.o" {
		t.Fatalf("OutputFiles = %v; want one file %q", result.OutputFiles, "a.o")
	}
	wantObj := digest.FromBytes("a.o", []byte("obj")).Digest()
	if got := digest.FromProto(result.OutputFiles[0].GetDigest()); got != wantObj {
		t.Errorf("a.o digest = %v; want %v (digest of %q)", got, wantObj, "obj")
	}
	// Directory output recorded once, with a real (non-empty) tree.
	if len(result.OutputDirectories) != 1 {
		t.Fatalf("OutputDirectories = %v; want exactly one (gen)", result.OutputDirectories)
	}
	od := result.OutputDirectories[0]
	if od.GetPath() != "gen" {
		t.Errorf("OutputDirectory path = %q; want %q", od.GetPath(), "gen")
	}
	td := digest.FromProto(od.GetTreeDigest())
	if td == digest.EmptyTree || td.SizeBytes == 0 {
		t.Fatalf("OutputDirectory tree = %v; want a real non-empty tree (empty tree = cache poisoning)", td)
	}
	got := traverseTree(t, ds, td, "gen")
	want := map[string]string{
		"gen/x.txt":     "X",
		"gen/sub/y.txt": "YY",
	}
	if !maps.Equal(got, want) {
		t.Errorf("dir tree files = %v; want %v", got, want)
	}
}
