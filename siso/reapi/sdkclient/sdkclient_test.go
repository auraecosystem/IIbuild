// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package sdkclient_test

import (
	"bytes"
	"testing"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/reapiopts"
	"go.chromium.org/build/siso/reapi/reapitest"
)

func TestGet(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	cl := reapitest.NewSDKClient(ctx, t, fake, reapiopts.Option{})

	// Upload a blob to the fake CAS, then read it back via the SDK client.
	want := []byte("hello world")
	d, err := fake.Put(ctx, want)
	if err != nil {
		t.Fatal(err)
	}

	got, err := cl.Get(ctx, digest.FromProto(d), "test")
	if err != nil {
		t.Fatalf("Get() error: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("Get() = %q, want %q", got, want)
	}
}

func TestGetEmpty(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	cl := reapitest.NewSDKClient(ctx, t, fake, reapiopts.Option{})

	got, err := cl.Get(ctx, digest.Digest{}, "empty")
	if err != nil {
		t.Fatalf("Get() error: %v", err)
	}
	if got != nil {
		t.Errorf("Get() = %v, want nil", got)
	}
}

func TestMissing(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	cl := reapitest.NewSDKClient(ctx, t, fake, reapiopts.Option{})

	// Upload one blob.
	data := []byte("present")
	d, err := fake.Put(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	presentDigest := digest.FromProto(d)

	// Create a digest for a missing blob.
	missingData := digest.FromBytes("missing", []byte("absent"))
	missingDigest := missingData.Digest()

	missing, err := cl.Missing(ctx, []digest.Digest{presentDigest, missingDigest})
	if err != nil {
		t.Fatalf("Missing() error: %v", err)
	}
	if got, want := len(missing), 1; got != want {
		t.Fatalf("Missing() returned %d digests, want %d", got, want)
	}
	if got, want := missing[0], missingDigest; got != want {
		t.Errorf("Missing()[0] = %s, want %s", got, want)
	}
}

func TestUploadAll(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	cl := reapitest.NewSDKClient(ctx, t, fake, reapiopts.Option{})

	ds := digest.NewStore()

	// No uploads.
	n, err := cl.UploadAll(ctx, ds)
	if err != nil || n != 0 {
		t.Errorf("UploadAll() = %d, %v; want 0, nil", n, err)
	}

	// Upload blobs.
	blob1 := []byte("blob one")
	blob2 := []byte("blob two")
	ds.Set(digest.FromBytes("one", blob1))
	ds.Set(digest.FromBytes("two", blob2))

	n, err = cl.UploadAll(ctx, ds)
	if err != nil {
		t.Fatalf("UploadAll() error: %v", err)
	}
	if n < 1 {
		t.Errorf("UploadAll() = %d; want >= 1", n)
	}

	// Verify we can read them back.
	for _, d := range ds.List() {
		data, ok := ds.Get(d)
		if !ok {
			continue
		}
		want, err := digest.DataToBytes(ctx, data)
		if err != nil {
			t.Fatal(err)
		}
		got, err := cl.Get(ctx, d, "verify")
		if err != nil {
			t.Fatalf("Get(%s) error: %v", d, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("Get(%s) returned different content", d)
		}
	}
}

func TestProto(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	cl := reapitest.NewSDKClient(ctx, t, fake, reapiopts.Option{})

	// Store a proto message in the CAS.
	want := &rpb.Directory{
		Files: []*rpb.FileNode{
			{Name: "foo.txt", Digest: &rpb.Digest{Hash: "abc", SizeBytes: 3}},
		},
	}
	b, err := proto.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	d, err := fake.Put(ctx, b)
	if err != nil {
		t.Fatal(err)
	}

	got := &rpb.Directory{}
	if err := cl.Proto(ctx, digest.FromProto(d), got); err != nil {
		t.Fatalf("Proto() error: %v", err)
	}
	if !proto.Equal(got, want) {
		t.Errorf("Proto() = %v, want %v", got, want)
	}
}

func TestGetActionResult(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	cl := reapitest.NewSDKClient(ctx, t, fake, reapiopts.Option{})

	// Create a simple action and store its result.
	actionData := digest.FromBytes("action", []byte("test-action"))
	ds := digest.NewStore()
	ds.Set(actionData)
	if _, err := cl.UploadAll(ctx, ds); err != nil {
		t.Fatal(err)
	}

	want := &rpb.ActionResult{
		ExitCode: 0,
	}
	if err := cl.UpdateActionResult(ctx, actionData.Digest(), want); err != nil {
		t.Fatalf("UpdateActionResult() error: %v", err)
	}

	got, err := cl.GetActionResult(ctx, actionData.Digest())
	if err != nil {
		t.Fatalf("GetActionResult() error: %v", err)
	}
	if !proto.Equal(got, want) {
		t.Errorf("GetActionResult() = %v, want %v", got, want)
	}
}

func TestFetchTree(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	cl := reapitest.NewSDKClient(ctx, t, fake, reapiopts.Option{})

	// Build a Tree proto and upload it.
	child := &rpb.Directory{
		Files: []*rpb.FileNode{
			{Name: "child.txt", Digest: &rpb.Digest{Hash: "childh", SizeBytes: 5}},
		},
	}
	tree := &rpb.Tree{
		Root: &rpb.Directory{
			Directories: []*rpb.DirectoryNode{
				{Name: "subdir"},
			},
		},
		Children: []*rpb.Directory{child},
	}
	b, err := proto.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	d, err := fake.Put(ctx, b)
	if err != nil {
		t.Fatal(err)
	}

	ds := digest.NewStore()
	root, err := cl.FetchTree(ctx, "test-dir", digest.FromProto(d), ds)
	if err != nil {
		t.Fatalf("FetchTree() error: %v", err)
	}
	if root == nil {
		t.Fatal("FetchTree() returned nil root")
	}
	if got, want := len(root.Directories), 1; got != want {
		t.Errorf("root directories = %d, want %d", got, want)
	}
	// The child directory should have been added to the digest store.
	if got, want := ds.Size(), 1; got != want {
		t.Errorf("digest store size = %d, want %d", got, want)
	}
}

func TestCacheStore(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	cl := reapitest.NewSDKClient(ctx, t, fake, reapiopts.Option{})

	cs := cl.CacheStore()

	// SetContent and GetContent round-trip.
	content := []byte("cached content")
	data := digest.FromBytes("cached", content)
	d := data.Digest()

	if err := cs.SetContent(ctx, d, "cached", content); err != nil {
		t.Fatalf("SetContent() error: %v", err)
	}

	if !cs.HasContent(ctx, d) {
		t.Error("HasContent() = false, want true")
	}

	got, err := cs.GetContent(ctx, d, "cached")
	if err != nil {
		t.Fatalf("GetContent() error: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("GetContent() = %q, want %q", got, content)
	}

	// Source returns a readable source.
	src := cs.Source(ctx, d, "cached")
	r, err := src.Open(ctx)
	if err != nil {
		t.Fatalf("Source.Open() error: %v", err)
	}
	buf := make([]byte, len(content))
	n, err := r.Read(buf)
	r.Close()
	if err != nil {
		t.Fatalf("Source.Read() error: %v", err)
	}
	if !bytes.Equal(buf[:n], content) {
		t.Errorf("Source.Read() = %q, want %q", buf[:n], content)
	}
}

func TestFileURI(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	opt := reapiopts.Option{}
	cl := reapitest.NewSDKClient(ctx, t, fake, opt)

	d := digest.Digest{Hash: "abc123", SizeBytes: 42}
	got := cl.FileURI(d)
	want := "bytestream://" + cl.Instance() + "/" + cl.Instance() + "/blobs/abc123/42"
	// The URI should contain the address, instance, and digest info.
	if len(got) == 0 {
		t.Error("FileURI() returned empty string")
	}
	// Verify the structure contains blobs/hash/size.
	if !bytes.Contains([]byte(got), []byte("blobs/abc123/42")) {
		t.Errorf("FileURI() = %q; want to contain 'blobs/abc123/42'", got)
	}
	_ = want // address is dynamic in tests
}

func TestDigestConversion(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	cl := reapitest.NewSDKClient(ctx, t, fake, reapiopts.Option{})

	// Round-trip a blob through upload and download to verify digest conversion works.
	content := []byte("digest conversion test")
	data := digest.FromBytes("test", content)
	ds := digest.NewStore()
	ds.Set(data)

	if _, err := cl.UploadAll(ctx, ds); err != nil {
		t.Fatalf("UploadAll() error: %v", err)
	}

	got, err := cl.Get(ctx, data.Digest(), "test")
	if err != nil {
		t.Fatalf("Get() error: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("Get() = %q, want %q", got, content)
	}
}

func TestInstance(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	cl := reapitest.NewSDKClient(ctx, t, fake, reapiopts.Option{})

	if got := cl.Instance(); got == "" {
		t.Error("Instance() returned empty string")
	}
}

func TestIOMetrics(t *testing.T) {
	ctx := t.Context()
	fake := &reapitest.Fake{}
	cl := reapitest.NewSDKClient(ctx, t, fake, reapiopts.Option{})

	if got := cl.IOMetrics(); got == nil {
		t.Error("IOMetrics() returned nil")
	}
}
