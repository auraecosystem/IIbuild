// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"fmt"
	"path"
	"strings"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type processFileTemplateFunction struct{}

func (processFileTemplateFunction) IsTarget() bool    { return false }
func (processFileTemplateFunction) HelpShort() string { return "process_file_template: Processes a list of files through a template." }
func (processFileTemplateFunction) Help() string      { return "" }

func (f processFileTemplateFunction) Run(scope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	ctx, err := contextFromScope(scope)
	if err != nil {
		return nil, err
	}

	if len(args) != 2 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for process_file_template.",
			Help:           "process_file_template() takes exactly two arguments: a list of source files and a template.",
		}
	}

	sourcesVal, err := resolve.AsValue[*resolve.ListValue](args[0])
	if err != nil {
		return nil, fmt.Errorf("first argument to process_file_template() must be a list of strings: %w", err)
	}

	var sources []string
	for v := range sourcesVal.Values() {
		s, err := resolve.AsValue[*resolve.StringValue](v)
		if err != nil {
			return nil, fmt.Errorf("source value in process_file_template() must be a string: %w", err)
		}
		sources = append(sources, s.RawGNString())
	}

	var templates []string
	if list, ok := resolve.AsValue[*resolve.ListValue](args[1]); ok == nil {
		for v := range list.Values() {
			s, err := resolve.AsValue[*resolve.StringValue](v)
			if err != nil {
				return nil, fmt.Errorf("template value in process_file_template() must be a string: %w", err)
			}
			templates = append(templates, s.RawGNString())
		}
	} else if str, ok := resolve.AsValue[*resolve.StringValue](args[1]); ok == nil {
		templates = append(templates, str.RawGNString())
	} else {
		return nil, fmt.Errorf("second argument to process_file_template() must be a string or a list of strings")
	}

	// Fetch build constants for interpolation
	buildDir := ctx.settings.buildSettings.BuildDir.Path() // e.g. "//out/Default/"
	
	tcPrefix := ""
	tc := ctx.settings.toolchainLabel
	if tc != (environment.Label{}) && tc != ctx.settings.buildSettings.DefaultToolchain {
		tcPrefix = tc.Name + "/"
	}
	
	rootGenDir := buildDir + tcPrefix + "gen"
	rootOutDir := buildDir + tcPrefix + "obj"
	currentDir := ctx.sourceDir.Path()

	var results []resolve.Value
	for _, source := range sources {
		// GN expansion components
		filename := source
		baseName := path.Base(filename)
		ext := path.Ext(filename)
		namePart := strings.TrimSuffix(baseName, ext)
		dirPart := path.Dir(filename)
		if strings.HasPrefix(filename, "//") && !strings.HasPrefix(dirPart, "//") {
			dirPart = "/" + dirPart
		}

		sourceTargetRelative := filename
		if strings.HasPrefix(filename, currentDir) {
			sourceTargetRelative = strings.TrimPrefix(strings.TrimPrefix(filename, currentDir), "/")
		}
		
		var sourceGenDir, sourceOutDir string
		if dirPart != "" {
			sourceGenDir = rootGenDir + "/" + strings.TrimPrefix(dirPart, "//")
			sourceOutDir = rootOutDir + "/" + strings.TrimPrefix(dirPart, "//")
		} else {
			sourceGenDir = rootGenDir
			sourceOutDir = rootOutDir
		}

		for _, templ := range templates {
			expanded := templ
			expanded = strings.ReplaceAll(expanded, "{{source}}", filename)
			expanded = strings.ReplaceAll(expanded, "{{source_name_part}}", namePart)
			expanded = strings.ReplaceAll(expanded, "{{source_file_part}}", baseName)
			expanded = strings.ReplaceAll(expanded, "{{source_dir}}", dirPart)
			expanded = strings.ReplaceAll(expanded, "{{source_target_relative}}", sourceTargetRelative)
			expanded = strings.ReplaceAll(expanded, "{{source_gen_dir}}", sourceGenDir)
			expanded = strings.ReplaceAll(expanded, "{{source_out_dir}}", sourceOutDir)
			results = append(results, resolve.NewOriginlessStringValue(expanded))
		}
	}

	return resolve.NewOriginlessListValue(results), nil
}
