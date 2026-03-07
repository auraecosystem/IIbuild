// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/resolve"
)

// builtinProvider provides GN builtin variables.
type builtinProvider struct {
	buildSettings *environment.BuildSettings
}

// ProgrammaticBuiltin implements resolve.ProgrammaticProvider.
func (p *builtinProvider) ProgrammaticBuiltin(scope *resolve.Scope, ident string) (resolve.Value, bool) {
	switch ident {
	case "python_path":
		return resolve.NewOriginlessStringValue(p.buildSettings.PythonPath), true
	case "root_build_dir":
		return resolve.NewOriginlessStringValue(p.buildSettings.BuildDir.WithNoTrailingSlash()), true
	case "root_gen_dir":
		_, err := contextFromScope(scope)
		if err != nil {
			return nil, false
		}
		res := p.buildSettings.BuildDir.Path()
		currTcVal := scope.Value("current_toolchain", false)
		defTcVal := scope.Value("default_toolchain", false)

		if currTcVal != nil && defTcVal != nil {
			currTcStr := currTcVal.(*resolve.StringValue).RawGNString()
			defTcStr := defTcVal.(*resolve.StringValue).RawGNString()
			if currTcStr != defTcStr && defTcStr != "" {
				res += currTcStr + "/"
			}
		}
		res += "gen"
		return resolve.NewOriginlessStringValue(res), true
	case "target_gen_dir":
		ctx, err := contextFromScope(scope)
		if err != nil {
			return nil, false
		}
		dir := ctx.sourceDir.Path()
		if len(dir) >= 2 && dir[:2] == "//" {
			dir = dir[2:]
		}
		res := p.buildSettings.BuildDir.Path()
		currTcVal := scope.Value("current_toolchain", false)
		defTcVal := scope.Value("default_toolchain", false)

		if currTcVal != nil && defTcVal != nil {
			currTcStr := currTcVal.(*resolve.StringValue).RawGNString()
			defTcStr := defTcVal.(*resolve.StringValue).RawGNString()
			if currTcStr != defTcStr && defTcStr != "" {
				res += currTcStr + "/"
			}
		}
		res += "gen/" + dir
		if len(res) > 0 && res[len(res)-1] == '/' {
			res = res[:len(res)-1]
		}
		return resolve.NewOriginlessStringValue(res), true
	case "target_out_dir":
		ctx, err := contextFromScope(scope)
		if err != nil {
			return nil, false
		}
		dir := ctx.sourceDir.Path()
		if len(dir) >= 2 && dir[:2] == "//" {
			dir = dir[2:]
		}
		res := p.buildSettings.BuildDir.Path()
		currTcVal := scope.Value("current_toolchain", false)
		defTcVal := scope.Value("default_toolchain", false)

		if currTcVal != nil && defTcVal != nil {
			currTcStr := currTcVal.(*resolve.StringValue).RawGNString()
			defTcStr := defTcVal.(*resolve.StringValue).RawGNString()
			if currTcStr != defTcStr && defTcStr != "" {
				res += currTcStr + "/"
			}
		}
		res += "obj/" + dir
		if len(res) > 0 && res[len(res)-1] == '/' {
			res = res[:len(res)-1]
		}
		return resolve.NewOriginlessStringValue(res), true
	case "root_out_dir":
		_, err := contextFromScope(scope)
		if err != nil {
			return nil, false
		}
		res := p.buildSettings.BuildDir.Path()
		currTcVal := scope.Value("current_toolchain", false)
		defTcVal := scope.Value("default_toolchain", false)

		if currTcVal != nil && defTcVal != nil {
			currTcStr := currTcVal.(*resolve.StringValue).RawGNString()
			defTcStr := defTcVal.(*resolve.StringValue).RawGNString()
			if currTcStr != defTcStr && defTcStr != "" {
				res += currTcStr + "/"
			}
		}
		if len(res) > 0 && res[len(res)-1] == '/' {
			res = res[:len(res)-1]
		}
		return resolve.NewOriginlessStringValue(res), true
	}
	return nil, false
}
