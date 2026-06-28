// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build !darwin

package osfs

import (
	"context"
	"errors"
)

// ReadDirAttrs always returns errors.ErrUnsupported on non-Darwin
// platforms. Callers fall back to the stdlib readdir + Lstat path.
// Darwin is where fdopendir/closedir dominates profiles; other
// platforms already have cheap directory enumeration via getdents64.
func (ofs *OSFS) ReadDirAttrs(ctx context.Context, dname string) ([]DirEntryInfo, error) {
	return nil, errors.ErrUnsupported
}
