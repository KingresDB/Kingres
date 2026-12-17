// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"encoding/json"
	"math"
	"testing"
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
