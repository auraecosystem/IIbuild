// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// sisoVersionRE matches the siso_version DEPS var, capturing the text around
// the git revision so only the hash is rewritten and formatting is preserved.
var sisoVersionRE = regexp.MustCompile(`('siso_version':\s*'git_revision:)[0-9a-f]+(')`)

// depsRevRE extracts the pinned git revision from a siso_version DEPS line.
var depsRevRE = regexp.MustCompile(`git_revision:([0-9a-f]+)`)

// revFromVar returns the git revision pinned in a siso_version DEPS line.
func revFromVar(s string) string {
	if m := depsRevRE.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// rollTarget is a checkout whose DEPS pins siso via the siso_version var.
type rollTarget struct {
	Name string // "chromium", "android"
	DEPS string // absolute path to the DEPS file
}

// rewriteSisoVersion rewrites the git_revision in the siso_version var to sha,
// returning the new content and how many siso_version vars it changed. Callers
// require that count to be exactly one, so a malformed or moved DEPS is a hard
// error rather than a silent no-op.
func rewriteSisoVersion(content, sha string) (string, int) {
	n := len(sisoVersionRE.FindAllStringIndex(content, -1))
	return sisoVersionRE.ReplaceAllString(content, "${1}"+sha+"${2}"), n
}

// rollPlan computes the siso_version change for a target, reading DEPS from
// origin/main (what -execute rolls from, so the dry-run preview matches). It
// returns the old and new var text for display, erroring if origin/main is
// unreadable or the var is not present exactly once.
func rollPlan(ctx context.Context, run cmdRunner, t rollTarget, sha string) (oldVar, newVar string, err error) {
	content, err := depsAtOriginMain(ctx, run, t)
	if err != nil {
		return "", "", err
	}
	if n := len(sisoVersionRE.FindAllString(content, -1)); n != 1 {
		return "", "", fmt.Errorf("expected 1 siso_version var in %s, found %d", t.DEPS, n)
	}
	oldVar = sisoVersionRE.FindString(content)
	newVar = sisoVersionRE.ReplaceAllString(oldVar, "${1}"+sha+"${2}")
	return oldVar, newVar, nil
}

// depsAtOriginMain returns the target's DEPS content at origin/main, resolving
// the file's path relative to the repo root so it works whether DEPS sits at
// the root or in a subdirectory.
func depsAtOriginMain(ctx context.Context, run cmdRunner, t rollTarget) (string, error) {
	dir := filepath.Dir(t.DEPS)
	prefix, err := run(ctx, "git", "-C", dir, "rev-parse", "--show-prefix")
	if err != nil {
		return "", err
	}
	rel := strings.TrimSpace(prefix) + filepath.Base(t.DEPS)
	return run(ctx, "git", "-C", dir, "show", "origin/main:"+rel)
}

// depsPath resolves a -chromium/-android flag to a DEPS file: a path already
// ending in DEPS is used as-is, otherwise DEPS is appended to the directory.
func depsPath(p string) string {
	if filepath.Base(p) == "DEPS" {
		return p
	}
	return filepath.Join(p, "DEPS")
}

// rollTargets builds the roll targets from the checkout paths given on the
// command line. Either may be empty.
func rollTargets(chromium, android string) []rollTarget {
	var ts []rollTarget
	if chromium != "" {
		ts = append(ts, rollTarget{Name: "chromium", DEPS: depsPath(chromium)})
	}
	if android != "" {
		ts = append(ts, rollTarget{Name: "android", DEPS: depsPath(android)})
	}
	return ts
}

// rollBranch is the working branch name for a roll CL.
func rollBranch(version string) string {
	return "siso-roll-" + strings.TrimPrefix(version, "v")
}

// rollCommands lists the git steps to land the roll in a target checkout. They
// are printed for the human to run (or for a future -upload mode to execute);
// the roll commit message comes from rollCommitMessage.
func rollCommands(t rollTarget, version string) []string {
	dir := filepath.Dir(t.DEPS)
	branch := rollBranch(version)
	return []string{
		fmt.Sprintf("git -C %s checkout -b %s origin/main", dir, branch),
		fmt.Sprintf("# apply the siso_version change above to %s", t.DEPS),
		fmt.Sprintf("git -C %s commit -a -F <roll-message>", dir),
		fmt.Sprintf("git -C %s cl upload", dir),
	}
}
