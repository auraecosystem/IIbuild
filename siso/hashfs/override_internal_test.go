// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package hashfs

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
)

// TestUpdateOverridesStaleLocalReadyEntry verifies that an authoritative write
// (Update -> commitEntry, which stores with override=true) replaces a stale
// local-ready entry whose file is missing on disk with a CAS-backed entry of
// the same digest, so Flush re-materializes the file from CAS. This is the
// self-heal that ForgetOutputs used to provide by dropping the stale entry.
func TestUpdateOverridesStaleLocalReadyEntry(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	hfs, err := New(ctx, Option{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer hfs.Close(ctx)

	const name = "out/gen.o"
	content := []byte("generated output")
	data := digest.FromBytes(name, content)
	cmdhash := []byte("cmdhash")
	mtime := time.Now()

	// Seed a stale local-ready entry: it claims the file exists locally, but
	// the file was removed from disk behind siso's back (it never existed
	// here). updateMtimeIfNeeded only warns on the missing file.
	err = hfs.Update(ctx, dir, []UpdateEntry{{
		Name:        name,
		Entry:       &merkletree.Entry{Name: name, Data: data},
		Mode:        0o644,
		ModTime:     mtime,
		CmdHash:     cmdhash,
		UpdatedTime: mtime,
		IsChanged:   true,
		IsLocal:     true,
	}})
	if err != nil {
		t.Fatalf("Update(local-ready %q): %v", name, err)
	}
	full := filepath.ToSlash(filepath.Join(dir, name))
	e, _, _, ok := hfs.directory.lookup(ctx, full)
	if !ok {
		t.Fatalf("precondition: %s not in hashfs", name)
	}
	if !e.local {
		t.Fatalf("precondition: seeded entry local=false; want true (local-ready)")
	}
	if _, err := os.Lstat(full); err == nil {
		t.Fatalf("precondition: %s exists on disk; want missing", full)
	}

	// Re-record the same digest from CAS (IsLocal=false). The override must
	// replace the stale local-ready entry with this CAS-backed one even though
	// the digest is identical.
	err = hfs.Update(ctx, dir, []UpdateEntry{{
		Name:        name,
		Entry:       &merkletree.Entry{Name: name, Data: data},
		Mode:        0o644,
		ModTime:     mtime,
		CmdHash:     cmdhash,
		UpdatedTime: mtime,
		IsChanged:   true,
		IsLocal:     false,
	}})
	if err != nil {
		t.Fatalf("Update(cas-backed %q): %v", name, err)
	}
	e, _, _, ok = hfs.directory.lookup(ctx, full)
	if !ok {
		t.Fatalf("%s missing from hashfs after override update", name)
	}
	if e.local {
		t.Errorf("entry local=true after override update; want false (CAS-backed entry should replace stale local-ready one)")
	}

	// Flush must re-materialize the missing file from CAS.
	if err := hfs.Flush(ctx, dir, []string{name}); err != nil {
		t.Fatalf("Flush(%q): %v", name, err)
	}
	got, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("ReadFile(%q) after flush: %v", full, err)
	}
	if string(got) != string(content) {
		t.Errorf("flushed content=%q; want %q", got, content)
	}
}

// TestUpdateOverrideKeepsPopulatedDir verifies that the override path does not
// wipe a populated directory's children when an empty output-directory entry is
// re-recorded over it (the directory-merge guard in shouldKeep stays intact
// under override).
func TestUpdateOverrideKeepsPopulatedDir(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	hfs, err := New(ctx, Option{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer hfs.Close(ctx)

	cmdhash := []byte("cmdhash")
	// Record "out/sub" as a step-owned output directory, then a child under it,
	// mirroring entriesFromResult recording an output dir and its files (both
	// carry the step's cmdhash).
	err = hfs.Update(ctx, dir, []UpdateEntry{{
		Name:    "out/sub",
		Entry:   &merkletree.Entry{Name: "out/sub"},
		Mode:    0o755 | os.ModeDir,
		CmdHash: cmdhash,
	}})
	if err != nil {
		t.Fatalf("Update(out/sub dir): %v", err)
	}
	child := "out/sub/child"
	cd := digest.Digest{Hash: "childhash", SizeBytes: 4}
	err = hfs.Update(ctx, dir, []UpdateEntry{{
		Name:    child,
		Entry:   &merkletree.Entry{Name: child, Data: digest.NewData(nil, cd)},
		Mode:    0o644,
		CmdHash: cmdhash,
	}})
	if err != nil {
		t.Fatalf("Update(%q): %v", child, err)
	}
	childFull := filepath.ToSlash(filepath.Join(dir, child))
	if _, _, _, ok := hfs.directory.lookup(ctx, childFull); !ok {
		t.Fatalf("precondition: %s not in hashfs", child)
	}

	// Re-record "out/sub" as an empty output directory (override=true via
	// commitEntry). The directory-merge guard must keep the populated dir.
	err = hfs.Update(ctx, dir, []UpdateEntry{{
		Name:    "out/sub",
		Entry:   &merkletree.Entry{Name: "out/sub"},
		Mode:    0o755 | os.ModeDir,
		CmdHash: cmdhash,
	}})
	if err != nil {
		t.Fatalf("Update(empty dir out/sub): %v", err)
	}
	if _, _, _, ok := hfs.directory.lookup(ctx, childFull); !ok {
		t.Errorf("override empty-dir update wiped child %s", child)
	}
}
