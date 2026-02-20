// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package gen provides gen subcommand.
package gen

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/subcommands"

	"go.chromium.org/build/gong/gn"
	"go.chromium.org/build/gong/gn/build"
	"go.chromium.org/build/gong/gn/build/ninjawriter"
	"go.chromium.org/build/gong/ui"
)

// Command implements gen subcommand.
type Command struct {
	gn.CommonFlags
}

func (*Command) Name() string     { return "gen" }
func (*Command) Synopsis() string { return "Generate Ninja files." }
func (*Command) Usage() string {
	return `gn gen <out_dir>

  Generates ninja files from the current tree and puts them in the given output
  directory.

  Not implemented yet, won't actually work.`
}
func (h *Command) SetFlags(f *flag.FlagSet) {
	h.SetCommonFlags(f)
}

func (h *Command) genOneDir(dir string) error {
	setup := build.NewSetup()
	if err := setup.DoSetup(dir, true, &h.CommonFlags); err != nil {
		return err
	}
	if err := setup.Run(); err != nil {
		return fmt.Errorf("setup.Run failed: %w", err)
	}

	// Create the build directory if it doesn't exist.
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create build directory: %w", err)
	}

	ninjaPath := filepath.Join(dir, "build.ninja")
	f, err := os.Create(ninjaPath)
	if err != nil {
		return fmt.Errorf("failed to create build.ninja: %w", err)
	}
	defer f.Close()

	// Temporarily only support default toolchain.
	tcLabel := setup.Builder.DefaultToolchain()
	tc, err := setup.Builder.Toolchain(tcLabel)
	if err != nil {
		return fmt.Errorf("failed to get default toolchain: %w", err)
	}

	if err := ninjawriter.WriteToolchain(f, tc); err != nil {
		return fmt.Errorf("failed to write toolchain: %w", err)
	}

	settings := setup.BuildSettings()
	for _, target := range setup.Builder.ResolvedTargets() {
		if err := ninjawriter.WriteTarget(f, target, settings); err != nil {
			return fmt.Errorf("failed to write target %q: %w", target.Label().UserVisibleString(false), err)
		}
	}

	fmt.Printf("Done. Wrote %s\n", ninjaPath)
	return nil
}

func (h *Command) Execute(ctx context.Context, f *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	for _, dir := range f.Args() {
		if err := h.genOneDir(dir); err != nil {
			if e, ok := errors.AsType[ui.PresentableError](err); ok {
				fmt.Fprint(os.Stderr, ui.FormatError(e))
				return subcommands.ExitFailure
			}
			fmt.Fprintf(os.Stderr, "gen failed with error: %v\n", err)
			return subcommands.ExitFailure
		}
	}
	return subcommands.ExitSuccess
}
