// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build windows

package execute

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func exitCodeExplain(exitCode int) string {
	if uint(exitCode) < 1<<16 {
		return ""
	}
	return fmt.Sprintf("# %v", windows.NTStatus(uint32(exitCode)))
}
