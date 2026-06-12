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
)

// execPlan narrows what executeRelease actually does, so a roll can be tested
// without pushing a tag or sending a CL to gerrit.
type execPlan struct {
	skipTag  bool // do not create/push the siso/vX.Y.Z tag
	noUpload bool // make the local roll commit but do not `git cl upload`
}

// loggedRunner wraps execRunner, echoing each command to out before running it
// so an -execute run shows exactly what it does to the repos.
func loggedRunner(out io.Writer) cmdRunner {
	return func(ctx context.Context, name string, args ...string) (string, error) {
		fmt.Fprintf(out, "  $ %s %s\n", name, strings.Join(args, " "))
		return execRunner(ctx, name, args...)
	}
}

// executeRelease performs the release side effects: tag the build repo, then
// roll each target (branch, edit DEPS, commit, upload). It refuses to run
// without a real bug or a version newer than the last release, so a misfire in
// the dry-run plan cannot become a backwards or unattributed release.
func executeRelease(ctx context.Context, run cmdRunner, out io.Writer, repo string, c candidate, bug string, targets []rollTarget, p execPlan) error {
	if bug == "" || bug == "TODO" {
		return fmt.Errorf("a real -bug id is required to execute (the roll commit references it)")
	}
	if cmp, err := compareVersions(c.Version, strings.TrimPrefix(c.PrevTag, "siso/")); err != nil || cmp <= 0 {
		return fmt.Errorf("refusing to execute: version %s is not newer than the last release %s", c.Version, c.PrevTag)
	}

	if p.skipTag {
		fmt.Fprintf(out, "  (skip tag: -skip-tag)\n")
	} else if err := tagRelease(ctx, run, repo, c.Version, c.SHA); err != nil {
		return err
	}

	msg := rollCommitMessage(c, bug)
	for _, t := range targets {
		fmt.Fprintf(out, "  roll %s:\n", t.Name)
		if err := applyRoll(ctx, run, out, t, c, msg, p); err != nil {
			return err
		}
	}
	return nil
}

// tagRelease creates and pushes the siso/vX.Y.Z lightweight tag on sha. It
// fails loudly if the tag already exists, which signals a partially-done
// release rather than silently moving it.
func tagRelease(ctx context.Context, run cmdRunner, repo, version, sha string) error {
	tag := "siso/" + version
	if _, err := run(ctx, "git", "-C", repo, "tag", tag, sha); err != nil {
		return fmt.Errorf("create tag %s: %w", tag, err)
	}
	if _, err := run(ctx, "git", "-C", repo, "push", "origin", tag); err != nil {
		return fmt.Errorf("push tag %s: %w", tag, err)
	}
	return nil
}

// applyRoll creates the roll branch, rewrites the DEPS siso_version, commits
// with msg, and (unless noUpload) uploads the CL for one target.
func applyRoll(ctx context.Context, run cmdRunner, out io.Writer, t rollTarget, c candidate, msg string, p execPlan) error {
	dir := filepath.Dir(t.DEPS)
	branch := rollBranch(c.Version)
	if _, err := run(ctx, "git", "-C", dir, "checkout", "-b", branch, "origin/main"); err != nil {
		return fmt.Errorf("%s: create branch: %w", t.Name, err)
	}

	data, err := os.ReadFile(t.DEPS)
	if err != nil {
		return fmt.Errorf("%s: %w", t.Name, err)
	}
	content, n := rewriteSisoVersion(string(data), c.SHA)
	if n != 1 {
		return fmt.Errorf("%s: expected 1 siso_version var in %s, changed %d", t.Name, t.DEPS, n)
	}
	if err := os.WriteFile(t.DEPS, []byte(content), 0o644); err != nil {
		return fmt.Errorf("%s: %w", t.Name, err)
	}
	fmt.Fprintf(out, "  edit %s (siso_version -> git_revision:%s)\n", t.DEPS, c.SHA[:12])

	if _, err := run(ctx, "git", "-C", dir, "commit", "-a", "-m", msg); err != nil {
		return fmt.Errorf("%s: commit: %w", t.Name, err)
	}
	if p.noUpload {
		fmt.Fprintf(out, "  (skip upload: -no-upload; commit is on branch %s)\n", branch)
		return nil
	}
	if _, err := run(ctx, "git", "-C", dir, "cl", "upload", "-f"); err != nil {
		return fmt.Errorf("%s: cl upload: %w", t.Name, err)
	}
	return nil
}
