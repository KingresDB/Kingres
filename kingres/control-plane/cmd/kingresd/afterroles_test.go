// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A slow completion of the archives that wait for their group does not delay the lease round that calls the hook: the call returns at once, a second call while one runs does
// nothing, and the run ends at its time limit.
func TestAfterRolesNeverHoldsTheLeaseRound(t *testing.T) {
	var wg sync.WaitGroup
	var calls atomic.Int32
	release := make(chan struct{})
	var sawDeadline atomic.Bool
	hook := afterRolesRunner(context.Background(), &wg, 50*time.Millisecond, func(ctx context.Context) ([]int, error) {
		calls.Add(1)
		if _, ok := ctx.Deadline(); ok {
			sawDeadline.Store(true)
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, ctx.Err()
	}, slog.New(slog.DiscardHandler))
	start := time.Now()
	hook(context.Background())
	hook(context.Background()) // skipped while the first runs
	if d := time.Since(start); d > 40*time.Millisecond {
		t.Fatalf("the hook waited for the completion: %v", d)
	}
	wg.Wait() // the limit ends the run, with nobody releasing it
	if calls.Load() != 1 || !sawDeadline.Load() {
		t.Fatalf("calls %d, deadline seen %v", calls.Load(), sawDeadline.Load())
	}
	hook(context.Background()) // free again
	close(release)
	wg.Wait()
	if calls.Load() != 2 {
		t.Fatalf("the next round did not ask again: %d", calls.Load())
	}
}

// The completion of the archives that wait for their group is asked for at the start of kingresd and then at an interval, not only by a lease round that may never
// name the group (review of pull request #93).
func TestAfterRolesIsRetriedAtStartAndPeriodically(t *testing.T) {
	var wg sync.WaitGroup
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	retryAfterRoles(ctx, &wg, 10*time.Millisecond, func(context.Context) { calls.Add(1) })
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	wg.Wait()
	if calls.Load() < 3 {
		t.Fatalf("the hook was called %d times", calls.Load())
	}
}
