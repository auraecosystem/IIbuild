// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import "testing"

func TestPushSkipDir(t *testing.T) {
	keep := map[string]bool{"third_party/angle/.git": true}
	for _, tc := range []struct {
		p, name string
		want    bool
	}{
		{"out", "out", true},
		{"src/out", "out", true},
		{"third_party/node/node_modules/fast-glob/out", "out", false},
		{".git", ".git", true},
		{".repo", ".repo", true},
		{"third_party/dawn/.git", ".git", true},
		{"third_party/angle/.git", ".git", false},
		{"third_party/angle/third_party/rapidjson/.git", ".git", true},
		{"third_party/angle", "angle", false},
	} {
		if got := pushSkipDir(tc.p, tc.name, keep); got != tc.want {
			t.Errorf("pushSkipDir(%q, %q)=%t; want %t", tc.p, tc.name, got, tc.want)
		}
	}
}
