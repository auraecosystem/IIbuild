// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"path/filepath"
	"sync"
)

// dirReadMu serializes file reads per directory across hashfs and
// scandeps. The kernel may take coarser-than-vnode locks on file
// reads (notably macOS 15+); queueing readers in user space lets
// the kernel see at most one outstanding read per directory at a
// time and avoids scheduler ping-ponging on contended dirs.
//
// Map keys are the directory path (filepath.Dir of the file). Values
// are *sync.Mutex. Entries are never removed; the map grows to the
// number of distinct directories touched in the build (~10s of
// thousands), bounded.
var dirReadMu sync.Map

// AcquireDirReadMutex returns the per-directory read mutex for dir.
// Callers performing a file read should Lock before opening and
// Unlock after the read completes (or, for mmap, once the mapping
// exists and the kernel-side read syscall has returned).
func AcquireDirReadMutex(dir string) *sync.Mutex {
	if v, ok := dirReadMu.Load(dir); ok {
		return v.(*sync.Mutex)
	}
	m := &sync.Mutex{}
	actual, _ := dirReadMu.LoadOrStore(dir, m)
	return actual.(*sync.Mutex)
}

// AcquireFileDirReadMutex returns the per-directory read mutex for
// the directory containing fname. Convenience wrapper around
// AcquireDirReadMutex.
func AcquireFileDirReadMutex(fname string) *sync.Mutex {
	return AcquireDirReadMutex(filepath.Dir(fname))
}
