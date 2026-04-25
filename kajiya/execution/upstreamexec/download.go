// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package upstreamexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	bspb "google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/digest"
)

// downloadOutputs walks the ActionResult and pulls every referenced blob
// into the local CAS. It also normalizes inline stdout/stderr into digest
// references and converts upstream Tree blobs into the
// {root,children}-as-individual-Directory-blobs shape that Kajiya's local
// action cache expects (see actioncache/local.go validateAction).
//
// On return, every digest referenced by ar can be served by the local CAS.
func (e *Executor) downloadOutputs(ctx context.Context, ar *repb.ActionResult) error {
	// Phase 1: normalize inline stdout/stderr into digest references so the
	// downstream code only has to consider digest fields.
	if len(ar.StdoutRaw) > 0 {
		d, err := e.cas.Put(ar.StdoutRaw)
		if err != nil {
			return fmt.Errorf("put inline stdout: %w", err)
		}
		ar.StdoutDigest = d.ToProto()
		ar.StdoutRaw = nil
	}
	if len(ar.StderrRaw) > 0 {
		d, err := e.cas.Put(ar.StderrRaw)
		if err != nil {
			return fmt.Errorf("put inline stderr: %w", err)
		}
		ar.StderrDigest = d.ToProto()
		ar.StderrRaw = nil
	}

	// Phase 2: collect the list of blobs to fetch from upstream. We download
	// output_files, stdout, and stderr directly. Output directories need
	// special handling — fetch the Tree first, then pull each file inside.
	toFetch := make([]digest.Digest, 0, len(ar.OutputFiles)+2)
	addDigest := func(pd *repb.Digest) error {
		if pd == nil {
			return nil
		}
		d, err := digest.NewFromProto(pd)
		if err != nil {
			return err
		}
		if d == digest.Empty {
			return nil
		}
		if e.cas.Has(d) {
			return nil
		}
		toFetch = append(toFetch, d)
		return nil
	}
	for _, f := range ar.OutputFiles {
		if err := addDigest(f.Digest); err != nil {
			return fmt.Errorf("output file %q: %w", f.Path, err)
		}
	}
	if err := addDigest(ar.StdoutDigest); err != nil {
		return fmt.Errorf("stdout digest: %w", err)
	}
	if err := addDigest(ar.StderrDigest); err != nil {
		return fmt.Errorf("stderr digest: %w", err)
	}

	// Output directories: if the upstream gave us a TreeDigest, queue it for
	// the same batch download. The root-only case (RootDirectoryDigest with
	// no TreeDigest) needs recursive handling and is processed in phase 3.
	for _, od := range ar.OutputDirectories {
		if od.TreeDigest == nil {
			continue
		}
		td, err := digest.NewFromProto(od.TreeDigest)
		if err != nil {
			return fmt.Errorf("output dir %q tree digest: %w", od.Path, err)
		}
		if !e.cas.Has(td) {
			toFetch = append(toFetch, td)
		}
	}
	if err := e.downloadBlobs(ctx, toFetch); err != nil {
		return err
	}

	// Phase 3: materialize each output directory into the local CAS as
	// individual Directory blobs (so actioncache validation's
	// FlattenDirectory can walk it) AND make sure both TreeDigest and
	// RootDirectoryDigest are populated on the result, regardless of what
	// the upstream sent.
	for _, od := range ar.OutputDirectories {
		switch {
		case od.TreeDigest != nil:
			td, err := digest.NewFromProto(od.TreeDigest)
			if err != nil {
				return fmt.Errorf("output dir %q tree digest: %w", od.Path, err)
			}
			rootDigest, fileDigests, err := e.materializeTree(td)
			if err != nil {
				return fmt.Errorf("output dir %q: %w", od.Path, err)
			}
			od.RootDirectoryDigest = rootDigest.ToProto()
			if err := e.fetchMissingFiles(ctx, fileDigests); err != nil {
				return fmt.Errorf("output dir %q: download files: %w", od.Path, err)
			}
		case od.RootDirectoryDigest != nil:
			// REAPI permits returning only RootDirectoryDigest. Fetch the
			// root and every nested Directory recursively, then download
			// every referenced file. Rebuild a Tree blob and populate
			// TreeDigest so REAPI clients (e.g. Bazel) reading our cached
			// result can still walk it the standard way.
			rootDigest, err := digest.NewFromProto(od.RootDirectoryDigest)
			if err != nil {
				return fmt.Errorf("output dir %q root digest: %w", od.Path, err)
			}
			dirs, fileDigests, err := e.fetchDirectoryRecursive(ctx, rootDigest)
			if err != nil {
				return fmt.Errorf("output dir %q: %w", od.Path, err)
			}
			treeDigest, err := e.storeTreeFromDirs(dirs)
			if err != nil {
				return fmt.Errorf("output dir %q: build Tree blob: %w", od.Path, err)
			}
			od.TreeDigest = treeDigest.ToProto()
			if err := e.fetchMissingFiles(ctx, fileDigests); err != nil {
				return fmt.Errorf("output dir %q: download files: %w", od.Path, err)
			}
		default:
			return fmt.Errorf("output dir %q has neither TreeDigest nor RootDirectoryDigest", od.Path)
		}
	}
	return nil
}

