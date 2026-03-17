// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cas

// Result is sent on the results channel after each successful upload or download.
type Result struct {
	Size int64
}
