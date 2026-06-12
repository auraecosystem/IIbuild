// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"context"
	"testing"
)

// linearAncestry models linear main history: a commit earlier in order is an
// ancestor of every later one. Commits absent from order are unknown.
func linearAncestry(order ...string) ancestryFunc {
	pos := map[string]int{}
	for i, c := range order {
		pos[c] = i
	}
	return func(_ context.Context, a, b string) (bool, bool) {
		ia, oka := pos[a]
		ib, okb := pos[b]
		if !oka || !okb {
			return false, false
		}
		return ia <= ib, true
	}
}

func greenBuild(builder, commit string) builderResult {
	return builderResult{Builder: builder, Status: "SUCCESS", SisoCommit: commit}
}

func TestClassifyCoverageAhead(t *testing.T) {
	anc := linearAncestry("old", "mid", "new")
	cov := classifyCoverage(context.Background(), anc, "new", []builderResult{
		greenBuild("a", "old"),
		greenBuild("b", "mid"),
	})
	if len(cov) != 2 || cov[0].Relation != relAhead || cov[1].Relation != relAhead {
		t.Fatalf("ahead: %+v", cov)
	}
	if candidateCovered(cov) {
		t.Error("a candidate ahead of every green build is not covered")
	}
}

func TestClassifyCoverageIncluded(t *testing.T) {
	anc := linearAncestry("old", "mid", "new")
	cov := classifyCoverage(context.Background(), anc, "old", []builderResult{
		greenBuild("a", "old"), // exact
		greenBuild("b", "mid"), // candidate included in this build
	})
	if cov[0].Relation != relExact || cov[1].Relation != relIncluded {
		t.Fatalf("included: %+v", cov)
	}
	if !candidateCovered(cov) {
		t.Error("a candidate included in all green builds is covered")
	}
}

func TestClassifyCoverageUnknown(t *testing.T) {
	anc := linearAncestry("a", "b") // "x" is not in local history
	cov := classifyCoverage(context.Background(), anc, "x", []builderResult{greenBuild("only", "a")})
	if cov[0].Relation != relUnknown {
		t.Fatalf("unknown commit should be relUnknown: %+v", cov)
	}
	if candidateCovered(cov) {
		t.Error("unknown relation must not count as covered")
	}
}

func TestNewestCoveredCommit(t *testing.T) {
	anc := linearAncestry("old", "mid", "new")
	results := []builderResult{
		greenBuild("a", "mid"),
		greenBuild("b", "new"),
		greenBuild("c", "old"),
	}
	// "old" is the only green commit that is an ancestor of all the others.
	if got := newestCoveredCommit(context.Background(), anc, results); got != "old" {
		t.Errorf("newestCoveredCommit = %q; want old", got)
	}
}

func TestTallyCoverage(t *testing.T) {
	cov := []coverage{
		{Relation: relExact},
		{Relation: relIncluded},
		{Relation: relAhead},
		{Relation: relUnknown},
		{Relation: relDiverged},
	}
	inc, ahead, other := tallyCoverage(cov)
	if inc != 2 || ahead != 1 || other != 2 {
		t.Errorf("tally = %d,%d,%d; want 2,1,2", inc, ahead, other)
	}
}
