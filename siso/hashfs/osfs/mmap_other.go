// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build !unix

package osfs

import "errors"

func mmapRead(fd int, size int64) ([]byte, error) {
	return nil, errors.ErrUnsupported
}

func munmap(data []byte) error {
	return nil
}
