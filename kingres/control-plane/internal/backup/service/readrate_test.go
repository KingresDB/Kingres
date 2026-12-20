// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
)

// The read rate of the estimate is the slowest measured server, in readable tenths (a page-cache read of a small probe file gave 1432.4482491828492).
func TestReadRateIsRoundedAndSlowest(t *testing.T) {
	raw := json.RawMessage(`{"servers":[{"readBytesPerSec":1432448249.1828492},{"readBytesPerSec":0},{"readBytesPerSec":2000000000}]}`)
	if got := readRate(raw); got != 1432.4 {
		t.Fatalf("readRate = %v, want 1432.4", got)
	}
	if got := readRate(json.RawMessage(`{"servers":[{"readBytesPerSec":12345}]}`)); got != 0.012 {
		t.Fatalf("slow rate = %v, want 0.012", got)
	}
	if got := readRate(json.RawMessage(`{"servers":[{}]}`)); got != 0 {
		t.Fatalf("not measured = %v, want 0", got)
	}
	if got := roundRate(math.Inf(1)); got != 0 {
		t.Fatalf("infinite rate = %v, want 0", got)
	}
}

func TestPlanReadRateIgnoresTheProbeOfADirectory(t *testing.T) {
	raw := json.RawMessage(`{"servers":[{"readBytesPerSec":1326100000}]}`)
	if got := planReadRate(catalog.Repository{Kind: "directory", LastProbe: raw}); got != 0 {
		t.Fatalf("a directory repository must count as not measured, got %v", got)
	}
	if got := planReadRate(catalog.Repository{Kind: "s3", LastProbe: raw}); got != 1326.1 {
		t.Fatalf("an object store keeps its measured rate, got %v", got)
	}
}
