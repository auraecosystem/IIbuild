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
	for _, tc := range []struct {
		name    string
		args    []resolve.Value
		wantErr any
	}{
		{
			name:    "zero",
			args:    []resolve.Value{},
			wantErr: resolve.ArgumentCountError{},
		},
		{
			name: "toomany",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("foo.gni"),
				resolve.NewOriginlessStringValue("bar.gni"),
			},
			wantErr: resolve.ArgumentCountError{},
		},
		{
			name: "non-string",
			args: []resolve.Value{
				&resolve.IntegerValue{},
			},
			wantErr: resolve.TypeError{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := NewSettings(
				&environment.BuildSettings{},
				NewImportManager(&fs.InputFileManager{FS: fstest.MapFS{}}),
			)

			f := importFunction{}
			_, err := f.Run(settings.NewScope(), &parse.FunctionCallNode{}, tc.args)
			wantErr := true
			gotErr := err != nil

			if gotErr != wantErr {
				t.Fatalf("f.Run(_, %v): got err=%v, want %T", tc.args, err, tc.wantErr)
			}
			if gotErr {
				if !errors.As(err, &tc.wantErr) {
					t.Errorf("f.Run(_, %v) got err=%v (%T), want %T", tc.args, err, err, tc.wantErr)
				}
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
		t.Fatalf(`MakeSourceDir("//subdir") = _, %v; want nil`, err)
	}

	subdir := resolve.NewScope(
		&scopeContext{
			settings:  settings,
			sourceDir: subdirContext,
		},
		nil,
		nil,
	)

	// Test 1: Import a relative file ("relative.gni" from "//subdir" resolves to "//subdir/relative.gni")
	args1 := []resolve.Value{resolve.NewOriginlessStringValue("relative.gni")}
	_, err = f.Run(subdir, callNode, args1)
	if err != nil {
		t.Fatalf("f.Run(_, %v)=_, %v; want nil", args1, err)
	}
	if v := subdir.Value("relative_var", false); v == nil {
		t.Fatalf("subdir.relative_var = nil; want non-nil")
	}

	// Test 2: Import an absolute file ("//root.gni" from "//subdir" resolves to "//root.gni")
	args2 := []resolve.Value{resolve.NewOriginlessStringValue("//root.gni")}
	_, err = f.Run(subdir, callNode, args2)
	if err != nil {
		t.Fatalf("f.Run(_, %v)=_, %v; want nil", args2, err)
	}
	if v := subdir.Value("root_var", false); v == nil {
		t.Fatalf("subdir.root_var = nil; want non-nil")
	}
}
