// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"fmt"
	"strings"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type printFunction struct{}

func (printFunction) HelpShort() string { return "print: Prints values to stdout." }
func (printFunction) Help() string      { return "Prints values to stdout." }
func (printFunction) IsTarget() bool    { return false }
func (printFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	out := make([]string, len(args))
	for i, arg := range args {
		out[i] = arg.RawGNString()
	}
	fmt.Println(strings.Join(out, " "))
	return nil, nil
}
