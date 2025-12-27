// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.
package hashfs

import (
	"fmt"
	"math"
	"testing"
)

func TestDJB2HashDistribution(t *testing.T) {
	const numShards = 4096
	const numItems = 10000
	counts := make([]int, numShards)

	for i := range numItems {
		s := fmt.Sprintf("src/component/dir_%d/file_%d.h", i%100, i)
		h := djb2Hash(s)
		shard := h % uint64(numShards)
		counts[shard]++
	}

	max := 0
	for _, c := range counts {
		if c > max {
			max = c
		}
	}

	lambda := float64(numItems) / float64(numShards)

	// Calculate dynamic threshold using Poisson distribution.
	// Find k such that P(X >= k) * numShards < 1e-6 (highly unlikely).
	threshold := int(lambda) + 1
	for {
		// P(X >= k) is roughly numShards * P(k) for tail.
		// Simply check if expected number of shards with k items is negligible.
		prob := poissonProb(lambda, threshold)
		expectedShards := prob * float64(numShards)
		if expectedShards < 1e-6 {
			break
		}
		threshold++
	}

	if max > threshold {
		t.Logf("Max items per shard: %d (Avg: %.2f)", max, lambda)
		t.Errorf("Distribution skewed: max %d > threshold %d (expected max for random distribution)", max, threshold)
	}
}

func poissonProb(lambda float64, k int) float64 {
	// P(k) = lambda^k * e^-lambda / k!
	// ln(P(k)) = k*ln(lambda) - lambda - ln(k!)
	lnKFact := 0.0
	for i := 1; i <= k; i++ {
		lnKFact += math.Log(float64(i))
	}
	lnP := float64(k)*math.Log(lambda) - lambda - lnKFact
	return math.Exp(lnP)
}
