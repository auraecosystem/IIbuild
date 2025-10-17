// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package atomicio_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sync/errgroup"

	"go.chromium.org/build/kajiya/atomicio"
)

func TestAtomicWriteFile(t *testing.T) {
	const numWriters = 256
	g, ctx := errgroup.WithContext(t.Context())

	filePath := filepath.Join(t.TempDir(), "test")
	for idx := range numWriters {
		g.Go(func() error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
				return atomicio.WriteFile(filePath, bytes.Repeat([]byte{byte(idx)}, 50))
			}
		})
	}

	err := g.Wait()
	if err != nil {
		t.Errorf("Test subroutines not completed due to %d", err)
	}

	contents, err := os.ReadFile(filePath)
	if err != nil {
		t.Errorf("Fail to open the file %q: %d", filePath, err)
	}

	isExpected := false
	for idx := range numWriters {
		if bytes.Equal(bytes.Repeat([]byte{byte(idx)}, 50), contents) {
			isExpected = true
		}
	}

	if !isExpected {
		t.Error("Content is incorrect as it does not match with any writings.")
	}
}
