// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// MemStore is a credential store that holds everything in memory and keeps the rules of the real one that the service depends on: an id has one binding for ever,
// a read names the binding of the use and is refused when it is not the sealed one, and a check that refuses leaves the old values in force. It counts what is
// asked of it. It is exported to the external test package of this directory only.
type MemStore struct {
	// Down lists the servers that are not ready (nil: all are).
	Down []string
	// RemoveErr, when set, is what Remove answers (the secret stays).
	RemoveErr error
	// OnWrite runs inside Write, before anything is stored (the race tests hold a writer there).
	OnWrite func(w Write)

	Mu     sync.Mutex
	Data   map[string]Secrets
	Bound  map[string]string // the canonical binding of each id
	Gen    map[string]int64
	Writes int
	// LastDeadline is the deadline of the context of the last write (zero: none).
	LastDeadline time.Time
	Reads        int
	Owners       map[string]int64 // the owner of each id
	n            int
}

// NewMemStore makes a store; ready false makes NotReady name a server.
func NewMemStore(ready bool) *MemStore {
	m := &MemStore{Data: map[string]Secrets{}, Bound: map[string]string{}, Gen: map[string]int64{}, Owners: map[string]int64{}}
	if !ready {
		m.Down = []string{"s2"}
	}
	return m
}

// NotReady implements SecretStore.
func (m *MemStore) NotReady(context.Context) ([]string, error) { return m.Down, nil }

// Write implements SecretStore.
func (m *MemStore) Write(ctx context.Context, w Write) (Written, error) {
	if f := m.OnWrite; f != nil {
		f(w)
	}
	canon, err := w.Binding.Canonical()
	if err != nil {
		return Written{}, err
	}
	m.Mu.Lock()
	defer m.Mu.Unlock()
	m.LastDeadline, _ = ctx.Deadline()
	id := w.ID
	if id == "" {
		m.n++
		id = fmt.Sprintf("s-%024d", m.n)
	} else if b, ok := m.Bound[id]; ok && b != canon {
		return Written{ID: id}, credsvc.ErrBindingChange
	}
	if w.Check != nil {
		if err := w.Check(ctx, w.Secrets); err != nil {
			return Written{ID: id}, fmt.Errorf("%w", ErrCheckFailed)
		}
	}
	m.Writes++
	cp := Secrets{}
	for k, v := range w.Secrets {
		cp[k] = append([]byte(nil), v...)
	}
	m.Data[id], m.Bound[id], m.Owners[id] = cp, canon, w.Owner
	m.Gen[id]++
	return Written{ID: id, Generation: m.Gen[id]}, nil
}

// Read implements SecretStore.
func (m *MemStore) Read(_ context.Context, id string, b secretstore.ConnectionBinding) (Secrets, error) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	m.Reads++
	s, ok := m.Data[id]
	if !ok {
		return nil, secretstore.ErrNotFound
	}
	canon, err := b.Canonical()
	if err != nil || canon != m.Bound[id] {
		return nil, secretstore.ErrBindingMismatch
	}
	cp := Secrets{}
	for k, v := range s {
		cp[k] = append([]byte(nil), v...)
	}
	return cp, nil
}

// Remove implements SecretStore.
func (m *MemStore) Remove(_ context.Context, id string) error {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.RemoveErr != nil {
		return m.RemoveErr
	}
	delete(m.Data, id)
	delete(m.Bound, id)
	delete(m.Owners, id)
	return nil
}

var (
	_ SecretStore = (*MemStore)(nil)
	_             = errors.New
)

// Lose drops the values of a secret and keeps its record, as a restored cluster or a lost key does: every read answers not found and a write is the next generation.
func (m *MemStore) Lose(id string) {
	m.Mu.Lock()
	defer m.Mu.Unlock()
	delete(m.Data, id)
}
