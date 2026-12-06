// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"sort"
	"sync"
	"time"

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

// Put implements RecordStore (the same version check as the table).
func (r *MemRecords) Put(_ context.Context, rec *Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Err != nil {
		return r.Err
	}
	cur, have := r.m[rec.ID]
	if (!have && rec.Version != 0) || (have && cur.Version != rec.Version) {
		return ErrConflict
	}
	rec.Version++
	keep := rec.LastUsedAt
	if have {
		keep = cur.LastUsedAt
	}
	stored := *rec
	stored.LastUsedAt = keep
	r.m[rec.ID] = stored
	return nil
}

// Touch implements RecordStore.
func (r *MemRecords) Touch(_ context.Context, id string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Err != nil {
		return r.Err
	}
	if cur, ok := r.m[id]; ok && !cur.Deleted {
		cur.LastUsedAt = at
		r.m[id] = cur
	}
	return nil
}

// Restore overwrites a record without any check: what a restore of the system database from an older copy does (tests).
func (r *MemRecords) Restore(rec Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.m[rec.ID] = rec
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
