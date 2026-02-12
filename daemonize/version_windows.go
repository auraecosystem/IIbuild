// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package daemonize

import (
	"fmt"
)

func version() (string, error) {
	return "", fmt.Errorf("version() not implemented on windows")
}
