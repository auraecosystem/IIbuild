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
// or rehearsed without pushing a tag, sending a CL, or bumping the version.
type execPlan struct {
	skipTag       bool   // do not create/push the siso/vX.Y.Z tag
	noUpload      bool   // make the local commits but do not upload (git cl / repo upload)
	skipBump      bool   // do not create the post-release version-bump CL
	gclientSync   bool   // run `gclient sync -D` on a chromium roll target before uploading
	androidScript string // android: the prebuilt-roll script (default ./upload_siso_prebuilts.sh)
}

// loggedRunner wraps execRunner, echoing each command to out before running it
// so an -execute run shows exactly what it does to the repos.
func loggedRunner(out io.Writer) cmdRunner {
	return func(ctx context.Context, name string, args ...string) (string, error) {
		fmt.Fprintf(out, "  $ %s %s\n", name, strings.Join(args, " "))
		return execRunner(ctx, name, args...)
	}
}

// executeRelease performs the release side effects: tag the build repo, roll
// each target, then bump the in-repo version for the next cycle. It refuses to
// run without a real bug or a version newer than the last release, so a misfire
// in the dry-run plan cannot become a backwards or unattributed release.
//
// Every step is idempotent: tags and branches are reused if a prior run created
// them, edits are skipped if already applied, and `git cl upload` updates the
// existing CL. So a run that fails partway (e.g. a roll upload needing a
// gclient sync) can be re-run after the fix without manual cleanup.
func executeRelease(ctx context.Context, run cmdRunner, out io.Writer, repo string, c candidate, bug string, targets []rollTarget, p execPlan) error {
	if bug == "" || bug == "TODO" {
		return fmt.Errorf("a real -bug id is required to execute (the roll commit references it)")
	}
	if cmp, err := compareVersions(c.Version, strings.TrimPrefix(c.PrevTag, "siso/")); err != nil || cmp <= 0 {
		return fmt.Errorf("refusing to execute: version %s is not newer than the last release %s", c.Version, c.PrevTag)
	}

	if p.skipTag {
		fmt.Fprint(out, "  (skip tag: -skip-tag)\n")
	} else if err := tagRelease(ctx, run, repo, c.Version, c.SHA, bug); err != nil {
		return err
	}

	if len(targets) > 0 && !p.noUpload && !p.gclientSync {
		fmt.Fprint(out, "  reminder: roll-target checkouts must be `gclient sync -D`'d (git cl upload's\n")
		fmt.Fprint(out, "            presubmit needs current sub-repos), or pass -gclient-sync.\n")
	}
	msg := rollCommitMessage(c, bug)
	for _, t := range targets {
		fmt.Fprintf(out, "  roll %s:\n", t.Name)
		roll := applyRoll
		if t.android() {
			roll = applyAndroidRoll
		}
		if err := roll(ctx, run, out, t, c, msg, p); err != nil {
			return err
		}
	}

	if p.skipBump {
		fmt.Fprint(out, "  (skip version bump: -skip-bump)\n")
	} else {
		fmt.Fprint(out, "  version bump:\n")
		if err := bumpVersion(ctx, run, out, repo, c.Version, p); err != nil {
			return err
		}
	}
	return nil
}

// tagRelease creates and pushes the siso/vX.Y.Z lightweight tag on sha. The
// build repo requires a push justification referencing the release bug.
//
// Tag creation is idempotent: if the tag already exists at sha (e.g. a prior
// run created it but the push failed) it is reused; if it exists at a different
// commit that is a hard error rather than silently moving the release.
func tagRelease(ctx context.Context, run cmdRunner, repo, version, sha, bug string) error {
	tag := "siso/" + version
	if existing, err := run(ctx, "git", "-C", repo, "rev-parse", "-q", "--verify", "refs/tags/"+tag); err == nil {
		if got := strings.TrimSpace(existing); got != sha {
			return fmt.Errorf("tag %s already exists at %s, want %s", tag, shortSHA(got), shortSHA(sha))
		}
	} else if _, err := run(ctx, "git", "-C", repo, "tag", tag, sha); err != nil {
		return fmt.Errorf("create tag %s: %w", tag, err)
	}
	justification := "push-justification=b/" + strings.TrimPrefix(bug, "b/")
	if _, err := run(ctx, "git", "-C", repo, "push", "-o", justification, "origin", tag); err != nil {
		return fmt.Errorf("push tag %s: %w", tag, err)
	}
	return nil
}

