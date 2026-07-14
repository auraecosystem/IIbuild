// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package invocations

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"go.chromium.org/build/siso/toolsupport/ninjautil"
)

var (
	sisoMetricsRe = regexp.MustCompile(`siso_metrics.(\d+).json`)
)

// OutdirRegistry manages metrics for a set of outdirs relative to a given workspace root.
type OutdirRegistry struct {
	workspaceRoot   string
	defaultManifest string
	defaultOutdir   string

	mu            sync.Mutex
	outdirMetrics map[string]*OutdirInfo
}

func MakeRegistry(workspaceRoot, defaultManifest, defaultOutdir string) OutdirRegistry {
	return OutdirRegistry{
		workspaceRoot:   workspaceRoot,
		defaultManifest: defaultManifest,
		defaultOutdir:   defaultOutdir,
		outdirMetrics:   make(map[string]*OutdirInfo),
	}
}

// Get lazy-loads outdir at a given path, returning cached result if possible.
func (r *OutdirRegistry) Get(outdir string) (*OutdirInfo, error) {
	abs := filepath.Join(r.workspaceRoot, outdir)
	r.mu.Lock()
	outdirInfo, ok := r.outdirMetrics[abs]
	defer r.mu.Unlock()
	if !ok {
		// For output directories with custom manifest paths (e.g. flat output directories),
		// use the manifest path specified by -f instead of falling back to the hardcoded "build.ninja".
		// TODO: refactor to generic manifest path resolution logic?
		manifestPath := "build.ninja"
		if abs == filepath.Join(r.workspaceRoot, r.defaultOutdir) {
			manifestPath = r.defaultManifest
		}
		var err error
		outdirInfo, err = loadOutdirInfo(r.workspaceRoot, abs, manifestPath)
		if err != nil {
			return nil, fmt.Errorf("couldn't load outdir %s: %w", abs, err)
		}
		r.outdirMetrics[abs] = outdirInfo
	}
	return outdirInfo, nil
}

// Invalidate drops info from the registery for a given path.
func (r *OutdirRegistry) Invalidate(outdir string) {
	abs := filepath.Join(r.workspaceRoot, outdir)
	delete(r.outdirMetrics, abs)
}

// OutdirInfo represents all data for one outdir.
type OutdirInfo struct {
	Path         string
	PathRel      string
	ManifestPath string
	Metrics      []*BuildMetrics
	LatestRevID  string

	Mu            sync.Mutex
	ManifestMtime time.Time
	NinjaState    *ninjautil.State
}

// loadOutdirInfo attempts to load all metrics found in the outdir.
func loadOutdirInfo(workspaceRoot, outDir, manifestPath string) (*OutdirInfo, error) {
	start := time.Now()
	fmt.Fprintf(os.Stderr, "load data at %s...", outDir)
	defer func() {
		fmt.Fprintf(os.Stderr, " returned in %v\n", time.Since(start))
	}()

	// Get path relative to workspaceRoot.
	execRel, err := filepath.Rel(workspaceRoot, outDir)
	if err != nil {
		return nil, fmt.Errorf("couldn't get ninja dir relative to workspace: %w", err)
	}

	// Validate manifest path.
	_, err = os.Stat(filepath.Join(outDir, manifestPath))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &ErrManifestNotExist{outDir, manifestPath}
	}

	outdirInfo := &OutdirInfo{
		Path:         outDir,
		PathRel:      execRel,
		ManifestPath: manifestPath,
		Mu:           sync.Mutex{},
	}

	// Attempt to load latest metrics first.
	// Only silently ignore if it doesn't exist, otherwise always return error.
	// TODO(b/349287453): consider tolerate fail, so frontend can show error?
	latestMetricsPath := filepath.Join(outDir, "siso_metrics.json")
	_, err = os.Stat(latestMetricsPath)
	if err == nil {
		latestMetrics, err := LoadBuildMetrics(latestMetricsPath)
		if err != nil {
			return nil, fmt.Errorf("failed to load latest metrics: %w", err)
		}
		outdirInfo.Metrics = append(outdirInfo.Metrics, latestMetrics)
		outdirInfo.LatestRevID = latestMetrics.Rev
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("failed to stat latest metrics: %w", err)
	}

	// Then load revisions if available.
	revPaths, err := filepath.Glob(filepath.Join(outDir, "siso_metrics.*.json"))
	if err != nil {
		return nil, fmt.Errorf("failed to glob revs: %w", err)
	}
	for _, revPath := range revPaths {
		baseName := filepath.Base(revPath)
		matches := sisoMetricsRe.FindStringSubmatch(baseName)
		if matches == nil {
			fmt.Fprintf(os.Stderr, "ignoring invalid %s\n", revPath)
			continue
		}
		revMetrics, err := LoadBuildMetrics(revPath)
		if err != nil {
			// TODO(b/349287453): show error in frontend as well?
			fmt.Fprintf(os.Stderr, "ignoring invalid rev metrics %s: %v\n", revPath, err)
			continue
		}
		outdirInfo.Metrics = append(outdirInfo.Metrics, revMetrics)
	}
	return outdirInfo, nil
}
