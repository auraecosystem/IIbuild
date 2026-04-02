// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package workspace provides functions for locating the workspace root
// of a siso project by walking upward from a given directory.
package workspace

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"go.chromium.org/build/siso/o11y/clog"
)

// Project specifies whether the workspace is for Chromium, Android, or other projects.
type Project int

const (
	Chromium Project = iota
	Android
	Other
)

func (p Project) String() string {
	switch p {
	case Chromium:
		return "Chromium"
	case Android:
		return "Android"
	default:
		return "Other"
	}
}

// marker is a path whose existence indicates a workspace root and Project type.
type marker struct {
	path string // marker to be found in workspace root
	kind Project
}

const (
	chromiumConfigRoot = "build/config/siso"
	androidConfigRoot  = "build/soong/siso_config"
)

// markers are the directory paths used to identify a siso Project root.
// The presence of any of these directories (relative to a parent directory)
// indicates that parent is the workspace root.
var markers = []marker{
	{chromiumConfigRoot, Chromium}, // Chromium
	{androidConfigRoot, Android},   // Android
	{".gn", Other},                 // Other project using GN
	{".git", Other},                // Other project using Git
}

// DirFlag contains ninja directory flags.
type DirFlag struct {
	OutDir        string
	ConfigRepoDir string
}

// Dirs holds the resolved directory information after InitDir.
type Dirs struct {
	// StartDir is the absolute path to Siso's original working directory.
	StartDir string
	// WorkspaceRoot is the absolute path to the root of the workspace.
	WorkspaceRoot string
	// OutDir is the relative path from WorkspaceRoot to the directory containing the build.ninja manifest.
	OutDir string
	// ConfigRepoDir is the relative path from WorkspaceRoot to the directory containing the config repo.
	ConfigRepoDir string
	// Project is the type of the workspace.
	Project Project
}

type contextKey struct{}

// NewContext returns a context with the resolved directory information.
func NewContext(ctx context.Context, d Dirs) context.Context {
	return context.WithValue(ctx, contextKey{}, d)
}

// FromContext returns the resolved directory information from the context.
// Returns false if InitDir was not called or failed.
func FromContext(ctx context.Context) (Dirs, bool) {
	d, ok := ctx.Value(contextKey{}).(Dirs)
	return d, ok
}

// AndroidOutDir returns out directory in android build.
func AndroidOutDir() string {
	outDir := os.Getenv("OUT_DIR")
	if outDir != "" {
		return outDir
	}
	return "out"
}

// RegisterFlags registers dir flags in fs.
func (f *DirFlag) RegisterFlags(fs *flag.FlagSet) {
	fs.StringVar(&f.OutDir, "C", ".", "ninja build directory")
	fs.StringVar(&f.ConfigRepoDir, "config_repo_dir", "", "config repo directory (relative to workspace root)")
}

// TODO: Update outdated comment with actual behavior
// InitDir prepares the environment for a build by finding the workspace root.
//
// It resolves the current working directory (evaluating symlinks),
// changes the working directory to f.OutDir, and searches upward for f.ConfigRepoDir.
//
// The current working directory becomes WorkspaceRoot/OutDir, where
// WorkspaceRoot/f.ConfigRepoDir exists.
func InitDir(ctx context.Context, outDir string, configRepoDir string) (Dirs, error) {
	startDir, err := os.Getwd()
	if err != nil {
		return Dirs{}, err
	}
	clog.Infof(ctx, "original working directory: %s", startDir)

	if err = os.Chdir(outDir); err != nil {
		return Dirs{}, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return Dirs{}, err
	}
	clog.Infof(ctx, "changed dir to: %s", cwd)

	workspaceRoot, project := detectWorkspace(ctx, cwd)
	clog.Infof(ctx, "workspace root: %s (%v)", workspaceRoot, project)

	outDir, err = filepath.Rel(workspaceRoot, cwd)
	if err != nil {
		return Dirs{}, err
	}
	clog.Infof(ctx, "ninja root: %s", outDir)

	if !filepath.IsLocal(outDir) {
		return Dirs{}, fmt.Errorf("ninja root %q is outside of workspace root %q", cwd, workspaceRoot)
	}

	if configRepoDir == "" {
		switch project {
		case Chromium:
			configRepoDir = chromiumConfigRoot
		case Android:
			// Soong prepares Siso config in $OUT_DIR/siso_config.
			configRepoDir = filepath.Join(AndroidOutDir(), "siso_config")
		default:
		}
	}
	clog.Infof(ctx, "config repo dir: %s", configRepoDir)

	return Dirs{
		StartDir:      startDir,
		WorkspaceRoot: workspaceRoot,
		OutDir:        outDir,
		ConfigRepoDir: configRepoDir,
		Project:       project,
	}, nil
}

// detectWorkspace walks upward from startDir looking for the given marker directory.
// Returns the directory containing the marker, or an error if not found.
func detectWorkspace(ctx context.Context, startDir string) (string, Project) {
	for _, marker := range markers {
		current := startDir
		for {
			if _, err := os.Stat(filepath.Join(current, marker.path)); err == nil {
				return current, marker.kind
			}
			parent := filepath.Dir(current)
			if parent == current {
				break
			}
			current = parent
		}
	}

	clog.Warningf(ctx, "could not detect workspace root above %s", startDir)
	return startDir, Other
}
