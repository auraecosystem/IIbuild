// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

import (
	"fmt"
	"iter"
	"path"
	"strings"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
)

// Target is an item in the GN dependency graph that represents a build target.
//
// Using their [Schema], targets are moved into a resolved state by the [Builder].
type Target struct {
	ItemInfo
	Schema     *Schema
	Values     map[string]ProcessedValue
	Resolution Resolution
}

// CompatibleWith checks whether the other item is also a *Target.
func (Target) CompatibleWith(item Item) bool {
	switch item.(type) {
	case *Target:
		return true
	}
	return false
}

// LabelKeyedStringMapFor returns the map of labels to strings for the variable, if it accepts a variable
// that is processed into a map of labels to strings.
func (t *Target) LabelKeyedStringMapFor(varName string) (map[environment.Label]string, error) {
	v, ok := t.Values[varName]
	if !ok {
		return nil, fmt.Errorf("%s not declared", varName)
	}
	mv, err := ProcessedValueAs[LabelKeyedStringMapValue](v)
	if err != nil {
		return nil, err
	}
	return mv.data, nil
}

// BoolFor returns the boolean for the variable, if it accepts a boolean.
func (t *Target) BoolFor(varName string) (bool, error) {
	v, ok := t.Values[varName]
	if !ok {
		return false, fmt.Errorf("%s not declared", varName)
	}
	bv, err := ProcessedValueAs[BoolValue](v)
	if err != nil {
		return false, err
	}
	return bv.bool, nil
}

// StringFor returns the string for the variable, if it accepts strings.
func (t *Target) StringFor(varName string) (string, error) {
	v, ok := t.Values[varName]
	if !ok {
		return "", fmt.Errorf("%s not declared", varName)
	}
	sv, err := ProcessedValueAs[StringValue](v)
	if err != nil {
		return "", err
	}
	return sv.str, nil
}

// StringsFor returns an iterator over strings for the variable, if it accepts string lists.
func (t *Target) StringsFor(varName string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		v, ok := t.Values[varName]
		if !ok {
			return
		}
		sv, err := ProcessedValueAs[StringListValue](v)
		if err != nil {
			yield("", err)
			return
		}
		for _, s := range sv.list {
			if !yield(s, nil) {
				return
			}
		}
	}
}

// SourceFileFor returns the source file for the variable, if it accepts a file.
func (t *Target) SourceFileFor(varName string) (fs.SourceFile, error) {
	v, ok := t.Values[varName]
	if !ok {
		return fs.SourceFile{}, fmt.Errorf("%s not declared", varName)
	}
	fv, err := ProcessedValueAs[FileValue](v)
	if err != nil {
		return fs.SourceFile{}, err
	}
	return fv.file, nil
}

// SourceFilesFor returns an iterator over source files for the variable, if it accepts file lists.
func (t *Target) SourceFilesFor(varName string) iter.Seq2[fs.SourceFile, error] {
	return func(yield func(fs.SourceFile, error) bool) {
		v, ok := t.Values[varName]
		if !ok {
			return
		}
		lv, err := ProcessedValueAs[FileListValue](v)
		if err != nil {
			yield(fs.SourceFile{}, err)
			return
		}
		for _, sourceFile := range lv.list {
			if !yield(sourceFile, nil) {
				return
			}
		}
	}
}

// LabelsFor returns an iterator over labels for the variable, if it accepts item (target, config, etc.) lists.
func (t *Target) LabelsFor(varName string) ([]environment.LabelWithOrigin, error) {
	v, ok := t.Values[varName]
	if !ok {
		return nil, nil
	}
	llv, err := ProcessedValueAs[LabelListValue](v)
	if err != nil {
		return nil, err
	}
	return llv.List, nil
}

