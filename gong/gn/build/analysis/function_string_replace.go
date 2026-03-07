// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"strings"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type stringReplaceFunction struct{}

func (stringReplaceFunction) HelpShort() string {
	return "string_replace: Replaces substring in the given string."
}

func (stringReplaceFunction) Help() string {
	return `string_replace: Replaces substring in the given string.`
}

func (stringReplaceFunction) IsTarget() bool { return false }

func (stringReplaceFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 3 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for string_replace. Expected 3.",
		}
	}

	strVal, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, resolve.TypeError{Value: args[0], Msg: "First argument to string_replace must be a string."}
	}

	oldVal, err := resolve.AsValue[*resolve.StringValue](args[1])
	if err != nil {
		return nil, resolve.TypeError{Value: args[1], Msg: "Second argument to string_replace must be a string."}
	}

	newVal, err := resolve.AsValue[*resolve.StringValue](args[2])
	if err != nil {
		return nil, resolve.TypeError{Value: args[2], Msg: "Third argument to string_replace must be a string."}
	}

	replaced := strings.Replace(strVal.RawGNString(), oldVal.RawGNString(), newVal.RawGNString(), -1)

	return resolve.NewOriginlessStringValue(replaced).CopyWithOrigin(call), nil
}
