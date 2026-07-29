// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package server implements the Cartfs gRPC service of sitc-vfs. It accepts
// file registrations from siso, injects them into the virtual filesystem,
// preserves local build outputs in the CAS store and prefetches urgent files.
package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"go.chromium.org/build/hashigo/digest"
	pb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"

	"go.chromium.org/build/sitc/cas"
	"go.chromium.org/build/sitc/internal/logf"
	"go.chromium.org/build/sitc/vfs"
)

// Server implements the Cartfs gRPC server on top of a VFS.
type Server struct {
	pb.UnimplementedCartfsServer
	vfs        *vfs.VFS
	cas        *cas.Store
	mountPoint string

	prefetchQueue chan *pb.FileRegistrationInfo
}

// New creates a Server for a mounted VFS.
func New(v *vfs.VFS, store *cas.Store, mountPoint string) *Server {
	return &Server{
		vfs:        v,
		cas:        store,
		mountPoint: mountPoint,
	}
}

// StartPrefetchWorkers starts n background workers that download files
// registered with IMMEDIATE urgency into the local CAS store.
func (s *Server) StartPrefetchWorkers(n int) {
	s.prefetchQueue = make(chan *pb.FileRegistrationInfo, 200000)
	for range n {
		go func() {
			for reg := range s.prefetchQueue {
				// The cache check runs outside treeMu.
				if s.cas.Contains(reg.Hash) {
					continue
				}

				// Prefetch is the lazy fetch class: the batcher may hold
				// it back to assemble a fuller batch.
				logf.Debugf("FUSE: [Prefetch] Cache miss! Fetching %s (%.8s)", reg.Path, reg.Hash)
				bgCtx := context.Background()
				fetchErr := s.cas.Prefetch(bgCtx, reg.Hash, int64(reg.Size))
				if fetchErr != nil {
					logf.Warnf("FUSE: Background prefetch failed for %s: %v", reg.Path, fetchErr)
				}
			}
		}()
	}
}

// RegisterFiles registers build outputs as virtual nodes, moves matching
// local outputs from the upper directory into the CAS store and queues
// urgent files for prefetch.
func (s *Server) RegisterFiles(ctx context.Context, req *pb.RegisterFilesRequest) (*pb.RegisterFilesResponse, error) {
	logf.Debugf("gRPC: Received RegisterFiles with %d files", len(req.Registrations))

	regs := make([]vfs.FileRegistration, len(req.Registrations))
	for i, reg := range req.Registrations {
		regs[i] = vfs.FileRegistration{
			Path:         reg.Path,
			Hash:         reg.Hash,
			Size:         int64(reg.Size),
			IsExecutable: reg.IsExecutable,
		}
	}
	results := s.vfs.RegisterFiles(ctx, regs)

	var totalMoveTime time.Duration
	var regErrors []*pb.RegistrationError
	upperDir := s.vfs.UpperDir()
	for i, res := range results {
		reg := req.Registrations[i]
		if res.Err != nil {
			regErrors = append(regErrors, &pb.RegistrationError{
				Path:         reg.Path,
				ErrorMessage: res.Err.Error(),
			})
			continue
		}
		if !res.Injected {
			continue
		}

		// Ingest copies a locally produced output into the shared CAS store,
		// hashing as it copies and publishing only if the bytes match the
		// registration. A retained upper file with the right size but stale
		// content can never poison the cache: it is rejected instead.
		if upperDir != "" {
			upperFilePath := filepath.Join(upperDir, res.Reg.Path)
			t1 := time.Now()
			if _, err := os.Lstat(upperFilePath); err == nil {
				wantDigest := digest.Digest{Hash: res.Reg.Hash, SizeBytes: res.Reg.Size}
				switch err := s.cas.Ingest(upperDir, res.Reg.Path, wantDigest); {
				case err == nil:
					logf.Debugf("FUSE: Moved local output %s to CAS cache", res.Reg.Path)
				case isDigestMismatch(err):
					logf.Warnf("FUSE: Local output %s does not match registration; discarded stale upper copy.", res.Reg.Path)
				default:
					logf.Warnf("FUSE: Failed to move local output %s to CAS cache: %v. Keeping in upper.", res.Reg.Path, err)
				}
				totalMoveTime += time.Since(t1)
			}
		}

		if reg.Urgency == pb.ContentPullUrgency_CONTENT_PULL_URGENCY_IMMEDIATE {
			select {
			case s.prefetchQueue <- reg:
			default:
				logf.Warnf("FUSE: Prefetch queue full, dropping prefetch for %s", reg.Path)
			}
		}
	}

	logf.Debugf("gRPC: RegisterFiles done for %d files (move=%v, errors=%d)",
		len(req.Registrations), totalMoveTime, len(regErrors))
	return &pb.RegisterFilesResponse{Errors: regErrors}, nil
}

// GetState reports the running state and the mount point to the client.
func (s *Server) GetState(ctx context.Context, req *pb.GetStateRequest) (*pb.GetStateResponse, error) {
	logf.Debugf("gRPC: Received GetState query.")
	return &pb.GetStateResponse{
		State:      pb.CartfsState_STATE_RUNNING,
		MountPoint: s.mountPoint,
	}, nil
}

// isDigestMismatch reports whether err is a CAS content-mismatch, meaning the
// upper file's bytes did not match the digest siso registered.
func isDigestMismatch(err error) bool {
	var e *cas.DigestMismatchError
	return errors.As(err, &e)
}
