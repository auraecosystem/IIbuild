// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package actioncache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/kajiya/atomicio"
	"go.chromium.org/build/kajiya/blobstore"
	"go.chromium.org/build/kajiya/digest"
)

// ActionCache is a simple action cache implementation that stores ActionResults on the local disk.
type ActionCache struct {
	dataDir string                               // directory where the action results are stored
	sharded bool                                 // whether action results are placed under {00, 01, ..., ff} subdirs
	syncer  singleflight.Group                   // synchronization mechanism to prevent concurrent puts of the same action
	cas     *blobstore.ContentAddressableStorage // CAS for validating referenced blobs
}

// Options configures a local ActionCache.
type Options struct {
	// Sharded enables a two-level on-disk layout where action results are
	// placed under subdirectories named by the first byte of their hash
	// ({00, 01, ..., ff}). Recommended for production where the cache may
	// hold many results; the zero value (no sharding) avoids 256 mkdir
	// calls and is cheaper for short-lived caches (e.g. in tests).
	Sharded bool
}

// New creates a new local ActionCache with default options. The data directory is created if it does not exist.
func New(ctx context.Context, dataDir string, cas *blobstore.ContentAddressableStorage) (*ActionCache, error) {
	return NewWithOpts(ctx, dataDir, cas, Options{})
}

// NewWithOpts creates a new local ActionCache. The data directory is created if it does not exist.
func NewWithOpts(ctx context.Context, dataDir string, cas *blobstore.ContentAddressableStorage, opts Options) (*ActionCache, error) {
	if dataDir == "" {
		return nil, fmt.Errorf("data directory must be specified")
	}

	if err := os.Mkdir(dataDir, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}

	// Ensure that our data directory has the correct layout.
	if _, err := blobstore.EnsureLayout(dataDir, opts.Sharded); err != nil {
		return nil, fmt.Errorf("migrating action cache layout: %w", err)
	}

	ac := &ActionCache{
		dataDir: dataDir,
		sharded: opts.Sharded,
		cas:     cas,
	}

	now := time.Now()
	count, blobs, err := ac.validate(ctx)
	dur := time.Since(now)
	slog.Info("validated results in action cache",
		"count", count,
		"referenced_blobs", len(blobs),
		"duration", dur)

	return ac, err
}

// isValidSubdir returns true if the given subdirectory name is valid inside the data directory.
// The provided path must be relative to the data directory.
func (c *ActionCache) isValidSubdir(s string) bool {
	if s == "." {
		return true
	}
	return c.sharded && len(s) == 2 && digest.IsHex(s[0]) && digest.IsHex(s[1])
}

// validateCache checks that all actions in the cache are valid.
func (c *ActionCache) validate(ctx context.Context) (count int, blobs []digest.Digest, err error) {
	var blobsMu sync.Mutex

	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(runtime.GOMAXPROCS(0))

	// Walk through all files in our data directory and verify that they have the
	// correct hash and size.
	err = filepath.WalkDir(c.dataDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// Verify that there are no unexpected directories.
		if d.IsDir() {
			relPath, err := filepath.Rel(c.dataDir, path)
			if err != nil {
				return err
			}
			if c.isValidSubdir(relPath) {
				return nil
			}
			return fmt.Errorf("unexpected subdirectory %s", path)
		}

		// Exit early if context is cancelled.
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		// Keep stats about the found action results.
		fi, err := d.Info()
		if err != nil {
			return err
		}
		count++

		// Validate file digests in parallel.
		g.Go(func() error {
			actionDigest, err := digest.New(d.Name(), fi.Size())
			if err != nil {
				return err
			}
			b, err := c.validateAction(actionDigest)
			blobsMu.Lock()
			blobs = append(blobs, b...)
			blobsMu.Unlock()
			return err
		})

		return nil
	})
	if err != nil {
		return 0, nil, err
	}

	// Wait for all goroutines to complete
	if err = g.Wait(); err != nil {
		return 0, nil, err
	}

	// Dedupe the list of blobs.
	slices.SortFunc(blobs, func(a, b digest.Digest) int { return strings.Compare(a.Hash, b.Hash) })
	blobs = slices.Compact(blobs)

	return count, blobs, nil
}

// validateAction checks that the action with the given digest is present in
// the action cache and that all blobs referenced by its result exist in the
// CAS.
func (c *ActionCache) validateAction(d digest.Digest) ([]digest.Digest, error) {
	actionResult, err := c.Get(d)
	if err != nil {
		return nil, err
	}
	blobs, err := c.ReferencedBlobs(actionResult)
	if err != nil {
		return nil, fmt.Errorf("action %s: %w", d, err)
	}
	return blobs, nil
}

