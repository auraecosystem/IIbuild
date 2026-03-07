// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"strings"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type stringSplitFunction struct{}

func (stringSplitFunction) HelpShort() string {
	return "string_split: Split string into a list of strings."
}

func (stringSplitFunction) Help() string {
	return `string_split: Split string into a list of strings.`
}

func (stringSplitFunction) IsTarget() bool { return false }

func (stringSplitFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for string_split. Expected 1 or 2.",
		}
	}

	strVal, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, resolve.TypeError{Value: args[0], Msg: "First argument to string_split must be a string."}
	}

	sep := ""
	if len(args) == 2 {
		sepVal, err := resolve.AsValue[*resolve.StringValue](args[1])
		if err != nil {
			return nil, resolve.TypeError{Value: args[1], Msg: "Second argument to string_split must be a string."}
		}
		sep = sepVal.RawGNString()
	}

	var parts []string
	if sep == "" {
		// If sep is empty, it splits by any whitespace.
		parts = strings.Fields(strVal.RawGNString())
	} else {
		parts = strings.Split(strVal.RawGNString(), sep)
	}

	var listArgs []resolve.Value
	for _, part := range parts {
		listArgs = append(listArgs, resolve.NewOriginlessStringValue(part).CopyWithOrigin(call))
	}

	return resolve.NewOriginlessListValue(listArgs).CopyWithOrigin(call), nil
}
