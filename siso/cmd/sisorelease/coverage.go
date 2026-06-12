// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"errors"
	"os/exec"
)

// ancestryFunc reports whether commit a is an ancestor of (or equal to) b, and
// whether the answer is known (both commits present in the local repo).
type ancestryFunc func(ctx context.Context, a, b string) (included, known bool)

// gitAncestry answers ancestry questions against a local checkout using
// `git merge-base --is-ancestor`, whose exit code is 0 (yes), 1 (no), or other
// (a commit is missing locally, so the relationship is unknown).
func gitAncestry(repo string) ancestryFunc {
	return func(ctx context.Context, a, b string) (bool, bool) {
		err := exec.CommandContext(ctx, "git", "-C", repo, "merge-base", "--is-ancestor", a, b).Run()
		if err == nil {
			return true, true
		}
		if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee.ExitCode() == 1 {
			return false, true
		}
		return false, false
	}
}

// coverageRelation is how the release candidate relates to one green build's
// siso commit.
type coverageRelation string

const (
	relExact    coverageRelation = "exact"    // candidate == the green build's commit
	relIncluded coverageRelation = "included" // candidate is in the green build's history
	relAhead    coverageRelation = "ahead"    // candidate is newer; the green build predates it
	relDiverged coverageRelation = "diverged" // neither is an ancestor of the other
	relUnknown  coverageRelation = "unknown"  // a commit is not present locally
)

// coverage pairs a green builder with how the candidate relates to the commit
// that builder actually built green.
type coverage struct {
	Builder  string
	Commit   string
	Relation coverageRelation
}

// classifyCoverage relates the candidate to every green builder's siso commit.
// Non-green builders are skipped; they carry no validation signal.
func classifyCoverage(ctx context.Context, anc ancestryFunc, candidate string, results []builderResult) []coverage {
	var cov []coverage
	for _, r := range results {
		if !r.green() || r.SisoCommit == "" {
			continue
		}
		rel := relUnknown
		switch {
		case r.SisoCommit == candidate:
			rel = relExact
		default:
			candIn, k1 := anc(ctx, candidate, r.SisoCommit)  // candidate ancestor of green build?
			greenIn, k2 := anc(ctx, r.SisoCommit, candidate) // green build ancestor of candidate?
			switch {
			case k1 && candIn:
				rel = relIncluded
			case k2 && greenIn:
				rel = relAhead
			case k1 && k2:
				rel = relDiverged
			}
		}
		cov = append(cov, coverage{Builder: r.Builder, Commit: r.SisoCommit, Relation: rel})
	}
	return cov
}

// candidateCovered reports whether the candidate is included in (or equal to)
// every green build, i.e. its code was built green on all of them.
func candidateCovered(cov []coverage) bool {
	if len(cov) == 0 {
		return false
	}
	for _, c := range cov {
		if c.Relation != relExact && c.Relation != relIncluded {
			return false
		}
	}
	return true
}

// newestCoveredCommit returns the newest siso commit included in every green
// build: the green commit that is an ancestor of all the other green commits
// (on linear main history, the oldest of them). It is the newest commit the
// builders have collectively validated. Empty if ancestry can't be resolved.
func newestCoveredCommit(ctx context.Context, anc ancestryFunc, results []builderResult) string {
	var greens []string
	for _, r := range results {
		if r.green() && r.SisoCommit != "" {
			greens = append(greens, r.SisoCommit)
		}
	}
	for _, cand := range greens {
		ancestorOfAll := true
		for _, other := range greens {
			if cand == other {
				continue
			}
			included, known := anc(ctx, cand, other)
			if !known || !included {
				ancestorOfAll = false
				break
			}
		}
		if ancestorOfAll {
			return cand
		}
	}
	return ""
}

// tallyCoverage counts how the candidate sits relative to the green builds.
func tallyCoverage(cov []coverage) (included, ahead, other int) {
	for _, c := range cov {
		switch c.Relation {
		case relExact, relIncluded:
			included++
		case relAhead:
			ahead++
		default:
			other++
		}
	}
	return included, ahead, other
}
