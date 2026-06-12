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

// tempRepo makes a build-repo dir with a siso/main.go carrying versionID, for
// tests that exercise the version bump (which reads/writes that file).
func tempRepo(t *testing.T, versionID string) string {
	t.Helper()
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "siso"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := "package main\n\nconst versionID = \"" + versionID + "\"\nconst versionStr = \"siso \" + versionID\n"
	if err := os.WriteFile(filepath.Join(repo, "siso", "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestExecuteReleaseFull(t *testing.T) {
	repo := tempRepo(t, "v1.5.18")
	deps := tempDEPS(t)
	c, targets := newerCandidate(deps)
	dir := filepath.Dir(deps)
	r := &recorder{}

	if err := executeRelease(context.Background(), r.run, io.Discard, repo, c, "493039424", targets, execPlan{}); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"git -C " + repo + " tag siso/v1.5.18 " + c.SHA,
		"git -C " + repo + " push -o push-justification=b/493039424 origin siso/v1.5.18",
		"git -C " + dir + " checkout -b siso-roll-1.5.18 origin/main",
		"git -C " + dir + " commit -m siso: update to version 1.5.18",
		"git -C " + dir + " cl upload -f",
		"git -C " + repo + " checkout -b siso-version-bump-1.5.19 origin/main",
		"git -C " + repo + " commit -m siso: update version string to v1.5.19",
		"git -C " + repo + " cl upload -f",
	} {
		if !r.has(want) {
			t.Errorf("missing command:\n  want prefix: %q\n  got: %v", want, r.cmds)
		}
	}

	if got, _ := os.ReadFile(deps); !strings.Contains(string(got), "git_revision:"+c.SHA) {
		t.Errorf("DEPS not rewritten:\n%s", got)
	}
	if got, _ := os.ReadFile(filepath.Join(repo, "siso", "main.go")); !strings.Contains(string(got), `versionID = "v1.5.19"`) {
		t.Errorf("versionID not bumped to v1.5.19:\n%s", got)
	}
}

func TestExecuteReleaseSkipTagNoUpload(t *testing.T) {
	repo := tempRepo(t, "v1.5.18")
	deps := tempDEPS(t)
	c, targets := newerCandidate(deps)
	r := &recorder{}

	if err := executeRelease(context.Background(), r.run, io.Discard, repo, c, "493039424", targets, execPlan{skipTag: true, noUpload: true}); err != nil {
		t.Fatal(err)
	}
	if r.has("git -C "+repo+" tag") || r.has("git -C "+repo+" push") {
		t.Errorf("-skip-tag should not tag/push: %v", r.cmds)
	}
	if r.has("git -C "+filepath.Dir(deps)+" cl upload") || r.has("git -C "+repo+" cl upload") {
		t.Errorf("-no-upload should not upload anywhere: %v", r.cmds)
	}
	if !r.has("git -C " + filepath.Dir(deps) + " commit") {
		t.Errorf("-no-upload should still make the roll commit: %v", r.cmds)
	}
}

func TestBumpVersion(t *testing.T) {
	repo := tempRepo(t, "v1.5.20")
	r := &recorder{}
	if err := bumpVersion(context.Background(), r.run, io.Discard, repo, "v1.5.20", execPlan{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"git -C " + repo + " checkout -b siso-version-bump-1.5.21 origin/main",
		"git -C " + repo + " commit -m siso: update version string to v1.5.21",
		"git -C " + repo + " cl upload -f",
	} {
		if !r.has(want) {
			t.Errorf("missing %q in %v", want, r.cmds)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(repo, "siso", "main.go")); !strings.Contains(string(got), `versionID = "v1.5.21"`) {
		t.Errorf("versionID not bumped:\n%s", got)
	}
}

func TestBumpVersionAlreadyAdvanced(t *testing.T) {
	repo := tempRepo(t, "v1.5.21") // already at the next version
	r := &recorder{}
	if err := bumpVersion(context.Background(), r.run, io.Discard, repo, "v1.5.20", execPlan{}); err != nil {
		t.Fatal(err)
	}
	if r.has("git -C " + repo + " commit") {
		t.Errorf("should skip the bump commit when versionID is already advanced: %v", r.cmds)
	}
}

func TestApplyRollGclientSync(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gclient"), []byte("solutions=[]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deps := filepath.Join(dir, "DEPS")
	if err := os.WriteFile(deps, []byte(depsSnippet), 0o644); err != nil {
		t.Fatal(err)
	}
	c := candidate{SHA: "87bad442ede1c60700dfabef5862c4a584621734", Version: "v1.5.18", PrevTag: "siso/v1.5.17", Changelog: "x"}
	r := &recorder{}
	if err := applyRoll(context.Background(), r.run, io.Discard, rollTarget{Name: "chromium", DEPS: deps}, c, "msg", execPlan{gclientSync: true}); err != nil {
		t.Fatal(err)
	}
	if !r.has("sh -c cd '" + dir + "' && gclient sync -D") {
		t.Errorf("gclient sync not run on a gclient checkout: %v", r.cmds)
	}
}

func TestApplyRollGclientSyncSkippedWhenNotGclient(t *testing.T) {
	dir := t.TempDir() // no .gclient
	deps := filepath.Join(dir, "DEPS")
	if err := os.WriteFile(deps, []byte(depsSnippet), 0o644); err != nil {
		t.Fatal(err)
	}
	c := candidate{SHA: "87bad442ede1c60700dfabef5862c4a584621734", Version: "v1.5.18", PrevTag: "siso/v1.5.17", Changelog: "x"}
	r := &recorder{}
	if err := applyRoll(context.Background(), r.run, io.Discard, rollTarget{Name: "android", DEPS: deps}, c, "msg", execPlan{gclientSync: true}); err != nil {
		t.Fatal(err)
	}
	if r.has("sh -c") {
		t.Errorf("must not gclient sync a non-gclient checkout: %v", r.cmds)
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

func TestApplyAndroidRoll(t *testing.T) {
	dir := "/aosp/prebuilts/siso"
	c := candidate{SHA: "87bad442ede1c60700dfabef5862c4a584621734", Version: "v1.5.20", PrevTag: "siso/v1.5.19", Changelog: "x"}
	r := &recorder{}
	p := execPlan{androidScript: "./upload_siso_prebuilts.sh"}
	if err := applyAndroidRoll(context.Background(), r.run, io.Discard, rollTarget{Name: "android", Dir: dir}, c, "msg", p); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"sh -c cd '" + dir + "' && repo start siso-roll-1.5.20 .",
		"sh -c cd '" + dir + "' && ./upload_siso_prebuilts.sh " + c.SHA,
		"git -C " + dir + " commit -am msg",
		"sh -c cd '" + dir + "' && repo upload .",
	} {
		if !r.has(want) {
			t.Errorf("missing %q in %v", want, r.cmds)
		}
	}
}

func TestApplyAndroidRollNoUpload(t *testing.T) {
	dir := "/aosp/x"
	c := candidate{SHA: "abc", Version: "v1.5.20"}
	r := &recorder{}
	if err := applyAndroidRoll(context.Background(), r.run, io.Discard, rollTarget{Name: "android", Dir: dir}, c, "m", execPlan{noUpload: true}); err != nil {
		t.Fatal(err)
	}
	if r.has("sh -c cd '" + dir + "' && repo upload .") {
		t.Errorf("-no-upload should not repo upload: %v", r.cmds)
	}
	if !r.has("git -C " + dir + " commit") {
		t.Errorf("should still make the local commit: %v", r.cmds)
	}
}
