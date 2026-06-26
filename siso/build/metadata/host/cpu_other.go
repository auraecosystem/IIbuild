// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build !windows

package host

// cpuCores returns the number of physical and logical CPU cores on the machine.
// On non-Windows platforms, we return ErrUnsupportedOS to fall back to the default cpuid implementation.
func cpuCores() (int, int, error) {
	return 0, 0, ErrUnsupportedOS
}
