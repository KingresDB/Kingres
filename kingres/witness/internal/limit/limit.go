// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package limit has the token buckets and the daily counter of the witness.
package limit

import (
	"sync"
	"time"
)

type bucket struct {
	tokens float64
	last   time.Time
}

// Buckets is a set of token buckets by key. Tokens refill evenly over the period and the burst is the whole amount.
type Buckets struct {
	mu     sync.Mutex
	amount float64
	period time.Duration
	m      map[string]*bucket
}

// maxKeys bounds the table: when it is full, buckets idle for a full period are dropped (they are full again anyway).
const maxKeys = 10000

// New makes buckets that allow amount events for each period.
func New(amount int, period time.Duration) *Buckets {
	return &Buckets{amount: float64(amount), period: period, m: map[string]*bucket{}}
}

// Allow takes a token of the key at now. When there is none, it returns false and how long to wait.
func (b *Buckets) Allow(key string, now time.Time) (bool, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	x := b.m[key]
	if x == nil {
		if len(b.m) >= maxKeys {
			for k, v := range b.m {
				if now.Sub(v.last) >= b.period {
					delete(b.m, k)
				}
			}
			if len(b.m) >= maxKeys {
				return false, b.period // a flood of keys: refuse until some are idle
			}
		}
		x = &bucket{tokens: b.amount, last: now}
		b.m[key] = x
	}
	if d := now.Sub(x.last); d > 0 {
		x.tokens += b.amount * float64(d) / float64(b.period)
		if x.tokens > b.amount {
			x.tokens = b.amount
		}
		x.last = now
	}
	if x.tokens >= 1 {
		x.tokens--
		return true, 0
	}
	need := (1 - x.tokens) / b.amount * float64(b.period)
	return false, time.Duration(need)
}

// Daily counts events of a key in the last 24 hours.
type Daily struct {
	mu  sync.Mutex
	max int
	m   map[string][]time.Time
}

// NewDaily allows max events for each key in any 24 hours.
func NewDaily(max int) *Daily { return &Daily{max: max, m: map[string][]time.Time{}} }

// Allow records an event of the key at now when the cap is not reached.
func (d *Daily) Allow(key string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	keep := d.m[key][:0]
	for _, t := range d.m[key] {
		if now.Sub(t) < 24*time.Hour {
			keep = append(keep, t)
		}
	}
	if len(keep) >= d.max {
		d.m[key] = keep
		return false
	}
	d.m[key] = append(keep, now)
	return true
}
