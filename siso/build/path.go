// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"

	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/path"
)

// Path manages paths used by the build.
type Path struct {
	WorkspaceRoot string
	OutDir        path.Path // relative to WorkspaceRoot, use slashes

	// Symbol table for seen paths.
	intern symtab
	// Stores paths converted from out dir relative to workspace relative.
	m sync.Map
}

// NewPath returns new path for the build.
func NewPath(workspaceRoot, outDir string) *Path {
	return &Path{
		WorkspaceRoot: workspaceRoot,
		OutDir:        path.New(outDir),
	}
}

// Check checks the path is valid.
func (p *Path) Check() error {
	if !filepath.IsAbs(p.WorkspaceRoot) {
		return fmt.Errorf("workspace root must be absolute path: %q", p.WorkspaceRoot)
	}
	if p.OutDir.IsAbs() {
		return fmt.Errorf("output dir must be relative to workspace: %q", p.OutDir)
	}
	return nil
}

// Intern interns the path string.
func (p *Path) Intern(s string) string {
	return p.intern.Intern(s)
}

// InternPath interns the path, returning a path.Path that shares storage
// with other equal paths seen during this build.
func (p *Path) InternPath(pp path.Path) path.Path {
	return path.Path(p.intern.Intern(string(pp)))
}

// MaybeFromWD attempts to convert output directory relative to workspace relative.
// It logs an error and returns the path as-is if this fails.
func (p *Path) MaybeFromWD(ctx context.Context, s string) path.Path {
	pp, err := p.FromWD(s)
	if err != nil {
		clog.Warningf(ctx, "Failed to get rel %s, %s: %v", p.WorkspaceRoot, s, err)
		return path.New(s)
	}
	return pp
}

// FromWD converts from output directory relative to workspace relative,
// slash-separated.
// It keeps absolute path if it is outside of workspace.
func (p *Path) FromWD(s string) (path.Path, error) {
	if s == "" {
		return "", nil
	}
	v, ok := p.m.Load(s)
	if ok {
		return v.(path.Path), nil
	}
	if filepath.IsAbs(s) {
		rel, err := filepath.Rel(p.WorkspaceRoot, s)
		if err != nil {
			return "", err
		}
		if !filepath.IsLocal(rel) {
			// use abs path for outside of workspace
			return path.New(s), nil
		}
		pp := path.Path(p.intern.Intern(filepath.ToSlash(rel)))
		v, _ = p.m.LoadOrStore(s, pp)
		return v.(path.Path), nil
	}
	pp := path.Path(p.intern.Intern(string(p.OutDir.Join(s))))
	v, _ = p.m.LoadOrStore(s, pp)
	return v.(path.Path), nil
}

// MaybeToWD converts from workspace relative to output directory
// relative, slash-separated. It keeps absolute path as is.
// It logs an error and returns the path as-is if this fails.
func (p *Path) MaybeToWD(ctx context.Context, s string) string {
	if s == "" {
		return ""
	}
	if filepath.IsAbs(s) {
		return s
	}
	rel, err := filepath.Rel(string(p.OutDir), s)
	if err != nil {
		clog.Warningf(ctx, "Failed to get rel %s, %s: %v", p.OutDir, s, err)
		return s
	}
	return string(path.New(rel))
}

// AbsFromWD converts cwd relative to absolute path.
func (p *Path) AbsFromWD(s string) string {
	if filepath.IsAbs(s) {
		return s
	}
	return filepath.Join(p.WorkspaceRoot, string(p.OutDir), s)
}
