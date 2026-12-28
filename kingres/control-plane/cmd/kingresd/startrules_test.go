// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// A kingresd that starts while a restore holds the server writes no rules; it writes them once the restore has ended, and tries again when that fails.
func TestTheStartWritesNoNetworkRulesWhileARestoreIsUnderWay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	var marker atomic.Bool
	var calls atomic.Int32
	done := make(chan struct{})
	marker.Store(true)
	startNetworkRules(ctx, &wg, time.Millisecond, 4*time.Millisecond, func() (bool, error) { return marker.Load(), nil }, func(context.Context) error {
		if calls.Add(1) == 1 {
			return errors.New("not yet")
		}
		close(done)
		return nil
	}, slog.Default())
	time.Sleep(30 * time.Millisecond)
	if n := calls.Load(); n != 0 {
		t.Fatalf("rules written during a restore: %d", n)
	}
	marker.Store(false)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("the rules were not applied after the restore")
	}
	wg.Wait()
	// no restore: at once
	calls.Store(0)
	startNetworkRules(ctx, &wg, time.Hour, time.Hour, func() (bool, error) { return false, nil }, func(context.Context) error { calls.Add(1); return nil }, slog.Default())
	if calls.Load() != 1 {
		t.Fatal("not applied at the start")
	}
	// no stored rules ends it after one call
	var asked atomic.Int32
	marker.Store(true)
	startNetworkRules(ctx, &wg, time.Millisecond, 4*time.Millisecond, func() (bool, error) { return marker.Load(), nil }, func(context.Context) error {
		asked.Add(1)
		return ops.ErrNoStoredRules
	}, slog.Default())
	marker.Store(false)
	wg.Wait()
	if asked.Load() != 1 {
		t.Fatalf("no stored rules: %d calls", asked.Load())
	}
	// a marker that cannot be read holds
	ctx2, cancel2 := context.WithCancel(ctx)
	startNetworkRules(ctx2, &wg, time.Millisecond, 4*time.Millisecond, func() (bool, error) { return false, errors.New("damaged") }, func(context.Context) error { calls.Add(100); return nil }, slog.Default())
	time.Sleep(20 * time.Millisecond)
	cancel2()
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("applied while the marker cannot be read")
	}
}
