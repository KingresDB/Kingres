// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"context"
	"errors"
	"math/rand"
	"sort"
	"sync"
	"time"
)

// MemStore is a fake database for testing the harness itself (P8-M's "fake store"): several groups, each a map
// of rows, with a commit that makes a transaction visible group by group (Atomic false: the behaviour of today's
// two-phase commit without atomic visibility) or all at once (Atomic true: the behaviour the design builds), and
// switchable bugs, each of which the checker has to find.
type MemStore struct {
	Groups int
	// Atomic: writes and reads take one global lock, so a read never sees a part of a transaction.
	Atomic bool
	// Gap is the pause between two groups of one commit and between two groups of one read when not Atomic.
	Gap time.Duration
	// Bugs (all off by default).
	LoseEvery    int     // every Nth acknowledged write loses its row at its last group
	FailRate     float64 // fraction of writes that fail definitely (nothing applied)
	AbortApplies bool    // a failed write is applied at its first group anyway (an aborted read)
	InfoRate     float64 // fraction of writes that return an indeterminate error after applying a prefix of the groups
	DuplicateRow bool    // a read returns the first row of every transaction twice

	global sync.RWMutex
	mu     []sync.RWMutex
	rows   []map[int64]int64 // per group: key -> transaction
	rngMu  sync.Mutex
	rng    *rand.Rand
	nw     int
}

// NewMemStore makes a store of n groups.
func NewMemStore(n int, seed int64) *MemStore {
	m := &MemStore{Groups: n, mu: make([]sync.RWMutex, n), rng: rand.New(rand.NewSource(seed))} //nolint:gosec // a test double
	for i := 0; i < n; i++ {
		m.rows = append(m.rows, map[int64]int64{})
	}
	return m
}

// MemLayout is the layout of a MemStore: key k lives in group k % groups; keys 1..n.
func MemLayout(groups, n int) *Layout {
	kg := make(map[int64]int, n)
	for k := 1; k <= n; k++ {
		kg[int64(k)] = k % groups
	}
	return NewLayout(kg)
}

func (m *MemStore) rand() float64 { m.rngMu.Lock(); defer m.rngMu.Unlock(); return m.rng.Float64() }

func (m *MemStore) ReadShapes() []string {
	return []string{ShapeWindow, ShapeScan, ShapeOrdered, ShapeKeys}
}
func (m *MemStore) WriteShapes() []string { return []string{WriteMultiRow} }
func (m *MemStore) Entries() int          { return 1 }

func (m *MemStore) pause() {
	if !m.Atomic && m.Gap > 0 {
		time.Sleep(m.Gap)
	}
}

func (m *MemStore) apply(g int, rows []Row, tx int64, del bool) {
	m.mu[g].Lock()
	defer m.mu[g].Unlock()
	for _, r := range rows {
		if r.G != g {
			continue
		}
		if del {
			delete(m.rows[g], r.K)
		} else {
			m.rows[g][r.K] = tx
		}
	}
}

func groupsOf(rows []Row) []int {
	set := map[int]bool{}
	for _, r := range rows {
		set[r.G] = true
	}
	var out []int
	for g := range set {
		out = append(out, g)
	}
	sort.Ints(out)
	return out
}

// Write implements Store.
func (m *MemStore) Write(ctx context.Context, _ int, w WriteSpec) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	groups := groupsOf(w.Rows)
	if m.Atomic {
		m.global.Lock()
		defer m.global.Unlock()
	}
	if !w.Retire && m.FailRate > 0 && m.rand() < m.FailRate {
		if m.AbortApplies {
			m.apply(groups[0], w.Rows, w.Tx, false)
		}
		return Definite(errors.New("memstore: injected failure"))
	}
	apply := groups
	var infoErr error
	if m.InfoRate > 0 && m.rand() < m.InfoRate {
		apply = groups[:len(groups)/2] // a prefix of the groups
		infoErr = errors.New("memstore: indeterminate")
	}
	lose := false
	if m.LoseEvery > 0 && !w.Retire && infoErr == nil {
		m.rngMu.Lock()
		m.nw++
		lose = m.nw%m.LoseEvery == 0
		m.rngMu.Unlock()
	}
	for i, g := range apply {
		if i > 0 {
			m.pause()
		}
		rows := w.Rows
		if lose && g == groups[len(groups)-1] {
			rows = nil
		}
		m.apply(g, rows, w.Tx, w.Retire)
	}
	return infoErr
}

func (m *MemStore) collect(match func(k, tx int64) bool, pausing bool) []Seen {
	by := map[int64][]int64{}
	for g := 0; g < m.Groups; g++ {
		if g > 0 && pausing {
			m.pause()
		}
		m.mu[g].RLock()
		for k, tx := range m.rows[g] {
			if match(k, tx) {
				by[tx] = append(by[tx], k)
			}
		}
		m.mu[g].RUnlock()
	}
	out := make([]Seen, 0, len(by))
	for tx, keys := range by {
		sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
		if m.DuplicateRow {
			keys = append(keys, keys[0])
		}
		out = append(out, Seen{Tx: tx, Keys: keys})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tx < out[j].Tx })
	return out
}

// Read implements Store.
func (m *MemStore) Read(ctx context.Context, _ int, r ReadSpec) ([]Seen, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.Atomic {
		m.global.RLock()
		defer m.global.RUnlock()
	}
	if r.Shape == ShapeKeys {
		set := make(map[int64]bool, len(r.Keys))
		for _, k := range r.Keys {
			set[k] = true
		}
		return m.collect(func(k, _ int64) bool { return set[k] }, true), nil
	}
	return m.collect(func(_, tx int64) bool { return tx >= r.Lo }, true), nil
}

// FinalRead implements Store.
func (m *MemStore) FinalRead(ctx context.Context) ([]Seen, error) {
	m.global.RLock()
	defer m.global.RUnlock()
	return m.collect(func(_, _ int64) bool { return true }, false), nil
}
