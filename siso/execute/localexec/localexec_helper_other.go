// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build !unix

package localexec

import (
	"context"

	rpb "go.chromium.org/build/remote-apis/build/bazel/remote/execution/v2"

	"go.chromium.org/build/siso/execute"
)

// runLocalViaHelper never handles the command on non-unix platforms: there is no
// fork() (CreateProcess on Windows), so the direct path in localexec.go is used.
func runLocalViaHelper(ctx context.Context, cmd *execute.Cmd) (*rpb.ActionResult, bool, error) {
	return nil, false, nil
}
