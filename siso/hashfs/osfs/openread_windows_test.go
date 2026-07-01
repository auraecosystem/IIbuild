// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build windows

package osfs

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtendedLengthPath(t *testing.T) {
	short := `C:/a/b/c.txt`
	if got, err := extendedLengthPath(short); err != nil || got != short {
		t.Errorf("extendedLengthPath(%q) = %q, %v; want %q, nil (short path unchanged)", short, got, err, short)
	}

	// A forward-slash absolute path past the threshold must come back as a
	// \\?\ extended path with backslashes, or CreateFile rejects it on hosts
	// without global long-path support.
	long := "C:/" + strings.Repeat("dir/", 80) + "leaf.txt"
	got, err := extendedLengthPath(long)
	if err != nil {
		t.Fatalf("extendedLengthPath(long) error: %v", err)
	}
	if !strings.HasPrefix(got, `\\?\`) {
		t.Errorf("extendedLengthPath(long) = %q; want a \\\\?\\ prefix", got)
	}
	if strings.ContainsRune(strings.TrimPrefix(got, `\\?\`), '/') {
		t.Errorf("extendedLengthPath(long) = %q; want no forward slashes after the prefix", got)
	}
}

// TestOpenReadDeepPath exercises the real read path (FileSource.Open ->
// openRead -> CreateFile) against a path longer than MAX_PATH.
func TestOpenReadDeepPath(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	deep := root
	for len(deep) < 300 {
		deep = filepath.Join(deep, "nested_directory_component")
	}
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatalf("MkdirAll(deep): %v", err)
	}
	fname := filepath.Join(deep, "leaf.txt")
	const body = "deep-file-body"
	if err := os.WriteFile(fname, []byte(body), 0o644); err != nil {
		t.Fatalf("WriteFile(deep leaf, len=%d): %v", len(fname), err)
	}

	ofs := New(ctx, "test", Option{})
	rc, err := ofs.FileSource(filepath.ToSlash(fname), int64(len(body))).Open(ctx)
	if err != nil {
		t.Fatalf("FileSource.Open(len=%d): %v", len(fname), err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != body {
		t.Errorf("read %q; want %q", got, body)
	}
}
