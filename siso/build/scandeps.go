// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"go.chromium.org/build/siso/scandeps"
	"go.chromium.org/build/siso/toolsupport/scandepsparams"
)

// PrepareScanDepsResult holds the result of PrepareScanDeps.
type PrepareScanDepsResult struct {
	Request      scandeps.Request
	ExecRoot     string
	HasExternals bool
}

// PrepareScanDeps prepares scandeps request and execution environment information.
func PrepareScanDeps(ctx context.Context, p *Path, params scandepsparams.ScanDepsParams, platform map[string]string, allowExternals, checkRemoteChroot, canonicalizeIncludes bool, timeout time.Duration) (*PrepareScanDepsResult, error) {
	// externals stores non local paths.
	// usually error, but can be used for scandeps for cros chroot case.
	var externals []string
	canonicalize := func(s string) string {
		s = p.MaybeFromWD(ctx, s)
		if !filepath.IsLocal(s) {
			externals = append(externals, s)
		}
		return s
	}
	for i, s := range params.Sources {
		params.Sources[i] = canonicalize(s)
	}
	if canonicalizeIncludes {
		for i, s := range params.Includes {
			params.Includes[i] = canonicalize(s)
		}
	}
	for i, s := range params.Files {
		params.Files[i] = canonicalize(s)
	}
	for i, s := range params.Dirs {
		params.Dirs[i] = canonicalize(s)
	}
	for i, s := range params.QuoteDirs {
		params.QuoteDirs[i] = canonicalize(s)
	}
	for i, s := range params.Frameworks {
		params.Frameworks[i] = canonicalize(s)
	}
	for i, s := range params.Sysroots {
		params.Sysroots[i] = canonicalize(s)
	}

	execRoot := p.ExecRoot
	hasExternals := len(externals) > 0
	if hasExternals {
		// If allowExternals is true, use execRoot as is.
		// If checkRemoteChroot is true (e.g. gcc) and it is remote chroot (container image),
		// use "/" as execRoot and convert paths to be relative to "/".
		// Otherwise, return error.
		if !allowExternals {
			isRemoteChroot := false
			if checkRemoteChroot {
				if _, ok := platform["dockerChrootPath"]; ok {
					isRemoteChroot = true
				}
			}

			if !isRemoteChroot {
				n := len(externals)
				v := externals[:min(len(externals), 5)]
				return nil, fmt.Errorf("%w %d %q...: platform=%q", errNotUnderExecRoot, n, v, platform)
			}
			// Convert paths from relative to exec root to relative to /
			// e.g.
			//  execRoot: /path/to/chromium/src
			//     path:  ../../../../usr/include
			// ->
			//  execRoot: /
			//     path:  usr/include
			execRoot = "/"
			rebaseToSystemRoot := func(s string) string {
				return filepath.Join(p.ExecRoot, s)[1:]
			}
			for i, s := range params.Sources {
				params.Sources[i] = rebaseToSystemRoot(s)
			}
			for i, s := range params.Includes {
				params.Includes[i] = rebaseToSystemRoot(s)
			}
			for i, s := range params.Files {
				params.Files[i] = rebaseToSystemRoot(s)
			}
			for i, s := range params.Dirs {
				params.Dirs[i] = rebaseToSystemRoot(s)
			}
			for i, s := range params.QuoteDirs {
				params.QuoteDirs[i] = rebaseToSystemRoot(s)
			}
			for i, s := range params.Frameworks {
				params.Frameworks[i] = rebaseToSystemRoot(s)
			}
			for i, s := range params.Sysroots {
				params.Sysroots[i] = rebaseToSystemRoot(s)
			}
		}
	}

	req := scandeps.Request{
		Defines:    params.Defines,
		Sources:    params.Sources,
		Includes:   params.Includes,
		Dirs:       params.Dirs,
		QuoteDirs:  params.QuoteDirs,
		Frameworks: params.Frameworks,
		Sysroots:   params.Sysroots,
		Timeout:    timeout,
	}
	return &PrepareScanDepsResult{
		Request:      req,
		ExecRoot:     execRoot,
		HasExternals: hasExternals,
	}, nil
}