// branchExists reports whether a local branch exists in the checkout at dir.
func branchExists(ctx context.Context, run cmdRunner, dir, branch string) bool {
	_, err := run(ctx, "git", "-C", dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

// ensureOnBranch checks out branch, reusing it if a prior run already created it
// (so a re-run keeps that run's commit), otherwise creating it from origin/main.
func ensureOnBranch(ctx context.Context, run cmdRunner, out io.Writer, dir, branch string) error {
	if branchExists(ctx, run, dir, branch) {
		fmt.Fprintf(out, "  reusing existing branch %s\n", branch)
		_, err := run(ctx, "git", "-C", dir, "checkout", branch)
		return err
	}
	_, err := run(ctx, "git", "-C", dir, "checkout", "-b", branch, "origin/main")
	return err
}

// applyRoll rolls siso_version in one target: it ensures the roll branch exists,
// rewrites DEPS (skipping if already at sha from a prior run), commits only the
// DEPS file, and (unless noUpload) uploads the CL.
func applyRoll(ctx context.Context, run cmdRunner, out io.Writer, t rollTarget, c candidate, msg string, p execPlan) error {
	dir := filepath.Dir(t.DEPS)
	branch := rollBranch(c.Version)
	if err := ensureOnBranch(ctx, run, out, dir, branch); err != nil {
		return fmt.Errorf("%s: %w", t.Name, err)
	}

	data, err := os.ReadFile(t.DEPS)
	if err != nil {
		return fmt.Errorf("%s: %w", t.Name, err)
	}
	if revFromVar(sisoVersionRE.FindString(string(data))) == c.SHA {
		fmt.Fprintf(out, "  %s DEPS already at %s; skipping edit+commit\n", t.Name, shortSHA(c.SHA))
	} else {
		content, n := rewriteSisoVersion(string(data), c.SHA)
		if n != 1 {
			return fmt.Errorf("%s: expected 1 siso_version var in %s, changed %d", t.Name, t.DEPS, n)
		}
		if err := os.WriteFile(t.DEPS, []byte(content), 0o644); err != nil {
			return fmt.Errorf("%s: %w", t.Name, err)
		}
		fmt.Fprintf(out, "  edit %s (siso_version -> git_revision:%s)\n", t.DEPS, shortSHA(c.SHA))
		if _, err := run(ctx, "git", "-C", dir, "commit", "-m", msg, "--", filepath.Base(t.DEPS)); err != nil {
			return fmt.Errorf("%s: commit: %w", t.Name, err)
		}
	}
	if p.noUpload {
		fmt.Fprintf(out, "  (skip upload: -no-upload; commit on branch %s)\n", branch)
		return nil
	}
	if p.gclientSync {
		if gclientCheckout(dir) {
			fmt.Fprintf(out, "  gclient sync -D (may take several minutes) ...\n")
			if _, err := run(ctx, "sh", "-c", "cd '"+dir+"' && gclient sync -D"); err != nil {
				return fmt.Errorf("%s: gclient sync: %w", t.Name, err)
			}
		} else {
			fmt.Fprintf(out, "  (%s is not a gclient checkout; skipping gclient sync)\n", t.Name)
		}
	}
	if _, err := run(ctx, "git", "-C", dir, "cl", "upload", "-f"); err != nil {
		return fmt.Errorf("%s: cl upload: %w", t.Name, err)
	}
	return nil
}

// gclientCheckout reports whether dir is inside a gclient checkout (a .gclient
// file exists at dir or an ancestor). AOSP (repo) checkouts are not, so the
// gclient sync step is skipped for them.
func gclientCheckout(dir string) bool {
	for d := dir; ; {
		if _, err := os.Stat(filepath.Join(d, ".gclient")); err == nil {
			return true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return false
		}
		d = parent
	}
}

// applyAndroidRoll rolls siso into the android (repo) checkout. android does not
// pin siso in DEPS; it runs a prebuilt-roll script and uploads via repo:
//
//	repo start <branch> .
//	<script> <sha>          (e.g. ./upload_siso_prebuilts.sh, updates the prebuilt)
//	git commit -am <msg>
//	repo upload .
//
// repo and the script have no -C flag, so they run from the project dir via sh.
// This path is unverified against a real android checkout; the script name
// (-android-script), the commit message format, and repo upload's prompts may
// need adjusting after a real run.
func applyAndroidRoll(ctx context.Context, run cmdRunner, out io.Writer, t rollTarget, c candidate, msg string, p execPlan) error {
	dir := t.Dir
	branch := rollBranch(c.Version)
	script := p.androidScript
	if script == "" {
		script = "./upload_siso_prebuilts.sh"
	}
	inDir := func(cmd string) error {
		_, err := run(ctx, "sh", "-c", "cd '"+dir+"' && "+cmd)
		return err
	}
	if err := inDir("repo start " + branch + " ."); err != nil {
		return fmt.Errorf("android: repo start: %w", err)
	}
	fmt.Fprintf(out, "  %s %s\n", script, shortSHA(c.SHA))
	if err := inDir(script + " " + c.SHA); err != nil {
		return fmt.Errorf("android: %s: %w", script, err)
	}
	if _, err := run(ctx, "git", "-C", dir, "commit", "-am", msg); err != nil {
		return fmt.Errorf("android: commit: %w", err)
	}
	if p.noUpload {
		fmt.Fprintf(out, "  (skip upload: -no-upload; commit on branch %s)\n", branch)
		return nil
	}
	if err := inDir("repo upload ."); err != nil {
		return fmt.Errorf("android: repo upload: %w", err)
	}
	return nil
}

// bumpVersion opens the next development cycle by editing the versionID in
// siso/main.go to the next patch version and uploading that as a CL on the
// build repo. Idempotent: reuses the bump branch and skips the commit if the
// version string is already advanced.
func bumpVersion(ctx context.Context, run cmdRunner, out io.Writer, repo, candidateVersion string, p execPlan) error {
	next, err := nextPatchVersion(candidateVersion)
	if err != nil {
		return fmt.Errorf("version bump: %w", err)
	}
	branch := "siso-version-bump-" + strings.TrimPrefix(next, "v")
	if err := ensureOnBranch(ctx, run, out, repo, branch); err != nil {
		return fmt.Errorf("version bump: %w", err)
	}

	mainGo := filepath.Join(repo, "siso", "main.go")
	data, err := os.ReadFile(mainGo)
	if err != nil {
		return fmt.Errorf("version bump: %w", err)
	}
	cur := ""
	if m := versionIDRE.FindStringSubmatch(string(data)); m != nil {
		cur = m[1]
	}
	if cur == next {
		fmt.Fprintf(out, "  versionID already %s; skipping bump commit\n", next)
	} else {
		content, n := bumpVersionString(string(data), next)
		if n != 1 {
			return fmt.Errorf("version bump: expected 1 versionID in siso/main.go, found %d", n)
		}
		if err := os.WriteFile(mainGo, []byte(content), 0o644); err != nil {
			return fmt.Errorf("version bump: %w", err)
		}
		fmt.Fprintf(out, "  bump siso/main.go versionID %s -> %s\n", cur, next)
		if _, err := run(ctx, "git", "-C", repo, "commit", "-m", "siso: update version string to "+next, "--", "siso/main.go"); err != nil {
			return fmt.Errorf("version bump commit: %w", err)
		}
	}
	if p.noUpload {
		fmt.Fprintf(out, "  (skip upload: -no-upload; bump commit on branch %s)\n", branch)
		return nil
	}
	if _, err := run(ctx, "git", "-C", repo, "cl", "upload", "-f"); err != nil {
		return fmt.Errorf("version bump cl upload: %w", err)
	}
	return nil
}
