// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"
	"google.golang.org/protobuf/proto"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/reapitest"
)

// TestBuild_OutputLocalGraphDirOutput is the regression test for the graph
// strategy + directory output key mismatch: the classifier keyed a directory
// output in slash-stripped form while NeedFlush looked it up with the trailing
// slash, so the lookup missed and a requested-leaf directory output was never
// written to local disk. A remote step produces the
// directory output gendir/ (no consumer, requested via default); under
// -output_local_strategy=graph it must still be materialized to disk.
func TestBuild_OutputLocalGraphDirOutput(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)
	setupFiles(t, dir, t.Name(), nil)

	memberContent := []byte("member-content")
	tree := &rpb.Tree{Root: &rpb.Directory{
		Files: []*rpb.FileNode{{
			Name:   "member.txt",
			Digest: digest.FromBytes("gendir/member.txt", memberContent).Digest().Proto(),
		}},
	}}
	treeBytes, err := proto.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	treeDigest := digest.FromBytes("gendir", treeBytes)
	fakere := &reapitest.Fake{
		ExecuteFunc: func(re *reapitest.Fake, action *rpb.Action) (*rpb.ActionResult, error) {
			if _, err := re.Put(ctx, memberContent); err != nil {
				return &rpb.ActionResult{ExitCode: 1, StderrRaw: fmt.Appendf(nil, "put member: %v", err)}, nil
			}
			if _, err := re.Put(ctx, treeBytes); err != nil {
				return &rpb.ActionResult{ExitCode: 1, StderrRaw: fmt.Appendf(nil, "put tree: %v", err)}, nil
			}
			return &rpb.ActionResult{
				ExitCode: 0,
				OutputDirectories: []*rpb.OutputDirectory{
					{Path: "gendir", TreeDigest: treeDigest.Digest().Proto()},
				},
			}, nil
		},
	}

	// Wire the "graph" strategy: one shared LocallyNeededSet backs both the
	// hashfs predicate and the scheduler.
	locallyNeeded := build.NewLocallyNeededSet()
	var ds build.DataSource
	defer func() {
		if err := ds.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	ds.Client = reapitest.New(ctx, t, fakere)
	ds.Cache = ds.Client.CacheStore()
	opt, graph, cleanup := setupBuild(ctx, t, dir, hashfs.Option{
		StateFile:   ".siso_fs_state",
		OutputLocal: locallyNeeded.OutputLocal,
		DataSource:  ds,
	})
	defer cleanup()
	opt.REAPIClient = ds.Client
	opt.LocallyNeeded = locallyNeeded

	stats, err := ninjabuild.Run(ctx, graph, opt, nil, ninjabuild.RunNinjaOpts{})
	if err != nil {
		t.Fatalf("ninja err: %v", err)
	}
	if stats.Done != stats.Total {
		t.Errorf("done=%d total=%d; want done==total: %#v", stats.Done, stats.Total, stats)
	}

	// gendir/ is requested, so graph must materialize its tree to local disk.
	got, err := os.ReadFile(filepath.Join(dir, "out/siso/gendir/member.txt"))
	if err != nil {
		t.Fatalf("gendir/member.txt should be on local disk: %v (the directory output's NeedFlush key missed the classifier's key)", err)
	}
	if string(got) != string(memberContent) {
		t.Errorf("gendir/member.txt content=%q; want %q", got, memberContent)
	}
}
