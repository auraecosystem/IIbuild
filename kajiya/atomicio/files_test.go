// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package atomicio_test

import (
	"os"
	"sync"
	"testing"

	"go.chromium.org/build/kajiya/atomicio"
)

func Test(t *testing.T) {
	const numWriters = 1000
	writtenValues := make([]int, numWriters)
	for i := range numWriters {
		writtenValues[i] = i + 1
	}

	var wg sync.WaitGroup
	wg.Add(numWriters)

	for _, val := range writtenValues {
		go func(val int) {
			defer wg.Done()
			atomicio.WriteFile("test_atomicity", []byte{byte(val)})
		}(val)
	}

	wg.Wait()

	contents, err := os.ReadFile("test_atomicity")
	if err != nil {
		t.Error("Fail to open the written file test_atomicity")
	}

	if len(contents) != 1 {
		t.Error("Content is incorrect.")
	}
	content := contents[0]

	isExpected := false
	for _, val := range writtenValues {
		if byte(val) == content {
			isExpected = true
		}
	}

	if !isExpected {
		t.Error("Content is incorrect.")
	}

	os.Remove("test_atomicity")
}
