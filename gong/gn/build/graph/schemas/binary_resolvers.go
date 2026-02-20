// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package schemas

import (
	"fmt"
	"path"
	"strings"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
)

// TODO: can this be merged with shared_library, static_library?
func cExecutableResolver(name string, cInputs []fs.SourceFile, ctx graph.ResolverContext) (graph.ResolutionMetadata, error) {
	var linkInputs []fs.OutputPath
	for _, source := range cInputs {
		sourceName := source.Filename()
		sourceType, _ := fileTypeCategory(source.Filename())
		// TODO: check for other source types.
		if sourceType == sourceH {
			continue
		}
		sourceBase := path.Base(sourceName)
		objFile, err := ctx.DeclareTool(
			"cxx",
			source,
			[]fs.SourceFile{source},
			fmt.Sprintf("%s.%s.o", name, sourceBase),
			map[string]string{
				// TODO: fill these out.
				"source_file_part": "",
				"source_name_part": "",
				"cflags":           strings.Join(ctx.ConfigValues.Cflags, " "),
			},
		)
		if err != nil {
			return nil, err
		}
		linkInputs = append(linkInputs, objFile)
	}

	for dep, err := range ctx.ResolvedTargetsFor("deps") {
		if err != nil {
			return nil, err
		}
		for _, depOutput := range dep.Metadata.Outputs() {
			val := depOutput.Value()
			if strings.HasSuffix(val, ".so") || strings.HasSuffix(val, ".a") || strings.HasSuffix(val, ".o") || strings.HasSuffix(val, ".rlib") {
				// TODO: It might be possible to avoid this copy by converting depOutputs
				// from fs.SourceFile to string.  Let's profile it later.
				linkInputs = append(linkInputs, depOutput)
			}
		}
	}

	var sourceLinkInputs []fs.SourceFile
	for _, in := range linkInputs {
		src, err := in.AsSourceFile()
		if err != nil {
			return nil, err
		}
		sourceLinkInputs = append(sourceLinkInputs, src)
	}
	out, err := ctx.DeclareTool(
		"link",
		fs.SourceFile{},
		sourceLinkInputs,
		name,
		map[string]string{
			"ldflags":      strings.Join(ctx.ConfigValues.Ldflags, " "),
			"libs":         "",
			"frameworks":   "",
			"swiftmodules": "",
		},
	)
	if err != nil {
		return nil, err
	}

	return DefaultMetadata{OutputPaths: []fs.OutputPath{out}}, nil
}

func rustBinaryResolver(name string, isLibrary bool, rsInputs []fs.SourceFile, ctx graph.ResolverContext) (graph.ResolutionMetadata, error) {
	defaultCrateRoot := "main.rs"
	if isLibrary {
		defaultCrateRoot = "lib.rs"
	}

	crateName, err := ctx.StringFor("crate_name")
	if err != nil {
		// Fall back to target name.
		crateName = name
	}

	foundCrateRoot := false
	crateRoot, err := ctx.SourceFileFor("crate_root")
	if err == nil {
		foundCrateRoot = true
	} else {
		for _, source := range rsInputs {
			if source.Base() == defaultCrateRoot {
				crateRoot = source
				foundCrateRoot = true
			}
		}
	}

	if !foundCrateRoot && len(rsInputs) == 1 {
		// If there's only one source, use that.
		crateRoot = rsInputs[0]
		foundCrateRoot = true
	}

	if !foundCrateRoot {
		return nil, CrateRootNotFoundError{
			expected: defaultCrateRoot,
		}
	}

	// Fetch aliased_deps if it exists, but ignore if it doesn't.
	aliasedDeps, _ := ctx.LabelKeyedStringMapFor("aliased_deps")

	var externs []string
	var transitiveRlibs []fs.SourceFile
	for dep, err := range ctx.ResolvedTargetsFor("deps") {
		if err != nil {
			return nil, err
		}
		if rustLib, ok := dep.Metadata.(RustLibraryMetadata); ok {
			src, err := rustLib.OutputRlib.AsSourceFile()
			if err != nil {
				return nil, err
			}
			transitiveRlibs = append(transitiveRlibs, src)
			transitiveRlibs = append(transitiveRlibs, rustLib.TransitiveRlibs...)
			depCrateName := rustLib.CrateName
			if alias, ok := aliasedDeps[dep.Label]; ok {
				depCrateName = alias
			}
			// TODO: maybe it's not filename? see test files for why this seems wrong.
			externs = append(externs, fmt.Sprintf("--extern %s=%s", depCrateName, rustLib.OutputRlib.Value()))
		}
	}

	allInputs := append(rsInputs, transitiveRlibs...)
	tool := "rust_bin"
	crateType := "bin"
	outputName := crateName
	if isLibrary {
		tool = "rust_rlib"
		crateType = "rlib"
		outputName = fmt.Sprintf("lib%s.rlib", outputName)
	}
	out, err := ctx.DeclareTool(
		tool,
		crateRoot,
		allInputs,
		outputName,
		map[string]string{
			"crate_name": crateName,
			"crate_type": crateType,
			"externs":    strings.Join(externs, " "),
			"rustflags":  strings.Join(ctx.ConfigValues.Rustflags, " "),
			"rustdeps":   "",
		},
	)
	if err != nil {
		return nil, err
	}

	if isLibrary {
		return RustLibraryMetadata{
			DefaultMetadata: DefaultMetadata{OutputPaths: []fs.OutputPath{out}},
			CrateName:       crateName,
			OutputRlib:      out,
			TransitiveRlibs: transitiveRlibs,
		}, nil
	}
	return DefaultMetadata{OutputPaths: []fs.OutputPath{out}}, nil
}
