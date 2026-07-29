// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/siso/blob"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/path"
	"go.chromium.org/build/siso/reapi/merkletree"
	"go.chromium.org/build/siso/toolsupport/cartfsutil"
	cartfspb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"
)

// fakeCartfsServer records RegisterFiles requests.
type fakeCartfsServer struct {
	cartfspb.UnimplementedCartfsServer
	mountPoint string

	mu         sync.Mutex
	registered []*cartfspb.FileRegistrationInfo
}

func (s *fakeCartfsServer) GetState(ctx context.Context, req *cartfspb.GetStateRequest) (*cartfspb.GetStateResponse, error) {
	return &cartfspb.GetStateResponse{MountPoint: s.mountPoint}, nil
}

func (s *fakeCartfsServer) RegisterFiles(ctx context.Context, req *cartfspb.RegisterFilesRequest) (*cartfspb.RegisterFilesResponse, error) {
	s.mu.Lock()
	s.registered = append(s.registered, req.Registrations...)
	s.mu.Unlock()
	return &cartfspb.RegisterFilesResponse{}, nil
}

func (s *fakeCartfsServer) numRegistered() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.registered)
}

// TestUpdateCartfsRegisterByDigest checks that Update only registers
// digest-backed outputs into cartfs when the option says the cartfs
// backend can fetch them, and that Flush materializes the bytes on disk
// otherwise.
func TestUpdateCartfsRegisterByDigest(t *testing.T) {
	for _, tc := range []struct {
		name             string
		registerByDigest bool
		wantRegistered   int
		wantOnDisk       bool
	}{
		{
			// Digests are fetchable from the backend's CAS: register by
			// digest, never write the bytes locally.
			name:             "cas_backed",
			registerByDigest: true,
			wantRegistered:   1,
			wantOnDisk:       false,
		},
		{
			// Digests may only exist in a local cache: registration must
			// not happen and Flush must write real bytes, or the file is
			// unservable through the mount.
			name:             "local_backed",
			registerByDigest: false,
			wantRegistered:   0,
			wantOnDisk:       true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			dir, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatal(err)
			}

			sock := filepath.Join(t.TempDir(), "cartfs.sock")
			lis, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			fake := &fakeCartfsServer{mountPoint: dir}
			srv := grpc.NewServer()
			cartfspb.RegisterCartfsServer(srv, fake)
			go func() { _ = srv.Serve(lis) }()
			t.Cleanup(srv.Stop)
			client, err := cartfsutil.New(ctx, "unix://"+sock)
			if err != nil {
				t.Fatalf("cartfsutil.New: %v", err)
			}
			t.Cleanup(func() { _ = client.Close() })

			hfs, err := hashfs.New(ctx, hashfs.Option{
				CartFS:                 client,
				CartFSRegisterByDigest: tc.registerByDigest,
			})
			if err != nil {
				t.Fatalf("hashfs.New: %v", err)
			}
			t.Cleanup(func() { _ = hfs.Close(ctx) })

			fname := "out/siso/foo.o"
			content := []byte("object file bytes")
			data := blob.FromBytes(digest.SHA256, fname, content)
			now := time.Now()
			err = hfs.Update(ctx, dir, []hashfs.UpdateEntry{{
				Name: path.Path(fname),
				Entry: &merkletree.Entry{
					Name: path.Path(fname),
					Data: data,
				},
				Mode:        0644,
				ModTime:     now,
				CmdHash:     []byte("cmdhash"),
				UpdatedTime: now,
				IsChanged:   true,
			}})
			if err != nil {
				t.Fatalf("Update: %v", err)
			}
			if got, want := fake.numRegistered(), tc.wantRegistered; got != want {
				t.Errorf("registered after Update = %d; want %d", got, want)
			}

			if err := hfs.Flush(ctx, dir, []path.Path{path.Path(fname)}); err != nil {
				t.Fatalf("Flush: %v", err)
			}
			b, err := os.ReadFile(filepath.Join(dir, fname))
			if tc.wantOnDisk {
				if err != nil {
					t.Fatalf("output not on disk after Flush: %v", err)
				}
				if got, want := string(b), string(content); got != want {
					t.Errorf("flushed content = %q; want %q", got, want)
				}
			} else if err == nil {
				t.Errorf("output unexpectedly written to disk (registration should have replaced the flush)")
			}
		})
	}
}
