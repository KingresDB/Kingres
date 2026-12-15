// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// The watch retries a failing pass until it works, reports a long failure once and its end once, and goes on checking afterwards.
func TestMigrateWatchRetriesAndReports(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	calls := 0
	var reports []MigrateReport
	clock := time.Unix(1000, 0)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMigrateWatch(ctx, migrateWatch{
			retry: time.Millisecond, recheck: time.Millisecond, alertAfter: time.Minute,
			now: func() time.Time { mu.Lock(); defer mu.Unlock(); return clock },
			pass: func(context.Context) error {
				mu.Lock()
				defer mu.Unlock()
				calls++
				switch {
				case calls <= 2:
					return errors.New("the lease is not held")
				case calls == 3:
					clock = clock.Add(2 * time.Minute) // the failure has lasted past alertAfter
					return errors.New("the lease is not held")
				case calls == 4:
					return errors.New("still not")
				}
				return nil
			},
			report: func(_ context.Context, r MigrateReport) { mu.Lock(); reports = append(reports, r); mu.Unlock() },
		})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n, got := calls, len(reports)
		mu.Unlock()
		if n >= 8 && got >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("calls %d reports %d: the watch did not retry or did not report", n, got)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(reports) != 2 || !reports[0].Stuck || reports[0].Err == nil || reports[1].Stuck || reports[1].Err != nil {
		t.Fatalf("reports: %+v (want one Stuck report with the error, then one that ends it)", reports)
	}
	if calls < 8 {
		t.Fatalf("the watch stopped checking after success: %d calls", calls)
	}
}

// A pass that works at once reports nothing.
func TestMigrateWatchQuietWhenItWorks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	calls, reports := 0, 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMigrateWatch(ctx, migrateWatch{retry: time.Millisecond, recheck: time.Millisecond, alertAfter: time.Minute, now: time.Now,
			pass:   func(context.Context) error { mu.Lock(); calls++; mu.Unlock(); return nil },
			report: func(context.Context, MigrateReport) { mu.Lock(); reports++; mu.Unlock() }})
	}()
	for {
		mu.Lock()
		n := calls
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if reports != 0 {
		t.Fatalf("%d reports for a pass that worked", reports)
	}
}
