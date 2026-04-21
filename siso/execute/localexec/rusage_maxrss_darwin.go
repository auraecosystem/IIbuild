// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build darwin || ios

package localexec

// maxRssScale converts ru_maxrss to bytes.
// Darwin reports ru_maxrss in bytes already.
const maxRssScale int64 = 1
