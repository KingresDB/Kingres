// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"sort"
	"sync"
	"time"
)

// DBState is what kingresd keeps in the system database about the atomic visibility of one database (migration 0058). The mode here is the stage the
// last finished task reached; the nodes' own settings are read back and compared, never trusted from here.
type DBState struct {
	Database string
	Mode     Mode
	Scope    Scope
	// ClusterReady is the cluster readiness of the database (design 4.1, N1): false from the moment a task or the keeper enters a gap until the
	// readiness is restored; GapReason says why.
	ClusterReady bool
	GapReason    string
	// CatalogVersion grows with every cluster state that is pushed; ExpectedHash is the settings hash pushed with it.
	CatalogVersion int64
	ExpectedHash   string
	// GapGen is the number of the present gap: it grows every time a gap is entered (a task, the hook after a promotion, the keeper that noticed a promotion).
	// What was decided about one gap (the age of it, the restore) is dropped when the number differs (review H2, M4, M5).
	GapGen int64
	// Primaries is the node that was the primary of each group when the state was last looked at; the keeper compares it with the catalog and enters a
	// gap for a group whose primary changed without the failover hook having said so (review H3).
	Primaries map[int32]int32
	// UpdatedAt and UpdatedBy are for display (the wall clock is never used for a decision).
	UpdatedAt time.Time
	UpdatedBy string
}

// KillState is the cluster-wide kill switch that the keeper makes every node agree with.
type KillState struct {
	Active bool
	Since  time.Time
	By     string
}

// Store keeps the state. Only the manager leader writes it; the methods are one statement each.
type Store interface {
	// Get returns the state of a database; a database that has none is off, autocommit and not ready, with no error.
	Get(ctx context.Context, db string) (DBState, error)
	// Put writes the state of a database.
	Put(ctx context.Context, s DBState) error
	// List returns every database that has a state, by name.
	List(ctx context.Context) ([]DBState, error)
	// Delete forgets a database (it was dropped).
	Delete(ctx context.Context, db string) error
	// Kill and PutKill read and write the kill switch.
	Kill(ctx context.Context) (KillState, error)
	PutKill(ctx context.Context, k KillState) error
}

func copyState(s DBState) DBState {
	if s.Primaries != nil {
		m := make(map[int32]int32, len(s.Primaries))
		for k, v := range s.Primaries {
			m[k] = v
		}
		s.Primaries = m
	}
	return s
}

func zeroState(db string) DBState {
	return DBState{Database: db, Mode: ModeOff, Scope: ScopeAutocommit}
}

// MemStore is a Store in memory (tests).
type MemStore struct {
	mu   sync.Mutex
	dbs  map[string]DBState
	kill KillState
	// FailPut, when set, makes Put fail (tests).
	FailPut func(DBState) error
}

// NewMemStore returns an empty store.
func NewMemStore() *MemStore { return &MemStore{dbs: map[string]DBState{}} }

// Get implements Store.
func (m *MemStore) Get(_ context.Context, db string) (DBState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.dbs[db]; ok {
		return copyState(s), nil
	}
	return zeroState(db), nil
}

// Put implements Store.
func (m *MemStore) Put(_ context.Context, s DBState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.FailPut != nil {
		if err := m.FailPut(s); err != nil {
			return err
		}
	}
	m.dbs[s.Database] = copyState(s)
	return nil
}

// List implements Store.
func (m *MemStore) List(context.Context) ([]DBState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]DBState, 0, len(m.dbs))
	for _, s := range m.dbs {
		out = append(out, copyState(s))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Database < out[j].Database })
	return out, nil
}

// Delete implements Store.
func (m *MemStore) Delete(_ context.Context, db string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.dbs, db)
	return nil
}

// Kill implements Store.
func (m *MemStore) Kill(context.Context) (KillState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.kill, nil
}

// PutKill implements Store.
func (m *MemStore) PutKill(_ context.Context, k KillState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.kill = k
	return nil
}
