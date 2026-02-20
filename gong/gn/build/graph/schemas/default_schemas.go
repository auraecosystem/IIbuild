// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package schemas defines target implementations.
// The word "schema" is an implementation detail specific to gong.
package schemas

import (
	"fmt"
	"path/filepath"
	"strings"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
)

// DefaultMetadata is a minimal implementation of resolution metadata
// that only provides outputs of the target.
type DefaultMetadata struct {
	OutputFiles []fs.SourceFile
}

// Outputs returns the output(s) from this target.
func (m DefaultMetadata) Outputs() []fs.SourceFile {
	return m.OutputFiles
}

// TODO: add helper functions re file extensions like below
// https://source.chromium.org/gn/gn/+/main:src/gn/source_file.cc?q=SourceFile::SOURCE_H&ss=gn%2Fgn
var (
	ActionSchema = graph.Schema{
		Name:    "action",
		Summary: "Declare a target that runs a script a single time.",
		Vars: map[string]graph.TargetVar{
			// TODO: support more variables.
			"script":  graph.FileVar{},
			"sources": graph.FileListVar{},
			"outputs": graph.FileListVar{},
			"args":    graph.StringListVar{},
			"depfile": graph.StringVar{},
		},
	}
	ExecutableSchema = graph.Schema{
		Name:    "executable",
		Summary: "Declare an executable target.",
		Vars: map[string]graph.TargetVar{
			// TODO: support more variables.
			"sources":    graph.FileListVar{},
			"deps":       graph.LabelListVar{Expected: &graph.Target{}},
			"configs":    graph.LabelListVar{Expected: &graph.Config{}},
			"outputs":      graph.FileListVar{},
			"crate_name":   graph.StringVar{},
			"aliased_deps": graph.LabelMapVar{Expected: &graph.Target{}},
		},
		Resolver: func(ctx graph.ResolverContext) (graph.ResolutionMetadata, error) {
			name, err := ctx.StringFor("name")
			if err != nil {
				return nil, err
			}
			var linkInputs []fs.SourceFile
			isRust := false
			var rustCrateRoot fs.SourceFile
			var rustInputs []fs.SourceFile

			for source := range ctx.SourceFilesFor("sources") {
				sourceName := source.Filename()
				sourceBase := filepath.Base(sourceName)
				ext := filepath.Ext(sourceBase)
				if ext == ".h" {
					continue
				}
				if ext == ".rs" {
					isRust = true
					if rustCrateRoot.IsZero() {
						rustCrateRoot = source
					}
					rustInputs = append(rustInputs, source)
					continue
				}
				objFile, err := ctx.DeclareTool(
					"cxx",
					source,
					[]fs.SourceFile{source},
					fmt.Sprintf("%s.%s.o", name, sourceBase),
					nil,
				)
				if err != nil {
					return nil, err
				}
				linkInputs = append(linkInputs, objFile)
			}

			if isRust {
				crateName := ctx.StringForDefault("crate_name", name)
				var transitiveRlibs []fs.SourceFile
				aliasedDeps, err := ctx.LabelMapFor("aliased_deps")
				if err != nil {
					return nil, err
				}

				var externs []string
				for dep, err := range ctx.ResolvedTargetsFor("deps") {
					if err != nil {
						return nil, err
					}
					// Check for RustLibraryMetadata
					if rustLib, ok := dep.Resolution.Metadata.(RustLibraryMetadata); ok {
						transitiveRlibs = append(transitiveRlibs, rustLib.OutputRlib)
						transitiveRlibs = append(transitiveRlibs, rustLib.TransitiveRlibs...)

						crateName := rustLib.CrateName
						// Check for alias.
						for alias, label := range aliasedDeps {
							if label == dep.Label {
								crateName = alias
								break
							}
						}
						externs = append(externs, fmt.Sprintf("--extern %s=%s", crateName, rustLib.OutputRlib.Filename()))
					}
				}
				rustInputs = append(rustInputs, transitiveRlibs...)

				out, err := ctx.DeclareTool(
					"rust_bin",
					rustCrateRoot,
					rustInputs,
					crateName,
					map[string]string{
						"crate_name":     crateName,
						"crate_type":     "bin",
						"target_out_dir": "obj/" + strings.TrimPrefix(ctx.Label.Dir.Path(), "//"),
						"rustflags":      "",
						"rustdeps":       "",
						"externs":        strings.Join(externs, " "),
					},
				)
				if err != nil {
					return nil, err
				}
				return DefaultMetadata{[]fs.SourceFile{out}}, nil
			}

			for dep, err := range ctx.ResolvedTargetsFor("deps") {
				if err != nil {
					return nil, err
				}
				for _, depOutput := range dep.Resolution.Metadata.Outputs() {
					switch filepath.Ext(depOutput.Filename()) {
					case ".a":
					case ".so":
						linkInputs = append(linkInputs, depOutput)
					default:
						return nil, NotImplementedError{
							what: fmt.Sprintf("%q dep not implemented yet", depOutput.Filename()),
						}
					}
				}
			}
			out, err := ctx.DeclareTool("link", fs.SourceFile{}, linkInputs, name, nil)
			if err != nil {
				return nil, err
			}
			return DefaultMetadata{[]fs.SourceFile{out}}, nil
		},
	}
	SharedLibrarySchema = graph.Schema{
		Name:    "shared_library",
		Summary: "Declare a shared library target.",
		Vars: map[string]graph.TargetVar{
			// TODO: support more variables.
			"sources": graph.FileListVar{},
			"deps":    graph.LabelListVar{Expected: &graph.Target{}},
			"configs": graph.LabelListVar{Expected: &graph.Config{}},
			"defines": graph.StringListVar{},
		},
		Resolver: func(ctx graph.ResolverContext) (graph.ResolutionMetadata, error) {
			name, err := ctx.StringFor("name")
			if err != nil {
				return nil, err
			}
			var linkInputs []fs.SourceFile
			outPrefix := fmt.Sprintf("lib%s", name)
			for source := range ctx.SourceFilesFor("sources") {
				sourceName := source.Filename()
				sourceBase := filepath.Base(sourceName)
				if filepath.Ext(sourceBase) == ".h" {
					continue
				}
				objFile, err := ctx.DeclareTool(
					"cxx",
					source,
					[]fs.SourceFile{source},
					fmt.Sprintf("%s.%s.o", outPrefix, sourceBase),
					nil,
				)
				if err != nil {
					return nil, err
				}
				linkInputs = append(linkInputs, objFile)
			}
			out, err := ctx.DeclareTool(
				"solink",
				fs.SourceFile{},
				linkInputs,
				fmt.Sprintf("%s.so", outPrefix),
				nil,
			)
			if err != nil {
				return nil, err
			}
			return DefaultMetadata{[]fs.SourceFile{out}}, nil
		},
	}
	SourceSetSchema = graph.Schema{
		Name:    "source_set",
		Summary: "Declare a source set target.",
		Vars: map[string]graph.TargetVar{
			// TODO: support more variables.
			"sources": graph.FileListVar{},
			"deps":    graph.LabelListVar{Expected: &graph.Target{}},
		},
	}
	StaticLibrarySchema = graph.Schema{
		Name:    "static_library",
		Summary: "Declare a shared library target.",
		Vars: map[string]graph.TargetVar{
			// TODO: support more variables.
			"sources": graph.FileListVar{},
			"deps":    graph.LabelListVar{Expected: &graph.Target{}},
			"configs": graph.LabelListVar{Expected: &graph.Config{}},
			"defines": graph.StringListVar{},
		},
		Resolver: func(ctx graph.ResolverContext) (graph.ResolutionMetadata, error) {
			name, err := ctx.StringFor("name")
			if err != nil {
				return nil, err
			}
			var linkInputs []fs.SourceFile
			outPrefix := fmt.Sprintf("lib%s", name)
			for source := range ctx.SourceFilesFor("sources") {
				sourceName := source.Filename()
				sourceBase := filepath.Base(sourceName)
				if filepath.Ext(sourceBase) == ".h" {
					continue
				}
				objFile, err := ctx.DeclareTool(
					"cxx",
					source,
					[]fs.SourceFile{source},
					fmt.Sprintf("%s.%s.o", outPrefix, sourceBase),
					nil,
				)
				if err != nil {
					return nil, err
				}
				linkInputs = append(linkInputs, objFile)
			}
			out, err := ctx.DeclareTool(
				"alink",
				fs.SourceFile{},
				linkInputs,
				fmt.Sprintf("%s.a", outPrefix),
				nil,
			)
			if err != nil {
				return nil, err
			}
			return DefaultMetadata{[]fs.SourceFile{out}}, nil
		},
	}
	CopySchema = graph.Schema{
		Name:    "copy",
		Summary: "Declare a target that copies files.",
		Vars: map[string]graph.TargetVar{
			// TODO: support more variables.
			"sources": graph.FileListVar{},
			"outputs": graph.FileListVar{},
		},
	}
	GroupSchema = graph.Schema{
		Name:    "group",
		Summary: "Declare a target that groups other targets.",
		Vars: map[string]graph.TargetVar{
			"deps": graph.LabelListVar{Expected: &graph.Target{}},
		},
		Resolver: func(ctx graph.ResolverContext) (graph.ResolutionMetadata, error) {
			var outputs []fs.SourceFile
			for dep, err := range ctx.ResolvedTargetsFor("deps") {
				if err != nil {
					return nil, err
				}
				outputs = append(outputs, dep.Resolution.Metadata.Outputs()...)
			}
			return DefaultMetadata{OutputFiles: outputs}, nil
		},
	}
)
