// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"strings"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type stringJoinFunction struct{}

func (stringJoinFunction) HelpShort() string {
	return "string_join: Join a list of strings with a separator."
}

func (stringJoinFunction) Help() string {
	return `string_join: Join a list of strings with a separator.

  string_join(separator, list_of_strings)
`
}

func (stringJoinFunction) IsTarget() bool { return false }

func (stringJoinFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 2 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for string_join. Expected 2.",
		}
	}

	separatorVal, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, resolve.TypeError{Value: args[0], Msg: "First argument to string_join must be a string."}
	}

	listVal, err := resolve.AsValue[*resolve.ListValue](args[1])
	if err != nil {
		return nil, resolve.TypeError{Value: args[1], Msg: "Second argument to string_join must be a list."}
	}

	var stringsToJoin []string
	for argVal := range listVal.Values() {
		strVal, err := resolve.AsValue[*resolve.StringValue](argVal)
		if err != nil {
			return nil, resolve.TypeError{Value: argVal, Msg: "Items in the list must be strings for string_join."}
		}
		stringsToJoin = append(stringsToJoin, strVal.RawGNString())
	}

	joined := strings.Join(stringsToJoin, separatorVal.RawGNString())
	return resolve.NewOriginlessStringValue(joined).CopyWithOrigin(call), nil
}
