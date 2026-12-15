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
			report: func(_ context.Context, r MigrateReport) error {
				mu.Lock()
				reports = append(reports, r)
				mu.Unlock()
				return nil
			},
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
			report: func(context.Context, MigrateReport) error { mu.Lock(); reports++; mu.Unlock(); return nil }})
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

// Review of 0.5.1 (second review, finding 1): a report is made again on the next pass until it was written; the watch counts it as made only then.
func TestMigrateWatchRepeatsAReportUntilItIsWritten(t *testing.T) {
	var mu sync.Mutex
	calls, raises, clears, raiseTries, clearTries := 0, 0, 0, 0, 0
	clock := time.Unix(1000, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
				if calls <= 6 {
					clock = clock.Add(time.Minute)
					return errors.New("the instance is down")
				}
				return nil
			},
			report: func(_ context.Context, r MigrateReport) error {
				mu.Lock()
				defer mu.Unlock()
				if r.Stuck {
					raiseTries++
					if raiseTries < 3 { // the database cannot be written yet
						return errors.New("read-only")
					}
					raises++
					return nil
				}
				clearTries++
				if clearTries < 3 {
					return errors.New("read-only")
				}
				clears++
				return nil
			},
		})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		c := clears
		mu.Unlock()
		if c >= 1 {
			break
		}
		if time.Now().After(deadline) {
			mu.Lock()
			defer mu.Unlock()
			t.Fatalf("raise tries %d raises %d clear tries %d clears %d", raiseTries, raises, clearTries, clears)
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if raises != 1 || raiseTries != 3 || clears != 1 || clearTries != 3 {
		t.Fatalf("raise tries %d raises %d clear tries %d clears %d: each must be repeated until written and then made once", raiseTries, raises, clearTries, clears)
	}
}
