// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"go.chromium.org/build/hashigo/digest"

	"go.chromium.org/build/siso/blob"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/path"
	"go.chromium.org/build/siso/reapi/merkletree"
	"go.chromium.org/build/siso/reapi/reapitest"
)

// Symlink pointing to a directory when directory is expected (b/527756492 fix).
func TestMatchInputRoot_symlink_to_dir(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("two phase caching test is only on linux")
	}
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Local filesystem setup:
	// prebuilts/clang-tools/linux-x86/lib/clang/22/include/stddef.h
	// prebuilts/clang-tools/linux-x86/clang-headers -> lib/clang/22/include
	incDir := filepath.Join(dir, "prebuilts/clang-tools/linux-x86/lib/clang/22/include")
	err = os.MkdirAll(incDir, 0755)
	if err != nil {
		t.Fatal(err)
	}
	headerContent := []byte("// stddef.h content")
	err = os.WriteFile(filepath.Join(incDir, "stddef.h"), headerContent, 0644)
	if err != nil {
		t.Fatal(err)
	}

	symlinkPath := filepath.Join(dir, "prebuilts/clang-tools/linux-x86/clang-headers")
	err = os.Symlink("lib/clang/22/include", symlinkPath)
	if err != nil {
		t.Fatal(err)
	}

	// Remote CAS setup:
	// prebuilts/clang-tools/linux-x86/clang-headers/stddef.h (clang-headers recorded as DirectoryNode)
	ds := blob.NewStore()
	tree := merkletree.New(digest.SHA256, ds)
	tree.Set(merkletree.Entry{
		Name: path.Path("prebuilts/clang-tools/linux-x86/clang-headers/stddef.h"),
		Data: blob.FromBytes(digest.SHA256, "stddef.h", headerContent),
	})
	inputRootDigest, err := tree.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}

	fakere := &reapitest.Fake{}
	reclient := reapitest.New(ctx, t, fakere)
	_, err = reclient.UploadAll(ctx, ds)
	if err != nil {
		t.Fatal(err)
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hashFS.Close(context.WithoutCancel(ctx))
	err = hashFS.WaitReady(ctx)
	if err != nil {
		t.Fatal(err)
	}

	b := &Builder{
		path:        NewPath(dir, "out/siso"),
		hashFS:      hashFS,
		reapiclient: reclient,
	}
	rt := reapiTwoPhaseCaching{b: b}

	inputs, err := rt.matchInputRoot(ctx, inputRootDigest)
	if err != nil {
		t.Fatalf("matchInputRoot failed unexpectedly: %v", err)
	}
	if len(inputs) == 0 {
		t.Errorf("matchInputRoot returned empty inputs, want matched input paths")
	}
}

// Symlink pointing to a file when directory is expected.
func TestMatchInputRoot_symlink_to_file_when_dir_wanted(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("two phase caching test is only on linux")
	}
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Local filesystem setup:
	// prebuilts/clang-tools/linux-x86/somefile.txt
	// prebuilts/clang-tools/linux-x86/clang-headers -> somefile.txt
	baseDir := filepath.Join(dir, "prebuilts/clang-tools/linux-x86")
	err = os.MkdirAll(baseDir, 0755)
	if err != nil {
		t.Fatal(err)
	}
	err = os.WriteFile(filepath.Join(baseDir, "somefile.txt"), []byte("not a dir"), 0644)
	if err != nil {
		t.Fatal(err)
	}
	err = os.Symlink("somefile.txt", filepath.Join(baseDir, "clang-headers"))
	if err != nil {
		t.Fatal(err)
	}

	// Remote CAS setup:
	ds := blob.NewStore()
	tree := merkletree.New(digest.SHA256, ds)
	tree.Set(merkletree.Entry{
		Name: path.Path("prebuilts/clang-tools/linux-x86/clang-headers/stddef.h"),
		Data: blob.FromBytes(digest.SHA256, "stddef.h", []byte("content")),
	})
	inputRootDigest, err := tree.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}

	fakere := &reapitest.Fake{}
	reclient := reapitest.New(ctx, t, fakere)
	_, err = reclient.UploadAll(ctx, ds)
	if err != nil {
		t.Fatal(err)
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hashFS.Close(context.WithoutCancel(ctx))
	err = hashFS.WaitReady(ctx)
	if err != nil {
		t.Fatal(err)
	}

	b := &Builder{
		path:        NewPath(dir, "out/siso"),
		hashFS:      hashFS,
		reapiclient: reclient,
	}
	rt := reapiTwoPhaseCaching{b: b}

	_, err = rt.matchInputRoot(ctx, inputRootDigest)
	if err == nil {
		t.Fatalf("matchInputRoot succeeded, want error for symlink to file when dir is wanted")
	}
}

