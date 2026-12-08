// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package storageprobe

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
)

func TestTheTestCapOnlyLowersTheSample(t *testing.T) {
	t.Cleanup(func() { SetTestSampleCap(0) })
	if got := SampleBytes(64 * clonesnap.GiB); got != 4*clonesnap.GiB {
		t.Fatalf("without a cap the sample of a large machine is %d, want 4 GiB", got)
	}
	SetTestSampleCap(100 << 20)
	if got := SampleBytes(64 * clonesnap.GiB); got != 100<<20 {
		t.Fatalf("the cap did not lower the sample: %d", got)
	}
	SetTestSampleCap(8 * clonesnap.GiB)
	if got := SampleBytes(64 * clonesnap.GiB); got != 4*clonesnap.GiB {
		t.Fatalf("a cap above the sample raised it: %d", got)
	}
}
