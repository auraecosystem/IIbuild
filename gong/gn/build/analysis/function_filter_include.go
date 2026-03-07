// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"path/filepath"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type filterIncludeFunction struct{}

func (filterIncludeFunction) HelpShort() string {
	return "filter_include: Filter a list of strings."
}

func (filterIncludeFunction) Help() string {
	return `filter_include: Filter a list of strings by pattern.`
}

func (filterIncludeFunction) IsTarget() bool { return false }

func (filterIncludeFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 2 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for filter_include. Expected 2.",
		}
	}

	valuesList, err := resolve.AsValue[*resolve.ListValue](args[0])
	if err != nil {
		return nil, resolve.TypeError{Value: args[0], Msg: "First argument must be a list of strings."}
	}

	patternsList, err := resolve.AsValue[*resolve.ListValue](args[1])
	if err != nil {
		return nil, resolve.TypeError{Value: args[1], Msg: "Second argument must be a list of string patterns."}
	}

	var patterns []string
	for _, pVal := range patternsList.Elements() {
		pStr, err := resolve.AsValue[*resolve.StringValue](pVal)
		if err != nil {
			return nil, resolve.TypeError{Value: pVal, Msg: "Pattern must be a string."}
		}
		patterns = append(patterns, pStr.RawGNString())
	}

	var result []resolve.Value
	for _, vVal := range valuesList.Elements() {
		vStr, err := resolve.AsValue[*resolve.StringValue](vVal)
		if err != nil {
			return nil, resolve.TypeError{Value: vVal, Msg: "Values list must contain strings."}
		}
		valString := vStr.RawGNString()
		
		matched := false
		for _, pattern := range patterns {
			isMatch, _ := filepath.Match(pattern, valString)
			if isMatch {
				matched = true
				break
			}
		}
		
		if matched {
			result = append(result, vVal.CopyWithOrigin(call))
		}
	}

	return resolve.NewOriginlessListValue(result).CopyWithOrigin(call), nil
}
