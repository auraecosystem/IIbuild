// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"testing"
	"testing/fstest"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

func TestImportFunction(t *testing.T) {
	buildSettings := &environment.BuildSettings{
		RootPath: ".",
	}

	testFs := fstest.MapFS{
		"test.gni": &fstest.MapFile{
			Data: []byte(`foo = "bar"`),
		},
	}

	inputFileManager := &fs.InputFileManager{FS: testFs}
	importManager := NewImportManager(buildSettings, inputFileManager)

	settings := NewSettings(buildSettings, importManager)

	scope := settings.NewScope()
	ctx := scope.ExecContext().(*scopeContext)
	var err error
	ctx.sourceDir, err = fs.MakeSourceDir("//")
	if err != nil {
		t.Fatal(err)
	}

	imp := importFunction{}

	// mock node call
	call := &parse.FunctionCallNode{}
	args := []resolve.Value{
		resolve.NewOriginlessStringValue("//test.gni"),
	}

	_, err = imp.Run(scope, call, args)
	if err != nil {
		t.Errorf("expected no error, got %v", err)
	}

	fooVal := scope.Value("foo", false)
	if fooVal == nil {
		t.Fatalf("foo from imported file was not in scope")
	}

	fooStr, ok := fooVal.(*resolve.StringValue)
	if !ok || fooStr.RawGNString() != "bar" {
		t.Errorf("expected foo = \"bar\", got %v", fooVal)
	}
}
