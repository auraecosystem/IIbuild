// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execute

import (
	"bytes"
	"context"
	"io"
	"testing"

	"google.golang.org/protobuf/proto"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/reapi/digest"
)

// fakeTreeSource is a hashfs.DataSource that serves preloaded blobs (e.g. a
// directory output's Tree proto) keyed by digest, so expandDirOutputs can
// fetch and flatten a directory output without a real CAS.
type fakeTreeSource struct {
	blobs map[digest.Digest][]byte
}

func (s fakeTreeSource) Source(_ context.Context, d digest.Digest, _ string) digest.Source {
	return fakeBlob{b: s.blobs[d]}
}

type fakeBlob struct{ b []byte }

func (b fakeBlob) Open(_ context.Context) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(b.b)), nil
}

func (b fakeBlob) String() string { return "fake-blob" }

// TestSetActionResult_ResetsDirOutputsExpanded asserts that installing a fresh
// action result via SetActionResult lets the directory outputs of that fresh
// result be flattened again.
//
// A single *Cmd can run expandDirOutputs more than once with different action
// results: a cache probe may expand a cached result (setting the re-entry
// guard), and if that probe does not satisfy the step, the same *Cmd executes
// for real and SetActionResult installs a fresh result. expandDirOutputs only
// flattens once per result, so installing a new result must clear the guard;
// otherwise the fresh result's directory output is recorded as a bare node and
// materializes empty (its inner files never reach hashfs).
func TestSetActionResult_ResetsDirOutputsExpanded(t *testing.T) {
	ctx := t.Context()

	d1 := digest.Digest{Hash: "filehash", SizeBytes: 5}
	tree := &rpb.Tree{
		Root: &rpb.Directory{
			Files: []*rpb.FileNode{
				{Name: "hello.txt", Digest: d1.Proto()},
			},
		},
	}
	treeBytes, err := proto.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	treeDg := digest.FromBytes("tree", treeBytes).Digest()

	ds := fakeTreeSource{blobs: map[digest.Digest][]byte{treeDg: treeBytes}}

	// Each result carries only the bare directory node, as a fresh remote/cache
	// result does before expansion flattens its inner files.
	newResult := func() *rpb.ActionResult {
		return &rpb.ActionResult{
			OutputDirectories: []*rpb.OutputDirectory{
				{Path: "gendir", TreeDigest: treeDg.Proto()},
			},
		}
	}

	c := &Cmd{
		WorkDir:    "out/Default",
		OutputDirs: []string{"out/Default/gendir"},
		outfiles: map[string]bool{
			"out/Default/gendir": true,
		},
		CmdHash: []byte("cmdhash"),
	}

	// First attempt (e.g. cache probe): expand the dir output, which flattens
	// gendir/hello.txt and sets the re-entry guard.
	c.SetActionResult(newResult(), true)
	if err := c.expandDirOutputs(ctx, ds); err != nil {
		t.Fatalf("first expandDirOutputs: %v", err)
	}
	if got := len(c.actionResult.GetOutputFiles()); got != 1 {
		t.Fatalf("first expand: OutputFiles=%d, want 1 (setup error, not the bug under test)", got)
	}

	// Real execution installs a fresh result for the same *Cmd.
	c.SetActionResult(newResult(), false)

	// Recording the fresh result must flatten its directory output too.
	if err := c.expandDirOutputs(ctx, ds); err != nil {
		t.Fatalf("second expandDirOutputs: %v", err)
	}

	files := c.actionResult.GetOutputFiles()
	if len(files) == 0 {
		t.Fatalf("fresh result's dir output not flattened: OutputFiles empty; want gendir/hello.txt (SetActionResult did not reset dirOutputsExpanded, so it materializes empty)")
	}
	if got := files[0].GetPath(); got != "gendir/hello.txt" {
		t.Errorf("flattened file = %q; want gendir/hello.txt", got)
	}
}
