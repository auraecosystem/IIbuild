// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package ninjawriter writes ninja files for a build invocation.
package ninjawriter

import (
	"fmt"
	"maps"
	"os"
	"slices"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
)

// WriteNinjaFiles writes the root ninja files, and the rules for each toolchain,
// to the build dir of the provided build invocation.
//
// TODO: use io/fs to test expected file outputs?
func WriteNinjaFiles(toolchains map[environment.Label]*graph.Toolchain, rulesByToolchain map[environment.Label][]string, buildSettings *environment.BuildSettings) error {
	// HACK: the default toolchain is not exposed from the analysis package right now,
	// and requires further thought to decide how to expose it.
	// for now, always pretend the first lexographic toolchain is the default toolchain,
	// and throw a very visible warning that this assumption is being made
	// so that people aren't caught out by this unexpected behavior.
	allToolchains := slices.Collect(maps.Keys(toolchains))
	if len(allToolchains) == 0 {
		return fmt.Errorf("no toolchains")
	}
	slices.SortFunc(allToolchains, func(a, b environment.Label) int {
		return a.Compare(b)
	})
	defaultToolchain := allToolchains[0]
	if len(allToolchains) > 1 {
		defaultToolchain = allToolchains[0]
		fmt.Fprintf(os.Stderr, "WARNING: default toolchain detection is NOT IMPLEMENTED!\n")
		fmt.Fprintf(os.Stderr, "WARNING: arbitrarily choosing %s as default!\n", defaultToolchain.UserVisibleString(false))
		fmt.Fprintf(os.Stderr, "WARNING: this is probably not what you want!\n")
	}

	// Write each toolchain.ninja file.
	var tcNinjasRel []string
	for tcLabel, rules := range rulesByToolchain {
		tc, ok := toolchains[tcLabel]
		if !ok {
			return fmt.Errorf("couldn't find toolchain %s", tcLabel.UserVisibleString(false))
		}

		var tcDir fs.SourceDir
		var err error
		if tcLabel == defaultToolchain {
			tcDir = buildSettings.BuildDir
		} else {
			// For now just assume the toolchain name is always a valid dir name. We may
			// want to clean up the in the future.
			// https://source.chromium.org/gn/gn/+/main:src/gn/filesystem_utils.cc;l=963-965;drc=4526cdec9338674dfcc2a4b87cfe4b3231d046a9
			tcDir, err = buildSettings.BuildDir.ResolveRelativeDir(tcLabel.Name)
			if err != nil {
				return fmt.Errorf("failed to determine toolchain %s outdir: %w", tcLabel.UserVisibleString(false), err)
			}
		}

		tcNinjaFile, err := tcDir.ResolveRelativeFile("toolchain.ninja")
		if err != nil {
			return fmt.Errorf("failed to determine target %s ninjafile: %w", tcLabel.UserVisibleString(false), err)
		}
		tcNinjaRel, err := fs.RebasePath(tcNinjaFile.Filename(), buildSettings.BuildDir, buildSettings.RootPath)
		if err != nil {
			return fmt.Errorf("failed to determine target %s ninjafile relpath: %w", tcLabel.UserVisibleString(false), err)
		}
		tcNinjasRel = append(tcNinjasRel, tcNinjaRel)

		outDirAbs := buildSettings.FullDirPath(tcDir)
		if err := os.MkdirAll(outDirAbs, 0755); err != nil {
			return fmt.Errorf("failed to create toolchain dir: %w", err)
		}

		tcFileAbs := buildSettings.FullPath(tcNinjaFile)
		tf, err := os.Create(tcFileAbs)
		if err != nil {
			return fmt.Errorf("failed to create toolchain file %s: %w", tcFileAbs, err)
		}
		defer tf.Close()

		if err := WriteToolchain(tf, tc, rules); err != nil {
			return fmt.Errorf("failed to write toolchain ninja: %w", err)
		}
	}

	// Unconditionally write the build.ninja. Ninja's build-out-of-date
	// checking will re-run GN when any build input is newer than build.ninja, so
	// any time the build is updated, build.ninja's timestamp needs to updated
	// also, even if the contents haven't been changed.
	buildNinjaFile, err := buildSettings.BuildDir.ResolveRelativeFile("build.ninja")
	if err != nil {
		return fmt.Errorf("failed to determine root ninjafile: %w", err)
	}
	buildNinjaAbs := buildSettings.FullPath(buildNinjaFile)
	bf, err := os.Create(buildNinjaAbs)
	if err != nil {
		return fmt.Errorf("failed to create root ninjafile: %w", err)
	}
	defer bf.Close()

	// TODO: check for err when printing
	fmt.Fprint(bf, "# TODO: ninja_required_version\n")
	fmt.Fprint(bf, "# TODO: rule gn\n")
	fmt.Fprint(bf, "# TODO: rule build.ninja.stamp\n")
	fmt.Fprint(bf, "# TODO: rule build.ninja\n")
	for _, tcNinjaRel := range tcNinjasRel {
		fmt.Fprintf(bf, "subninja %s\n", tcNinjaRel)
	}
	fmt.Fprint(bf, "# TODO: build all\n")

	return nil
}
