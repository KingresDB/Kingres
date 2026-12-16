// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package auth

import (
	"net"
	"sort"
	"sync"
	"time"
)

// Limiter is a sliding-window rate limiter keyed by an arbitrary string (a
// client address or a user name). It is safe for concurrent use and bounds
// its memory: when more than maxKeys keys are tracked, expired keys are
// dropped first and, if the table is still full, the least recently used tenth
// is dropped. A new key is never refused because the table is full: refusing
// would let anyone who fills the table lock every new client out (CP2-10).
type Limiter struct {
	limit   int
	window  time.Duration
	maxKeys int
	now     func() time.Time

	mu   sync.Mutex
	hits map[string][]time.Time
}

// NewLimiter allows limit events per key in any window. now is the clock.
func NewLimiter(limit int, window time.Duration, now func() time.Time) *Limiter {
	return &Limiter{
		limit: limit, window: window, maxKeys: 50000, now: now,
		hits: map[string][]time.Time{},
	}
}

// Allow records an event for key and reports whether it is within the limit.
// When it is not, retryAfter is the time until the oldest event leaves the
// window. A refused event is not recorded, so a client that backs off is
// admitted again after the window.
func (l *Limiter) Allow(key string) (ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-l.window)
	h := l.hits[key]
	i := 0
	for i < len(h) && !h[i].After(cutoff) {
		i++
	}
	h = h[i:]
	if len(h) >= l.limit {
		l.hits[key] = h
		return false, h[0].Add(l.window).Sub(now)
	}
	if _, exists := l.hits[key]; !exists && len(l.hits) >= l.maxKeys {
		l.evictLocked(cutoff)
	}
	l.hits[key] = append(h, now)
	return true, 0
}

// Reset forgets the events of key, for example after a successful login.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hits, key)
}

// evictLocked drops the keys whose events have all left the window and, when
// that does not make room, the least recently used tenth of the table (one
// pass per tenth, so a flood does not cost a scan per request).
func (l *Limiter) evictLocked(cutoff time.Time) {
	for k, h := range l.hits {
		if len(h) == 0 || !h[len(h)-1].After(cutoff) {
			delete(l.hits, k)
		}
	}
	if len(l.hits) < l.maxKeys {
		return
	}
	last := make([]time.Time, 0, len(l.hits))
	for _, h := range l.hits {
		last = append(last, h[len(h)-1])
	}
	sort.Slice(last, func(i, j int) bool { return last[i].Before(last[j]) })
	drop := len(last) - l.maxKeys + l.maxKeys/10 + 1
	if drop > len(last) {
		drop = len(last)
	}
	threshold := last[drop-1]
	for k, h := range l.hits {
		if !h[len(h)-1].After(threshold) {
			delete(l.hits, k)
		}
	}
}

// AddressKey is the key under which a client address is limited: an IPv4
// address as it is, an IPv6 address by its /64 prefix (one subscriber holds a
// whole /64, so per-address keys would be free to mint). Text that is not an
// IP address is returned unchanged.
func AddressKey(host string) string {
	ip := net.ParseIP(host)
	if ip == nil || ip.To4() != nil {
		return host
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// Blocked reports, without recording an event, whether key has used up its
// limit, and if so how long until it may try again.
func (l *Limiter) Blocked(key string) (blocked bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-l.window)
	h := l.hits[key]
	i := 0
	for i < len(h) && !h[i].After(cutoff) {
		i++
	}
	h = h[i:]
	if len(h) >= l.limit {
		return true, h[0].Add(l.window).Sub(now)
	}
	return false, 0
}

// Record adds an event for key without checking the limit; it is used with
// Blocked to count only failed attempts.
func (l *Limiter) Record(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-l.window)
	if _, exists := l.hits[key]; !exists && len(l.hits) >= l.maxKeys {
		l.evictLocked(cutoff)
	}
	h := l.hits[key]
	i := 0
	for i < len(h) && !h[i].After(cutoff) {
		i++
	}
	l.hits[key] = append(h[i:], now)
}

// Release gives back the newest event of key, so that an event taken with
// Allow before the outcome was known can be refunded when the outcome turns
// out not to count (a successful sign-in). It does nothing when key has no
// event in the window.
func (l *Limiter) Release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.hits[key]
	if len(h) == 0 {
		return
	}
	if len(h) == 1 {
		delete(l.hits, key)
		return
	}
	l.hits[key] = h[:len(h)-1]
}

// AllowSlot is Allow that also returns the event it recorded (slot), so that ReleaseSlot can refund that very event and no other one.
func (l *Limiter) AllowSlot(key string) (slot time.Time, ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-l.window)
	h := l.hits[key]
	i := 0
	for i < len(h) && !h[i].After(cutoff) {
		i++
	}
	h = h[i:]
	if len(h) >= l.limit {
		l.hits[key] = h
		return time.Time{}, false, h[0].Add(l.window).Sub(now)
	}
	if _, exists := l.hits[key]; !exists && len(l.hits) >= l.maxKeys {
		l.evictLocked(cutoff)
	}
	l.hits[key] = append(h, now)
	return now, true, 0
}

// ReleaseSlot gives back the event that AllowSlot recorded at slot. Events of other attempts, which came later or earlier, stay: a successful sign-in
// that runs in parallel with failed ones does not refund one of theirs. It does nothing when the event has left the window (or was reset).
func (l *Limiter) ReleaseSlot(key string, slot time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.hits[key]
	for i := len(h) - 1; i >= 0; i-- {
		if h[i].Equal(slot) {
			h = append(h[:i:i], h[i+1:]...)
			if len(h) == 0 {
				delete(l.hits, key)
			} else {
				l.hits[key] = h
			}
			return
		}
	}
}
