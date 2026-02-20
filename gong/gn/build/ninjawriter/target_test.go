// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninjawriter

import (
	"bytes"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
	"go.chromium.org/build/gong/gn/build/graph/schemas"
)

func mustFile(t *testing.T, s string) fs.SourceFile {
	f, err := fs.MakeSourceFile(s)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestWriteTarget(t *testing.T) {
	target := &graph.Target{
		Resolution: graph.Resolution{
			Actions: []graph.RunToolAction{
				{
					Tool:   "cxx",
					Source: mustFile(t, "//src/main.cc"),
					Inputs: []fs.SourceFile{mustFile(t, "//src/main.cc")},
					Output: mustFile(t, "//obj/src/main.o"),
				},
				{
					Tool:   "link",
					Source: mustFile(t, "//obj/src/main.o"),
					Inputs: []fs.SourceFile{mustFile(t, "//obj/src/main.o")},
					Output: mustFile(t, "//bin/app"),
				},
			},
			Metadata: schemas.DefaultMetadata{OutputFiles: []fs.SourceFile{mustFile(t, "//bin/app")}},
		},
	}
	bs := &environment.BuildSettings{}
	bs.SetRootPath("/")
	outDir, _ := fs.MakeSourceDir("/out")
	bs.BuildDir = outDir

	want := `build ../obj/src/main.o: cxx ../src/main.cc
build ../bin/app: link ../obj/src/main.o
`

	var buf bytes.Buffer
	if err := WriteTarget(&buf, target, bs); err != nil {
		t.Fatalf("WriteTarget()=%v; want nil err", err)
	}

	if diff := cmp.Diff(buf.String(), want); diff != "" {
		t.Errorf("WriteTarget(); diff (-want +got):\n%s", diff)
	}
}
