// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package e2etests

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/siso/build"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
)

// wantRestatStamp is stamp.out's expected content for the dir-output restat
// fixtures whose base/input is "hello": gendir.py copies it into gen/data and
// gen/sub/nested (identical members), and stamp.py concatenates them, so the
// result is the doubled input.
const wantRestatStamp = "hellohello"

// Test restat=1 behavior.
// It will skip following steps if mtime is not updated.
// https://ninja-build.org/manual.html#:~:text=appears%20in%20commands.-,restat,-if%20present%2C%20causes
//
// restat
//
//	if present, causes Ninja to re-stat the command’s outputs after
//	execution of the command. Each output whose modification time the
//	command did not change will be treated as though it had never
//	needed to be built. This may cause the output’s reverse
//	dependencies to be removed from the list of pending build
//	actions.
func TestBuild_Restat(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	exists := func(fname string) error {
		_, err := os.Stat(filepath.Join(dir, "out/siso", fname))
		return err
	}

	hashfsOpts := hashfs.Option{
		StateFile: ".siso_fs_state",
	}

	func() {
		t.Logf("first build")
		setupFiles(t, dir, t.Name(), nil)
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()

		_, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if err := exists("foo.out"); err != nil {
			t.Errorf("foo.out doesn't exist: %v", err)
		}
		if err := exists("bar.out"); err != nil {
			t.Errorf("bar.out doesn't exist: %v", err)
		}
	}()

	func() {
		t.Logf("second build. touch base/foo.in, expect only foo.out is built")
		touchFile(t, dir, "base/foo.in")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		var metricsBuffer syncBuffer
		opt.MetricsJSONWriter = &metricsBuffer

		stat, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if stat.Skipped != 2 { // all(phony) and bar.out
			t.Errorf("Skipped=%d; want 2", stat.Skipped)
		}
		dec := json.NewDecoder(bytes.NewReader(metricsBuffer.buf.Bytes()))
		for dec.More() {
			var m build.StepMetric
			err := dec.Decode(&m)
			if err != nil {
				t.Errorf("decode %v", err)
			}
			if m.StepID == "" {
				continue
			}
			switch filepath.Base(m.Output()) {
			case "foo.out":
				if m.Err {
					t.Errorf("%s err=%t; want false", m.Output(), m.Err)
				}
			default:
				t.Errorf("unexpected output %q: %#v", m.Output(), m)
			}
		}
	}()

	func() {
		t.Logf("third build, update base/foo.in")
		modifyFile(t, dir, "base/foo.in", func(buf []byte) []byte {
			return append(buf, []byte(" modified")...)
		})
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		var metricsBuffer syncBuffer
		opt.MetricsJSONWriter = &metricsBuffer

		stat, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if stat.Skipped != 1 { // all(phony)
			t.Errorf("Skipped=%d; want 1", stat.Skipped)
			for _, fname := range []string{
				"base/foo.in",
				"base/bar.in",
				"out/siso/foo.out",
				"out/siso/bar.out",
			} {
				fi, err := opt.HashFS.Stat(ctx, dir, fname)
				if err != nil {
					t.Logf("%s: err=%v", fname, err)
				} else {
					t.Logf("%s: %s", fname, fi.ModTime())
				}
			}
		}
		dec := json.NewDecoder(bytes.NewReader(metricsBuffer.buf.Bytes()))
		for dec.More() {
			var m build.StepMetric
			err := dec.Decode(&m)
			if err != nil {
				t.Errorf("decode %v", err)
			}
			if m.StepID == "" {
				continue
			}
			switch filepath.Base(m.Output()) {
			case "foo.out", "bar.out":
				if m.Err {
					t.Errorf("%s err=%t; want false", m.Output(), m.Err)
				}
			default:
				t.Errorf("unexpected output %q", m.Output())
			}
		}
	}()
}

