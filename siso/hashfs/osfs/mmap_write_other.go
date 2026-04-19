// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build !unix

package osfs

import (
	"errors"
	"io/fs"
)

func writeViaMmapSupported() bool { return false }

func writeViaMmap(name string, perm fs.FileMode, size int64, fill func(dst []byte) ([]byte, error)) error {
	return errors.ErrUnsupported
}
