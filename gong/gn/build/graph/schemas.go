// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

import (
	"fmt"
	"path/filepath"

	"go.chromium.org/build/gong/gn/build/fs"
)

// TODO: add helper functions re file extensions like below
// https://source.chromium.org/gn/gn/+/main:src/gn/source_file.cc?q=SourceFile::SOURCE_H&ss=gn%2Fgn
var (
	ActionSchema = Schema{
		Name:    "action",
		Summary: "Declare a target that runs a script a single time.",
		Vars: map[string]varType{
			// TODO: support more variables.
			"script":  FileType,
			"sources": FileListType,
			"outputs": FileListType,
			"args":    StringListType,
			"depfile": StringType,
		},
	}
	ExecutableSchema = Schema{
		Name:    "executable",
		Summary: "Declare an executable target.",
		Vars: map[string]varType{
			// TODO: support more variables.
			"sources": FileListType,
			"deps":    TargetLabelListType,
			"configs": ConfigLabelListType,
			"outputs": FileListType,
		},
		Resolver: func(ctx ResolverContext) (fs.SourceFile, error) {
			name, err := ctx.StringFor("name")
			if err != nil {
				return fs.SourceFile{}, err
			}
			var linkInputs []fs.SourceFile
			for source := range ctx.SourceFilesFor("sources") {
				sourceName := source.Filename()
				sourceBase := filepath.Base(sourceName)
				if filepath.Ext(sourceBase) == ".h" {
					continue
				}
				objFile, err := ctx.DeclareTool(
					"cxx",
					[]fs.SourceFile{source},
					fmt.Sprintf("%s.%s.o", name, sourceBase),
				)
				if err != nil {
					return fs.SourceFile{}, err
				}
				linkInputs = append(linkInputs, objFile)
			}
			for dep, err := range ctx.ResolvedTargetsFor("deps") {
				if err != nil {
					return fs.SourceFile{}, err
				}
				switch filepath.Ext(dep.Output.Filename()) {
				case ".a":
				case ".so":
					linkInputs = append(linkInputs, dep.Output)
				default:
					return fs.SourceFile{}, NotImplementedError{
						what: fmt.Sprintf("%q dep not implemented yet", dep.Output.Filename()),
					}
				}
			}
			return ctx.DeclareTool(
				"link",
				linkInputs,
				name,
			)
		},
	}
	SharedLibrarySchema = Schema{
		Name:    "shared_library",
		Summary: "Declare a shared library target.",
		Vars: map[string]varType{
			// TODO: support more variables.
			"sources": FileListType,
			"deps":    TargetLabelListType,
			"configs": ConfigLabelListType,
			"defines": StringListType,
		},
		Resolver: func(ctx ResolverContext) (fs.SourceFile, error) {
			name, err := ctx.StringFor("name")
			if err != nil {
				return fs.SourceFile{}, err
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
					[]fs.SourceFile{source},
					fmt.Sprintf("%s.%s.o", outPrefix, sourceBase),
				)
				if err != nil {
					return fs.SourceFile{}, err
				}
				linkInputs = append(linkInputs, objFile)
			}
			return ctx.DeclareTool(
				"alink",
				linkInputs,
				fmt.Sprintf("%s.a", outPrefix),
			)
		},
	}
	SourceSetSchema = Schema{
		Name:    "source_set",
		Summary: "Declare a source set target.",
		Vars: map[string]varType{
			// TODO: support more variables.
			"sources": FileListType,
			"deps":    TargetLabelListType,
		},
	}
	StaticLibrarySchema = Schema{
		Name:    "static_library",
		Summary: "Declare a shared library target.",
		Vars: map[string]varType{
			// TODO: support more variables.
			"sources": FileListType,
			"deps":    TargetLabelListType,
			"configs": ConfigLabelListType,
			"defines": StringListType,
		},
		Resolver: func(ctx ResolverContext) (fs.SourceFile, error) {
			name, err := ctx.StringFor("name")
			if err != nil {
				return fs.SourceFile{}, err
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
					[]fs.SourceFile{source},
					fmt.Sprintf("%s.%s.o", outPrefix, sourceBase),
				)
				if err != nil {
					return fs.SourceFile{}, err
				}
				linkInputs = append(linkInputs, objFile)
			}
			return ctx.DeclareTool(
				"solink",
				linkInputs,
				fmt.Sprintf("%s.so", outPrefix),
			)
		},
	}
	CopySchema = Schema{
		Name:    "copy",
		Summary: "Declare a target that copies files.",
		Vars: map[string]varType{
			// TODO: support more variables.
			"sources": FileListType,
			"outputs": FileListType,
		},
	}
)
