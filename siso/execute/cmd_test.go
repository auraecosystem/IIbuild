// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package execute

import (
	"context"
	"iter"
	"slices"
	"testing"
	"time"

	rpb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

func sliceSeq(s []string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, v := range s {
			if !yield(v) {
				return
			}
		}
	}
}

func TestInputsAccessors_Slice(t *testing.T) {
	cmd := &Cmd{Inputs: []string{"a", "b", "c"}}
	if got, want := cmd.InputsLen(), 3; got != want {
		t.Errorf("InputsLen() = %d, want %d", got, want)
	}
	if got, want := cmd.InputsContains("b"), true; got != want {
		t.Errorf("InputsContains(b) = %v, want %v", got, want)
	}
	if got, want := cmd.InputsContains("z"), false; got != want {
		t.Errorf("InputsContains(z) = %v, want %v", got, want)
	}
	if got, want := slices.Collect(cmd.IterInputs()), []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("IterInputs() = %v, want %v", got, want)
	}
}

func TestInputsAccessors_Seq(t *testing.T) {
	src := []string{"a", "b", "c"}
	cmd := &Cmd{}
	cmd.SetInputsSeq(func() iter.Seq[string] { return sliceSeq(src) })

	if got, want := cmd.InputsLen(), 3; got != want {
		t.Errorf("InputsLen() = %d, want %d", got, want)
	}
	// Seq producer must still be active after a length walk.
	if cmd.inputsSeqFn == nil {
		t.Errorf("InputsLen materialized the seq producer; want it preserved")
	}
	if cmd.Inputs != nil {
		t.Errorf("InputsLen materialized into Inputs; got %v, want nil", cmd.Inputs)
	}

	if got, want := cmd.InputsContains("b"), true; got != want {
		t.Errorf("InputsContains(b) = %v, want %v", got, want)
	}
	if got, want := cmd.InputsContains("z"), false; got != want {
		t.Errorf("InputsContains(z) = %v, want %v", got, want)
	}
	if cmd.inputsSeqFn == nil {
		t.Errorf("InputsContains materialized the seq producer; want it preserved")
	}

	if got, want := slices.Collect(cmd.IterInputs()), []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("IterInputs() = %v, want %v", got, want)
	}
	if cmd.inputsSeqFn == nil {
		t.Errorf("IterInputs materialized the seq producer; want it preserved")
	}

	cmd.MaterializeInputs()
	if cmd.inputsSeqFn != nil {
		t.Errorf("MaterializeInputs did not clear inputsSeqFn")
	}
	if got, want := cmd.Inputs, []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("after Materialize, Inputs = %v, want %v", got, want)
	}
}

func TestSetInputs_ClearsSeqProducer(t *testing.T) {
	cmd := &Cmd{}
	cmd.SetInputsSeq(func() iter.Seq[string] { return sliceSeq([]string{"old"}) })
	cmd.SetInputs([]string{"x", "y"})
	if cmd.inputsSeqFn != nil {
		t.Errorf("SetInputs did not clear inputsSeqFn")
	}
	if got, want := slices.Collect(cmd.IterInputs()), []string{"x", "y"}; !slices.Equal(got, want) {
		t.Errorf("IterInputs after SetInputs = %v, want %v", got, want)
	}
}

func TestSetInputsByHandler_SetsFlag(t *testing.T) {
	cmd := &Cmd{}
	if cmd.InputsSetByHandler() {
		t.Errorf("fresh Cmd: InputsSetByHandler = true, want false")
	}
	cmd.SetInputs([]string{"a"})
	if cmd.InputsSetByHandler() {
		t.Errorf("after SetInputs: InputsSetByHandler = true, want false")
	}
	cmd.SetInputsByHandler([]string{"b"})
	if !cmd.InputsSetByHandler() {
		t.Errorf("after SetInputsByHandler: InputsSetByHandler = false, want true")
	}
	if got, want := cmd.Inputs, []string{"b"}; !slices.Equal(got, want) {
		t.Errorf("Inputs = %v, want %v", got, want)
	}
}

func TestSetInputsSeq_ClearsPriorState(t *testing.T) {
	cmd := &Cmd{Inputs: []string{"old1", "old2"}}
	cmd.SetInputsFn(func() []string { return []string{"fn1"} })
	cmd.SetInputsSeq(func() iter.Seq[string] { return sliceSeq([]string{"seq1", "seq2"}) })
	if cmd.inputsFn != nil {
		t.Errorf("SetInputsSeq did not clear inputsFn")
	}
	if cmd.Inputs != nil {
		t.Errorf("SetInputsSeq did not clear Inputs slice")
	}
	if got, want := slices.Collect(cmd.IterInputs()), []string{"seq1", "seq2"}; !slices.Equal(got, want) {
		t.Errorf("IterInputs = %v, want %v", got, want)
	}
}

func TestMaterializeInputs_FromSliceProducer(t *testing.T) {
	cmd := &Cmd{}
	cmd.SetInputsFn(func() []string { return []string{"a", "b"} })
	cmd.MaterializeInputs()
	if cmd.inputsFn != nil {
		t.Errorf("MaterializeInputs did not clear inputsFn")
	}
	if got, want := cmd.Inputs, []string{"a", "b"}; !slices.Equal(got, want) {
		t.Errorf("Inputs = %v, want %v", got, want)
	}
}