// Test restat=1 behavior when restat_content=true is set
func TestBuild_Restat_RestatContent(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	exists := func(fname string) error {
		_, err := os.Stat(filepath.Join(dir, "out/siso", fname))
		return err
	}

	hashfsOpts := hashfs.Option{
		StateFile: ".siso_fs_state",
	}

	func() {
		t.Logf("first build")
		setupFiles(t, dir, t.Name(), nil)
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()

		_, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if err := exists("foo.out"); err != nil {
			t.Errorf("foo.out doesn't exist: %v", err)
		}
		if err := exists("bar.out"); err != nil {
			t.Errorf("bar.out doesn't exist: %v", err)
		}
	}()

	func() {
		t.Logf("second build. touch base/foo.in, expect only foo.out is built")
		touchFile(t, dir, "base/foo.in")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		var metricsBuffer syncBuffer
		opt.MetricsJSONWriter = &metricsBuffer

		stat, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if stat.Skipped != 2 { // all(phony) and bar.out
			t.Errorf("Skipped=%d; want 2", stat.Skipped)
		}
		dec := json.NewDecoder(bytes.NewReader(metricsBuffer.buf.Bytes()))
		for dec.More() {
			var m build.StepMetric
			err := dec.Decode(&m)
			if err != nil {
				t.Errorf("decode %v", err)
			}
			if m.StepID == "" {
				continue
			}
			switch filepath.Base(m.Output()) {
			case "foo.out":
				if m.Err {
					t.Errorf("%s err=%t; want false", m.Output(), m.Err)
				}
			default:
				t.Errorf("unexpected output %q: %#v", m.Output(), m)
			}
		}
	}()

	func() {
		t.Logf("third build, update base/foo.in")
		modifyFile(t, dir, "base/foo.in", func(buf []byte) []byte {
			return append(buf, []byte(" modified")...)
		})
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		var metricsBuffer syncBuffer
		opt.MetricsJSONWriter = &metricsBuffer

		stat, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if stat.Skipped != 1 { // all(phony)
			t.Errorf("Skipped=%d; want 1", stat.Skipped)
			for _, fname := range []string{
				"base/foo.in",
				"base/bar.in",
				"out/siso/foo.out",
				"out/siso/bar.out",
			} {
				fi, err := opt.HashFS.Stat(ctx, dir, fname)
				if err != nil {
					t.Logf("%s: err=%v", fname, err)
				} else {
					t.Logf("%s: mod=%s updated=%s", fname, fi.ModTime(), fi.UpdatedTime())
				}
			}
		}
		dec := json.NewDecoder(bytes.NewReader(metricsBuffer.buf.Bytes()))
		for dec.More() {
			var m build.StepMetric
			err := dec.Decode(&m)
			if err != nil {
				t.Errorf("decode %v", err)
			}
			if m.StepID == "" {
				continue
			}
			switch filepath.Base(m.Output()) {
			case "foo.out", "bar.out":
				if m.Err {
					t.Errorf("%s err=%t; want false", m.Output(), m.Err)
				}
			default:
				t.Errorf("unexpected output %q", m.Output())
			}
		}
	}()
}

// Test restat=1 behavior for multiple output.
// some output may keep mtime, but some output was updated.
func TestBuild_RestatMultiout(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	ctx := t.Context()
	dir := tempDir(t)

	exists := func(fname string) error {
		_, err := os.Stat(filepath.Join(dir, "out/siso", fname))
		return err
	}

	hashfsOpts := hashfs.Option{
		StateFile: ".siso_fs_state",
	}

	func() {
		t.Logf("first build")
		setupFiles(t, dir, t.Name(), nil)
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()

		_, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if err := exists("foo.out"); err != nil {
			t.Errorf("foo.out doesn't exist: %v", err)
		}
		if err := exists("foo.out2"); err != nil {
			t.Errorf("foo.out2 doesn't exist: %v", err)
		}
		if err := exists("bar.out"); err != nil {
			t.Errorf("bar.out doesn't exist: %v", err)
		}
	}()

	st, err := hashfs.Load(ctx, hashfs.Option{StateFile: filepath.Join(dir, "out/siso/.siso_fs_state")})
	if err != nil {
		t.Fatal(err)
	}
	stmap := hashfs.StateMap(st)

	touchFile(t, dir, "base/foo.in")

	func() {
		t.Logf("second build. touch base/foo.in, expect only foo.out2 is updated and bar.out is updated")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		stat, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if stat.Skipped != 1 { // all(phony)
			t.Errorf("Skipped=%d; want 1", stat.Skipped)
		}
	}()

	nst, err := hashfs.Load(ctx, hashfs.Option{StateFile: filepath.Join(dir, "out/siso/.siso_fs_state")})
	if err != nil {
		t.Fatal(err)
	}
	nstmap := hashfs.StateMap(nst)

	fname := filepath.ToSlash(filepath.Join(dir, "out/siso/foo.out"))
	first := stmap[fname]
	second := nstmap[fname]
	if x, y := first.GetId().GetModTime(), second.GetId().GetModTime(); x == y {
		t.Errorf("foo.out mtime %d; want not %d", x, y)
	}
	if x, y := first.GetUpdatedTime(), second.GetUpdatedTime(); x >= y {
		t.Errorf("foo.out updated time %d; want < %d", x, y)
	}
	fname = filepath.ToSlash(filepath.Join(dir, "out/siso/foo.out2"))
	first = stmap[fname]
	second = nstmap[fname]
	if x, y := first.GetId().GetModTime(), second.GetId().GetModTime(); x >= y {
		t.Errorf("foo.out2 mtime %d; want < %d", x, y)
	}
	if x, y := first.GetUpdatedTime(), second.GetUpdatedTime(); x >= y {
		t.Errorf("foo.out2 updated time %d; want < %d", x, y)
	}
	fname = filepath.ToSlash(filepath.Join(dir, "out/siso/bar.out"))
	first = stmap[fname]
	second = nstmap[fname]
	if x, y := first.GetId().GetModTime(), second.GetId().GetModTime(); x >= y {
		t.Errorf("bar.out mtime %d; want < %d", x, y)
	}
	if x, y := first.GetUpdatedTime(), second.GetUpdatedTime(); x >= y {
		t.Errorf("bar.out updated time %d; want < %d", x, y)
	}
}