// DeclareTool declares a tool call.
func (t *Target) DeclareTool(outDir fs.OutputPath, tool string, source fs.SourceFile, inputs []fs.SourceFile, orderOnlyDeps []fs.OutputPath, outputName string, expansions map[string]string) (fs.OutputPath, error) {
	buildDirPath := outDir.BuildDir().Path()
	relPath := outputName
	if strings.HasPrefix(outputName, buildDirPath) {
		relPath = strings.TrimPrefix(outputName, buildDirPath)
	} else if strings.HasPrefix(outputName, "//") {
		// Output outside build dir is placed relative to OutDir
		relPath = path.Join(outDir.Path(), strings.TrimPrefix(outputName, "//"))
	} else {
		relPath = path.Join(outDir.Path(), outputName)
	}
	outPath := fs.MakeOutputPath(outDir.BuildDir(), relPath)
	t.Resolution.Actions = append(t.Resolution.Actions, RunToolAction{
		Tool:          tool,
		Source:        source,
		Inputs:        inputs,
		OrderOnlyDeps: orderOnlyDeps,
		Output:        outPath,
		Expansions:    expansions,
	})
	return outPath, nil
}

// DeclareScript declares a script call.
func (t *Target) DeclareScript(outDir fs.OutputPath, script fs.SourceFile, args []string, outputNames []string, inputs []fs.SourceFile, depfile string, rspfileContent []string) ([]fs.OutputPath, error) {
	var parsedArgs []SubstitutionPattern
	for _, arg := range args {
		parsed, err := makeSubstitutionPattern(arg)
		if err != nil {
			return nil, err
		}
		parsedArgs = append(parsedArgs, parsed)
	}
	var parsedRsp []SubstitutionPattern
	for _, r := range rspfileContent {
		parsed, err := makeSubstitutionPattern(r)
		if err != nil {
			return nil, err
		}
		parsedRsp = append(parsedRsp, parsed)
	}
	var outputs []fs.OutputPath
	buildDirPath := outDir.BuildDir().Path()
	for _, name := range outputNames {
		relPath := name
		if strings.HasPrefix(name, buildDirPath) {
			relPath = strings.TrimPrefix(name, buildDirPath)
		} else if strings.HasPrefix(name, "//") {
			relPath = path.Join(outDir.Path(), strings.TrimPrefix(name, "//"))
		} else {
			relPath = path.Join(outDir.Path(), name)
		}
		outputs = append(outputs, fs.MakeOutputPath(outDir.BuildDir(), relPath))
	}
	t.Resolution.Actions = append(t.Resolution.Actions, RunScriptAction{
		Script:         script,
		Args:           parsedArgs,
		Outputs:        outputs,
		Inputs:         inputs,
		Depfile:        depfile,
		RspfileContent: parsedRsp,
	})
	return outputs, nil
}

// DeclareScriptForeach declares a script call for each source file.
func (t *Target) DeclareScriptForeach(outDir fs.OutputPath, script fs.SourceFile, args []string, sources []fs.SourceFile, outputPatterns []string, depfile string) ([]fs.OutputPath, error) {
	outputMap := make(map[fs.SourceFile][]fs.OutputPath)
	var allOutputs []fs.OutputPath

	for _, src := range sources {
		outputs := t.ExpandOutputPatterns(outputPatterns, src, outDir)
		outputMap[src] = outputs
		allOutputs = append(allOutputs, outputs...)
	}

	t.Resolution.Actions = append(t.Resolution.Actions, RunScriptForeachAction{
		Script:  script,
		Args:    args,
		Sources: sources,
		Outputs: outputMap,
		Depfile: depfile,
	})
	return allOutputs, nil
}

// DeclareCopy declares a copy action (which maps sources to output patterns and runs the tool "copy").
func (t *Target) DeclareCopy(outDir fs.OutputPath, sources []fs.SourceFile, outputPatterns []string) ([]fs.OutputPath, error) {
	var allOutputs []fs.OutputPath

	for _, src := range sources {
		outputs := t.ExpandOutputPatterns(outputPatterns, src, outDir)
		allOutputs = append(allOutputs, outputs...)
		// Copy is modeled as a RunToolAction applying the "copy" tool for each source file natively in GN.
		for _, out := range outputs {
			t.Resolution.Actions = append(t.Resolution.Actions, RunToolAction{
				Tool:   "copy",
				Source: src,
				Output: out,
			})
		}
	}
	return allOutputs, nil
}

// DeclareOutputs purely expands the output patterns without generating any Ninja actions. Used for schema aggregation like bundle_data.
func (t *Target) DeclareOutputs(outDir fs.OutputPath, sources []fs.SourceFile, outputPatterns []string) ([]fs.OutputPath, error) {
	var allOutputs []fs.OutputPath

	for _, src := range sources {
		outputs := t.ExpandOutputPatterns(outputPatterns, src, outDir)
		allOutputs = append(allOutputs, outputs...)
	}
	return allOutputs, nil
}

