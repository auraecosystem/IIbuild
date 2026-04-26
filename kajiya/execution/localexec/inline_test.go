// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package localexec

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	repb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/kajiya/blobstore"
)

// newCASForTest creates a small CAS rooted in a temp directory. Tests that
// only exercise the saveStdOutErr / inlineOutputFileContents helpers can
// drive a minimal Executor pointing at it.
func newCASForTest(t *testing.T) *blobstore.ContentAddressableStorage {
	t.Helper()
	cas, err := blobstore.New(context.Background(), filepath.Join(t.TempDir(), "cas"), true)
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	return cas
}

func TestSaveStdOutErr_KeepsRawWhenInlineRequested(t *testing.T) {
	e := &Executor{cas: newCASForTest(t)}
	stdout := []byte("hello-stdout")
	stderr := []byte("hello-stderr")

	ar := &repb.ActionResult{StdoutRaw: stdout, StderrRaw: stderr}
	if err := e.saveStdOutErr(ar, true, true); err != nil {
		t.Fatalf("saveStdOutErr: %v", err)
	}

	if !bytes.Equal(ar.StdoutRaw, stdout) {
		t.Errorf("StdoutRaw = %q, want %q", ar.StdoutRaw, stdout)
	}
	if !bytes.Equal(ar.StderrRaw, stderr) {
		t.Errorf("StderrRaw = %q, want %q", ar.StderrRaw, stderr)
	}
	if ar.StdoutDigest == nil || ar.StderrDigest == nil {
		t.Errorf("digests must be set even when inlining: stdout=%v stderr=%v", ar.StdoutDigest, ar.StderrDigest)
	}
}

func TestSaveStdOutErr_DropsRawWhenInlineNotRequested(t *testing.T) {
	e := &Executor{cas: newCASForTest(t)}
	ar := &repb.ActionResult{
		StdoutRaw: []byte("hello-stdout"),
		StderrRaw: []byte("hello-stderr"),
	}
	if err := e.saveStdOutErr(ar, false, false); err != nil {
		t.Fatalf("saveStdOutErr: %v", err)
	}

	if ar.StdoutRaw != nil {
		t.Errorf("StdoutRaw = %q, want nil", ar.StdoutRaw)
	}
	if ar.StderrRaw != nil {
		t.Errorf("StderrRaw = %q, want nil", ar.StderrRaw)
	}
	if ar.StdoutDigest == nil || ar.StderrDigest == nil {
		t.Errorf("digests must be set: stdout=%v stderr=%v", ar.StdoutDigest, ar.StderrDigest)
	}
}

func TestSaveStdOutErr_DropsRawOnOversize(t *testing.T) {
	e := &Executor{cas: newCASForTest(t)}
	big := bytes.Repeat([]byte{'x'}, maxInlineSize+1)
	ar := &repb.ActionResult{StdoutRaw: big}
	if err := e.saveStdOutErr(ar, true, false); err != nil {
		t.Fatalf("saveStdOutErr: %v", err)
	}
	if ar.StdoutRaw != nil {
		t.Errorf("StdoutRaw kept inline despite exceeding maxInlineSize (%d > %d)", len(big), maxInlineSize)
	}
	if ar.StdoutDigest == nil {
		t.Errorf("StdoutDigest must be set even when content too large to inline")
	}
}

func TestInlineOutputFileContents_PopulatesRequested(t *testing.T) {
	cas := newCASForTest(t)
	e := &Executor{cas: cas}

	wantData := []byte("file-contents")
	d, err := cas.Put(wantData)
	if err != nil {
		t.Fatalf("cas.Put: %v", err)
	}
	ar := &repb.ActionResult{
		OutputFiles: []*repb.OutputFile{
			{Path: "out/wanted.txt", Digest: d.ToProto()},
			{Path: "out/other.txt", Digest: d.ToProto()},
		},
	}
	want := map[string]struct{}{"out/wanted.txt": {}}
	if err := e.inlineOutputFileContents(ar, want); err != nil {
		t.Fatalf("inlineOutputFileContents: %v", err)
	}

	if !bytes.Equal(ar.OutputFiles[0].Contents, wantData) {
		t.Errorf("requested file contents = %q, want %q", ar.OutputFiles[0].Contents, wantData)
	}
	if ar.OutputFiles[1].Contents != nil {
		t.Errorf("non-requested file contents = %q, want nil", ar.OutputFiles[1].Contents)
	}
}

func TestInlineOutputFileContents_SkipsOversize(t *testing.T) {
	cas := newCASForTest(t)
	e := &Executor{cas: cas}

	big := bytes.Repeat([]byte{'y'}, maxInlineSize+1)
	d, err := cas.Put(big)
	if err != nil {
		t.Fatalf("cas.Put: %v", err)
	}
	ar := &repb.ActionResult{
		OutputFiles: []*repb.OutputFile{{Path: "out/big.bin", Digest: d.ToProto()}},
	}
	if err := e.inlineOutputFileContents(ar, map[string]struct{}{"out/big.bin": {}}); err != nil {
		t.Fatalf("inlineOutputFileContents: %v", err)
	}
	if ar.OutputFiles[0].Contents != nil {
		t.Errorf("oversized file was inlined; want digest-only fallback")
	}
	if ar.OutputFiles[0].Digest == nil {
		t.Errorf("Digest must remain set on oversized inline fallback")
	}
}

func TestInlineOutputFileContents_NoopWhenSetEmpty(t *testing.T) {
	e := &Executor{cas: newCASForTest(t)}
	ar := &repb.ActionResult{
		OutputFiles: []*repb.OutputFile{{Path: "out/x.txt", Digest: &repb.Digest{Hash: "deadbeef", SizeBytes: 4}}},
	}
	// Empty + nil sets must both be no-ops; no CAS reads, no errors, no
	// Contents written even though the digest doesn't exist in the CAS.
	for _, want := range []map[string]struct{}{nil, {}} {
		if err := e.inlineOutputFileContents(ar, want); err != nil {
			t.Errorf("inlineOutputFileContents(%v): %v", want, err)
		}
		if ar.OutputFiles[0].Contents != nil {
			t.Errorf("Contents populated for set %v; want nil", want)
		}
	}
}
