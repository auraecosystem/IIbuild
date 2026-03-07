// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestPathExistsFunction(t *testing.T) {
	f := pathExistsFunction{}

	tempDir := t.TempDir()
	err := os.WriteFile(filepath.Join(tempDir, "file.txt"), []byte("content"), 0644)
	if err != nil {
		t.Fatalf("failed to create test file: %v", err)
	}
	err = os.Mkdir(filepath.Join(tempDir, "dir"), 0755)
	if err != nil {
		t.Fatalf("failed to create test dir: %v", err)
	}

	buildSettings := &environment.BuildSettings{
		RootPath: tempDir,
	}
	srcDir, err := fs.MakeSourceDir("//")
	if err != nil {
		t.Fatalf("failed to make source dir: %v", err)
	}

	scope := resolve.NewScope(
		&scopeContext{
			settings:  NewSettings(buildSettings, NewImportManager(&fs.InputFileManager{})),
			sourceDir: srcDir,
		},
		nil,
		nil,
	)

	t.Run("existing file", func(t *testing.T) {
		val, err := f.Run(
			scope,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "path_exists"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue("file.txt"),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.BooleanValue](val)
		if err != nil {
			t.Fatalf("expected boolean value: %v", err)
		}
		if !got.Value() {
			t.Error("path_exists(file.txt) = false; want true")
		}
	})

	t.Run("existing dir", func(t *testing.T) {
		val, err := f.Run(
			scope,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "path_exists"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue("dir/"),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.BooleanValue](val)
		if err != nil {
			t.Fatalf("expected boolean value: %v", err)
		}
		if !got.Value() {
			t.Error("path_exists(dir/) = false; want true")
		}
	})

	t.Run("non-existing path", func(t *testing.T) {
		val, err := f.Run(
			scope,
			&parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "path_exists"),
			},
			[]resolve.Value{
				resolve.NewOriginlessStringValue("non_existent.txt"),
			},
		)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		got, err := resolve.AsValue[*resolve.BooleanValue](val)
		if err != nil {
			t.Fatalf("expected boolean value: %v", err)
		}
		if got.Value() {
			t.Error("path_exists(non_existent.txt) = true; want false")
		}
	})
}
