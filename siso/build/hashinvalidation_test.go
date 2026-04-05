// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package build

import (
	"context"
	"iter"
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/siso/hashfs"
	"go.chromium.org/build/siso/reapi/digest"
)

// hashInvalidationStepDef extends fakeStepDef with configurable
// TriggerInputs and DepInputs for hash-invalidation unit tests.
type hashInvalidationStepDef struct {
	fakeStepDef
	triggerInputs []string
	depInputs     []string
	bindings      map[string]string
}

func (d hashInvalidationStepDef) TriggerInputs(context.Context) []string {
	return d.triggerInputs
}

func (d hashInvalidationStepDef) DepInputs(context.Context) (iter.Seq[string], error) {
	return func(yield func(string) bool) {
		for _, in := range d.depInputs {
			if !yield(in) {
				return
			}
		}
	}, nil
}

func (d hashInvalidationStepDef) Binding(b string) string {
	if d.bindings != nil {
		if v, ok := d.bindings[b]; ok {
			return v
		}
	}
	return d.fakeStepDef.Binding(b)
}

// setupHashInvalidationTest creates a Builder with a real HashFS and
// test files on disk. Returns the builder, a cleanup function, and
// the exec root path.
func setupHashInvalidationTest(t *testing.T, files map[string]string) (*Builder, string, func()) {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()

	// Create test files.
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	hfs, err := hashfs.New(ctx, hashfs.Option{})
	if err != nil {
		t.Fatal(err)
	}

	b := &Builder{
		hashFS: hfs,
		path:   NewPath(dir, "out/siso"),
	}
	cleanup := func() {
		hfs.Close(ctx)
	}
	return b, dir, cleanup
}

// recordInputDigests is a test helper that stats the output to initialize
// its hashfs entry, then records the given input digests on it.
func recordInputDigests(t *testing.T, ctx context.Context, b *Builder, root, output string, paths []string, digests []digest.Digest) {
	t.Helper()
	if _, err := b.hashFS.Stat(ctx, root, output); err != nil {
		t.Fatalf("stat output %s: %v", output, err)
	}
	b.hashFS.SetInputDigests(ctx, root, output, paths, digests)
}

