// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// recorder is a cmdRunner that records the commands it was asked to run and
// (mostly) succeeds, so executor tests assert the command sequence without
// touching real repos or gerrit. It reports the release tag as not yet existing
// so tagRelease takes the create-then-push path.
type recorder struct{ cmds []string }

func (r *recorder) run(_ context.Context, name string, args ...string) (string, error) {
	r.cmds = append(r.cmds, name+" "+strings.Join(args, " "))
	if strings.Contains(strings.Join(args, " "), "--verify") {
		return "", fmt.Errorf("not found")
	}
	return "", nil
}

func (r *recorder) has(prefix string) bool {
	for _, c := range r.cmds {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func tempDEPS(t *testing.T) string {
	t.Helper()
	deps := filepath.Join(t.TempDir(), "DEPS")
	if err := os.WriteFile(deps, []byte(depsSnippet), 0o644); err != nil {
		t.Fatal(err)
	}
	return deps
}

func newerCandidate(deps string) (candidate, []rollTarget) {
	c := candidate{
		SHA:       "87bad442ede1c60700dfabef5862c4a584621734",
		Version:   "v1.5.18",
		PrevTag:   "siso/v1.5.17",
		Changelog: "87bad442 siso: a change",
	}
	return c, []rollTarget{{Name: "chromium", DEPS: deps}}
}

func TestExecuteReleaseFull(t *testing.T) {
	deps := tempDEPS(t)
	c, targets := newerCandidate(deps)
	dir := filepath.Dir(deps)
	r := &recorder{}

	if err := executeRelease(context.Background(), r.run, io.Discard, "/build", c, "493039424", targets, execPlan{}); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"git -C /build tag siso/v1.5.18 " + c.SHA,
		"git -C /build push -o push-justification=b/493039424 origin siso/v1.5.18",
		"git -C " + dir + " checkout -b siso-roll-1.5.18 origin/main",
		"git -C " + dir + " commit -a -m siso: update to version 1.5.18",
		"git -C " + dir + " cl upload -f",
	} {
		if !r.has(want) {
			t.Errorf("missing command:\n  want prefix: %q\n  got: %v", want, r.cmds)
		}
	}

	got, err := os.ReadFile(deps)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "git_revision:"+c.SHA) {
		t.Errorf("DEPS not rewritten:\n%s", got)
	}
}

func TestExecuteReleaseSkipTagNoUpload(t *testing.T) {
	deps := tempDEPS(t)
	c, targets := newerCandidate(deps)
	r := &recorder{}

	if err := executeRelease(context.Background(), r.run, io.Discard, "/build", c, "493039424", targets, execPlan{skipTag: true, noUpload: true}); err != nil {
		t.Fatal(err)
	}
	if r.has("git -C /build tag") || r.has("git -C /build push") {
		t.Errorf("-skip-tag should not tag/push: %v", r.cmds)
	}
	if r.has("git -C " + filepath.Dir(deps) + " cl upload") {
		t.Errorf("-no-upload should not upload: %v", r.cmds)
	}
	if !r.has("git -C " + filepath.Dir(deps) + " commit") {
		t.Errorf("-no-upload should still commit: %v", r.cmds)
	}
}

func TestExecuteReleaseGuards(t *testing.T) {
	deps := tempDEPS(t)
	c, targets := newerCandidate(deps)
	r := &recorder{}

	// No real bug.
	if err := executeRelease(context.Background(), r.run, io.Discard, "/build", c, "", targets, execPlan{}); err == nil {
		t.Error("empty bug should be refused")
	}
	if err := executeRelease(context.Background(), r.run, io.Discard, "/build", c, "TODO", targets, execPlan{}); err == nil {
		t.Error("TODO bug should be refused")
	}

	// Backwards version.
	back := c
	back.Version = "v1.5.14"
	if err := executeRelease(context.Background(), r.run, io.Discard, "/build", back, "493039424", targets, execPlan{}); err == nil {
		t.Error("non-newer version should be refused")
	}
	if len(r.cmds) != 0 {
		t.Errorf("guards must run before any command, got: %v", r.cmds)
	}
}
