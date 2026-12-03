// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Limits of a write load: it must never fill a disk of the machine that runs the tests.
const (
	MaxLoadRate  = 8 << 20 // bytes per second
	MaxLoadTotal = 1 << 30 // bytes in all
	loadRowBytes = 8 << 10
)

// Load is a bounded stream of writes that runs beside a test (the upgrade of a cluster that is being written to). It writes rows of about 8 KB at the rate it was asked for, at
// most MaxLoadRate, and stops by itself at the total it was asked for, at most MaxLoadTotal, or when the test ends.
type Load struct {
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
	rows   atomic.Int64
	errs   atomic.Int64
	last   atomic.Value // string: the last error
}

// StartLoad starts the writes: write is called once for a row of n bytes. The load stops with the test.
func StartLoad(t testing.TB, write func(ctx context.Context, n int) error, bytesPerSec, total int64) *Load {
	t.Helper()
	l := startLoad(write, bytesPerSec, total)
	t.Cleanup(func() { l.Stop() })
	return l
}

func startLoad(write func(ctx context.Context, n int) error, bytesPerSec, total int64) *Load {
	bytesPerSec = max(min(bytesPerSec, MaxLoadRate), loadRowBytes)
	total = max(min(total, MaxLoadTotal), loadRowBytes)
	ctx, cancel := context.WithCancel(context.Background())
	l := &Load{cancel: cancel, done: make(chan struct{})}
	interval := time.Duration(float64(time.Second) * float64(loadRowBytes) / float64(bytesPerSec))
	go func() {
		defer close(l.done)
		tick := time.NewTicker(interval)
		defer tick.Stop()
		var written int64
		for written < total {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if err := write(ctx, loadRowBytes); err != nil {
				if ctx.Err() != nil {
					return
				}
				l.errs.Add(1)
				l.last.Store(err.Error())
				continue
			}
			l.rows.Add(1)
			written += loadRowBytes
		}
	}()
	return l
}

// Stop ends the writes and waits for the last one; it may be called again.
func (l *Load) Stop() {
	l.once.Do(func() { l.cancel() })
	<-l.done
}

// Rows is the number of rows that were written, Errors the number of writes that failed and LastError the last of them.
func (l *Load) Rows() int64   { return l.rows.Load() }
func (l *Load) Errors() int64 { return l.errs.Load() }
func (l *Load) LastError() string {
	s, _ := l.last.Load().(string)
	return s
}
