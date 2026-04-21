// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix && !darwin && !ios

package localexec

// maxRssScale converts ru_maxrss to bytes.
// Linux, Android, and the BSDs report ru_maxrss in kilobytes.
const maxRssScale int64 = 1024
