// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"bytes"
	"context"
	"sort"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// Switcher moves a table from snapshotting to mirrored (design section 7, mirrored_at): when the last chunk of a table was made it waits for the committed position to pass
// that chunk's position, then, between two groups of the applier loop (the same goroutine, so no transaction is half in one mode), records the table as mirrored with the
// position and turns the lenient mode of the applier off for it. Every later transaction of the table is strict. A crash between the record and the switch leaves the
// record ahead: the next start reads mirrored tables as strict, and the position is above the chunk's, so that is right; a crash before the record leaves the table lenient
// for a while longer, which is safe.
type Switcher struct {
	// Mark records the table as mirrored at the position (state, mirrored_at).
	Mark func(ctx context.Context, table string, at cce.Position) error

	mu      sync.Mutex
	waiting map[string]cce.Position
	tables  map[string]*applier.Table
}

// Register tells the switcher which applier table a source table is (the loop's OnStructure calls it).
func (s *Switcher) Register(name string, t *applier.Table) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tables == nil {
		s.tables = map[string]*applier.Table{}
	}
	s.tables[name] = t
}

// SnapshotComplete is called by the Merger when the last chunk of a table was made, at the position of its transaction.
func (s *Switcher) SnapshotComplete(name string, at cce.Position) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting == nil {
		s.waiting = map[string]cce.Position{}
	}
	s.waiting[name] = at
}

// Forget drops the waiting of a table whose snapshot restarted.
func (s *Switcher) Forget(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.waiting, name)
}

// Committed is called after a group committed up to a position; it returns the tables that became mirrored.
func (s *Switcher) Committed(ctx context.Context, committed cce.Position) ([]string, error) {
	s.mu.Lock()
	var due []string
	for n, at := range s.waiting {
		if bytes.Compare(at.Order, committed.Order) <= 0 {
			due = append(due, n)
		}
	}
	s.mu.Unlock()
	sort.Strings(due)
	for _, n := range due {
		if s.Mark != nil {
			if err := s.Mark(ctx, n, committed); err != nil {
				return nil, err
			}
		}
		s.mu.Lock()
		if t := s.tables[n]; t != nil {
			t.Lenient = false
		}
		delete(s.waiting, n)
		s.mu.Unlock()
	}
	return due, nil
}
