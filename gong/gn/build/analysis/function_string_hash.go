// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"crypto/sha256"
	"encoding/hex"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type stringHashFunction struct{}

func (stringHashFunction) HelpShort() string { return "string_hash: Return a hash of a string." }
func (stringHashFunction) Help() string      { return "Stub for string_hash." }
func (stringHashFunction) IsTarget() bool    { return false }
func (stringHashFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 1 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "string_hash takes exactly one argument.",
		}
	}
	v, err := resolve.AsValue[*resolve.StringValue](args[0])
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256([]byte(v.RawGNString()))
	hashStr := hex.EncodeToString(hash[:])
	return resolve.NewStringValueAt(call, hashStr[:8]), nil
}

