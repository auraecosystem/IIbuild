// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// cmdRunner executes name with args and returns its stdout. It is a function
// type so tests can substitute recorded git/bb output for real processes.
type cmdRunner func(ctx context.Context, name string, args ...string) (string, error)

// execRunner runs the command for real.
func execRunner(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// versionIDRE matches the release version declared in siso/main.go, e.g.
//
//	const versionID = "v1.5.18"
var versionIDRE = regexp.MustCompile(`(?m)^const versionID = "(v\d+\.\d+\.\d+)"`)

// candidate is the commit chosen for release and everything derived from it.
// Every field follows from SHA, so a release has exactly one human input.
type candidate struct {
	SHA       string // full 40-char commit hash
	Subject   string // commit subject, for display only
	Version   string // versionID read from siso/main.go at SHA, e.g. "v1.5.18"
	PrevTag   string // previous release tag, e.g. "siso/v1.5.17"
	Changelog string // `git log --oneline PrevTag..SHA -- siso`, trimmed
}

// resolveCommit turns any git ref into a full SHA and its subject line.
func resolveCommit(ctx context.Context, run cmdRunner, repo, ref string) (sha, subject string, err error) {
	out, err := run(ctx, "git", "-C", repo, "rev-parse", ref)
	if err != nil {
		return "", "", err
	}
	sha = strings.TrimSpace(out)
	out, err = run(ctx, "git", "-C", repo, "log", "-1", "--format=%s", sha)
	if err != nil {
		return "", "", err
	}
	return sha, strings.TrimSpace(out), nil
}

// readVersionID returns the versionID constant from siso/main.go at sha.
func readVersionID(ctx context.Context, run cmdRunner, repo, sha string) (string, error) {
	out, err := run(ctx, "git", "-C", repo, "show", sha+":siso/main.go")
	if err != nil {
		return "", err
	}
	m := versionIDRE.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("versionID constant not found in siso/main.go at %s", sha)
	}
	return m[1], nil
}

// latestReleaseTag returns the newest siso/v* tag by version order, skipping
// the candidate's own version tag. That tag, if present, is the one this
// release creates (e.g. a local tag left by a prior run whose push failed), not
// a prior release; counting it would make the previous release and the
// version-newer guard wrong.
func latestReleaseTag(ctx context.Context, run cmdRunner, repo, candidateVersion string) (string, error) {
	out, err := run(ctx, "git", "-C", repo, "tag", "--list", "siso/v*", "--sort=-version:refname")
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(out, "\n") {
		tag := strings.TrimSpace(line)
		if tag == "" || strings.TrimPrefix(tag, "siso/") == candidateVersion {
			continue
		}
		return tag, nil
	}
	return "", fmt.Errorf("no prior siso/v* tag (other than %s) in %s", candidateVersion, repo)
}

// changelog returns the one-line log of siso/ commits in (prevTag, sha]. The
// pathspec is anchored with :(top) so it filters the repo-root siso/ directory
// regardless of whether repo points at the build root or the siso/ subdir.
func changelog(ctx context.Context, run cmdRunner, repo, prevTag, sha string) (string, error) {
	out, err := run(ctx, "git", "-C", repo, "log", "--oneline", prevTag+".."+sha, "--", ":(top)siso")
	if err != nil {
		return "", err
	}
	return strings.TrimRight(out, "\n"), nil
}

// changelogBlock renders the "% git log ..." invocation and the changelog it
// produced. It is shared verbatim by the roll commit message and the release
// bug so the two stay identical.
func changelogBlock(c candidate) string {
	var b strings.Builder
	b.WriteString("% git log --oneline \\\n")
	fmt.Fprintf(&b, " %s..%s siso\n", c.PrevTag, c.SHA)
	b.WriteString(c.Changelog)
	return b.String()
}

// rollCommitMessage renders the chromium/android DEPS roll commit message in
// the exact format the team ships (title + the git-log invocation that
// produced the changelog + the changelog + the Bug: trailer).
func rollCommitMessage(c candidate, bug string) string {
	if bug == "" {
		bug = "TODO"
	}
	return fmt.Sprintf("siso: update to version %s\n\n%s\n\nBug: %s\n",
		strings.TrimPrefix(c.Version, "v"), changelogBlock(c), bug)
}

// parseVersion splits a vMAJOR.MINOR.PATCH string into its components. A
// leading "v" is optional so callers can pass either a tag suffix or a raw
// version.
func parseVersion(v string) (major, minor, patch int, err error) {
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) != 3 {
		return 0, 0, 0, fmt.Errorf("not a vMAJOR.MINOR.PATCH version: %q", v)
	}
	out := [3]int{}
	for i, p := range parts {
		n, e := strconv.Atoi(p)
		if e != nil {
			return 0, 0, 0, fmt.Errorf("bad component %q in %q: %w", p, v, e)
		}
		out[i] = n
	}
	return out[0], out[1], out[2], nil
}

// nextPatchVersion increments the patch component, e.g. v1.5.18 -> v1.5.19.
func nextPatchVersion(v string) (string, error) {
	major, minor, patch, err := parseVersion(v)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("v%d.%d.%d", major, minor, patch+1), nil
}

// bumpVersionString rewrites the versionID constant in siso/main.go to next,
// returning the new content and how many versionID declarations it changed
// (which the caller requires to be exactly one).
func bumpVersionString(content, next string) (string, int) {
	n := len(versionIDRE.FindAllStringIndex(content, -1))
	return versionIDRE.ReplaceAllString(content, `const versionID = "`+next+`"`), n
}

// compareVersions orders two vMAJOR.MINOR.PATCH strings, returning -1, 0, or
// +1. The release version must be strictly greater than the last release.
func compareVersions(a, b string) (int, error) {
	am, an, ap, err := parseVersion(a)
	if err != nil {
		return 0, err
	}
	bm, bn, bp, err := parseVersion(b)
	if err != nil {
		return 0, err
	}
	if c := cmp.Compare(am, bm); c != 0 {
		return c, nil
	}
	if c := cmp.Compare(an, bn); c != 0 {
		return c, nil
	}
	return cmp.Compare(ap, bp), nil
}
