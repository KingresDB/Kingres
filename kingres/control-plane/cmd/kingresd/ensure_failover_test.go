// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"strings"
	"testing"
)

// Review of 0.5.1 (finding 5): the registration of the primaries for a request is refused while a group is in a failover, and goes through otherwise.
func TestRegisteringPrimariesForARequestWaitsForAFailover(t *testing.T) {
	var got []string
	ensure := func(_ context.Context, db string) error { got = append(got, db); return nil }
	busy := map[int32]bool{}
	f := ensureNotInFailover(func(context.Context) map[int32]bool { return busy }, ensure)
	if err := f(context.Background(), "a"); err != nil || len(got) != 1 {
		t.Fatalf("no failover: %v %v", err, got)
	}
	busy[2] = true
	if err := f(context.Background(), "b"); err == nil || !strings.Contains(err.Error(), "failover") || len(got) != 1 {
		t.Fatalf("a failover is running: %v %v", err, got)
	}
	if err := ensureNotInFailover(nil, ensure)(context.Background(), "c"); err != nil || len(got) != 2 {
		t.Fatalf("no failover machinery: %v %v", err, got)
	}
}
