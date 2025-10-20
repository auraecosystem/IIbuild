// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package atomicio_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/kajiya/atomicio"
)

func TestAtomicWriteFile(t *testing.T) {
	const byteLength = 50
	var want = bytes.Repeat([]byte{byte(32)}, byteLength)

	filePath := filepath.Join(t.TempDir(), "test")
	if err := atomicio.WriteFile(filePath, want); err != nil {
		t.Fatalf("Test subroutines not completed due to %v", err)
	}

	contents, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Fail to open the file %q:\n %v", filePath, err)
	}

	gotSize := len(contents)
	if gotSize != byteLength {
		t.Fatalf("WriteFile() got size %d, want size %d", gotSize, byteLength)
	}

	if !bytes.Equal(want, contents) {
		t.Errorf("WriteFile() got %v, want %v", contents, want)
	}
}
