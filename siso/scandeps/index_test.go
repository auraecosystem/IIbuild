// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package scandeps

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/path"
)

// TestScanDeps_SourceInDeepSubdir reproduces the simdutf/crc32 failure
// pattern from chrome cache-warm: a source file lives in a deep
// subdirectory (third_party/nasm/nasmlib/crc32.c), the cxx command
// adds parent dirs as -I flags, and addSource implicitly adds the
// source's own dir via pushDir. The test asserts that the source file
// itself is in the scandeps result set.
func TestScanDeps_SourceInDeepSubdir(t *testing.T) {
	ctx := t.Context()
	dir := tempDir(t)

	files := map[string]string{
		// Source file: simple, no #includes other than its own header.
		"third_party/nasm/nasmlib/crc32.c": `
#include "crc32.h"
`,
		// Header sibling to the source (in the same deep subdir).
		"third_party/nasm/nasmlib/crc32.h": `
`,
		// Some unrelated headers in the parent's -I dirs.
		"third_party/nasm/nasm.h": `
`,
		"third_party/nasm/include/nasmint.h": `
`,
	}
	for fname, content := range files {
		fname := filepath.Join(dir, fname)
		if err := os.MkdirAll(filepath.Dir(fname), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fname, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	hashFS, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}
	scanDeps := New(ctx, hashFS, Options{})

	req := Request{
		Sources: []path.Path{
			"third_party/nasm/nasmlib/crc32.c",
		},
		Dirs: []path.Path{
			"",
			"third_party/nasm",
			"third_party/nasm/include",
		},
	}

	got, err := scanDeps.Scan(ctx, dir, req)
	if err != nil {
		t.Fatalf("scandeps()=%v, %v; want nil err", got, err)
	}

	want := []path.Path{
		"third_party/nasm",
		"third_party/nasm/include",
		"third_party/nasm/nasmlib",
		"third_party/nasm/nasmlib/crc32.c",
		"third_party/nasm/nasmlib/crc32.h",
	}
	if diff := cmp.Diff(want, got, cmpopts.SortSlices(func(a, b path.Path) bool { return a < b })); diff != "" {
		t.Errorf("scandeps diff -want +got:\n%s", diff)
	}
}

