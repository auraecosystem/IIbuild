// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package server_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/hashigo/digest"
	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"go.chromium.org/build/siso/reapi/reapitest"
	pb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"

	"go.chromium.org/build/sitc/server"
	"go.chromium.org/build/sitc/vfs/vfstest"
)

// TestWorkspaceBuildLifecycle walks the whole workspace flow hermetically:
// clone a remote source tree, read sources, write local intermediates,
// register a remote-executed output and a locally written output, check the
// server state, and delete an output again. It is the in-process equivalent
// of "sitc clone && build && sitc delete" against a tiny project.
func TestWorkspaceBuildLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	// Source tree in the fake CAS: src/main.c and src/lib.h.
	mainC := []byte("int main() { return 0; }\n")
	libH := []byte("#pragma once\n")
	mainDigest, err := fakeRE.Put(ctx, mainC)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	libDigest, err := fakeRE.Put(ctx, libH)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	srcDir := &rpb.Directory{
		Files: []*rpb.FileNode{
			{Name: "lib.h", Digest: libDigest},
			{Name: "main.c", Digest: mainDigest},
		},
	}
	srcBytes, err := proto.Marshal(srcDir)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	srcDigest, err := fakeRE.Put(ctx, srcBytes)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	rootDir := &rpb.Directory{
		Directories: []*rpb.DirectoryNode{{Name: "src", Digest: srcDigest}},
	}
	rootBytes, err := proto.Marshal(rootDir)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	rootDigest, err := fakeRE.Put(ctx, rootBytes)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}

	// Clone: mount the tree.
	m := vfstest.Mount(t, vfstest.Options{
		REAPI:      reapiClient,
		RootDigest: digest.FromProto(rootDigest),
	})
	cServer := server.New(m.VFS, m.Store, m.MountDir)
	cServer.StartPrefetchWorkers(2)

	// Compile-style reads of the remote sources.
	for path, want := range map[string][]byte{
		"src/main.c": mainC,
		"src/lib.h":  libH,
	} {
		got, err := os.ReadFile(filepath.Join(m.MountDir, path))
		if err != nil {
			t.Fatalf("ReadFile %s: %v", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("ReadFile %s: got %q, want %q", path, got, want)
		}
	}

	// Local intermediate written through the mount (lands in upper).
	outDir := filepath.Join(m.MountDir, "out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	depFile := []byte("main.o: src/main.c src/lib.h\n")
	if err := os.WriteFile(filepath.Join(outDir, "main.d"), depFile, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Remote-executed output: bytes exist only in the remote CAS, siso
	// registers it by digest.
	mainO := []byte("ELF object bytes")
	mainODigest, err := fakeRE.Put(ctx, mainO)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	// Locally produced output: bytes written through the mount first.
	localO := []byte("locally linked bytes")
	if err := os.WriteFile(filepath.Join(outDir, "local.o"), localO, 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	localSum := sha256.Sum256(localO)

	resp, err := cServer.RegisterFiles(ctx, &pb.RegisterFilesRequest{
		Registrations: []*pb.FileRegistrationInfo{
			{
				Path:    "out/main.o",
				Hash:    mainODigest.Hash,
				Size:    uint64(mainODigest.SizeBytes),
				Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_ON_ACCESS,
			},
			{
				Path:    "out/local.o",
				Hash:    hex.EncodeToString(localSum[:]),
				Size:    uint64(len(localO)),
				Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_ON_ACCESS,
			},
		},
	})
	if err != nil {
		t.Fatalf("RegisterFiles: %v", err)
	}
	if len(resp.Errors) > 0 {
		t.Fatalf("RegisterFiles returned errors: %v", resp.Errors)
	}

	// Both outputs must be readable through the mount with the right bytes.
	for path, want := range map[string][]byte{
		"out/main.o":  mainO,
		"out/local.o": localO,
		"out/main.d":  depFile,
	} {
		got, err := os.ReadFile(filepath.Join(m.MountDir, path))
		if err != nil {
			t.Fatalf("ReadFile %s after register: %v", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("ReadFile %s: got %q, want %q", path, got, want)
		}
	}

	// The server reports itself running.
	state, err := cServer.GetState(ctx, &pb.GetStateRequest{})
	if err != nil {
		t.Fatalf("GetState: %v", err)
	}
	if got, want := state.State, pb.CartfsState_STATE_RUNNING; got != want {
		t.Errorf("GetState: got %v, want %v", got, want)
	}

	// Clean-build-style delete of an output.
	if err := os.Remove(filepath.Join(m.MountDir, "out", "main.o")); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(m.MountDir, "out", "main.o")); !os.IsNotExist(err) {
		t.Errorf("out/main.o still visible after delete: %v", err)
	}
	// The sibling output survives.
	if _, err := os.Lstat(filepath.Join(m.MountDir, "out", "local.o")); err != nil {
		t.Errorf("out/local.o disappeared with its sibling: %v", err)
	}
}

// TestRegisterAfterNegativeLookup pins the interaction between the 1-hour
// negative dentry cache and late registration: a path that was stat'ed
// while absent must become visible once RegisterFiles injects it.
func TestRegisterAfterNegativeLookup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fakeRE := &reapitest.Fake{}
	reapiClient := reapitest.New(ctx, t, fakeRE)

	content := []byte("late output")
	rdg, err := fakeRE.Put(ctx, content)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}

	m := vfstest.Mount(t, vfstest.Options{REAPI: reapiClient})
	cServer := server.New(m.VFS, m.Store, m.MountDir)

	// Prime a negative dentry: the file does not exist yet.
	target := filepath.Join(m.MountDir, "gen", "late.txt")
	if err := os.MkdirAll(filepath.Join(m.MountDir, "gen"), 0755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("Lstat before register: got %v, want ENOENT", err)
	}

	resp, err := cServer.RegisterFiles(ctx, &pb.RegisterFilesRequest{
		Registrations: []*pb.FileRegistrationInfo{{
			Path:    "gen/late.txt",
			Hash:    rdg.Hash,
			Size:    uint64(rdg.SizeBytes),
			Urgency: pb.ContentPullUrgency_CONTENT_PULL_URGENCY_ON_ACCESS,
		}},
	})
	if err != nil {
		t.Fatalf("RegisterFiles: %v", err)
	}
	if len(resp.Errors) > 0 {
		t.Fatalf("RegisterFiles returned errors: %v", resp.Errors)
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile after register: %v (negative dentry not invalidated?)", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("ReadFile: got %q, want %q", got, content)
	}
}
