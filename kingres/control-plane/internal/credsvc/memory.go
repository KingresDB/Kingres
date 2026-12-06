// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"sort"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// MemRecords is a RecordStore in memory, for the tests of this package and of the owners that call it.
type MemRecords struct {
	mu sync.Mutex
	m  map[string]Record
	// Err, when set, is returned by every call (the system database is not reachable).
	Err error
}

// NewMemRecords makes an empty record store.
func NewMemRecords() *MemRecords { return &MemRecords{m: map[string]Record{}} }

// Get implements RecordStore.
func (r *MemRecords) Get(_ context.Context, id string) (Record, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Err != nil {
		return Record{}, false, r.Err
	}
	v, ok := r.m[id]
	return v, ok, nil
}

// Put implements RecordStore.
func (r *MemRecords) Put(_ context.Context, rec Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Err != nil {
		return r.Err
	}
	r.m[rec.ID] = rec
	return nil
}

// List implements RecordStore.
func (r *MemRecords) List(_ context.Context) ([]Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Err != nil {
		return nil, r.Err
	}
	out := make([]Record, 0, len(r.m))
	for _, v := range r.m {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// MemOwners is an Owners in memory: the binding that each owner carries and the references of each secret.
type MemOwners struct {
	mu       sync.Mutex
	bindings map[OwnerRef]secretstore.Binding
	refs     map[string][]OwnerRef
}

// NewMemOwners makes an empty owner registry.
func NewMemOwners() *MemOwners {
	return &MemOwners{bindings: map[OwnerRef]secretstore.Binding{}, refs: map[string][]OwnerRef{}}
}

// SetBinding registers an owner and its binding.
func (o *MemOwners) SetBinding(ref OwnerRef, b secretstore.Binding) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.bindings[ref] = b
}

// SetReferences sets the owners that reference a secret.
func (o *MemOwners) SetReferences(id string, refs ...OwnerRef) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.refs[id] = refs
}

// Binding implements Owners.
func (o *MemOwners) Binding(_ context.Context, ref OwnerRef, kind secretstore.Kind) (secretstore.Binding, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	b, ok := o.bindings[ref]
	if !ok || b.SecretKind() != kind {
		return nil, ErrOwnerBinding
	}
	return b, nil
}

// References implements Owners.
func (o *MemOwners) References(_ context.Context, id string) ([]OwnerRef, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]OwnerRef(nil), o.refs[id]...), nil
}
