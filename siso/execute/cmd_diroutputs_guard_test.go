// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execute

import (
	"testing"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/reapi/digest"
)

// TestExpandDirOutputs_FailureLeavesGuardClear locks in that a failed
// expandDirOutputs leaves dirOutputsExpanded false. The guard is set only after
// a successful in-place mutation, so a retry (one that does not go through
// SetActionResult, which would reset it anyway) can still flatten the tree
// instead of being short-circuited into recording an empty directory.
func TestExpandDirOutputs_FailureLeavesGuardClear(t *testing.T) {
	ctx := t.Context()

	// A directory output whose tree blob is present but malformed: DataToBytes
	// reads it (the digest matches the bytes) and ParseTree then fails, so
	// expandDirOutputs returns an error partway through.
	bad := []byte("not-a-valid-tree-proto")
	treeDg := digest.FromBytes("tree", bad).Digest()
	ds := fakeTreeSource{blobs: map[digest.Digest][]byte{treeDg: bad}}

	c := &Cmd{
		WorkDir:    "out/Default",
		OutputDirs: []string{"out/Default/gendir"},
		outfiles: map[string]bool{
			"out/Default/gendir": true,
		},
		CmdHash: []byte("cmdhash"),
	}
	c.SetActionResult(&rpb.ActionResult{
		OutputDirectories: []*rpb.OutputDirectory{
			{Path: "gendir", TreeDigest: treeDg.Proto()},
		},
	}, false)

	if err := c.expandDirOutputs(ctx, ds); err == nil {
		t.Fatal("expandDirOutputs: want an error for the malformed tree, got nil")
	}
	if c.dirOutputsExpanded {
		t.Error("dirOutputsExpanded is true after a failed expansion; the guard was burned, so a retry would short-circuit and record an empty directory")
	}
}
