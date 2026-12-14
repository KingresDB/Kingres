// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"bytes"
	"encoding/json"
	"sync"
)

// Cursors is the resume state of the incremental snapshot (design section 7): the key of the last row of the last chunk of each table that is being copied, and the tables
// that are complete. It is written in the progress row, in the same cluster transaction as the chunk it describes, so a crash resumes a table where its last committed chunk
// ended instead of starting it again.
type Cursors struct {
	Keys map[string][]string `json:"cursors,omitempty"`
	Done []string            `json:"done,omitempty"`
}

type cursorEntry struct {
	order []byte
	cur   Cursors
}

// CursorLog connects the Merger to the progress row. The Merger records the cursors after every chunk, at the order (position) of the chunk's transaction; the store asks,
// when the applier commits a group up to a position, for the newest record at or below that position, so the row never runs ahead of the rows that are committed with it
// and never behind a chunk that is. Records at or below the answered position are dropped.
type CursorLog struct {
	mu      sync.Mutex
	entries []cursorEntry
}

// Record notes the cursors after the chunk at order. The orders are not decreasing (the stream is in order).
func (l *CursorLog) Record(order []byte, c Cursors) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, cursorEntry{order: append([]byte(nil), order...), cur: c})
}

// At returns the newest record whose order is not above the committed order; ok is false when none is (the row keeps what it holds).
func (l *CursorLog) At(order []byte) (c Cursors, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for n < len(l.entries) && bytes.Compare(l.entries[n].order, order) <= 0 {
		n++
	}
	if n == 0 {
		return Cursors{}, false
	}
	c = l.entries[n-1].cur
	l.entries = l.entries[n:]
	return c, true
}

// JSON is the text kept in the row.
func (c Cursors) JSON() []byte {
	b, _ := json.Marshal(c)
	return b
}

// ParseCursors reads the text of the row (empty or null: nothing is copied yet).
func ParseCursors(b []byte) (Cursors, error) {
	var c Cursors
	if len(b) == 0 || string(b) == "null" {
		return c, nil
	}
	err := json.Unmarshal(b, &c)
	return c, err
}

// IsDone says whether a table is recorded as completely copied.
func (c Cursors) IsDone(table string) bool {
	for _, d := range c.Done {
		if d == table {
			return true
		}
	}
	return false
}

// Forget drops what is recorded for the tables: they are copied again from their first row.
func (c *Cursors) Forget(tables ...string) {
	for _, t := range tables {
		delete(c.Keys, t)
		kept := c.Done[:0]
		for _, d := range c.Done {
			if d != t {
				kept = append(kept, d)
			}
		}
		c.Done = kept
	}
}
