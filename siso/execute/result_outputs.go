// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execute

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"

	"google.golang.org/protobuf/proto"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

// SetResultOutputs populates result's output files, symlinks, and
// directories from the command's declared outputs, recording every blob
// needed to fetch them in ds. It is used when uploading a locally produced
// result to the action cache (and by the sandbox debug tool).
//
// File outputs (and the depfile) are enumerated from hashfs and recorded
// as OutputFiles/OutputSymlinks; directory outputs are built into real
// REAPI Trees and recorded as OutputDirectories. It consumes the typed
// Outputs/OutputDirs fields directly rather than the flattened AllOutputs,
// so a directory output is always handled as a directory (its contents are
// enumerated and a tree is built) and never collapses to an empty tree. A
// flattened list strips the directory's trailing slash, after which the
// recording layer can no longer tell it from a file and caches a bare
// empty-tree node, making a later cache hit materialize the directory empty.
//
// TODO(dir-outputs): represent outputs as typed targets (path + kind) end
// to end. Then this file/dir split falls out of the type rather than these
// two loops, AllOutputs/Entries can no longer strip the kind, and the
// trailing-slash convention stops being load-bearing past the ninja edge.
func (c *Cmd) SetResultOutputs(ctx context.Context, result *rpb.ActionResult, ds *digest.Store) error {
	fileEntries, err := c.HashFS.Entries(ctx, c.WorkspaceRoot, c.FileOutputsWithDepfile())
	if err != nil {
		return err
	}
	ResultFromEntries(ctx, result, c.WorkDir, fileEntries)
	for _, entry := range fileEntries {
		ds.Set(entry.Data)
	}
	for _, dir := range c.OutputDirs {
		td, err := dirOutputTree(ctx, c.HashFS, c.WorkspaceRoot, dir, ds)
		if err != nil {
			return err
		}
		relPath, err := filepath.Rel(c.WorkDir, dir)
		if err != nil {
			return fmt.Errorf("rel path for dir output %s: %w", dir, err)
		}
		result.OutputDirectories = append(result.OutputDirectories, &rpb.OutputDirectory{
			Path:       filepath.ToSlash(relPath),
			TreeDigest: td.Proto(),
		})
	}
	return nil
}

// dirOutputTree builds the REAPI Tree for a directory output by
// enumerating its contents from hashfs, registers the Tree blob and the
// content blobs in ds, and returns the Tree digest. The cached result
// round-trips through expandDirOutputs (ParseTree + merkletree.Traverse)
// into the real contents. An empty directory yields the canonical empty
// Tree.
//
// The Tree digest is deterministic across rebuilds of identical content: it
// is the action-cache key for a directory output, so an unstable digest
// would defeat cache/CAS dedup of an unchanged output.
//
// dir is relative to root (the workspace root). The Tree is rooted at dir,
// i.e. its entries are named relative to dir, matching the OutputDirectory
// Path frame the consumer traverses.
func dirOutputTree(ctx context.Context, hashFS *hashfs.HashFS, root, dir string, ds *digest.Store) (digest.Digest, error) {
	entries, err := hashFS.Entries(ctx, root, []string{dir + "/"})
	if err != nil {
		return digest.Digest{}, fmt.Errorf("enumerate dir output %s: %w", dir, err)
	}
	mt := merkletree.New(ds)
	prefix := dir + "/"
	for _, ent := range entries {
		rel, ok := strings.CutPrefix(ent.Name, prefix)
		if !ok || rel == "" {
			// The bare directory itself (an empty dir input expands to the
			// dir; see expandDirInputs) or an entry outside dir: nothing to
			// add here. Empty subdirectories are added by the walk below.
			continue
		}
		if err := mt.Set(merkletree.Entry{
			Name:         rel,
			Data:         ent.Data,
			IsExecutable: ent.IsExecutable,
			Target:       ent.Target,
		}); err != nil {
			return digest.Digest{}, fmt.Errorf("merkletree set %s: %w", ent.Name, err)
		}
	}
	// hashFS.Entries flattens the directory to its files, so an empty
	// subdirectory contributes no entry above. A remote backend records
	// every subdirectory (empty or not) in the tree, so a locally produced
	// and cached directory output must too; otherwise a cache hit
	// materializes the output missing its empty directories. Walk the tree
	// and add each directory explicitly. mt.Set is idempotent for a
	// directory already created by a file under it, so this only
	// materializes the empty ones.
	fsys := hashFS.FileSystem(ctx, root)
	walkErr := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		rel, ok := strings.CutPrefix(p, prefix)
		if !ok || rel == "" {
			return nil
		}
		return mt.Set(merkletree.Entry{Name: rel})
	})
	if walkErr != nil {
		return digest.Digest{}, fmt.Errorf("enumerate dirs for dir output %s: %w", dir, walkErr)
	}
	if _, err := mt.Build(ctx); err != nil {
		return digest.Digest{}, fmt.Errorf("build tree for dir output %s: %w", dir, err)
	}
	rootDir := mt.RootDirectory()
	// Assemble Tree.Children in a stable order. mt.Directories() ranges a
	// Go map, so its order varies run to run; the Tree blob is digested by
	// its bytes, so an unstable child order would give identical directory
	// content a different tree digest (cache key) on every build. Sort by
	// each child's own digest for a deterministic, content-derived order.
	children := make([]*rpb.Directory, 0, len(mt.Directories()))
	for _, d := range mt.Directories() {
		if d != rootDir {
			children = append(children, d)
		}
	}
	childHash := make(map[*rpb.Directory]string, len(children))
	for _, d := range children {
		cd, err := digest.FromProtoMessage(d)
		if err != nil {
			return digest.Digest{}, fmt.Errorf("child dir digest for dir output %s: %w", dir, err)
		}
		childHash[d] = cd.Digest().Hash
	}
	sort.Slice(children, func(i, j int) bool {
		return childHash[children[i]] < childHash[children[j]]
	})
	tree := &rpb.Tree{Root: rootDir, Children: children}
	b, err := proto.Marshal(tree)
	if err != nil {
		return digest.Digest{}, fmt.Errorf("marshal tree for dir output %s: %w", dir, err)
	}
	td := digest.FromBytes(fmt.Sprintf("tree:%s", dir), b)
	ds.Set(td)
	return td.Digest(), nil
}
