// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package query

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/subcommands"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/buildconfig"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/o11y/clog"
)

type filegroupsCommand struct {
	ninjaDir       ninjabuild.DirFlag
	configFilename string
	exportFile     string
}

func (*filegroupsCommand) Name() string {
	return "filegroups"
}

func (*filegroupsCommand) Synopsis() string {
	return "list filegroups and their contents"
}

func (*filegroupsCommand) Usage() string {
	return `list filegroups and their contents

 $ siso query filegroups -C <dir> [-config <siso.star>] [-export <file>]

prints filegroup statistics.
`
}

func (c *filegroupsCommand) SetFlags(flagSet *flag.FlagSet) {
	c.ninjaDir.RegisterFlags(flagSet)
	flagSet.StringVar(&c.configFilename, "config", "siso.star", "starlark config filename")
	flagSet.StringVar(&c.exportFile, "export", "", "export all filenames to this file")
}

func (c *filegroupsCommand) Execute(ctx context.Context, flagSet *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	err := c.run(ctx)
	if err != nil {
		switch {
		case errors.Is(err, flag.ErrHelp):
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return subcommands.ExitUsageError
		default:
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return subcommands.ExitFailure
		}
	}
	return subcommands.ExitSuccess
}

func (c *filegroupsCommand) run(ctx context.Context) error {
	fg, exportFile, err := c.setup(ctx)
	if err != nil {
		return err
	}

	allFilesSet := c.printStats(fg)

	if exportFile != "" {
		var allFiles []string
		for f := range allFilesSet {
			allFiles = append(allFiles, f)
		}
		sort.Strings(allFiles)
		err = os.WriteFile(exportFile, []byte(strings.Join(allFiles, "\n")+"\n"), 0644)
		if err != nil {
			return fmt.Errorf("failed to export: %w", err)
		}
		fmt.Printf("\nExported %d unique filenames to %s\n", len(allFiles), exportFile)
	}

	return nil
}

func (c *filegroupsCommand) setup(ctx context.Context) (buildconfig.Filegroups, string, error) {
	startDir, execRoot, dir, err := ninjabuild.InitDir(ctx, c.ninjaDir)
	if err != nil {
		return buildconfig.Filegroups{}, "", err
	}
	buildPath := build.NewPath(execRoot, dir)

	// Resolve export file path before we might have changed directory or if it is relative to startDir.
	exportFile := c.exportFile
	if exportFile != "" && !filepath.IsAbs(exportFile) {
		exportFile = filepath.Join(startDir, exportFile)
	}

	hfs, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		return buildconfig.Filegroups{}, "", err
	}

	cfgrepos := map[string]fs.FS{
		"config":           os.DirFS(filepath.Join(execRoot, c.ninjaDir.ConfigRepoDir)),
		"config_overrides": os.DirFS(filepath.Join(execRoot, ".siso_remote")),
	}
	// flags could be empty or populated from some default.
	flags := map[string]string{}

	cfg, err := buildconfig.New(ctx, c.configFilename, flags, cfgrepos)
	if err != nil {
		return buildconfig.Filegroups{}, "", err
	}
	// Try to set args.gn if it exists, otherwise use a dummy empty string.
	gnArgs, err := os.ReadFile(filepath.Join(execRoot, dir, "args.gn"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return buildconfig.Filegroups{}, "", err
	}
	err = cfg.Metadata.Set("args.gn", string(gnArgs))
	if err != nil {
		clog.Warningf(ctx, "failed to set args.gn in metadata: %v", err)
	}

	_, err = cfg.Init(ctx, hfs, buildPath)
	if err != nil {
		return buildconfig.Filegroups{}, "", err
	}

	fg, err := cfg.UpdateFilegroups(ctx, hfs, buildPath, buildconfig.Filegroups{
		ETags:      make(map[string]string),
		Filegroups: make(map[string][]string),
	})
	return fg, exportFile, err
}

func (c *filegroupsCommand) printStats(fg buildconfig.Filegroups) map[string]bool {
	allFilesSet := make(map[string]bool)

	// Sort filegroup names for consistent output
	var keys []string
	for k := range fg.Filegroups {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		files := fg.Filegroups[k]
		fmt.Printf("filegroup %s size: %d\n", k, len(files))

		// Per filegroup extension stats
		fgCounts := make(map[string]int)
		for _, f := range files {
			ext := filepath.Ext(f)
			if ext == "" {
				ext = "(no extension)"
			}
			fgCounts[ext]++
			allFilesSet[f] = true
		}

		// Print per filegroup stats
		var fgExts []string
		for ext := range fgCounts {
			fgExts = append(fgExts, ext)
		}
		sort.Strings(fgExts)
		for _, ext := range fgExts {
			fmt.Printf("  %s: %d\n", ext, fgCounts[ext])
		}
		fmt.Println()
	}

	return allFilesSet
}
