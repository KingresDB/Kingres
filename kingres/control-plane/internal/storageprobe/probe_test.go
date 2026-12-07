// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package storageprobe

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
)

// The sample of the speed measurement is the larger of 1 GiB and a quarter of the memory, capped at 4 GiB (16.4).
func TestSampleBytes(t *testing.T) {
	for _, tc := range []struct{ mem, want int64 }{
		{0, clonesnap.GiB}, {2 * clonesnap.GiB, clonesnap.GiB}, {4 * clonesnap.GiB, clonesnap.GiB}, {8 * clonesnap.GiB, 2 * clonesnap.GiB},
		{16 * clonesnap.GiB, 4 * clonesnap.GiB}, {64 * clonesnap.GiB, 4 * clonesnap.GiB},
	} {
		if got := SampleBytes(tc.mem); got != tc.want {
			t.Errorf("SampleBytes(%d) = %d, want %d", tc.mem, got, tc.want)
		}
	}
}

// A probe result is kept for ten minutes: a second plan screen does not probe again, a result of eleven minutes ago is replaced, and two directories are separate.
func TestCacheKeepsAResultForTenMinutes(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	c := &Cache{Now: func() time.Time { return now }}
	runs := 0
	probe := func() Result { runs++; return Result{Share: clonesnap.ShareYes, CopyBytesPerSecond: int64(runs)} }
	r, ran := c.Get("/d1", probe)
	if !ran || runs != 1 || r.Share != clonesnap.ShareYes || !r.At.Equal(now) {
		t.Fatalf("first: %+v %v %d", r, ran, runs)
	}
	now = now.Add(9*time.Minute + 59*time.Second)
	if r, ran = c.Get("/d1", probe); ran || runs != 1 || r.CopyBytesPerSecond != 1 {
		t.Fatalf("inside the ten minutes: %+v %v %d", r, ran, runs)
	}
	if _, ran = c.Get("/d2", probe); !ran || runs != 2 {
		t.Fatalf("another directory: %v %d", ran, runs)
	}
	now = now.Add(2 * time.Second)
	if r, ran = c.Get("/d1", probe); !ran || runs != 3 || r.CopyBytesPerSecond != 3 {
		t.Fatalf("after the ten minutes: %+v %v %d", r, ran, runs)
	}
}
