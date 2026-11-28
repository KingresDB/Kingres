// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package app

import (
	"sync"
	"time"
)

// Codes of the application in the answer of CheckTx (they never reach the state: only the local mempool is concerned).
const (
	// CodeNoop: the transaction repeats what is registered.
	CodeNoop = 1008
	// CodeRateLimited: more transactions for one log than the mempool takes from it.
	CodeRateLimited = 1009
)

// The mempool takes at most limitBurst transactions at once for one log and limitPerSecond more each second. A log has a handful of
// checkpoints a minute at most; the limit is about the memory and the signature checks a flood costs, not about the use of a member.
const (
	limitBurst     = 40
	limitPerSecond = 5
	limitMaxLogs   = 4096
)

type bucket struct {
	tokens float64
	at     time.Time
}

// limiter is a token bucket for each log origin. It is local to the node (CheckTx is not consensus) and bounded in size.
type limiter struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]*bucket
}

func newLimiter(now func() time.Time) *limiter { return &limiter{now: now, m: map[string]*bucket{}} }

func (l *limiter) allow(origin string) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.now()
	b := l.m[origin]
	if b == nil {
		if len(l.m) >= limitMaxLogs {
			// forget the buckets that are full again: nothing is lost by it
			for k, v := range l.m {
				if t.Sub(v.at).Seconds()*limitPerSecond+v.tokens >= limitBurst {
					delete(l.m, k)
				}
			}
			if len(l.m) >= limitMaxLogs {
				return false
			}
		}
		b = &bucket{tokens: limitBurst, at: t}
		l.m[origin] = b
	}
	b.tokens += t.Sub(b.at).Seconds() * limitPerSecond
	if b.tokens > limitBurst {
		b.tokens = limitBurst
	}
	b.at = t
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
