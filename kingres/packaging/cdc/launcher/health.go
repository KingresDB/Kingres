// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"sync"
	"time"
)

// The launcher is the main process of the sidecar container and must outlive every failure of a runner (ADR 0086, notes of the build): a failing runner (a JVM that dies,
// is killed for memory, or cannot start) must never end the container, because a container that crash-loops takes the whole pod out of its service endpoints and a
// database server must not leave service for a failure of change data capture.  The launcher therefore treats a runner's end as an event, not as its own end: it
// counts the quick failures, refuses new runners for a capped, growing time after them (so a broken runner is not started in a tight loop, and kingresd, which asks for
// a runner by connecting, sees the refusal and retries by its own schedule), and reports the failure in report.json so the control plane can say runner_failing.
// Only a crash of the launcher itself ends the container.
const (
	quickRunner    = 10 * time.Second // a runner that ends sooner than this with an error has failed to run
	healthyRunner  = 60 * time.Second // a runner that lived this long clears the count
	backoffStart   = 1 * time.Second
	backoffCeiling = 60 * time.Second
)

// health counts the failures of runners and tells when the next runner may start.
type health struct {
	mu       sync.Mutex
	now      func() time.Time
	failures int       // consecutive failures
	until    time.Time // no runner starts before this
	last     string    // how the last runner failed
	lastAt   time.Time
}

func newHealth(now func() time.Time) *health {
	if now == nil {
		now = time.Now
	}
	return &health{now: now}
}

// backoff is the wait after n consecutive failures: 1 s, doubling, capped at one minute.
func backoff(n int) time.Duration {
	d := backoffStart
	for i := 1; i < n && d < backoffCeiling; i++ {
		d *= 2
	}
	if d > backoffCeiling {
		d = backoffCeiling
	}
	return d
}

// ended records the end of a runner that ran for lived; err is nil for a clean end.
func (h *health) ended(lived time.Duration, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case err == nil || lived >= healthyRunner:
		// A clean end (the connection was closed and the runner stopped) or a long life is not a failure; the count starts again.
		h.failures = 0
		h.until = time.Time{}
	case lived < quickRunner:
		h.failures++
		h.until = h.now().Add(backoff(h.failures))
	default:
		// It lived a while and then failed: one failure, the shortest wait.
		h.failures = 1
		h.until = h.now().Add(backoff(1))
	}
	if err != nil {
		h.last = err.Error()
		h.lastAt = h.now()
	}
}

// allow says whether a runner may start now and, when it may not, for how long it may not.
func (h *health) allow() (bool, time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if d := h.until.Sub(h.now()); d > 0 {
		return false, d
	}
	return true, 0
}

// snapshot is what the report says of the failures.
func (h *health) snapshot() (failures int, last string, lastAt time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.failures, h.last, h.lastAt
}
