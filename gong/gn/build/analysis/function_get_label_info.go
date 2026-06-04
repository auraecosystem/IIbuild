// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"strings"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type getLabelInfoFunction struct{}

func (getLabelInfoFunction) HelpShort() string { return "get_label_info: Extracts information from a label." }
func (getLabelInfoFunction) Help() string      { return "Stub for get_label_info." }
func (getLabelInfoFunction) IsTarget() bool    { return false }
func (getLabelInfoFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 2 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for get_label_info.",
		}
	}
	whatVal, err := resolve.AsValue[*resolve.StringValue](args[1])
	if err != nil {
		return nil, err
	}
	what := whatVal.RawGNString()

	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}

	label, err := environment.ResolveLabel(ctx.sourceDir, ctx.settings.toolchainLabel, args[0])
	if err != nil {
		return resolve.NewOriginlessStringValue(""), nil
	}

	switch what {
	case "dir":
		return resolve.NewOriginlessStringValue(label.Dir.WithNoTrailingSlash()), nil
	case "root_out_dir":
		res := ctx.settings.buildSettings.BuildDir.Path()
		tc := label.ToolchainLabel()
		if tc != (environment.Label{}) && tc != ctx.settings.buildSettings.DefaultToolchain {
			res += tc.Name + "/"
		}
		if len(res) > 0 && res[len(res)-1] == '/' {
			res = res[:len(res)-1]
		}
		return resolve.NewOriginlessStringValue(res), nil
	case "root_gen_dir":
		res := ctx.settings.buildSettings.BuildDir.Path()
		tc := label.ToolchainLabel()
		if tc != (environment.Label{}) && tc != ctx.settings.buildSettings.DefaultToolchain {
			res += tc.Name + "/"
		}
		res += "gen"
		return resolve.NewOriginlessStringValue(res), nil
	case "target_gen_dir":
		genDir := ctx.settings.buildSettings.BuildDir.Path()
		tc := label.ToolchainLabel()
		if tc != (environment.Label{}) && tc != ctx.settings.buildSettings.DefaultToolchain {
			genDir += tc.Name + "/"
		}
		genDir += "gen"
		targetAsPath := strings.TrimPrefix(label.Dir.WithNoTrailingSlash(), "//")
		if targetAsPath == "" {
			return resolve.NewOriginlessStringValue(genDir), nil
		}
		return resolve.NewOriginlessStringValue(genDir + "/" + targetAsPath), nil
	case "target_out_dir":
		objDir := ctx.settings.buildSettings.BuildDir.Path()
		tc := label.ToolchainLabel()
		if tc != (environment.Label{}) && tc != ctx.settings.buildSettings.DefaultToolchain {
			objDir += tc.Name + "/"
		}
		objDir += "obj"
		targetAsPath := strings.TrimPrefix(label.Dir.WithNoTrailingSlash(), "//")
		if targetAsPath == "" {
			return resolve.NewOriginlessStringValue(objDir), nil
		}
		return resolve.NewOriginlessStringValue(objDir + "/" + targetAsPath), nil
	case "name":
		return resolve.NewOriginlessStringValue(label.Name), nil
	case "label_no_toolchain":
		return resolve.NewOriginlessStringValue(label.UserVisibleString(false)), nil
	case "toolchain":
		tcLabel := label.ToolchainLabel()
		return resolve.NewOriginlessStringValue(tcLabel.UserVisibleString(false)), nil
	case "label_with_toolchain":
		return resolve.NewOriginlessStringValue(label.UserVisibleString(true)), nil
	default:
		return resolve.NewOriginlessStringValue(""), nil
	}
}
