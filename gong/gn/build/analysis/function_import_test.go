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

			_, err := importFunction{}.Run(settings.NewScope(), &parse.FunctionCallNode{}, tc.args)
			wantErr := true
			gotErr := err != nil

			if gotErr != wantErr {
				t.Fatalf("import(%v) got err=%v, want %T", tc.args, err, tc.wantErr)
			}
			if gotErr {
				if !errors.As(err, &tc.wantErr) {
					t.Errorf("import(%v) got err=%v (%T), want %T", tc.args, err, err, tc.wantErr)
				}
			}
		})
	}
}

func TestImportFunction_ResolvesRelativeToCurDir(t *testing.T) {
	files := fstest.MapFS{
		"root.gni": &fstest.MapFile{
			Data: []byte(`imported_from_absolute = 1`),
		},
		"subdir/relative.gni": &fstest.MapFile{
			Data: []byte(`imported_from_relative = 2`),
		},
	}
	settings := NewSettings(
		&environment.BuildSettings{},
		NewImportManager(&fs.InputFileManager{FS: files}),
	)

	dest := resolve.NewScope(
		&scopeContext{settings: settings, sourceDir: mustDir(t, "//subdir")},
		nil,
		nil,
	)

	_, err := importFunction{}.Run(dest, &parse.FunctionCallNode{}, []resolve.Value{resolve.NewOriginlessStringValue("relative.gni")})
	if err != nil {
		t.Fatalf(`import("relative.gni")=_, %v; want nil err`, err)
	}
	if v := dest.Value("imported_from_relative", false); v == nil {
		t.Errorf("dest.imported_from_relative = nil; want non-nil")
	}

	_, err = importFunction{}.Run(dest, &parse.FunctionCallNode{}, []resolve.Value{resolve.NewOriginlessStringValue("//root.gni")})
	if err != nil {
		t.Fatalf(`import("//root.gni")=_, %v; want nil err`, err)
	}
	if v := dest.Value("imported_from_absolute", false); v == nil {
		t.Errorf("dest.imported_from_absolute = nil; want non-nil")
	}
}
