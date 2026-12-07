// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package storageprobe

import "sync/atomic"

// testSampleCap is the most that the sample of the speed measurement may be, when a test build gave one (SetTestSampleCap); zero means no cap. The sample is up to 4 GiB,
// which a cluster test on a small machine cannot write for every instance within the budget of a plan. The product never sets it, and a build without the tag
// kingres_testhooks has no code that does.
var testSampleCap atomic.Int64

// SetTestSampleCap caps SampleBytes (cluster tests only).
func SetTestSampleCap(n int64) { testSampleCap.Store(n) }

func capSample(n int64) int64 {
	if c := testSampleCap.Load(); c > 0 && n > c {
		return c
	}
	return n
}
