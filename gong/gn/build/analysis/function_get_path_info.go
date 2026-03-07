// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"fmt"
	"strings"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type getPathInfoFunction struct{}

func (getPathInfoFunction) HelpShort() string { return "get_path_info: Extracts information from a path." }
func (getPathInfoFunction) Help() string      { return "Stub for get_path_info." }
func (getPathInfoFunction) IsTarget() bool    { return false }
func (getPathInfoFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) != 2 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for get_path_info.",
		}
	}
	whatVal, err := resolve.AsValue[*resolve.StringValue](args[1])
	if err != nil {
		return nil, err
	}
	what := whatVal.RawGNString()

	getOnePathInfo := func(p string, scope *resolve.Scope) (string, error) {
		ctx, err := contextFromScope(scope)
		if err != nil {
			return "", err
		}

		switch what {
		case "abspath":
			if len(p) > 2 && p[:2] == "//" {
				return p, nil
			}
			var rebased string

			if p == "." || p == ".." || strings.HasSuffix(p, "/.") || strings.HasSuffix(p, "/..") {
				p += "/"
			}

			if strings.HasSuffix(p, "/") {
				sourceDir, err := ctx.sourceDir.ResolveRelativeDir(p)
				if err != nil {
					return "", err
				}
				rebased = sourceDir.Path()
			} else {
				sourceFile, err := ctx.sourceDir.ResolveRelativeFile(p)
				if err != nil {
					return "", err
				}
				rebased = sourceFile.Filename()
			}

			if len(rebased) > 2 && rebased[:2] == "//" {
				return rebased, nil
			}
			return "//" + rebased, nil

		case "file":
			idx := strings.LastIndexAny(p, "/\\")
			if idx >= 0 {
				return p[idx+1:], nil
			}
			return p, nil

		case "name":
			idx := strings.LastIndexAny(p, "/\\")
			file := p
			if idx >= 0 {
				file = p[idx+1:]
			}
			extIdx := strings.LastIndex(file, ".")
			if extIdx >= 0 {
				return file[:extIdx], nil
			}
			return file, nil

		case "extension":
			idx := strings.LastIndexAny(p, "/\\")
			file := p
			if idx >= 0 {
				file = p[idx+1:]
			}
			extIdx := strings.LastIndex(file, ".")
			if extIdx >= 0 && extIdx < len(file)-1 {
				return file[extIdx+1:], nil
			}
			return "", nil

		case "dir":
			idx := strings.LastIndexAny(p, "/\\")
			if idx > 0 {
				if idx == 1 && p[:2] == "//" {
					return "//", nil
				}
				return p[:idx], nil
			} else if idx == 0 {
				return "/", nil
			}
			return ".", nil

		case "out_dir":
			ctx, err := contextFromScope(scope)
			if err == nil && ctx != nil && ctx.settings != nil && ctx.settings.buildSettings != nil {
				base := ctx.settings.buildSettings.BuildDir.Path()
				tc := ctx.settings.toolchainLabel
				if tc != (environment.Label{}) && tc != ctx.settings.buildSettings.DefaultToolchain {
					base += tc.Name + "/"
				}
				base += "obj/"
				sourceDir, err := ctx.sourceDir.ResolveRelativeDir(p)
				if err == nil {
					targetAsPath := strings.TrimPrefix(sourceDir.Path(), "//")
					return base + targetAsPath, nil
				}
			}
			return "", fmt.Errorf("could not determine out_dir for %s", p)
			
		case "gen_dir":
			ctx, err := contextFromScope(scope)
			if err == nil && ctx != nil && ctx.settings != nil && ctx.settings.buildSettings != nil {
				base := ctx.settings.buildSettings.BuildDir.Path()
				tc := ctx.settings.toolchainLabel
				if tc != (environment.Label{}) && tc != ctx.settings.buildSettings.DefaultToolchain {
					base += tc.Name + "/"
				}
				base += "gen/"
				sourceDir, err := ctx.sourceDir.ResolveRelativeDir(p)
				if err == nil {
					targetAsPath := strings.TrimPrefix(sourceDir.Path(), "//")
					return base + targetAsPath, nil
				}
			}
			return "", fmt.Errorf("could not determine gen_dir for %s", p)
		default:
			return p, nil
		}
	}

	switch v := args[0].(type) {
	case *resolve.ListValue:
		var items []resolve.Value
		for item := range v.Values() {
			itemStr, err := resolve.AsValue[*resolve.StringValue](item)
			if err != nil {
				return nil, err
			}
			res, err := getOnePathInfo(itemStr.RawGNString(), scope)
			if err != nil {
				return nil, err
			}
			items = append(items, resolve.NewOriginlessStringValue(res))
		}
		return resolve.NewOriginlessListValue(items), nil

	case *resolve.StringValue:
		res, err := getOnePathInfo(v.RawGNString(), scope)
		if err != nil {
			return nil, err
		}
		return resolve.NewOriginlessStringValue(res), nil

	default:
		return nil, resolve.TypeError{
			Value: args[0],
			Msg:   "get_path_info requires a string or list of strings.",
		}
	}
}
