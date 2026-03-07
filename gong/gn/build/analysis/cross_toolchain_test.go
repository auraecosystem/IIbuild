// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"testing"
	"testing/fstest"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestCrossToolchainSupport(t *testing.T) {
	testFS := &fstest.MapFS{
		"build/BUILDCONFIG.gn": {
			Data: []byte(`set_default_toolchain("//toolchains:default")`),
		},
		"toolchains/BUILD.gn": {
			Data: []byte(`
toolchain("default") {
    tool("link") { command = "link" }
}
toolchain("secondary") {
    tool("link") { command = "link" }
    toolchain_args = { is_secondary = true }
}`),
		},
		"BUILD.gn": {
			Data: []byte(`
executable("app") {
    deps = [ "//lib:foo(//toolchains:secondary)" ]
}`),
		},
		"lib/BUILD.gn": {
			Data: []byte(`
declare_args() {
    is_secondary = false
}
shared_library("foo") {
    # We can check if toolchain_args were passed correctly and override declare_args
    if (is_secondary) {
        sources = [ "secondary.cc" ]
    } else {
        sources = [ "default.cc" ]
    }
}`),
		},
	}

	builder, loader := tempBuildEnv(t, testFS)
	loader.ToolchainArgsFetcher = func(lbl environment.Label) (*resolve.ScopeValue, bool) {
		toolchain, ok := builder.GetToolchain(lbl)
		if !ok {
			return nil, false
		}
		if toolchain.Args != nil {
			return toolchain.Args, true
		}
		return nil, true
	}

	type pendingLoad struct {
		file      fs.SourceFile
		toolchain environment.Label
	}

	pending := []pendingLoad{{mustFile(t, "//BUILD.gn"), environment.Label{}}}
	var resolvedItems []graph.Item

	// Track stalled count to prevent infinite loop if deadlock occurs.
	stalledCount := 0
	for len(pending) > 0 {
		current := pending[0]
		items, err := loader.Load(current.file, syntax.LocationRange{}, current.toolchain)
		if err == ErrToolchainNotReady {
			stalledCount++
			if stalledCount > len(pending) {
				t.Fatalf("deadlock: all %d pending loads are waiting for toolchains", len(pending))
			}
			// Requeue
			pending = append(pending[1:], current)
			continue
		}
		if err != nil {
			t.Fatalf("Load(%s, %s) failed: %v", current.file.Filename(), current.toolchain.UserVisibleString(true), err)
		}
		stalledCount = 0
		pending = pending[1:]

		for _, item := range items {
			unresolvedDeps, resolved, err := builder.RecordDefinedItem(item)
			if err != nil {
				t.Fatalf("RecordDefinedItem(%s) failed: %v", item.Label().UserVisibleString(true), err)
			}
			resolvedItems = append(resolvedItems, resolved...)

			for _, dep := range unresolvedDeps {
				depFile, err := loader.BuildFileForLabel(dep.Label)
				if err != nil {
					t.Fatalf("BuildFileForLabel(%s) failed: %v", dep.Label.UserVisibleString(true), err)
				}
				pending = append(pending, pendingLoad{depFile, dep.Label.ToolchainLabel()})
			}
		}
	}

	// Verify items
	fooLabel := environment.Label{
		Dir:           mustDir(t, "//lib/"),
		Name:          "foo",
		ToolchainDir:  mustDir(t, "//toolchains/"),
		ToolchainName: "secondary",
	}
	
	found := false
	for _, item := range resolvedItems {
		if item.Label() == fooLabel {
			found = true
			target := item.(*graph.Target)
			var sources []fs.SourceFile
			target.SourceFilesFor("sources")(func(f fs.SourceFile, err error) bool {
				if err != nil {
					t.Fatalf("SourceFilesFor failed: %v", err)
					return false
				}
				sources = append(sources, f)
				return true
			})
			if len(sources) != 1 || sources[0].Filename() != "//lib/secondary.cc" {
				t.Errorf("//lib:foo(//toolchains:secondary) has wrong sources: %v; want [//lib/secondary.cc]", sources)
			}
		}
	}
	if !found {
		var gotResolved []string
		for _, item := range resolvedItems {
			gotResolved = append(gotResolved, item.Label().UserVisibleString(true))
		}
		t.Errorf("//lib:foo(//toolchains:secondary) not found in resolved items: %v", gotResolved)
	}
}
