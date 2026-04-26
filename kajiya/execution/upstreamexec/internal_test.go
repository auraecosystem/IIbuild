// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package upstreamexec

import (
	"strings"
	"testing"

	iradix "github.com/hashicorp/go-immutable-radix/v2"

	"go.chromium.org/build/kajiya/digest"
	"go.chromium.org/build/kajiya/execution/model"
)

// makeAction constructs a minimally-populated *model.Action with the given
// action/command digests and an input trie containing the provided
// directories. Used to drive collectInputDigests.
func makeAction(actionD, cmdD digest.Digest, dirs []*model.KajiyaDirectory) *model.Action {
	tx := iradix.New[*model.KajiyaDirectory]().Txn()
	for i, d := range dirs {
		// Synthetic path keys; collectInputDigests doesn't care about the
		// keys, only the values.
		key := []byte("./d" + string(rune('a'+i)) + "/")
		tx.Insert(key, d)
	}
	return &model.Action{
		ActionDigest:  actionD,
		CommandDigest: cmdD,
		InputTrie:     tx.Commit(),
	}
}

func TestCollectInputDigests_DedupesAndDropsEmpty(t *testing.T) {
	actionD := digest.FromBlob([]byte("action"))
	cmdD := digest.FromBlob([]byte("cmd"))
	dirAD := digest.FromBlob([]byte("dirA"))
	dirBD := digest.FromBlob([]byte("dirB"))
	fileX := digest.FromBlob([]byte("fileX"))
	fileY := digest.FromBlob([]byte("fileY"))

	dirA := &model.KajiyaDirectory{
		Digest: dirAD,
		Files: []model.KajiyaFile{
			{Name: "x", Digest: fileX},
			{Name: "y", Digest: fileY},
			// Duplicate of fileX inside the same directory.
			{Name: "x-copy", Digest: fileX},
			// Empty digest — must be filtered out.
			{Name: "empty", Digest: digest.Empty},
		},
	}
	dirB := &model.KajiyaDirectory{
		Digest: dirBD,
		Files: []model.KajiyaFile{
			// Duplicate of fileY across sibling directory.
			{Name: "y", Digest: fileY},
		},
	}

	got := collectInputDigests(makeAction(actionD, cmdD, []*model.KajiyaDirectory{dirA, dirB}))

	// Build a set for membership checks. The order is deterministic in the
	// implementation (insertion order via slice) but we don't lock it down
	// here — the contract is "every required digest, exactly once, no empty".
	gotSet := make(map[digest.Digest]int, len(got))
	for _, d := range got {
		gotSet[d]++
	}
	want := []digest.Digest{actionD, cmdD, dirAD, dirBD, fileX, fileY}
	for _, d := range want {
		if gotSet[d] != 1 {
			t.Errorf("digest %v appears %d times, want 1", d, gotSet[d])
		}
	}
	if _, ok := gotSet[digest.Empty]; ok {
		t.Errorf("collectInputDigests included digest.Empty")
	}
	if got, want := len(got), len(want); got != want {
		t.Errorf("len = %d, want %d (got=%v)", got, want, got)
	}
}

func TestCollectInputDigests_NoDirectories(t *testing.T) {
	actionD := digest.FromBlob([]byte("action"))
	cmdD := digest.FromBlob([]byte("cmd"))
	got := collectInputDigests(makeAction(actionD, cmdD, nil))
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2 (got=%v)", len(got), got)
	}
}

// TestCollectInputDigests_AllEmpty verifies that an action whose every blob
// reference is the canonical empty digest yields an empty slice — including
// the action and command digests, if those happen to be empty.
func TestCollectInputDigests_AllEmpty(t *testing.T) {
	dir := &model.KajiyaDirectory{
		Digest: digest.Empty,
		Files: []model.KajiyaFile{
			{Name: "e", Digest: digest.Empty},
		},
	}
	got := collectInputDigests(makeAction(digest.Empty, digest.Empty, []*model.KajiyaDirectory{dir}))
	if len(got) != 0 {
		t.Errorf("got %d digests, want 0 (got=%v)", len(got), got)
	}
}

// REAPI ByteStream resource names are protocol-visible: every upstream
// service parses these. Lock the formats down so a refactor can't silently
// break interop with real RBEs.

func TestReadResourceName_Format(t *testing.T) {
	d, err := digest.New(strings.Repeat("a", 64), 17)
	if err != nil {
		t.Fatalf("digest.New: %v", err)
	}

	tests := []struct {
		name     string
		instance string
		want     string
	}{
		{name: "no_instance", instance: "", want: "blobs/" + strings.Repeat("a", 64) + "/17"},
		{name: "simple_instance", instance: "foo", want: "foo/blobs/" + strings.Repeat("a", 64) + "/17"},
		{name: "nested_instance", instance: "foo/bar", want: "foo/bar/blobs/" + strings.Repeat("a", 64) + "/17"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := readResourceName(tc.instance, d); got != tc.want {
				t.Errorf("readResourceName(%q, ...) = %q, want %q", tc.instance, got, tc.want)
			}
		})
	}
}

func TestUploadResourceName_Format(t *testing.T) {
	d, err := digest.New(strings.Repeat("b", 64), 99)
	if err != nil {
		t.Fatalf("digest.New: %v", err)
	}

	for _, instance := range []string{"", "foo", "foo/bar"} {
		t.Run("instance="+instance, func(t *testing.T) {
			got := uploadResourceName(instance, d)
			parts := strings.Split(got, "/")
			// Expected shape: [instance...]/uploads/<uuid>/blobs/<hash>/<size>
			// Anchor on the trailing well-known segments.
			if len(parts) < 5 {
				t.Fatalf("resource name has too few segments: %q", got)
			}
			tail := parts[len(parts)-5:]
			if tail[0] != "uploads" {
				t.Errorf("expected 'uploads' segment, got %q (full: %q)", tail[0], got)
			}
			if tail[2] != "blobs" {
				t.Errorf("expected 'blobs' segment, got %q (full: %q)", tail[2], got)
			}
			if tail[3] != d.Hash {
				t.Errorf("hash segment = %q, want %q", tail[3], d.Hash)
			}
			if tail[4] != "99" {
				t.Errorf("size segment = %q, want \"99\"", tail[4])
			}
			if instance != "" && !strings.HasPrefix(got, instance+"/") {
				t.Errorf("resource name %q does not start with instance %q", got, instance)
			}
			if instance == "" && strings.HasPrefix(got, "/") {
				t.Errorf("empty instance produced leading slash: %q", got)
			}
		})
	}
}

// TestUploadResourceName_UUIDsAreUnique guards against accidental reuse — two
// successive uploads must use distinct UUID segments so the upstream can
// distinguish concurrent uploads of the same digest.
func TestUploadResourceName_UUIDsAreUnique(t *testing.T) {
	d, err := digest.New(strings.Repeat("c", 64), 1)
	if err != nil {
		t.Fatalf("digest.New: %v", err)
	}
	a := uploadResourceName("instance", d)
	b := uploadResourceName("instance", d)
	if a == b {
		t.Errorf("two uploadResourceName calls returned the same string: %q", a)
	}
}
