// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package storageprobe reads what a server knows about the disk of one of its instances for a clone or a snapshot (design section 16.1 and 16.4 of phase 23): the free
// and total bytes of the data directory by statfs, the device it is on, and the two measurements of the probe, whether the file system can share the blocks of two files
// (FICLONE) and how fast it copies a file. The probe writes and removes files of its own below the instance's data directory (base/pgsql_tmp/kingres_probe_*): it needs
// no privilege that the service user does not have, it is run when a plan is asked for and never otherwise, and its result is a measurement kept in memory for ten
// minutes, never a switch. A server that is not Linux answers "unknown".
package storageprobe

import (
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
)

// FS is what statfs says about the file system of a directory.
type FS struct {
	TotalBytes int64
	FreeBytes  int64
	// Type is the statfs f_type as hex, for display.
	Type string
	// Device identifies the file system: equal for two directories on one file system, opaque otherwise.
	Device string
}

// Result is one probe.
type Result struct {
	Share clonesnap.Share
	// CopyBytesPerSecond is the speed of a copy of a sample larger than the page cache can hold (0: not measured).
	CopyBytesPerSecond int64
	At                 time.Time
}

// TTL is how long a probe result is kept (16.4): a plan screen does not probe twice.
const TTL = 10 * time.Minute

// SampleBytes is the size of the sample of the speed measurement: the larger of 1 GiB and a quarter of the memory, capped at 4 GiB, so that the figure is the disk's and
// not the cache's.
func SampleBytes(memoryBytes int64) int64 {
	n := memoryBytes / 4
	if n < clonesnap.GiB {
		n = clonesnap.GiB
	}
	if n > 4*clonesnap.GiB {
		n = 4 * clonesnap.GiB
	}
	return capSample(n)
}

// Cache keeps the last probe of each directory for TTL and lets one probe of a directory run at a time.
type Cache struct {
	mu      sync.Mutex
	entries map[string]Result
	// Now is the clock (a test replaces it).
	Now func() time.Time
}

// Get returns the cached result of dir when it is younger than TTL, and otherwise runs probe and keeps its result. The second answer says whether the probe ran.
func (c *Cache) Get(dir string, probe func() Result) (Result, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	if r, ok := c.entries[dir]; ok && now().Sub(r.At) < TTL {
		return r, false
	}
	r := probe()
	if r.At.IsZero() {
		r.At = now()
	}
	if c.entries == nil {
		c.entries = map[string]Result{}
	}
	c.entries[dir] = r
	return r, true
}

// Forget drops the kept result of dir (a probe that was cut short must not be kept for ten minutes).
func (c *Cache) Forget(dir string) {
	c.mu.Lock()
	delete(c.entries, dir)
	c.mu.Unlock()
}