// TestBuild_RestatDirOutput verifies restat_content for a directory
// output. gendir rewrites gen/ on every run (newer file mtimes) but the
// content is identical, so restat_content must treat the directory as
// unchanged and skip the downstream stamp.out. If the directory's
// effective mtime is advanced by the rewritten child mtimes, stamp.out
// is rebuilt and restat is defeated.
func TestBuild_RestatDirOutput(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)
	ctx := t.Context()
	dir := tempDir(t)

	hashfsOpts := hashfs.Option{StateFile: ".siso_fs_state"}

	func() {
		t.Logf("first build")
		setupFiles(t, dir, t.Name(), nil)
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		_, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		// stamp.out concatenates gen/data + gen/sub/nested, both "hello", so
		// it must hold "hellohello": confirms the directory was materialized
		// with real content, not consumed empty.
		readFileEq(t, filepath.Join(dir, "out/siso/stamp.out"), wantRestatStamp)
	}()

	func() {
		t.Logf("second build: touch base/input (same content); gendir re-runs and rewrites gen/ with newer mtimes but identical content; stamp.out must be skipped")
		touchFile(t, dir, "base/input")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		stat, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if stat.Skipped != 2 { // all(phony) and stamp.out
			t.Errorf("Skipped=%d; want 2 (all + stamp.out); stamp.out rebuilt means restat_content was defeated for the directory output", stat.Skipped)
		}
		// Skipped, so the content must be unchanged.
		readFileEq(t, filepath.Join(dir, "out/siso/stamp.out"), wantRestatStamp)
	}()
}

// Same as TestBuild_RestatDirOutput but the gendir rule sets ONLY
// restat_content (in the siso config), with no ninja `restat = 1`. The
// directory output must still be restat'd: a rewrite with identical
// content keeps the directory's mtime so the downstream stamp step is
// skipped. (Without restat=1 the local dir entry falls into the
// RestatContent branch, whose digest comparison is inert for local
// recording; it must fall back to the mtime comparison that
// restoreDirMtime already set up.)
func TestBuild_RestatContentDirOutput(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)
	ctx := t.Context()
	dir := tempDir(t)

	hashfsOpts := hashfs.Option{StateFile: ".siso_fs_state"}

	func() {
		t.Logf("first build")
		setupFiles(t, dir, t.Name(), nil)
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		_, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		readFileEq(t, filepath.Join(dir, "out/siso/stamp.out"), wantRestatStamp)
	}()

	func() {
		t.Logf("second build: touch base/input (same content); gendir re-runs and rewrites gen/ with newer mtimes but identical content; stamp.out must be skipped")
		touchFile(t, dir, "base/input")
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		stat, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if stat.Skipped != 2 { // all(phony) and stamp.out
			t.Errorf("Skipped=%d; want 2 (all + stamp.out); stamp.out rebuilt means restat_content alone did not restat the directory output", stat.Skipped)
		}
		// Skipped, so the content must be unchanged.
		readFileEq(t, filepath.Join(dir, "out/siso/stamp.out"), wantRestatStamp)
	}()
}