// fetchMissingFiles downloads any digests not already present in the local CAS.
// digests is allowed to contain duplicates and digest.Empty entries.
func (e *Executor) fetchMissingFiles(ctx context.Context, digests []digest.Digest) error {
	var missing []digest.Digest
	seen := make(map[digest.Digest]struct{}, len(digests))
	for _, d := range digests {
		if d == digest.Empty {
			continue
		}
		if _, dup := seen[d]; dup {
			continue
		}
		seen[d] = struct{}{}
		if !e.cas.Has(d) {
			missing = append(missing, d)
		}
	}
	return e.downloadBlobs(ctx, missing)
}

// fetchDirectoryRecursive downloads the Directory blob at root and every
// Directory transitively reachable from it, then returns:
//   - dirs: a flat slice of every Directory proto, with dirs[0] being the
//     root. Each is also stored individually in the local CAS.
//   - files: every file digest referenced anywhere in the subtree.
//
// BFS layer-by-layer so each download round-trip can pull every directory at
// the next depth in one batch instead of issuing N serial RPCs.
func (e *Executor) fetchDirectoryRecursive(ctx context.Context, root digest.Digest) (dirs []*repb.Directory, files []digest.Digest, err error) {
	queue := []digest.Digest{root}
	seen := map[digest.Digest]struct{}{root: {}}

	for len(queue) > 0 {
		// Fetch any directory blobs at this level that aren't local yet.
		var toFetch []digest.Digest
		for _, d := range queue {
			if !e.cas.Has(d) {
				toFetch = append(toFetch, d)
			}
		}
		if err := e.downloadBlobs(ctx, toFetch); err != nil {
			return nil, nil, fmt.Errorf("fetch directory blobs: %w", err)
		}

		// Parse each directory at this level, accumulate next-level digests.
		var nextQueue []digest.Digest
		for _, d := range queue {
			data, err := e.cas.Get(d)
			if err != nil {
				return nil, nil, fmt.Errorf("read directory blob %s: %w", d, err)
			}
			var dir repb.Directory
			if err := proto.Unmarshal(data, &dir); err != nil {
				return nil, nil, fmt.Errorf("unmarshal directory blob %s: %w", d, err)
			}
			dirs = append(dirs, &dir)
			for _, f := range dir.Files {
				fd, err := digest.NewFromProto(f.Digest)
				if err != nil {
					return nil, nil, fmt.Errorf("file %q in dir %s: %w", f.Name, d, err)
				}
				files = append(files, fd)
			}
			for _, sub := range dir.Directories {
				sd, err := digest.NewFromProto(sub.Digest)
				if err != nil {
					return nil, nil, fmt.Errorf("subdir %q in dir %s: %w", sub.Name, d, err)
				}
				if _, ok := seen[sd]; ok {
					continue
				}
				seen[sd] = struct{}{}
				nextQueue = append(nextQueue, sd)
			}
		}
		queue = nextQueue
	}
	return dirs, files, nil
}

