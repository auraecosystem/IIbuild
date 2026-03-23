// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"errors"
)

// failures manages number of failures.
type failures struct {
	allowed  int
	n        int
	firstErr error
}

// record counts non-nil, non-Canceled errors and saves the first one.
func (f *failures) record(err error) {
	if err == nil {
		return
	}
	if errors.Is(err, context.Canceled) {
		return
	}
	if f.firstErr == nil {
		f.firstErr = err
	}
	f.n++
}
