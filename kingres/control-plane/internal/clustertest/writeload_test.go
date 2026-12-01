// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// The load writes at about the rate it was asked for, never above the limit, stops by itself at its total and when it is stopped, and counts a failed write without stopping.
func TestTheWriteLoadIsBounded(t *testing.T) {
	var calls, bytes atomic.Int64
	// a rate far above the limit is cut to the limit; the total is cut to the limit too
	l := startLoad(func(_ context.Context, n int) error { calls.Add(1); bytes.Add(int64(n)); return nil }, 1<<40, 1<<50)
	time.Sleep(300 * time.Millisecond)
	l.Stop()
	l.Stop()
	if got := bytes.Load(); got > MaxLoadRate/2 { // 0.3 s at 8 MB/s is 2.4 MB; leave room for the timer
		t.Errorf("%d bytes in 0.3 s is above the limit", got)
	}
	if calls.Load() == 0 || l.Rows() != calls.Load() {
		t.Errorf("rows %d, calls %d", l.Rows(), calls.Load())
	}
	// it stops at its total
	bytes.Store(0)
	l = startLoad(func(_ context.Context, n int) error { bytes.Add(int64(n)); return nil }, MaxLoadRate, 10*loadRowBytes)
	select {
	case <-l.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the load did not stop at its total")
	}
	if bytes.Load() != 10*loadRowBytes {
		t.Errorf("wrote %d", bytes.Load())
	}
	// a failed write is counted and the load goes on
	var n atomic.Int64
	l = startLoad(func(_ context.Context, _ int) error {
		if n.Add(1)%2 == 1 {
			return errors.New("the server is gone")
		}
		return nil
	}, MaxLoadRate, 1<<20)
	time.Sleep(200 * time.Millisecond)
	l.Stop()
	if l.Errors() == 0 || l.Rows() == 0 || l.LastError() != "the server is gone" {
		t.Errorf("errors %d rows %d last %q", l.Errors(), l.Rows(), l.LastError())
	}
}