// storeTreeFromDirs builds a repb.Tree from `dirs` (with dirs[0] as the root)
// and stores it in the local CAS. Returns the resulting Tree blob digest so
// callers can populate OutputDirectory.TreeDigest.
func (e *Executor) storeTreeFromDirs(dirs []*repb.Directory) (digest.Digest, error) {
	if len(dirs) == 0 {
		return digest.Empty, fmt.Errorf("storeTreeFromDirs: no directories")
	}
	tree := &repb.Tree{
		Root:     dirs[0],
		Children: dirs[1:],
	}
	b, err := proto.Marshal(tree)
	if err != nil {
		return digest.Empty, err
	}
	return e.cas.Put(b)
}

// materializeTree reads the Tree blob at treeDigest from the local CAS,
// stores Tree.Root and each Tree.Children entry as individual Directory
// blobs in the local CAS, and returns the digest of the root directory plus
// every file digest referenced anywhere in the tree.
//
// The Tree proto produced by REAPI servers groups all directories of an
// output sub-tree into one blob (root + flat list of children). Kajiya's
// local action cache validation walks tree state via per-Directory blobs
// instead, so we have to split.
func (e *Executor) materializeTree(treeDigest digest.Digest) (rootDigest digest.Digest, fileDigests []digest.Digest, err error) {
	treeBytes, err := e.cas.Get(treeDigest)
	if err != nil {
		return digest.Empty, nil, fmt.Errorf("get tree blob %s: %w", treeDigest, err)
	}
	var tree repb.Tree
	if err := proto.Unmarshal(treeBytes, &tree); err != nil {
		return digest.Empty, nil, fmt.Errorf("unmarshal tree blob %s: %w", treeDigest, err)
	}

	// Collect file digests from a single Directory.
	collectFiles := func(d *repb.Directory) error {
		for _, f := range d.Files {
			fd, err := digest.NewFromProto(f.Digest)
			if err != nil {
				return fmt.Errorf("file %q: %w", f.Name, err)
			}
			fileDigests = append(fileDigests, fd)
		}
		return nil
	}

	// Marshal each Directory and store it in the local CAS. cas.Put computes
	// the digest from the bytes; we trust that to match the references in
	// parent directories (RBE produces consistent Trees).
	storeDir := func(d *repb.Directory) (digest.Digest, error) {
		b, err := proto.Marshal(d)
		if err != nil {
			return digest.Empty, fmt.Errorf("marshal directory: %w", err)
		}
		dd, err := e.cas.Put(b)
		if err != nil {
			return digest.Empty, fmt.Errorf("put directory blob: %w", err)
		}
		return dd, nil
	}

	if tree.Root == nil {
		return digest.Empty, nil, fmt.Errorf("tree blob %s has no root", treeDigest)
	}
	rootDigest, err = storeDir(tree.Root)
	if err != nil {
		return digest.Empty, nil, err
	}
	if err := collectFiles(tree.Root); err != nil {
		return digest.Empty, nil, err
	}
	for _, child := range tree.Children {
		if _, err := storeDir(child); err != nil {
			return digest.Empty, nil, err
		}
		if err := collectFiles(child); err != nil {
			return digest.Empty, nil, err
		}
	}
	return rootDigest, fileDigests, nil
}

// downloadBlobs fetches every blob in `digests` from upstream into the local
// CAS. Blobs >= byteStreamThreshold use ByteStream.Read; smaller blobs are
// bin-packed into BatchReadBlobs requests bounded by Executor.maxBatchSize.
// Already-present blobs in `digests` are still fetched (the caller is
// expected to have filtered via cas.Has).
func (e *Executor) downloadBlobs(ctx context.Context, digests []digest.Digest) error {
	var smallBatch []digest.Digest
	var smallBatchSize int64
	flush := func() error {
		if len(smallBatch) == 0 {
			return nil
		}
		err := e.downloadBatch(ctx, smallBatch)
		smallBatch = smallBatch[:0]
		smallBatchSize = 0
		return err
	}
	for _, d := range digests {
		// Same rule as upload: byteStreamThreshold is a heuristic, but a blob
		// strictly larger than the upstream's advertised batch limit MUST go
		// through ByteStream regardless — BatchReadBlobs would reject the
		// request when the total exceeds MaxBatchTotalSizeBytes.
		if d.Size >= byteStreamThreshold || d.Size > e.maxBatchSize {
			if err := flush(); err != nil {
				return err
			}
			if err := e.downloadByteStream(ctx, d); err != nil {
				return err
			}
			continue
		}
		if smallBatchSize+d.Size > e.maxBatchSize && len(smallBatch) > 0 {
			if err := flush(); err != nil {
				return err
			}
		}
		smallBatch = append(smallBatch, d)
		smallBatchSize += d.Size
	}
	return flush()
}