// TestBuild_RestatDirOutput_ContentChangeRebuilds is the change-detection
// complement: when the directory output's content actually changes, the
// downstream consumer MUST rebuild. This guards the restat directory
// logic against the opposite failure (always treating the dir as
// unchanged and never rebuilding). It reuses the restat_content-only
// fixture so it also confirms the local RestatContent path detects
// changes, not just preserves unchanged content.
func TestBuild_RestatDirOutput_ContentChangeRebuilds(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)
	ctx := t.Context()
	dir := tempDir(t)

	hashfsOpts := hashfs.Option{StateFile: ".siso_fs_state"}

	func() {
		t.Logf("first build")
		setupFiles(t, dir, "TestBuild_RestatContentDirOutput", nil)
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		_, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		readFileEq(t, filepath.Join(dir, "out/siso/stamp.out"), wantRestatStamp)
	}()

	func() {
		t.Logf("second build: CHANGE base/input content; gendir rewrites gen/ with DIFFERENT content; stamp.out must rebuild")
		modifyFile(t, dir, "base/input", func(buf []byte) []byte {
			return append(buf, []byte(" changed")...)
		})
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		stat, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if stat.Skipped != 1 { // only all(phony); gendir + stamp.out both rebuild
			t.Errorf("Skipped=%d; want 1 (only all). stamp.out skipped means a changed directory output was wrongly treated as unchanged", stat.Skipped)
		}
		// The rebuild must reflect the new content (gen/data + gen/sub/nested,
		// both "hello changed").
		readFileEq(t, filepath.Join(dir, "out/siso/stamp.out"), "hello changedhello changed")
	}()
}

// TestBuild_RestatContentDirOutput_PinnedMtime guards the content-exact
// restat_content path. The gendir rule rewrites gen/data with content driven
// by base/input but pins the member's mtime to a constant on every run,
// reproducing a reproducible archive (SOURCE_DATE_EPOCH / zip 1980). On the
// second build base/input changes to DIFFERENT content of the SAME length, so
// gen/data's size and mtime are both unchanged across builds. The downstream
// stamp.out must still rebuild: a size+mtime reuse shortcut in the directory
// tree digest would miss this, so RestatDirMtime reads content exactly
// (DirContentDigest) for restat_content. If stamp.out is skipped, the
// same-size/same-mtime content change was missed.
func TestBuild_RestatContentDirOutput_PinnedMtime(t *testing.T) {
	if !runInSubProcess(t) {
		return
	}
	requirePython3(t)
	ctx := t.Context()
	dir := tempDir(t)

	hashfsOpts := hashfs.Option{StateFile: ".siso_fs_state"}

	func() {
		t.Logf("first build")
		setupFiles(t, dir, t.Name(), nil)
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		_, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		// base/input is "11"; gen/data holds it, so stamp.out is "11".
		readFileEq(t, filepath.Join(dir, "out/siso/stamp.out"), "11")
	}()

	func() {
		t.Logf("second build: replace base/input with different content of the SAME length; gendir rewrites gen/data with new content but pins its mtime, so size+mtime are unchanged. stamp.out must rebuild.")
		modifyFile(t, dir, "base/input", func(buf []byte) []byte {
			// Same-length replacement (each byte incremented) so gen/data
			// keeps its size while its content changes.
			out := make([]byte, len(buf))
			for i, b := range buf {
				out[i] = b + 1
			}
			return out
		})
		opt, graph, cleanup := setupBuild(ctx, t, dir, hashfsOpts)
		defer cleanup()
		stat, err := ninjabuild.Run(ctx, graph, opt, []string{"all"}, ninjabuild.RunNinjaOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if stat.Skipped != 1 { // only all(phony); gendir + stamp.out both rebuild
			t.Errorf("Skipped=%d; want 1 (only all). stamp.out skipped means a same-size/same-mtime content change in the directory output was missed (mtime/size reuse not bypassed for restat_content)", stat.Skipped)
		}
		// "11" incremented byte-wise becomes "22"; the rebuild must reflect it.
		readFileEq(t, filepath.Join(dir, "out/siso/stamp.out"), "22")
	}()
}