func (t *Target) ExpandOutputPatterns(patterns []string, source fs.SourceFile, outDir fs.OutputPath) []fs.OutputPath {
	var outputs []fs.OutputPath
	var filename, baseName, ext, namePart, dirPart, sourceTargetRelative string
	var sourceGenDir, sourceOutDir string
	if !source.IsZero() {
		filename = source.Filename()
		baseName = path.Base(filename)
		ext = path.Ext(filename)
		namePart = strings.TrimSuffix(baseName, ext)
		dirPart = path.Dir(filename)

		targetDir := t.Label().Dir.Path() // e.g. //ui/accessibility/extensions
		sourceTargetRelative = filename
		if strings.HasPrefix(filename, targetDir) {
			sourceTargetRelative = strings.TrimPrefix(strings.TrimPrefix(filename, targetDir), "/")
		}

		buildDir := outDir.BuildDir().Path()
		// TODO: handle toolchain prefixes here when we support them correctly
		rootGenDir := buildDir + "gen"
		rootOutDir := buildDir + "obj"

		if dirPart != "" {
			sourceGenDir = rootGenDir + "/" + strings.TrimPrefix(dirPart, "//")
			sourceOutDir = rootOutDir + "/" + strings.TrimPrefix(dirPart, "//")
		} else {
			sourceGenDir = rootGenDir
			sourceOutDir = rootOutDir
		}
	}

	for _, p := range patterns {
		expanded := p
		expanded = strings.ReplaceAll(expanded, "{{source}}", filename)
		expanded = strings.ReplaceAll(expanded, "{{source_name_part}}", namePart)
		expanded = strings.ReplaceAll(expanded, "{{source_file_part}}", baseName)
		expanded = strings.ReplaceAll(expanded, "{{source_dir}}", dirPart)
		expanded = strings.ReplaceAll(expanded, "{{source_target_relative}}", sourceTargetRelative)
		expanded = strings.ReplaceAll(expanded, "{{source_gen_dir}}", sourceGenDir)
		expanded = strings.ReplaceAll(expanded, "{{source_out_dir}}", sourceOutDir)

		relPath := expanded
		buildDirPath := outDir.BuildDir().Path()
		if strings.HasPrefix(expanded, buildDirPath) {
			relPath = strings.TrimPrefix(expanded, buildDirPath)
		} else if strings.HasPrefix(expanded, "//") {
			relPath = path.Join(outDir.Path(), strings.TrimPrefix(expanded, "//"))
		} else {
			relPath = path.Join(outDir.Path(), expanded)
		}
		
		outputs = append(outputs, fs.MakeOutputPath(outDir.BuildDir(), relPath))
	}
	return outputs
}

// OutDir returns the output directory for this target.
func (t *Target) OutDir(buildSettings *environment.BuildSettings, defaultToolchain environment.Label) fs.OutputPath {
	// The source dir is source-absolute, so we trim off the two leading
	// slashes to append to the toolchain object directory.
	targetAsPath := strings.TrimPrefix(t.Label().Dir.Path(), "//")
	
	base := "obj"
	// Mojo and other generated files are in gen/
	if t.Schema != nil && (t.Schema.Name == "action" || t.Schema.Name == "action_foreach" || t.Schema.Name == "generated_file" || t.Schema.Name == "copy") {
		base = "gen"
	}

	tc := t.Label().ToolchainLabel()
	prefix := ""
	if tc != (environment.Label{}) && tc != defaultToolchain {
		prefix = tc.Name + "/"
	}

	return fs.MakeOutputPath(buildSettings.BuildDir, path.Join(prefix+base, targetAsPath))
}

// LabelTargetPair represents a label, and a pointer to its target if that
// dependency has been resolved.
type LabelTargetPair struct {
	// Label is the label of the dependency.
	Label environment.Label
	// Origin is the parse node where this dependency was defined.
	Origin parse.Node
	// Target is the resolved target. This may be nil if the target has not
	// been resolved yet.
	Target *Target
}
