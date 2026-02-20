// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

import "go.chromium.org/build/gong/gn/build/environment"

// MockTarget provides a way to instantiate a Target with a specific label for testing.
func MockTarget(label environment.Label) *Target {
	return &Target{
		ItemInfo: ItemInfo{
			label: label,
		},
	}
}
