// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"errors"
	"testing"
	"testing/fstest"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

func TestImportFunction_Arguments(t *testing.T) {
	files := fstest.MapFS{}
	settings := NewSettings(
		&environment.BuildSettings{},
		NewImportManager(&fs.InputFileManager{FS: files}),
	)
	destScope := settings.NewScope()

	f := importFunction{}
	callNode := &parse.FunctionCallNode{}

	tests := []struct {
		name        string
		args        []resolve.Value
		wantErrType interface{}
	}{
		{
			name:        "Zero arguments",
			args:        []resolve.Value{},
			wantErrType: resolve.ArgumentCountError{},
		},
		{
			name: "Too many arguments",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("foo.gni"),
				resolve.NewOriginlessStringValue("bar.gni"),
			},
			wantErrType: resolve.ArgumentCountError{},
		},
		{
			name: "Non-string argument",
			args: []resolve.Value{
				&resolve.IntegerValue{},
			},
			wantErrType: nil, // Just expect some error
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := f.Run(destScope, callNode, tt.args)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if tt.wantErrType != nil && !errors.As(err, &tt.wantErrType) {
				t.Errorf("expected error of type %T, got %T: %v", tt.wantErrType, err, err)
			}
		})
	}
}

func TestImportFunction_PathResolution(t *testing.T) {
	// Setup a mocked file system where we have two files with the same name
	// in different directories, so we can verify the relative resolution works.
	files := fstest.MapFS{
		"root.gni": &fstest.MapFile{
			Data: []byte(`root_var = 1`),
		},
		"subdir/relative.gni": &fstest.MapFile{
			Data: []byte(`relative_var = 2`),
		},
	}

	settings := NewSettings(
		&environment.BuildSettings{},
		NewImportManager(&fs.InputFileManager{FS: files}),
	)

	f := importFunction{}
	callNode := &parse.FunctionCallNode{}

	// Create a scope rooted at //subdir
	subdirContext, err := fs.MakeSourceDir("//subdir")
	if err != nil {
		t.Fatalf("MakeSourceDir failed: %v", err)
	}

	subdirScope := resolve.NewScope(
		&scopeContext{
			settings:  settings,
			sourceDir: subdirContext,
		},
		nil,
		nil,
	)

	// Test 1: Import a relative file ("relative.gni" from "//subdir" resolves to "//subdir/relative.gni")
	_, err = f.Run(subdirScope, callNode, []resolve.Value{
		resolve.NewOriginlessStringValue("relative.gni"),
	})
	if err != nil {
		t.Fatalf("Run failed for relative path: %v", err)
	}
	if v := subdirScope.Value("relative_var", false); v == nil {
		t.Errorf("expected relative_var to be imported")
	}

	// Test 2: Import an absolute file ("//root.gni" from "//subdir" resolves to "//root.gni")
	_, err = f.Run(subdirScope, callNode, []resolve.Value{
		resolve.NewOriginlessStringValue("//root.gni"),
	})
	if err != nil {
		t.Fatalf("Run failed for absolute path: %v", err)
	}
	if v := subdirScope.Value("root_var", false); v == nil {
		t.Errorf("expected root_var to be imported")
	}
}
