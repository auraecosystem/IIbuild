// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type splitListFunction struct{}

func (splitListFunction) HelpShort() string { return "split_list: Stub." }
func (splitListFunction) Help() string      { return "Stub for split_list." }
func (splitListFunction) IsTarget() bool    { return false }
func (splitListFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	return resolve.NewOriginlessListValue(nil), nil
}
