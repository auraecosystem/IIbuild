// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package atomicio_test

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"go.chromium.org/build/kajiya/atomicio"
)

func TestAtomicWriteFile(t *testing.T) {
	const byteLength = 50
	var mu sync.Mutex

	filePath := filepath.Join(t.TempDir(), "test")
	for idx := range 256 { // Starting 256 routines to modify the same file.
		mu.Lock()
		if err := atomicio.WriteFile(filePath, bytes.Repeat([]byte{byte(idx)}, byteLength)); err != nil {
			t.Fatalf("Test subroutines not completed due to %v", err)
		}
		mu.Unlock()
	}

	contents, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Fail to open the file %q: %v", filePath, err)
	}

	gotSize := len(contents)
	if gotSize != byteLength {
		t.Fatalf("WriteFile() got size %d, want size %d", gotSize, byteLength)
	}

	want := bytes.Repeat([]byte{contents[0]}, byteLength)
	if !bytes.Equal(want, contents) {
		t.Errorf("WriteFile() got %v, want %v", contents, want)
	}
}
