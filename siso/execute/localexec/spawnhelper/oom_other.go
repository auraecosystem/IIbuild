// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix && !linux

package spawnhelper

// applyOOMScoreAdj is a no-op outside Linux; oom_score_adj is a Linux concept.
func applyOOMScoreAdj(pid, score int) {}
