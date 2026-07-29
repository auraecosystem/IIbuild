// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"go.chromium.org/build/hashigo/digest"
	"go.chromium.org/build/siso/blob"
	sisopath "go.chromium.org/build/siso/path"
	"go.chromium.org/build/siso/reapi/merkletree"
)

// synthGitQueries are the commit-metadata queries the synthetic .git
// must answer with the same output as the real repo. They cover what
// build actions like ANGLE's commit_id.py run.
var synthGitQueries = [][]string{
	{"rev-parse", "HEAD"},
	{"rev-parse", "--short=12", "HEAD"},
	{"show", "-s", "--format=%ci", "HEAD"},
	{"rev-list", "HEAD", "--count"},
}

func runGit(dir string, env []string, args ...string) (string, error) {
	out, err := runGitRaw(dir, env, args...)
	return strings.TrimSpace(string(out)), err
}

func runGitRaw(dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	var out, errbuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errbuf
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, errbuf.String())
	}
	return out.Bytes(), nil
}

// synthGitEntries builds a minimal synthetic .git directory for the
// repo at <root>/<repoPath> and returns its files as merkletree
// entries under <repoPath>/.git/. The synthetic repo answers the
// synthGitQueries with the same output as the real repo while staying
// a few MB instead of the full .git:
//   - HEAD, a ref file and a minimal config make it a valid git dir,
//   - a commit-graph covering the reachable history serves rev-list
//     without any pack data,
//   - the HEAD commit object, the root trees of HEAD and its parents,
//     and the tree objects changed between them serve rev-parse and
//     show (which walks the parent diff even with -s).
//
// The result is verified against the real repo before it is returned.
func synthGitEntries(root, repoPath string) ([]merkletree.Entry, error) {
	repo := filepath.Join(root, repoPath)
	head, err := runGit(repo, nil, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	objectsDir, err := runGit(repo, nil, "rev-parse", "--git-path", "objects")
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(objectsDir) {
		objectsDir = filepath.Join(repo, objectsDir)
	}

	tmp, err := os.MkdirTemp("", "sitc-synthgit-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	synth := filepath.Join(tmp, "git")
	for _, d := range []string{"refs/heads", "objects/info"} {
		if err := os.MkdirAll(filepath.Join(synth, d), 0755); err != nil {
			return nil, err
		}
	}
	files := map[string]string{
		"HEAD":            "ref: refs/heads/main\n",
		"refs/heads/main": head + "\n",
		"config":          "[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(synth, name), []byte(content), 0644); err != nil {
			return nil, err
		}
	}

	// Write a commit-graph for the reachable history into the synthetic
	// repo. The real object store is visible through an alternates file
	// during the write only; rev-list then walks the graph without
	// reading any objects.
	alternates := filepath.Join(synth, "objects", "info", "alternates")
	if err := os.WriteFile(alternates, []byte(objectsDir+"\n"), 0644); err != nil {
		return nil, err
	}
	if _, err := runGit(repo, []string{"GIT_DIR=" + synth}, "commit-graph", "write", "--reachable"); err != nil {
		return nil, err
	}

	// Collect the objects that rev-parse and show need.
	objs := map[string]string{head: "commit"}
	addTree := func(rev string) error {
		oid, err := runGit(repo, nil, "rev-parse", rev+"^{tree}")
		if err != nil {
			return err
		}
		objs[oid] = "tree"
		return nil
	}
	if err := addTree(head); err != nil {
		return nil, err
	}
	parentsLine, err := runGit(repo, nil, "rev-list", "--parents", "-n", "1", head)
	if err != nil {
		return nil, err
	}
	for _, parent := range strings.Fields(parentsLine)[1:] {
		// show peels parent commits to their trees via the commit
		// buffer, so the parent objects must be present as well.
		objs[parent] = "commit"
		if err := addTree(parent); err != nil {
			return nil, err
		}
		diff, err := runGit(repo, nil, "diff-tree", "-t", "-r", parent, head)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(diff) {
			if !strings.HasPrefix(line, ":") {
				continue
			}
			meta, _, ok := strings.Cut(line[1:], "\t")
			if !ok {
				continue
			}
			f := strings.Fields(meta)
			if len(f) < 4 {
				continue
			}
			for _, i := range []int{0, 1} {
				// mode f[i], oid f[i+2]: only tree objects; the diff
				// never reads blob contents.
				if f[i] == "040000" && !strings.HasPrefix(f[i+2], "0000000") {
					objs[f[i+2]] = "tree"
				}
			}
		}
	}
	for oid, typ := range objs {
		raw, err := runGitRaw(repo, nil, "cat-file", typ, oid)
		if err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		zw := zlib.NewWriter(&buf)
		fmt.Fprintf(zw, "%s %d\x00", typ, len(raw))
		zw.Write(raw)
		if err := zw.Close(); err != nil {
			return nil, err
		}
		dir := filepath.Join(synth, "objects", oid[:2])
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, oid[2:]), buf.Bytes(), 0444); err != nil {
			return nil, err
		}
	}

	// Drop the alternates so the verification below only sees the
	// synthetic object store.
	if err := os.Remove(alternates); err != nil {
		return nil, err
	}
	for _, q := range synthGitQueries {
		want, err := runGit(repo, nil, q...)
		if err != nil {
			return nil, err
		}
		got, err := runGit(tmp, []string{"GIT_DIR=" + synth, "GIT_WORK_TREE=" + repo}, q...)
		if err != nil {
			return nil, fmt.Errorf("synthetic .git for %s failed verification (use -keep_git=%s instead): git %s: %w", repoPath, repoPath, strings.Join(q, " "), err)
		}
		if got != want {
			return nil, fmt.Errorf("synthetic .git for %s failed verification (use -keep_git=%s instead): git %s = %q; want %q", repoPath, repoPath, strings.Join(q, " "), got, want)
		}
	}

	var entries []merkletree.Entry
	err = filepath.WalkDir(synth, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(synth, p)
		if err != nil {
			return err
		}
		name := repoPath + "/.git/" + filepath.ToSlash(rel)
		entries = append(entries, merkletree.Entry{
			Name: sisopath.Path(name),
			Data: blob.FromBytes(digest.SHA256, name, b),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}