// ReferencedBlobs returns the digests of every blob that ar references and
// verifies that each one exists in the CAS. On the first missing blob it
// returns a *blobstore.MissingBlobsError so callers can map the failure to a
// protocol-appropriate status code (e.g. NOT_FOUND).
//
// Both OutputDirectory shapes are validated transitively. For
// RootDirectoryDigest we walk via FlattenDirectory and verify every nested
// Directory + file digest. For TreeDigest we fetch the Tree blob, then
// verify every File digest inlined inside tree.Root and tree.Children
// (the Directory protos themselves don't need separate CAS entries because
// the Tree blob carries them inline; structural validity — every
// DirectoryNode in tree.Root/Children pointing to a Directory that's
// actually present in tree.Children — is the producer's responsibility,
// not a CAS-presence question).
func (c *ActionCache) ReferencedBlobs(ar *repb.ActionResult) ([]digest.Digest, error) {
	blobs := make([]digest.Digest, 0, len(ar.OutputFiles)+2)

	addBlob := func(h *repb.Digest) error {
		// Empty digests are guaranteed to be present in the CAS and just waste memory.
		if h == nil || (h.SizeBytes == 0 && h.Hash == digest.Empty.Hash) {
			return nil
		}
		d, err := digest.NewFromProto(h)
		if err != nil {
			return err
		}
		if !c.cas.Has(d) {
			return &blobstore.MissingBlobsError{Blobs: []digest.Digest{d}}
		}
		blobs = append(blobs, d)
		return nil
	}

	for _, file := range ar.OutputFiles {
		if err := addBlob(file.Digest); err != nil {
			return nil, err
		}
	}
	if err := addBlob(ar.StdoutDigest); err != nil {
		return nil, err
	}
	if err := addBlob(ar.StderrDigest); err != nil {
		return nil, err
	}
	for _, dir := range ar.OutputDirectories {
		// REAPI servers may set TreeDigest, RootDirectoryDigest, or both.
		// REAPI clients (e.g. Bazel) materialize output directories via
		// TreeDigest, so if it's set we MUST verify the Tree blob is present
		// — otherwise a cache hit would hand the client a result whose
		// referenced Tree blob is gone. Independently, if
		// RootDirectoryDigest is set we walk it via FlattenDirectory to
		// verify every nested Directory + File blob is local.
		hadAnyRef := false
		if dir.TreeDigest != nil {
			if err := addBlob(dir.TreeDigest); err != nil {
				return nil, err
			}
			treeDigest, err := digest.NewFromProto(dir.TreeDigest)
			if err != nil {
				return nil, fmt.Errorf("invalid tree digest: %w", err)
			}
			tree, err := c.cas.Tree(treeDigest)
			if err != nil {
				return nil, err
			}
			// Walk every File digest inlined in the Tree's root and
			// children directories: a missing file would only surface
			// later when a client tried to fetch it via ByteStream.
			inlineDirs := append([]*repb.Directory{tree.Root}, tree.Children...)
			for _, d := range inlineDirs {
				if d == nil {
					continue
				}
				for _, file := range d.Files {
					if err := addBlob(file.Digest); err != nil {
						return nil, err
					}
				}
			}
			hadAnyRef = true
		}
		if dir.RootDirectoryDigest != nil {
			rootDigest, err := digest.NewFromProto(dir.RootDirectoryDigest)
			if err != nil {
				return nil, fmt.Errorf("invalid root directory digest: %w", err)
			}
			dirDigests, dirs, err := c.cas.FlattenDirectory(rootDigest)
			if err != nil {
				return nil, err
			}
			blobs = append(blobs, dirDigests...)
			for _, dir := range dirs {
				for _, file := range dir.Files {
					if err := addBlob(file.Digest); err != nil {
						return nil, err
					}
				}
			}
			hadAnyRef = true
		}
		if !hadAnyRef {
			return nil, fmt.Errorf("output directory has neither TreeDigest nor RootDirectoryDigest")
		}
	}

	return blobs, nil
}

// path returns the path to the file with digest d in the action cache.
func (c *ActionCache) path(d digest.Digest) string {
	if c.sharded {
		return filepath.Join(c.dataDir, d.Hash[:2], d.Hash)
	}
	return filepath.Join(c.dataDir, d.Hash)
}

// Get returns the cached ActionResult for the given digest.
func (c *ActionCache) Get(actionDigest digest.Digest) (*repb.ActionResult, error) {
	p := c.path(actionDigest)

	// Read the action result for the requested action into a byte slice.
	buf, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}

	// Unmarshal it into an ActionResult message and return it to the client.
	actionResult := &repb.ActionResult{}
	if err := proto.Unmarshal(buf, actionResult); err != nil {
		return nil, err
	}

	return actionResult, nil
}

// Put stores the given ActionResult for the given digest.
func (c *ActionCache) Put(actionDigest digest.Digest, ar *repb.ActionResult) error {
	_, err, _ := c.syncer.Do(actionDigest.Hash, func() (any, error) {
		// Marshal the action result. We use deterministic marshalling to ensure
		// that the below comparison works correctly.
		actionResultRaw, err := proto.MarshalOptions{Deterministic: true}.Marshal(ar)
		if err != nil {
			return nil, err
		}

		// Check if the action result is already in the cache. If yes
		// and it is the same as the one we want to store, we can skip
		// writing it to disk.
		buf, err := os.ReadFile(c.path(actionDigest))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if err == nil && bytes.Equal(buf, actionResultRaw) {
			// Already cached and the same result, nothing to do.
			return nil, nil
		}

		// Store the action result in our action cache.
		err = atomicio.WriteFile(c.path(actionDigest), actionResultRaw)
		return nil, err
	})
	return err
}

// Remove deletes the cached ActionResult for the given digest.
func (c *ActionCache) Remove(d digest.Digest) error {
	return fmt.Errorf("not implemented yet")
}
