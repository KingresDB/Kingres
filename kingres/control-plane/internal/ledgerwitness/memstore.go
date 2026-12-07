// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// MemStore is a Store in memory with the behaviour of the one in PostgreSQL that the tests rely on: the term guard (a write under another term is
// scheduler.ErrDeposed), the unique name and key, the revision compare and swap, and the cascade of a delete.
type MemStore struct {
	mu     sync.Mutex
	term   scheduler.Term
	rows   map[int64]*Row
	next   int64
	set    Settings
	states map[[2]int64]State
	cosigs map[[3]int64]Cosignature
	// Hook, when set, is called at the start of every write with its kind; an error it returns is the error of the write, which changes nothing.
	Hook func(kind string) error
	// Now is the clock of the "database" (time.Now when nil).
	Now func() time.Time
}

// NewMemStore returns an empty store holding term 1 and the default settings.
func NewMemStore() *MemStore {
	return &MemStore{term: 1, rows: map[int64]*Row{}, next: 1, set: DefaultSettings(), states: map[[2]int64]State{}, cosigs: map[[3]int64]Cosignature{}}
}

// SetTerm sets the stored term (a new leader).
func (m *MemStore) SetTerm(t scheduler.Term) { m.mu.Lock(); m.term = t; m.mu.Unlock() }

func (m *MemStore) now() time.Time {
	if m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}

func (m *MemStore) guard(term scheduler.Term, kind string) error {
	if m.Hook != nil {
		if err := m.Hook(kind); err != nil {
			return err
		}
	}
	if term != m.term {
		return scheduler.ErrDeposed
	}
	return nil
}

// Witnesses implements Store.
func (m *MemStore) Witnesses(context.Context) ([]Row, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Row
	for _, r := range m.rows {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Witness implements Store.
func (m *MemStore) Witness(_ context.Context, id int64) (Row, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok {
		return Row{}, ErrNotFound
	}
	return *r, nil
}

func (m *MemStore) taken(r Row, except int64) bool {
	for _, x := range m.rows {
		if x.ID != except && (x.Name == r.Name || x.VKey == r.VKey) {
			return true
		}
	}
	return false
}

// Create implements Store.
func (m *MemStore) Create(_ context.Context, term scheduler.Term, r Row) (Row, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.guard(term, "create"); err != nil {
		return Row{}, err
	}
	if m.taken(r, 0) {
		return Row{}, ErrExists
	}
	r.ID, r.Revision = m.next, 1
	m.next++
	r.CreatedAt, r.UpdatedAt = m.now(), m.now()
	if r.Enabled {
		t := m.now()
		r.EnabledSince = &t
	}
	c := r
	m.rows[r.ID] = &c
	return r, nil
}

// Update implements Store.
func (m *MemStore) Update(_ context.Context, term scheduler.Term, r Row, expect int64) (Row, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.guard(term, "update"); err != nil {
		return Row{}, err
	}
	old, ok := m.rows[r.ID]
	if !ok {
		return Row{}, ErrNotFound
	}
	if old.Revision != expect {
		return Row{}, ErrConflict
	}
	if m.taken(Row{Name: r.Name, VKey: old.VKey}, r.ID) {
		return Row{}, ErrExists
	}
	n := *old
	n.Name, n.SubmissionURL, n.MonitorURL, n.Operator, n.Independent = r.Name, r.SubmissionURL, r.MonitorURL, r.Operator, r.Independent
	if r.Enabled && !old.Enabled {
		t := m.now()
		n.EnabledSince = &t
	}
	if !r.Enabled {
		n.EnabledSince = nil
	}
	n.Enabled = r.Enabled
	n.Revision++
	n.UpdatedAt = m.now()
	m.rows[r.ID] = &n
	return n, nil
}

// Delete implements Store.
func (m *MemStore) Delete(_ context.Context, term scheduler.Term, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.guard(term, "delete"); err != nil {
		return err
	}
	if _, ok := m.rows[id]; !ok {
		return ErrNotFound
	}
	delete(m.rows, id)
	for k := range m.states {
		if k[0] == id {
			delete(m.states, k)
		}
	}
	for k := range m.cosigs {
		if k[0] == id {
			delete(m.cosigs, k)
		}
	}
	return nil
}

// Settings implements Store.
func (m *MemStore) Settings(context.Context) (Settings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.set, nil
}

// SetSettings implements Store.
func (m *MemStore) SetSettings(_ context.Context, term scheduler.Term, s Settings) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.guard(term, "settings"); err != nil {
		return err
	}
	m.set = s
	return nil
}

// States implements Store.
func (m *MemStore) States(context.Context) ([]State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []State
	for _, s := range m.states {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].WitnessID != out[j].WitnessID {
			return out[i].WitnessID < out[j].WitnessID
		}
		return out[i].LogID < out[j].LogID
	})
	return out, nil
}

func (m *MemStore) checkRev(id, rev int64) error {
	r, ok := m.rows[id]
	if !ok {
		return ErrNotFound
	}
	if r.Revision != rev {
		return ErrConflict
	}
	return nil
}

// PutCosignature implements Store.
func (m *MemStore) PutCosignature(_ context.Context, term scheduler.Term, c Cosignature, st State, rev int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.guard(term, "cosignature"); err != nil {
		return err
	}
	if err := m.checkRev(c.WitnessID, rev); err != nil {
		return err
	}
	k := [3]int64{c.WitnessID, c.LogID, c.Size}
	if old, ok := m.cosigs[k]; !ok || c.Time > old.Time {
		c.Sig = append([]byte(nil), c.Sig...)
		c.StoredAt = m.now()
		m.cosigs[k] = c
	}
	m.states[[2]int64{st.WitnessID, st.LogID}] = st
	return nil
}

// PutState implements Store.
func (m *MemStore) PutState(_ context.Context, term scheduler.Term, st State, rev int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.guard(term, "state"); err != nil {
		return err
	}
	if err := m.checkRev(st.WitnessID, rev); err != nil {
		return err
	}
	m.states[[2]int64{st.WitnessID, st.LogID}] = st
	return nil
}

// Cosignatures implements Store.
func (m *MemStore) Cosignatures(_ context.Context, logID, size int64) ([]Cosignature, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Cosignature
	for k, c := range m.cosigs {
		if k[1] == logID && k[2] == size {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
