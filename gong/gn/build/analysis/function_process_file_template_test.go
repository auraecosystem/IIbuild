// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"testing"
	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/resolve"
)

func TestProcessFileTemplate(t *testing.T) {
	root := parseGniTest(t, "testdata/process_file_template.gni")

	buildDir, _ := fs.MakeSourceDir("//out/Default/")
	sourceDir, _ := fs.MakeSourceDir("//")

	// Create settings
	s := NewSettings(&environment.BuildSettings{BuildDir: buildDir}, nil)
	
	ctx := &scopeContext{
		sourceDir:     sourceDir,
		settings:      s,
		itemCollector: &ItemCollector{},
	}

	// Create root scope, wrapped with context
	rootScope := resolve.NewScope(ctx, nil, map[string]resolve.FunctionInfo{
		"assert":                resolve.AssertFunction{},
		"assert_failure":        resolve.AssertFailureFunction{},
		"process_file_template": processFileTemplateFunction{},
	})

	_, err := resolve.ExecuteNode(root, rootScope)
	if err != nil {
		t.Errorf("execute failed: %v", err)
	}
}
