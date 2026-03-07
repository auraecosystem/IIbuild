// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"fmt"
	"sync"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

// ImportManager provides a cache of the results of importing scopes so the results can
// be re-used rather than running the imported files multiple times.
type ImportManager struct {
	importsLock       sync.Mutex
	imports           map[fs.SourceFile]*importInfo
	importsInProgress map[string]struct{}
	inputFileManager  *fs.InputFileManager
	buildSettings     *environment.BuildSettings
}

func NewImportManager(buildSettings *environment.BuildSettings, inputFileManager *fs.InputFileManager) *ImportManager {
	return &ImportManager{
		imports:           make(map[fs.SourceFile]*importInfo),
		importsInProgress: make(map[string]struct{}),
		inputFileManager:  inputFileManager,
		buildSettings:     buildSettings,
	}
}

type importInfo struct {
	loadLock   sync.Mutex
	scope      *resolve.Scope
	loadResult error
}

// DoImport does an import of the given file into the given scope.
// It returns an error if the import fails.
func (im *ImportManager) DoImport(file fs.SourceFile, nodeForErr parse.Node, destScope *resolve.Scope, settings *Settings) error {
	// Key for the current import to detect simple loops.
	// In a complete implementation we might need thread IDs if we run imports concurrently.
	key := file.Filename()

	im.importsLock.Lock()
	info, ok := im.imports[file]
	if !ok {
		info = &importInfo{}
		im.imports[file] = info
	}

	if _, inProgress := im.importsInProgress[key]; inProgress {
		im.importsLock.Unlock()
		return fmt.Errorf("%s is part of an import loop", file.Filename())
	}
	im.importsInProgress[key] = struct{}{}
	im.importsLock.Unlock()

	var importScope *resolve.Scope
	var loadErr error

	info.loadLock.Lock()
	if info.scope == nil && info.loadResult == nil {
		info.scope, info.loadResult = im.uncachedImport(settings, file, nodeForErr)
	}
	importScope = info.scope
	loadErr = info.loadResult
	info.loadLock.Unlock()

	// Clear in progress state
	im.importsLock.Lock()
	delete(im.importsInProgress, key)
	im.importsLock.Unlock()

	if loadErr != nil {
		return loadErr
	}

	// Merge the imported scope into the destination scope
	opts := resolve.ScopeMergeOptions{
		SkipPrivateVars:     true,
		DestinationMarkUsed: true,
	}

	return importScope.NonRecursiveMergeTo(destScope, opts)
}

func (im *ImportManager) uncachedImport(settings *Settings, file fs.SourceFile, nodeForErr parse.Node) (*resolve.Scope, error) {
	root, err := im.inputFileManager.LoadFile(nodeForErr.LocationRange(), im.buildSettings, file)
	if err != nil {
		return nil, err
	}

	scope := resolve.NewScope(
		&scopeContext{
			settings:       settings,
			sourceDir:      file.Dir(),
			targetDefaults: make(map[string]*resolve.Scope),
		},
		&builtinProvider{buildSettings: im.buildSettings},
		FunctionMap(im.buildSettings),
	)

	// scope.SetProcessingImport()
	_, err = resolve.ExecuteNode(root, scope)
	// scope.ClearProcessingImport()

	if err != nil {
		// Append "whence it was imported" info if we had real error types
		return nil, fmt.Errorf("failed to execute import %s: %w", file.Filename(), err)
	}

	return scope, nil
}
