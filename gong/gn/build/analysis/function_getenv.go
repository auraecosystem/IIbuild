// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"os"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type getenvFunction struct{}

func (getenvFunction) HelpShort() string { return "getenv: Get an environment variable." }
func (getenvFunction) Help() string      { return "getenv: Get an environment variable." }
func (getenvFunction) IsTarget() bool    { return false }
func (getenvFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 1 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments to getenv().",
			Help:           "Usage: getenv(env_var_name)",
		}
	}

	strVal, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, err
	}

	envVar := strVal.RawGNString()
	envValue := os.Getenv(envVar)

	// GN `getenv` returns the empty string if the var isn't defined or is empty.
	return resolve.NewOriginlessStringValue(envValue), nil
}


