// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import "testing"

// The keeper job passes about every liveKeeperEvery, a tenth more or less, and each pass renews the lease of the running goroutines: the lease must outlast a
// period with a margin, or a run is stopped between two passes of a leader that leads.
func TestTheLeaseOfARunOutlastsTheKeeperPeriod(t *testing.T) {
	if liveInLease < 2*liveKeeperEvery {
		t.Fatalf("the lease %v does not cover two periods of the keeper job (%v)", liveInLease, liveKeeperEvery)
	}
}
