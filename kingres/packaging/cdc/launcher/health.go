// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"sync"
	"time"
)

// The launcher is the main process of the sidecar container and must outlive every failure of a runner (ADR 0086, notes of the build): a failing runner (a JVM that dies
// or cannot start) must never end the container, because a container that crash-loops takes the whole pod out of its service endpoints and a database server must
// not leave service for a failure of change data capture.  The launcher therefore treats a runner's end as an event, not as its own end: it counts the failed runs and
// reports them in report.json so the control plane and the operator can say that runners fail.  It does NOT refuse runners after a failure: it cannot tell which
// mirror a connection belongs to (the connection goes straight to the runner), so a refusal would punish the healthy mirrors for one broken mirror; kingresd already
// backs off per mirror (1 to 30 s) and pauses a mirror after cdc.runnerMaxRestarts failures in an hour.  Only a crash of the launcher itself ends the container.
const (
	healthyRunner = 60 * time.Second // a runner that lived this long was not failing: it clears the count
	failureWindow = 10 * time.Minute // a failure older than this no longer counts as "failing now"
)

// health counts the consecutive failed runs of runners.
type health struct {
	mu       sync.Mutex
	now      func() time.Time
	failures int // consecutive failed runs: ended with an error after less than healthyRunner
	last     string
	lastAt   time.Time
}

func newHealth(now func() time.Time) *health {
	if now == nil {
		now = time.Now
	}
	return &health{now: now}
}

// ended records the end of a runner that ran for lived; err is nil for a clean end. A clean end says nothing about other runners (a source test ends cleanly while a
// mirror's runner fails) and leaves the count alone; a runner that lived at least healthyRunner clears it.
func (h *health) ended(lived time.Duration, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if lived >= healthyRunner {
		h.failures = 0
	}
	if err != nil && lived < healthyRunner {
		h.failures++
	}
	if err != nil {
		h.last = err.Error()
		h.lastAt = h.now()
	}
}

// snapshot is what the report says of the failures: the consecutive failed runs (0 when the last failure is older than failureWindow) and how the last runner ended.
func (h *health) snapshot() (failures int, last string, lastAt time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failures > 0 && h.now().Sub(h.lastAt) > failureWindow {
		return 0, h.last, h.lastAt
	}
	return h.failures, h.last, h.lastAt
}
