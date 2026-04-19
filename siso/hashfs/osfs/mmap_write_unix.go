// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix

package osfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/unix"
)

// writeViaMmapSupported reports whether writeViaMmap can be used on
// this platform. Callers should gate the fast path on this.
func writeViaMmapSupported() bool { return true }

// writeViaMmap creates the file named name by writing directly into a
// memory-mapped temp file next to it, then atomically renaming into
// place. fill is invoked with a slice backed by the mapped pages (len
// 0, cap size) and must return a slice with len == size sharing the
// same backing array.
//
// This path exists so that callers downloading a blob of known size
// can decompress straight into the destination's page cache, avoiding
// a size-of-blob heap allocation for the intermediate buffer. Not
// suitable for executable outputs: those go through install-helper to
// avoid a fork/exec ETXTBSY race.
func writeViaMmap(name string, perm fs.FileMode, size int64, fill func(dst []byte) ([]byte, error)) error {
	if size < 0 {
		return fmt.Errorf("writeViaMmap: negative size %d", size)
	}
	if size == 0 {
		return os.WriteFile(name, nil, perm)
	}
	dir := filepath.Dir(name)
	base := filepath.Base(name)
	f, err := os.CreateTemp(dir, "."+base+".siso-")
	if err != nil {
		return fmt.Errorf("writeViaMmap create temp in %s: %w", dir, err)
	}
	tmpName := f.Name()
	ok := false
	defer func() {
		if !ok {
			os.Remove(tmpName)
		}
	}()
	if err := f.Truncate(size); err != nil {
		f.Close()
		return fmt.Errorf("writeViaMmap truncate %d: %w", size, err)
	}
	data, err := unix.Mmap(int(f.Fd()), 0, int(size), unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		f.Close()
		return fmt.Errorf("writeViaMmap mmap %d: %w", size, err)
	}
	backing := unsafe.SliceData(data)
	result, fillErr := fill(data[:0])
	if fillErr != nil {
		_ = unix.Munmap(data)
		f.Close()
		return fillErr
	}
	if int64(len(result)) != size {
		_ = unix.Munmap(data)
		f.Close()
		return fmt.Errorf("writeViaMmap: fill wrote %d, want %d", len(result), size)
	}
	if unsafe.SliceData(result) != backing {
		_ = unix.Munmap(data)
		f.Close()
		return errors.New("writeViaMmap: fill returned reallocated slice")
	}
	if err := unix.Munmap(data); err != nil {
		f.Close()
		return fmt.Errorf("writeViaMmap munmap: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("writeViaMmap close: %w", err)
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return fmt.Errorf("writeViaMmap chmod: %w", err)
	}
	if err := os.Rename(tmpName, name); err != nil {
		return fmt.Errorf("writeViaMmap rename: %w", err)
	}
	ok = true
	return nil
}