func TestStepDigestCheck_AllMatch(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{
		"src/a.txt":        "content a",
		"src/b.txt":        "content b",
		"out/siso/gen/out": "output",
	}
	b, dir, cleanup := setupHashInvalidationTest(t, files)
	defer cleanup()

	da, err := b.hashFS.DigestFromDisk(ctx, dir, "src/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	db, err := b.hashFS.DigestFromDisk(ctx, dir, "src/b.txt")
	if err != nil {
		t.Fatal(err)
	}
	recordInputDigests(t, ctx, b, dir, "out/siso/gen/out",
		[]string{"src/a.txt", "src/b.txt"},
		[]digest.Digest{da, db},
	)

	stepDef := hashInvalidationStepDef{
		fakeStepDef:   fakeStepDef{outputs: []string{"out/siso/gen/out"}},
		triggerInputs: []string{"src/a.txt", "src/b.txt"},
	}

	if !b.stepDigestCheck(ctx, stepDef) {
		t.Error("stepDigestCheck returned false; want true (all inputs match)")
	}
}

func TestStepDigestCheck_ContentChanged(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{
		"src/a.txt":        "content a",
		"out/siso/gen/out": "output",
	}
	b, dir, cleanup := setupHashInvalidationTest(t, files)
	defer cleanup()

	da, err := b.hashFS.DigestFromDisk(ctx, dir, "src/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	recordInputDigests(t, ctx, b, dir, "out/siso/gen/out",
		[]string{"src/a.txt"},
		[]digest.Digest{da},
	)

	// Modify content on disk.
	if err := os.WriteFile(filepath.Join(dir, "src/a.txt"), []byte("modified"), 0644); err != nil {
		t.Fatal(err)
	}

	stepDef := hashInvalidationStepDef{
		fakeStepDef:   fakeStepDef{outputs: []string{"out/siso/gen/out"}},
		triggerInputs: []string{"src/a.txt"},
	}

	if b.stepDigestCheck(ctx, stepDef) {
		t.Error("stepDigestCheck returned true; want false (content changed)")
	}
}

func TestStepDigestCheck_NewInputAdded(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{
		"src/a.txt":        "content a",
		"src/new.txt":      "new input",
		"out/siso/gen/out": "output",
	}
	b, dir, cleanup := setupHashInvalidationTest(t, files)
	defer cleanup()

	// Only record a.txt.
	da, err := b.hashFS.DigestFromDisk(ctx, dir, "src/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	recordInputDigests(t, ctx, b, dir, "out/siso/gen/out",
		[]string{"src/a.txt"},
		[]digest.Digest{da},
	)

	// Step now has a new input not in the recorded set.
	stepDef := hashInvalidationStepDef{
		fakeStepDef:   fakeStepDef{outputs: []string{"out/siso/gen/out"}},
		triggerInputs: []string{"src/a.txt", "src/new.txt"},
	}

	if b.stepDigestCheck(ctx, stepDef) {
		t.Error("stepDigestCheck returned true; want false (new input added)")
	}
}

func TestStepDigestCheck_InputRemoved(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{
		"src/a.txt":        "content a",
		"src/b.txt":        "content b",
		"out/siso/gen/out": "output",
	}
	b, dir, cleanup := setupHashInvalidationTest(t, files)
	defer cleanup()

	// Record both a.txt and b.txt.
	da, err := b.hashFS.DigestFromDisk(ctx, dir, "src/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	db, err := b.hashFS.DigestFromDisk(ctx, dir, "src/b.txt")
	if err != nil {
		t.Fatal(err)
	}
	recordInputDigests(t, ctx, b, dir, "out/siso/gen/out",
		[]string{"src/a.txt", "src/b.txt"},
		[]digest.Digest{da, db},
	)

	// Step only has a.txt (b.txt was removed).
	stepDef := hashInvalidationStepDef{
		fakeStepDef:   fakeStepDef{outputs: []string{"out/siso/gen/out"}},
		triggerInputs: []string{"src/a.txt"},
	}

	if b.stepDigestCheck(ctx, stepDef) {
		t.Error("stepDigestCheck returned true; want false (input removed, count check should catch)")
	}
}

func TestStepDigestCheck_NoRecordedDigests(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{
		"src/a.txt":        "content a",
		"out/siso/gen/out": "output",
	}
	b, _, cleanup := setupHashInvalidationTest(t, files)
	defer cleanup()

	// Don't record any digests — simulates first build.
	stepDef := hashInvalidationStepDef{
		fakeStepDef:   fakeStepDef{outputs: []string{"out/siso/gen/out"}},
		triggerInputs: []string{"src/a.txt"},
	}

	if b.stepDigestCheck(ctx, stepDef) {
		t.Error("stepDigestCheck returned true; want false (no recorded digests)")
	}
}

func TestStepDigestCheck_OverlappingInputs(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{
		"src/a.txt":        "content a",
		"out/siso/gen/out": "output",
	}
	b, dir, cleanup := setupHashInvalidationTest(t, files)
	defer cleanup()

	da, err := b.hashFS.DigestFromDisk(ctx, dir, "src/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	recordInputDigests(t, ctx, b, dir, "out/siso/gen/out",
		[]string{"src/a.txt"},
		[]digest.Digest{da},
	)

	// a.txt appears in both TriggerInputs and DepInputs (overlap).
	// Without dedup, the count check would fail (checked=2 vs recorded=1).
	stepDef := hashInvalidationStepDef{
		fakeStepDef:   fakeStepDef{outputs: []string{"out/siso/gen/out"}},
		triggerInputs: []string{"src/a.txt"},
		depInputs:     []string{"src/a.txt"},
	}

	if !b.stepDigestCheck(ctx, stepDef) {
		t.Error("stepDigestCheck returned false; want true (overlapping inputs should be deduped)")
	}
}

func TestStepDigestCheck_DepInputChanged(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{
		"src/main.c":       "int main() {}",
		"src/header.h":     "// header v1",
		"out/siso/gen/out": "output",
	}
	b, dir, cleanup := setupHashInvalidationTest(t, files)
	defer cleanup()

	dm, err := b.hashFS.DigestFromDisk(ctx, dir, "src/main.c")
	if err != nil {
		t.Fatal(err)
	}
	dh, err := b.hashFS.DigestFromDisk(ctx, dir, "src/header.h")
	if err != nil {
		t.Fatal(err)
	}
	recordInputDigests(t, ctx, b, dir, "out/siso/gen/out",
		[]string{"src/main.c", "src/header.h"},
		[]digest.Digest{dm, dh},
	)

	// Modify the dep input (header) on disk.
	if err := os.WriteFile(filepath.Join(dir, "src/header.h"), []byte("// header v2"), 0644); err != nil {
		t.Fatal(err)
	}

	stepDef := hashInvalidationStepDef{
		fakeStepDef:   fakeStepDef{outputs: []string{"out/siso/gen/out"}},
		triggerInputs: []string{"src/main.c"},
		depInputs:     []string{"src/header.h"},
	}

	if b.stepDigestCheck(ctx, stepDef) {
		t.Error("stepDigestCheck returned true; want false (dep input content changed)")
	}
}

func TestStepDigestCheck_NoOutputs(t *testing.T) {
	ctx := t.Context()
	b, _, cleanup := setupHashInvalidationTest(t, nil)
	defer cleanup()

	stepDef := hashInvalidationStepDef{
		fakeStepDef: fakeStepDef{outputs: nil},
	}

	if b.stepDigestCheck(ctx, stepDef) {
		t.Error("stepDigestCheck returned true; want false (no outputs)")
	}
}

func TestStepDigestCheck_MissingInputFile(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{
		"src/a.txt":        "content a",
		"out/siso/gen/out": "output",
	}
	b, dir, cleanup := setupHashInvalidationTest(t, files)
	defer cleanup()

	da, err := b.hashFS.DigestFromDisk(ctx, dir, "src/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	recordInputDigests(t, ctx, b, dir, "out/siso/gen/out",
		[]string{"src/a.txt"},
		[]digest.Digest{da},
	)

	// Delete the input file.
	os.Remove(filepath.Join(dir, "src/a.txt"))

	stepDef := hashInvalidationStepDef{
		fakeStepDef:   fakeStepDef{outputs: []string{"out/siso/gen/out"}},
		triggerInputs: []string{"src/a.txt"},
	}

	if b.stepDigestCheck(ctx, stepDef) {
		t.Error("stepDigestCheck returned true; want false (input file deleted)")
	}
}
