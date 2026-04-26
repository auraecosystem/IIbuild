// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package atomicio_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"go.chromium.org/build/kajiya/atomicio"
)

func TestAtomicWriteFile(t *testing.T) {
	var want = bytes.Repeat([]byte{byte(32)}, 50)

	filePath := filepath.Join(t.TempDir(), "test")
	if err := atomicio.WriteFile(filePath, want); err != nil {
		t.Fatalf("Test subroutines not completed due to %v", err)
	}

	contents, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Fail to open the file %q: %v", filePath, err)
	}

	if !bytes.Equal(want, contents) {
		t.Errorf("WriteFile() got %v, want %v", contents, want)
	}
}

// TestAtomicWriteFile_OverwriteAtomicity races a writer alternating between
// two distinct payloads against a reader that observes the file. The reader
// must always see one of the two complete payloads — never a partial or
// truncated state. This pins down the rename-on-write atomicity property
// the rest of the codebase relies on.
func TestAtomicWriteFile_OverwriteAtomicity(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "data")

	v1 := bytes.Repeat([]byte{'A'}, 4096)
	v2 := bytes.Repeat([]byte{'B'}, 4096)

	if err := atomicio.WriteFile(target, v1); err != nil {
		t.Fatalf("initial WriteFile: %v", err)
	}

	var stop atomic.Bool
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		toggle := false
		for !stop.Load() {
			payload := v1
			if toggle {
				payload = v2
			}
			toggle = !toggle
			if err := atomicio.WriteFile(target, payload); err != nil {
				t.Errorf("WriteFile in writer goroutine: %v", err)
				return
			}
		}
	}()

	for range 200 {
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !bytes.Equal(got, v1) && !bytes.Equal(got, v2) {
			t.Fatalf("reader observed partial state: len=%d, first byte=%q", len(got), got[:1])
		}
	}
	stop.Store(true)
	wg.Wait()
}

// TestAtomicWriteFile_TempCleanedOnFailure forces the rename step to fail
// (by aiming at a destination that already exists and is a directory) and
// asserts that no leftover tmp_* file remains in the parent directory.
func TestAtomicWriteFile_TempCleanedOnFailure(t *testing.T) {
	dir := t.TempDir()

	// Create a directory at the destination path. os.Rename of a regular
	// file onto an existing non-empty directory fails with EISDIR/ENOTDIR
	// on every platform we run on, which is what we want to exercise.
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	// Put a sentinel inside so the rename cannot succeed on platforms that
	// would otherwise allow renaming over an empty directory.
	if err := os.WriteFile(filepath.Join(target, "sentinel"), []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile sentinel: %v", err)
	}

	if err := atomicio.WriteFile(target, []byte("payload")); err == nil {
		t.Fatal("WriteFile succeeded; want error because target is a directory")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "tmp_") {
			t.Errorf("leftover temp file after failed WriteFile: %s", e.Name())
		}
	}
}

// TestAtomicWriteFile_PreservesParentDir asserts the happy path leaves the
// parent directory containing only the target file: the temp file is renamed
// into place, not left behind.
func TestAtomicWriteFile_PreservesParentDir(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "result")

	if err := atomicio.WriteFile(target, []byte("payload")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "result" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("parent dir contains %v, want exactly [result]", names)
	}
}

// TestAtomicWriteFile_ParentMissing surfaces the failure mode where the
// parent directory does not exist: WriteFile must surface the error from
// CreateTemp (no temp file was created, so cleanup is trivially correct).
func TestAtomicWriteFile_ParentMissing(t *testing.T) {
	target := filepath.Join(t.TempDir(), "missing-parent", "result")
	err := atomicio.WriteFile(target, []byte("payload"))
	if err == nil {
		t.Fatal("WriteFile to missing parent succeeded; want error")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("error = %v, want one wrapping os.ErrNotExist", err)
	}
}
