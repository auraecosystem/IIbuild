// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type writeFileFunction struct{}

func (writeFileFunction) HelpShort() string { return "write_file: Stub." }
func (writeFileFunction) Help() string      { return "Stub for write_file." }
func (writeFileFunction) IsTarget() bool    { return false }
func (writeFileFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	// Returns none
	return nil, nil
}
