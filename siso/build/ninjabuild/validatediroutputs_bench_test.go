// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package ninjabuild

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/toolsupport/ninjautil"
)

// loadSyntheticState builds a State with nFiles file-output edges and nDirs
// (non-overlapping) directory-output edges, to measure validateDirOutputs at
// scale. Chromium's largest build.ninja is multi-GB / tens of millions of
// nodes, so the per-node cost here is what matters.
func loadSyntheticState(b *testing.B, ctx context.Context, nFiles, nDirs int) *ninjautil.State {
	b.Helper()
	dir := b.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "out/siso"), 0755); err != nil {
		b.Fatal(err)
	}
	var sb strings.Builder
	sb.WriteString("rule r\n  command = touch $out\n\n")
	for i := range nFiles {
		fmt.Fprintf(&sb, "build out%d.o: r in%d.cc\n", i, i)
	}
	for k := range nDirs {
		fmt.Fprintf(&sb, "build gen%d/: r\n", k)
	}
	if err := os.WriteFile(filepath.Join(dir, "out/siso/build.ninja"), []byte(sb.String()), 0644); err != nil {
		b.Fatal(err)
	}
	b.Chdir(filepath.Join(dir, "out/siso"))
	state, err := Load(ctx, "build.ninja", build.NewPath(dir, "out/siso"))
	if err != nil {
		b.Fatal(err)
	}
	return state
}

func BenchmarkValidateDirOutputs(b *testing.B) {
	ctx := b.Context()
	for _, nFiles := range []int{10_000, 100_000, 1_000_000} {
		for _, nDirs := range []int{0, 100} {
			b.Run(fmt.Sprintf("files=%d/dirs=%d", nFiles, nDirs), func(b *testing.B) {
				state := loadSyntheticState(b, ctx, nFiles, nDirs)
				b.ReportAllocs()
				for b.Loop() {
					if err := validateDirOutputs(state); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// BenchmarkLoad measures full parse+freeze+validate, so the validateDirOutputs
// numbers can be read as a fraction of the actual startup parse cost.
func BenchmarkLoad(b *testing.B) {
	ctx := b.Context()
	const nFiles = 1_000_000
	for _, nDirs := range []int{0, 100} {
		b.Run(fmt.Sprintf("files=%d/dirs=%d", nFiles, nDirs), func(b *testing.B) {
			dir := b.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "out/siso"), 0755); err != nil {
				b.Fatal(err)
			}
			var sb strings.Builder
			sb.WriteString("rule r\n  command = touch $out\n\n")
			for i := range nFiles {
				fmt.Fprintf(&sb, "build out%d.o: r in%d.cc\n", i, i)
			}
			for k := range nDirs {
				fmt.Fprintf(&sb, "build gen%d/: r\n", k)
			}
			if err := os.WriteFile(filepath.Join(dir, "out/siso/build.ninja"), []byte(sb.String()), 0644); err != nil {
				b.Fatal(err)
			}
			b.Chdir(filepath.Join(dir, "out/siso"))
			path := build.NewPath(dir, "out/siso")
			for b.Loop() {
				if _, err := Load(ctx, "build.ninja", path); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