// Broken symlink when directory is expected.
func TestMatchInputRoot_broken_symlink_when_dir_wanted(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("two phase caching test is only on linux")
	}
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Local filesystem setup:
	// prebuilts/clang-tools/linux-x86/clang-headers -> non_existent
	baseDir := filepath.Join(dir, "prebuilts/clang-tools/linux-x86")
	err = os.MkdirAll(baseDir, 0755)
	if err != nil {
		t.Fatal(err)
	}
	err = os.Symlink("non_existent", filepath.Join(baseDir, "clang-headers"))
	if err != nil {
		t.Fatal(err)
	}

	// Remote CAS setup:
	ds := blob.NewStore()
	tree := merkletree.New(digest.SHA256, ds)
	tree.Set(merkletree.Entry{
		Name: path.Path("prebuilts/clang-tools/linux-x86/clang-headers/stddef.h"),
		Data: blob.FromBytes(digest.SHA256, "stddef.h", []byte("content")),
	})
	inputRootDigest, err := tree.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}

	fakere := &reapitest.Fake{}
	reclient := reapitest.New(ctx, t, fakere)
	_, err = reclient.UploadAll(ctx, ds)
	if err != nil {
		t.Fatal(err)
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hashFS.Close(context.WithoutCancel(ctx))
	err = hashFS.WaitReady(ctx)
	if err != nil {
		t.Fatal(err)
	}

	b := &Builder{
		path:        NewPath(dir, "out/siso"),
		hashFS:      hashFS,
		reapiclient: reclient,
	}
	rt := reapiTwoPhaseCaching{b: b}

	_, err = rt.matchInputRoot(ctx, inputRootDigest)
	if err == nil {
		t.Fatalf("matchInputRoot succeeded, want error for broken symlink when dir is wanted")
	}
}

// Regular directory matching directory.
func TestMatchInputRoot_regular_dir(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("two phase caching test is only on linux")
	}
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Local filesystem setup:
	headersDir := filepath.Join(dir, "prebuilts/clang-tools/linux-x86/clang-headers")
	err = os.MkdirAll(headersDir, 0755)
	if err != nil {
		t.Fatal(err)
	}
	headerContent := []byte("// stddef.h content")
	err = os.WriteFile(filepath.Join(headersDir, "stddef.h"), headerContent, 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Remote CAS setup:
	ds := blob.NewStore()
	tree := merkletree.New(digest.SHA256, ds)
	tree.Set(merkletree.Entry{
		Name: path.Path("prebuilts/clang-tools/linux-x86/clang-headers/stddef.h"),
		Data: blob.FromBytes(digest.SHA256, "stddef.h", headerContent),
	})
	inputRootDigest, err := tree.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}

	fakere := &reapitest.Fake{}
	reclient := reapitest.New(ctx, t, fakere)
	_, err = reclient.UploadAll(ctx, ds)
	if err != nil {
		t.Fatal(err)
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hashFS.Close(context.WithoutCancel(ctx))
	err = hashFS.WaitReady(ctx)
	if err != nil {
		t.Fatal(err)
	}

	b := &Builder{
		path:        NewPath(dir, "out/siso"),
		hashFS:      hashFS,
		reapiclient: reclient,
	}
	rt := reapiTwoPhaseCaching{b: b}

	inputs, err := rt.matchInputRoot(ctx, inputRootDigest)
	if err != nil {
		t.Fatalf("matchInputRoot failed unexpectedly: %v", err)
	}
	if len(inputs) == 0 {
		t.Errorf("matchInputRoot returned empty inputs, want matched input paths")
	}
}

// File digest mismatch.
func TestMatchInputRoot_file_digest_mismatch(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("two phase caching test is only on linux")
	}
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}

	filePath := filepath.Join(dir, "foo.txt")
	err = os.WriteFile(filePath, []byte("local content"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	ds := blob.NewStore()
	tree := merkletree.New(digest.SHA256, ds)
	tree.Set(merkletree.Entry{
		Name: path.Path("foo.txt"),
		Data: blob.FromBytes(digest.SHA256, "foo.txt", []byte("remote content")),
	})
	inputRootDigest, err := tree.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}

	fakere := &reapitest.Fake{}
	reclient := reapitest.New(ctx, t, fakere)
	_, err = reclient.UploadAll(ctx, ds)
	if err != nil {
		t.Fatal(err)
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hashFS.Close(context.WithoutCancel(ctx))
	err = hashFS.WaitReady(ctx)
	if err != nil {
		t.Fatal(err)
	}

	b := &Builder{
		path:        NewPath(dir, "out/siso"),
		hashFS:      hashFS,
		reapiclient: reclient,
	}
	rt := reapiTwoPhaseCaching{b: b}

	_, err = rt.matchInputRoot(ctx, inputRootDigest)
	if err == nil {
		t.Fatalf("matchInputRoot succeeded, want error for digest mismatch")
	}
}

// Symlink target mismatch.
func TestMatchInputRoot_symlink_target_mismatch(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("two phase caching test is only on linux")
	}
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}

	symPath := filepath.Join(dir, "link.txt")
	err = os.Symlink("targetA", symPath)
	if err != nil {
		t.Fatal(err)
	}

	ds := blob.NewStore()
	tree := merkletree.New(digest.SHA256, ds)
	tree.Set(merkletree.Entry{
		Name:   path.Path("link.txt"),
		Target: "targetB",
	})
	inputRootDigest, err := tree.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}

	fakere := &reapitest.Fake{}
	reclient := reapitest.New(ctx, t, fakere)
	_, err = reclient.UploadAll(ctx, ds)
	if err != nil {
		t.Fatal(err)
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	defer hashFS.Close(context.WithoutCancel(ctx))
	err = hashFS.WaitReady(ctx)
	if err != nil {
		t.Fatal(err)
	}

	b := &Builder{
		path:        NewPath(dir, "out/siso"),
		hashFS:      hashFS,
		reapiclient: reclient,
	}
	rt := reapiTwoPhaseCaching{b: b}

	_, err = rt.matchInputRoot(ctx, inputRootDigest)
	if err == nil {
		t.Fatalf("matchInputRoot succeeded, want error for symlink target mismatch")
	}
}
