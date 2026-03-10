// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"errors"
	"fmt"
	"os"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

// ImportManager caches results of scope imports for a toolchain so the results can
// be re-used rather than running the imported files multiple times.
type ImportManager struct {
	inputFileManager *fs.InputFileManager
	imports          map[fs.SourceFile]*importInfo
}

// importInfo represents a load succeeding or failing.
// Errors must be recorded as multiple concurrent loads may be happening for the same file,
// thus the same error must be returned to all waiters.
type importInfo struct {
	scope *resolve.Scope
	err   error
}

func NewImportManager(inputFileManager *fs.InputFileManager) *ImportManager {
	return &ImportManager{
		inputFileManager: inputFileManager,
		imports:          make(map[fs.SourceFile]*importInfo),
	}
}

// DoImport does an import of the given file into the given scope.
func (im *ImportManager) DoImport(file fs.SourceFile, nodeForErr parse.Node, destScope *resolve.Scope, settings *Settings) error {
	// Circular import check using the immutable import chain.
	// We extract the chain from the destScope. If it doesn't have a valid context (e.g. in some raw tests), we just use an empty chain.
	var importChain []fs.SourceFile
	if ctx, err := contextFromScope(destScope); err == nil {
		importChain = ctx.importChain
	}

	for _, f := range importChain {
		if f == file {
			return &ImportLoopError{
				OriginNode: parse.OriginNode{Node: nodeForErr},
				cause:      file,
				chain:      importChain,
			}
		}
	}

	info, ok := im.imports[file]
	if !ok {
		scope, err := im.uncachedImport(settings, im.inputFileManager, file, nodeForErr, destScope)
		fmt.Fprintf(os.Stderr, "err is %T\n", err)
		if err != nil {
			// Only wrap errors that are not already import errors.
			if _, ok := errors.AsType[*ImportError](err); ok {
				info = &importInfo{err: err}
			} else if _, ok := errors.AsType[*ImportLoopError](err); ok {
				info = &importInfo{err: err}
			} else {
				info = &importInfo{
					err: &ImportError{
						file: file,
						err:  err,
					},
				}
			}
		} else {
			info = &importInfo{scope: scope}
		}
		im.imports[file] = info
	}

	if info.err != nil {
		return info.err
	}

	opts := resolve.ScopeMergeOptions{
		SkipPrivateVars:     true,
		DestinationMarkUsed: true, // Don't require all imported values be used.
		SourceNode:          nodeForErr,
		SourceFriendlyName:  "import",
	}

	if err := info.scope.NonRecursiveMergeTo(destScope, opts); err != nil {
		return err
	}
	return nil
}

// uncachedImport actually parses and executes a new scope for the import file.
func (im *ImportManager) uncachedImport(settings *Settings, inputFileManager *fs.InputFileManager, file fs.SourceFile, nodeForErr parse.Node, destScope *resolve.Scope) (*resolve.Scope, error) {
	// Uses the builder's stored InputsResolver logic underneath via input_file_manager
	root, err := inputFileManager.LoadFile(nodeForErr.LocationRange(), settings.buildSettings, file)
	if err != nil {
		return nil, err
	}

	scope := settings.NewScope()

	// Create the new import chain by appending this file to the destScope's chain.
	var newChain []fs.SourceFile
	if destCtx, err := contextFromScope(destScope); err == nil {
		newChain = make([]fs.SourceFile, len(destCtx.importChain), len(destCtx.importChain)+1)
		copy(newChain, destCtx.importChain)
		newChain = append(newChain, file)
	} else {
		newChain = []fs.SourceFile{file}
	}

	// settings.NewScope sets up context, we just need to overwrite its import chain.
	if newCtx, err := contextFromScope(scope); err == nil {
		newCtx.importChain = newChain
	}

	// Unlike C++ GN, Gong's ScopeContext automatically excludes target state
	// functions, so we don't strictly need a special "ScopePerFileProvider(_, false)".
	// In the future this might be formalized.

	if _, err := resolve.ExecuteNode(root, scope); err != nil {
		return nil, err
	}
	return scope, nil
}