func TestAllInputsContains_RSPFile(t *testing.T) {
	cmd := &Cmd{RSPFile: "rsp"}
	cmd.SetInputsSeq(func() iter.Seq[string] { return sliceSeq([]string{"a", "b"}) })
	if !cmd.AllInputsContains("rsp") {
		t.Errorf("AllInputsContains(rsp) = false; want true")
	}
	if !cmd.AllInputsContains("a") {
		t.Errorf("AllInputsContains(a) = false; want true")
	}
	if cmd.AllInputsContains("z") {
		t.Errorf("AllInputsContains(z) = true; want false")
	}
	// Membership probe must not have materialized.
	if cmd.inputsSeqFn == nil {
		t.Errorf("AllInputsContains materialized the seq producer; want it preserved")
	}
}

func TestCanonicalizeDir(t *testing.T) {
	for _, tc := range []struct {
		name           string
		cmd            *Cmd
		ents           []merkletree.Entry
		treeInputs     []merkletree.TreeEntry
		wantEnts       []merkletree.Entry
		wantTreeInputs []merkletree.TreeEntry
	}{
		{
			name: "empty-dir",
			cmd: &Cmd{
				WorkDir: "",
			},
			ents: []merkletree.Entry{
				{
					Name: "out/Default",
				},
			},
			treeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
			},
			wantEnts: []merkletree.Entry{
				{
					Name: "out/Default",
				},
			},
			wantTreeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
			},
		},
		{
			name: "dot-dir",
			cmd: &Cmd{
				WorkDir: "",
			},
			ents: []merkletree.Entry{
				{
					Name: "out/Default",
				},
			},
			treeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
			},
			wantEnts: []merkletree.Entry{
				{
					Name: "out/Default",
				},
			},
			wantTreeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
			},
		},
		{
			name: "canonicalize-dir",
			cmd: &Cmd{
				WorkDir: "out/Default",
			},
			ents: []merkletree.Entry{
				{
					Name: "out/Default/file",
				},
				{
					Name: "out/Default/dir/file",
				},
				{
					Name: "file",
				},
				{
					Name: "dir/file",
				},
			},
			treeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
				{
					Name: "out/Default/sdk",
				},
			},
			wantEnts: []merkletree.Entry{
				{
					Name: "out/x/file",
				},
				{
					Name: "out/x/dir/file",
				},
				{
					Name: "file",
				},
				{
					Name: "dir/file",
				},
			},
			wantTreeInputs: []merkletree.TreeEntry{
				{
					Name: "toolchain",
				},
				{
					Name: "out/x/sdk",
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			ents, treeInputs := tc.cmd.canonicalizeDir(ctx, tc.ents, tc.treeInputs)
			if diff := cmp.Diff(ents, tc.wantEnts, cmp.Comparer(cmpDigestData)); diff != "" {
				t.Errorf("ents: -got +want:\n%s", diff)
			}
			if diff := cmp.Diff(treeInputs, tc.wantTreeInputs); diff != "" {
				t.Errorf("treeInputs: -got +want:\n%s", diff)
			}
		})
	}
}

func cmpDigestData(a, b digest.Data) bool {
	if a.IsZero() == b.IsZero() {
		return true
	}
	return a.Digest() == b.Digest()
}

func TestEntriesFromResult_Auxiliary(t *testing.T) {
	ctx := t.Context()
	now := time.Now()

	d1 := digest.Digest{Hash: "hash1", SizeBytes: 1}
	d2 := digest.Digest{Hash: "hash2", SizeBytes: 2}
	tree := &rpb.Tree{
		Root: &rpb.Directory{
			Files: []*rpb.FileNode{
				{
					Name:   "file",
					Digest: d1.Proto(),
				},
			},
		},
	}
	treeData, err := digest.FromProtoMessage(tree)
	if err != nil {
		t.Fatal(err)
	}
	d3 := treeData.Digest()

	cmd := &Cmd{
		WorkDir: "out/Default",
		Outputs: []string{
			"out/Default/main.o",
		},
		AuxiliaryLogOutputFiles: []string{
			"out/Default/aux.d",
		},
		AuxiliaryLogOutputDirs: []string{
			"out/Default/aux_dir",
		},
		outfiles: map[string]bool{
			"out/Default/main.o": true,
		},
		actionResult: &rpb.ActionResult{
			OutputFiles: []*rpb.OutputFile{
				{Path: "main.o", Digest: d1.Proto()},
				{Path: "aux.d", Digest: d2.Proto()},
			},
			OutputDirectories: []*rpb.OutputDirectory{
				{Path: "aux_dir", TreeDigest: d3.Proto()},
			},
		},
	}

	ds := mockDataSource{}
	entries, additionalEntries := cmd.entriesFromResult(ctx, ds, now)

	// Verify main outputs (entries)
	wantEntries := []hashfs.UpdateEntry{
		{
			Name: "out/Default/main.o",
			Entry: &merkletree.Entry{
				Name: "out/Default/main.o",
				Data: digest.NewData(ds.Source(ctx, d1, "out/Default/main.o"), d1),
			},
			UpdatedTime: now,
			ModTime:     now,
			IsChanged:   true,
			Mode:        0644,
		},
	}
	if diff := cmp.Diff(entries, wantEntries, cmpopts.IgnoreUnexported(hashfs.UpdateEntry{}, merkletree.Entry{}, digest.Data{}), cmpopts.IgnoreFields(hashfs.UpdateEntry{}, "Action")); diff != "" {
		t.Errorf("entries mismatch (-got +want):\n%s", diff)
	}

	// Verify additional outputs (should be empty for auxiliary outputs)
	if len(additionalEntries) != 0 {
		t.Errorf("additionalEntries: got %q, want empty", additionalEntries)
	}

}

type mockDataSource struct{}

func (mockDataSource) Source(ctx context.Context, d digest.Digest, name string) digest.Source {
	return nil
}

func (mockDataSource) Close(ctx context.Context) error { return nil }
