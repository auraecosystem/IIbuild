// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/genproto/googleapis/bytestream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// fakeReadClient implements bytestream.ByteStream_ReadClient for testing.
type fakeReadClient struct {
	grpc.ClientStream
	chunks [][]byte
	index  int
}

func (f *fakeReadClient) Recv() (*bytestream.ReadResponse, error) {
	if f.index >= len(f.chunks) {
		return nil, io.EOF
	}
	resp := &bytestream.ReadResponse{Data: f.chunks[f.index]}
	f.index++
	return resp, nil
}

func (f *fakeReadClient) Header() (metadata.MD, error) { return nil, nil }
func (f *fakeReadClient) Trailer() metadata.MD         { return nil }
func (f *fakeReadClient) CloseSend() error             { return nil }
func (f *fakeReadClient) Context() context.Context     { return context.Background() }
func (f *fakeReadClient) SendMsg(any) error            { return nil }
func (f *fakeReadClient) RecvMsg(any) error            { return nil }

// fakeByteStreamClient implements bytestream.ByteStreamClient for testing.
type fakeByteStreamClient struct {
	readFunc func(ctx context.Context, req *bytestream.ReadRequest) (bytestream.ByteStream_ReadClient, error)
}

func (f *fakeByteStreamClient) Read(ctx context.Context, in *bytestream.ReadRequest, opts ...grpc.CallOption) (bytestream.ByteStream_ReadClient, error) {
	return f.readFunc(ctx, in)
}

func (f *fakeByteStreamClient) Write(ctx context.Context, opts ...grpc.CallOption) (bytestream.ByteStream_WriteClient, error) {
	return nil, nil
}

func (f *fakeByteStreamClient) QueryWriteStatus(ctx context.Context, in *bytestream.QueryWriteStatusRequest, opts ...grpc.CallOption) (*bytestream.QueryWriteStatusResponse, error) {
	return nil, nil
}

func digest(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func TestDownloadFile(t *testing.T) {
	content := []byte("hello, world!")

	dir := t.TempDir()
	outPath := filepath.Join(dir, digest(content))

	client := &fakeByteStreamClient{
		readFunc: func(_ context.Context, _ *bytestream.ReadRequest) (bytestream.ByteStream_ReadClient, error) {
			return &fakeReadClient{
				chunks: [][]byte{content},
			}, nil
		},
	}

	f := DigestedFile{
		Path:   outPath,
		Size:   int64(len(content)),
		Digest: digest(content),
	}

	if err := downloadFile(t.Context(), client, f); err != nil {
		t.Fatalf("downloadFile() = %v, want nil", err)
	}

	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile(%q) = %v", outPath, err)
	}
	if got, want := string(got), string(content); got != want {
		t.Errorf("file content = %q, want %q", got, want)
	}
}

func TestDownloadFileMultipleChunks(t *testing.T) {
	content := []byte("chunk1chunk2chunk3")

	dir := t.TempDir()
	outPath := filepath.Join(dir, digest(content))

	client := &fakeByteStreamClient{
		readFunc: func(_ context.Context, _ *bytestream.ReadRequest) (bytestream.ByteStream_ReadClient, error) {
			return &fakeReadClient{
				chunks: [][]byte{
					[]byte("chunk1"),
					[]byte("chunk2"),
					[]byte("chunk3"),
				},
			}, nil
		},
	}

	f := DigestedFile{
		Path:   outPath,
		Size:   int64(len(content)),
		Digest: digest(content),
	}

	if err := downloadFile(t.Context(), client, f); err != nil {
		t.Fatalf("downloadFile() = %v, want nil", err)
	}

	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile(%q) = %v", outPath, err)
	}
	if got, want := string(got), string(content); got != want {
		t.Errorf("file content = %q, want %q", got, want)
	}
}

func TestDownloadFileEmptyBlob(t *testing.T) {
	dir := t.TempDir()
	emptyDigest := digest([]byte{})
	outPath := filepath.Join(dir, emptyDigest)

	client := &fakeByteStreamClient{}

	f := DigestedFile{
		Path:   outPath,
		Size:   0,
		Digest: emptyDigest,
	}

	if err := downloadFile(t.Context(), client, f); err != nil {
		t.Fatalf("downloadFile() = %v, want nil", err)
	}

	info, err := os.Stat(outPath)
	if err != nil {
		t.Fatalf("Stat(%q) = %v", outPath, err)
	}
	if got, want := info.Size(), int64(0); got != want {
		t.Errorf("file size = %d, want %d", got, want)
	}
}

func TestDownloadFileDigestMismatch(t *testing.T) {
	content := []byte("some data")

	dir := t.TempDir()
	wrongDigest := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	outPath := filepath.Join(dir, wrongDigest)

	client := &fakeByteStreamClient{
		readFunc: func(_ context.Context, _ *bytestream.ReadRequest) (bytestream.ByteStream_ReadClient, error) {
			return &fakeReadClient{
				chunks: [][]byte{content},
			}, nil
		},
	}

	f := DigestedFile{
		Path:   outPath,
		Size:   int64(len(content)),
		Digest: wrongDigest,
	}

	if err := downloadFile(t.Context(), client, f); !errors.Is(err, ErrDigestMismatch) {
		t.Errorf("downloadFile() = %v, want %v", err, ErrDigestMismatch)
	}
}

func TestDownloadFileSizeMismatch(t *testing.T) {
	content := []byte("short")

	dir := t.TempDir()
	outPath := filepath.Join(dir, digest(content))

	client := &fakeByteStreamClient{
		readFunc: func(_ context.Context, _ *bytestream.ReadRequest) (bytestream.ByteStream_ReadClient, error) {
			return &fakeReadClient{
				chunks: [][]byte{content},
			}, nil
		},
	}

	f := DigestedFile{
		Path:   outPath,
		Size:   999, // Wrong size.
		Digest: digest(content),
	}

	if err := downloadFile(t.Context(), client, f); !errors.Is(err, ErrIncompleteDownload) {
		t.Errorf("downloadFile() = %v, want %v", err, ErrIncompleteDownload)
	}
}

func TestDedupDownloadCopiesCachedFile(t *testing.T) {
	content := []byte("dedup test content")
	d := digest(content)

	dir := t.TempDir()
	srcPath := filepath.Join(dir, "src")
	dstPath := filepath.Join(dir, "dst")

	// Write the source file to simulate a previous download.
	if err := os.WriteFile(srcPath, content, 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(srcPath)
	if err != nil {
		t.Fatal(err)
	}

	// Create a client with a pre-populated download cache.
	c := &Client{}
	c.dlCache.Store(d, cachedBlob{path: srcPath, mtime: info.ModTime()})

	f := DigestedFile{Path: dstPath, Size: int64(len(content)), Digest: d}
	if err := c.dedupDownload(f); err != nil {
		t.Fatalf("dedupDownload() = %v, want nil", err)
	}

	got, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("ReadFile(%q) = %v", dstPath, err)
	}
	if got, want := string(got), string(content); got != want {
		t.Errorf("file content = %q, want %q", got, want)
	}
}

func TestCopyFile(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "src")
	dstPath := filepath.Join(dir, "sub", "dst")

	content := []byte("copy me")
	if err := os.WriteFile(srcPath, content, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := copyFile(srcPath, dstPath); err != nil {
		t.Fatalf("copyFile() = %v, want nil", err)
	}

	got, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("ReadFile(%q) = %v", dstPath, err)
	}
	if got, want := string(got), string(content); got != want {
		t.Errorf("file content = %q, want %q", got, want)
	}
}
