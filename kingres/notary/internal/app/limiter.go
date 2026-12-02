// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package app

import (
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/notary/registry"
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

// The governance transactions (register_log) are rare: a member takes part in a few a day. The mempool takes at most memberBurst votes of one
// member at once and memberPerSecond more each second (one every ten seconds). The registry has no owner of a log, so a transaction of a log
// is not charged to a member; only the votes are (choice I-3 of the design, section 26).
const (
	memberBurst     = 6
	memberPerSecond = 0.1
	memberMax       = registry.MaxMembers * 4
)

type bucket struct {
	tokens float64
	at     time.Time
}

// limiter is a token bucket for each log origin. It is local to the node (CheckTx is not consensus) and bounded in size.
type limiter struct {
	mu            sync.Mutex
	now           func() time.Time
	m             map[string]*bucket
	burst, perSec float64
	max           int
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, m: map[string]*bucket{}, burst: limitBurst, perSec: limitPerSecond, max: limitMaxLogs}
}

// newMemberLimiter is the limiter of the votes of one member.
func newMemberLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, m: map[string]*bucket{}, burst: memberBurst, perSec: memberPerSecond, max: memberMax}
}

// allowAll charges one token to every key, or to none of them when one key has no token left: a vote that is refused costs nobody.
func (l *limiter) allowAll(keys []string) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.now()
	// the buckets are taken in the first loop and charged through the pointers: making room for a later key may evict an earlier one from the map
	bs := make([]*bucket, 0, len(keys))
	for _, k := range keys {
		b, ok := l.refill(k, t)
		if !ok {
			return false
		}
		bs = append(bs, b)
	}
	for _, b := range bs {
		b.tokens--
	}
	return true
}

// refill brings the bucket of key up to date at time t (making it full when it is new) and says whether it holds a token. The caller holds mu.
func (l *limiter) refill(key string, t time.Time) (*bucket, bool) {
	b := l.m[key]
	if b == nil {
		if len(l.m) >= l.max {
			// forget the buckets that are full again: nothing is lost by it
			for k, v := range l.m {
				if t.Sub(v.at).Seconds()*l.perSec+v.tokens >= l.burst {
					delete(l.m, k)
				}
			}
			if len(l.m) >= l.max {
				return nil, false
			}
		}
		b = &bucket{tokens: l.burst, at: t}
		l.m[key] = b
	}
	b.tokens += t.Sub(b.at).Seconds() * l.perSec
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.at = t
	return b, b.tokens >= 1
}

// refund gives back the token that allow took for key (the transaction was refused for another reason after it was charged).
func (l *limiter) refund(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.m[key]; b != nil && b.tokens < l.burst {
		b.tokens++
	}
}

func (l *limiter) allow(key string) bool { return l.allowAll([]string{key}) }