// downloadBatch fetches `batch` via a single BatchReadBlobs request and
// stores the returned bytes in the local CAS. cas.Put recomputes the digest,
// so corrupted responses surface as a hash mismatch error in Put — except
// Put currently trusts the bytes; we explicitly compare the digest returned
// by Put against the requested one to catch this.
func (e *Executor) downloadBatch(ctx context.Context, batch []digest.Digest) error {
	resp, err := e.casClient.BatchReadBlobs(ctx, &repb.BatchReadBlobsRequest{
		InstanceName: e.instanceName,
		Digests:      toProtoDigests(batch),
	})
	if err != nil {
		return fmt.Errorf("BatchReadBlobs: %w", err)
	}
	got := make(map[digest.Digest]bool, len(batch))
	for _, r := range resp.Responses {
		if r.Status != nil && codes.Code(r.Status.Code) != codes.OK {
			return fmt.Errorf("BatchReadBlobs blob %s/%d: %s",
				r.Digest.GetHash(), r.Digest.GetSizeBytes(), r.Status.Message)
		}
		want, err := digest.NewFromProto(r.Digest)
		if err != nil {
			return fmt.Errorf("BatchReadBlobs returned invalid digest: %w", err)
		}
		actual, err := e.cas.Put(r.Data)
		if err != nil {
			return fmt.Errorf("put blob %s into local CAS: %w", want, err)
		}
		if actual != want {
			return fmt.Errorf("BatchReadBlobs returned wrong bytes for %s: got digest %s", want, actual)
		}
		got[want] = true
	}
	for _, d := range batch {
		if !got[d] {
			return fmt.Errorf("BatchReadBlobs did not return blob %s", d)
		}
	}
	return nil
}

// downloadByteStream fetches a single blob via ByteStream.Read and stores it
// in the local CAS. The resource name format for reads is:
//
//	{instance}/blobs/{hash}/{size}
//
// (or just `blobs/...` if instance is empty).
func (e *Executor) downloadByteStream(ctx context.Context, d digest.Digest) error {
	resourceName := readResourceName(e.instanceName, d)
	stream, err := e.bsClient.Read(ctx, &bspb.ReadRequest{ResourceName: resourceName})
	if err != nil {
		return fmt.Errorf("ByteStream.Read open %s: %w", d, err)
	}
	// Buffer the whole blob in memory before handing it to cas.Put. For the
	// blob sizes we expect (multi-MiB outputs), this is acceptable; a
	// streaming-into-CAS variant is a follow-up if memory pressure becomes a
	// concern.
	buf := make([]byte, 0, d.Size)
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("ByteStream.Read recv %s: %w", d, err)
		}
		buf = append(buf, resp.Data...)
	}
	if int64(len(buf)) != d.Size {
		return fmt.Errorf("ByteStream.Read size mismatch for %s: got %d bytes", d, len(buf))
	}
	actual, err := e.cas.Put(buf)
	if err != nil {
		return fmt.Errorf("put blob %s into local CAS: %w", d, err)
	}
	if actual != d {
		return fmt.Errorf("ByteStream.Read returned wrong bytes for %s: got digest %s", d, actual)
	}
	return nil
}

// readResourceName builds the REAPI ByteStream read resource name.
//
//	{instance}/blobs/{hash}/{size}
func readResourceName(instance string, d digest.Digest) string {
	parts := []string{"blobs", d.Hash, strconv.FormatInt(d.Size, 10)}
	if instance == "" {
		return path.Join(parts...)
	}
	return path.Join(append([]string{instance}, parts...)...)
}
