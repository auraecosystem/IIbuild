// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"errors"
	"testing"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestRebasePathFunction(t *testing.T) {
	f := rebasePathFunction{}
	for _, tc := range []struct {
		name     string
		args     []resolve.Value
		curDir   fs.SourceDir
		buildDir fs.SourceDir
		rootPath string
		want     string
		wantErr  any
	}{
		{
			name: "source-absolute paths",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//foo/bar.txt"),
				resolve.NewOriginlessStringValue("//foo/"),
			},
			want: "bar.txt",
		},
		{
			name: "source-absolute up one level",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//foo/bar.txt"),
				resolve.NewOriginlessStringValue("//baz/"),
			},
			want: "../foo/bar.txt",
		},
		{
			name: "directory path",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//foo/bar/"),
				resolve.NewOriginlessStringValue("//baz/"),
			},
			want: "../foo/bar/",
		},
		{
			name: "new_base is a file",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//foo/bar.txt"),
				resolve.NewOriginlessStringValue("//baz/qux.txt"),
			},
			// This seems incorrect but matches C++ GN behavior at time of writing.
			// To reproduce, in function_rebase_path_unittest.cc, add the following:
			//     EXPECT_EQ("../../foo/bar.txt", RebaseOne(scope, "//foo/bar.txt", "//baz/qux.txt", "."));
			// Adding such a test should pass.
			want: "../../foo/bar.txt",
		},
		{
			name:    "too few args",
			args:    []resolve.Value{},
			wantErr: &resolve.ArgumentCountError{},
		},
		{
			name:    "too many args",
			args:    []resolve.Value{&resolve.StringValue{}, &resolve.StringValue{}, &resolve.StringValue{}, &resolve.StringValue{}},
			wantErr: &resolve.ArgumentCountError{},
		},
		{
			name:    "invalid input type",
			args:    []resolve.Value{&resolve.IntegerValue{}},
			wantErr: &resolve.TypeError{},
		},
		{
			name: "invalid new_base type",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//foo"),
				&resolve.IntegerValue{},
			},
			wantErr: &resolve.TypeError{},
		},
		{
			name: "list input",
			args: []resolve.Value{
				resolve.NewOriginlessListValue([]resolve.Value{
					resolve.NewOriginlessStringValue("foo.txt"),
					resolve.NewOriginlessStringValue("bar.txt"),
				}),
				resolve.NewOriginlessStringValue("//out/Debug/"),
				resolve.NewOriginlessStringValue("."),
			},
			curDir: mustDir(t, "//gn/"),
			want:   `["../../gn/foo.txt", "../../gn/bar.txt"]`,
		},
		{
			name: "relative input",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("foo/bar.txt"),
				resolve.NewOriginlessStringValue("//foo/"),
			},
			curDir: mustDir(t, "//"),
			want:   "bar.txt",
		},
		{
			name: "relative input with non-root curDir",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("bar.txt"),
				resolve.NewOriginlessStringValue("//"),
			},
			curDir: mustDir(t, "//foo/"),
			want:   "foo/bar.txt",
		},
		{
			name: "empty new_base (system path)",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//foo/bar.txt"),
				resolve.NewOriginlessStringValue(""),
			},
			rootPath: "/path/to/src",
			want:     "/path/to/src/foo/bar.txt",
		},
		{
			name: "empty new_base with current_base",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("foo.txt"),
				resolve.NewOriginlessStringValue(""),
				resolve.NewOriginlessStringValue("//baz/"),
			},
			rootPath: "/path/to/src",
			want:     "/path/to/src/baz/foo.txt",
		},
		{
			name: "system absolute to-dir",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("foo/"),
				resolve.NewOriginlessStringValue("//"),
				resolve.NewOriginlessStringValue("/ssd/out/Debug"),
			},
			curDir:   mustDir(t, "//"),
			buildDir: mustDir(t, "/ssd/out/Debug/"),
			rootPath: "/hdd/src",
			want:     "../../ssd/out/Debug/foo/",
		},
		{
			name: "system absolute from-dir",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("foo/"),
				resolve.NewOriginlessStringValue("/ssd/out/Debug"),
				resolve.NewOriginlessStringValue("//"),
			},
			curDir:   mustDir(t, "//"),
			buildDir: mustDir(t, "/ssd/out/Debug/"),
			rootPath: "/hdd/src",
			want:     "../../../hdd/src/foo/",
		},
		{
			name: "relative new_base",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//foo/bar.txt"),
				resolve.NewOriginlessStringValue("baz/"),
			},
			curDir: mustDir(t, "//"),
			want:   "../foo/bar.txt",
		},
		{
			name: "relative new_base with non-root curDir",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//foo/bar.txt"),
				resolve.NewOriginlessStringValue("."),
			},
			curDir: mustDir(t, "//baz/"),
			want:   "../foo/bar.txt",
		},
		{
			name: "relative input and new_base with non-root curDir",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("sub/file.txt"),
				resolve.NewOriginlessStringValue("."),
			},
			curDir: mustDir(t, "//foo/bar/"),
			want:   "sub/file.txt",
		},
		{
			name: "directory path with non-root curDir",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("sub/dir/"),
				resolve.NewOriginlessStringValue("//"),
			},
			curDir: mustDir(t, "//foo/"),
			want:   "foo/sub/dir/",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := NewSettings(&environment.BuildSettings{})
			if tc.rootPath != "" {
				settings.buildSettings.RootPath = tc.rootPath
			} else {
				settings.buildSettings.RootPath = "/default/root"
			}
			if !tc.buildDir.Empty() {
				settings.buildSettings.BuildDir = tc.buildDir
			}

			scope := resolve.NewScope(
				&scopeContext{
					settings:  settings,
					sourceDir: tc.curDir,
				},
				nil,
				nil,
			)
			callNode := &parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "rebase_path"),
			}

			got, err := f.Run(scope, callNode, tc.args)

			wantErr := tc.wantErr != nil
			gotErr := err != nil

			if gotErr != wantErr {
				t.Fatalf("Run(...) got err=%v (%T), wantErr %T", err, err, tc.wantErr)
			}

			if tc.wantErr != nil {
				if !errors.As(err, tc.wantErr) {
					t.Errorf("Run(...) got err=%v (%T), wantErr %T", err, err, tc.wantErr)
				}
				return
			}

			if tc.want != got.RawGNString() {
				t.Errorf("Run(...) got %q; want %q", got.RawGNString(), tc.want)
			}
		})
	}
}
