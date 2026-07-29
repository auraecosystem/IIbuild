// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitTestRepo creates a repo with a few commits, including subdirectory
// changes and a merge, so the synthetic .git needs tree objects beyond
// the root trees.
func gitTestRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
			"GIT_AUTHOR_DATE=2026-01-02T03:04:05+09:00",
			"GIT_COMMITTER_DATE=2026-01-02T03:04:05+09:00")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, content string) {
		t.Helper()
		fname := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(fname), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fname, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write("a.txt", "a\n")
	write("sub/dir/b.txt", "b\n")
	git("add", ".")
	git("commit", "-q", "-m", "one")
	write("sub/dir/b.txt", "b2\n")
	git("add", ".")
	git("commit", "-q", "-m", "two")
	git("checkout", "-q", "-b", "side", "HEAD~1")
	write("side.txt", "s\n")
	git("add", ".")
	git("commit", "-q", "-m", "side")
	git("checkout", "-q", "main")
	git("merge", "-q", "--no-ff", "-m", "merge", "side")
	return dir
}

func gitQuery(t *testing.T, gitDir, workTree string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_DIR="+gitDir)
	if workTree != "" {
		cmd.Env = append(cmd.Env, "GIT_WORK_TREE="+workTree)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestSynthGitEntries(t *testing.T) {
	repo := gitTestRepo(t)
	root := filepath.Dir(repo)
	repoPath := filepath.Base(repo)

	entries, err := synthGitEntries(root, repoPath)
	if err != nil {
		t.Fatalf("synthGitEntries: %v", err)
	}

	// Materialize the entries and compare git query results against the
	// real repo.
	out := t.TempDir()
	for _, e := range entries {
		if !strings.HasPrefix(string(e.Name), repoPath+"/.git/") {
			t.Errorf("entry %q not under %s/.git/", e.Name, repoPath)
		}
		fname := filepath.Join(out, string(e.Name))
		if err := os.MkdirAll(filepath.Dir(fname), 0755); err != nil {
			t.Fatal(err)
		}
		b, err := e.Data.Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		data := make([]byte, e.Data.Digest().SizeBytes)
		if _, err := b.Read(data); err != nil && err.Error() != "EOF" {
			t.Fatal(err)
		}
		b.Close()
		if err := os.WriteFile(fname, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	synthDir := filepath.Join(out, repoPath, ".git")
	for _, q := range [][]string{
		{"rev-parse", "HEAD"},
		{"rev-parse", "--short=12", "HEAD"},
		{"show", "-s", "--format=%ci", "HEAD"},
		{"rev-list", "HEAD", "--count"},
	} {
		got := gitQuery(t, synthDir, filepath.Join(out, repoPath), q...)
		want := gitQuery(t, filepath.Join(repo, ".git"), repo, q...)
		if got != want {
			t.Errorf("git %v = %q; want %q", q, got, want)
		}
	}
}
